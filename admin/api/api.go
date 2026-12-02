package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golitespeed/admin/auth"
	"golitespeed/internal/cache"
	"golitespeed/internal/config"
	"golitespeed/internal/logging"
	"golitespeed/internal/metrics"
	"golitespeed/internal/vhost"
)

// Server exposes the GoLiteSpeed Management REST API and serves the Vue Admin Dashboard.
type Server struct {
	cfg     *config.Config
	vhosts  *vhost.Manager
	cache   *cache.Store
	metrics *metrics.Collector
	logger  *logging.Logger
	auth    *auth.Manager
	httpSrv *http.Server
}

// New creates an Admin API & Dashboard server.
func New(
	cfg *config.Config,
	vhosts *vhost.Manager,
	cacheStore *cache.Store,
	collector *metrics.Collector,
	logger *logging.Logger,
) *Server {
	s := &Server{
		cfg:     cfg,
		vhosts:  vhosts,
		cache:   cacheStore,
		metrics: collector,
		logger:  logger,
		auth:    auth.NewManager(cfg.Admin.Username, cfg.Admin.Password, cfg.Admin.AuthSecret, 24*time.Hour),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/auth/login", s.handleLogin)
	mux.HandleFunc("/api/stats", s.requireAuth(s.handleStats))
	mux.HandleFunc("/api/domains", s.requireAuth(s.handleDomains))
	mux.HandleFunc("/api/domains/", s.requireAuth(s.handleDomainByName))
	mux.HandleFunc("/api/php", s.requireAuth(s.handlePHP))
	mux.HandleFunc("/api/cache", s.requireAuth(s.handleCache))
	mux.HandleFunc("/api/cache/purge", s.requireAuth(s.handleCachePurge))
	mux.HandleFunc("/api/logs", s.requireAuth(s.handleLogs))
	mux.HandleFunc("/api/config", s.requireAuth(s.handleConfig))
	mux.Handle("/", s.spaHandler())

	s.httpSrv = &http.Server{
		Addr:              cfg.Admin.Listen,
		Handler:           withCORS(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s
}

func (s *Server) Start() error {
	if !s.cfg.Admin.Enabled {
		return nil
	}
	go func() {
		s.logger.Slog.Info("admin dashboard listening", "addr", s.cfg.Admin.Listen)
		if err := s.httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Slog.Error("admin server stopped", "error", err)
		}
	}()
	return nil
}

func (s *Server) Shutdown(ctx context.Context) error {
	if !s.cfg.Admin.Enabled || s.httpSrv == nil {
		return nil
	}
	return s.httpSrv.Shutdown(ctx)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	token, err := s.auth.Authenticate(req.Username, req.Password)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"token":    token,
		"username": req.Username,
	})
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hdr := r.Header.Get("Authorization")
		token := strings.TrimPrefix(hdr, "Bearer ")
		if hdr == "" || token == hdr {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if _, ok := s.auth.Verify(token); !ok {
			writeError(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"server":  s.cfg.Server.Name,
		"version": "0.1.0",
	})
}

func (s *Server) handleStats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"metrics": s.metrics.Snapshot(),
		"cache":   s.cache.Stats(),
		"domains": len(s.vhosts.List()),
	})
}

func (s *Server) handleDomains(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"domains": s.vhosts.List(),
		})
	case http.MethodPost:
		var req struct {
			Domain      string                    `json:"domain"`
			Aliases     []string                  `json:"aliases"`
			Root        string                    `json:"root"`
			PHPVersion  string                    `json:"php_version"`
			PHPSocket   string                    `json:"php_socket"`
			ProxyRoutes []config.ProxyRouteConfig `json:"proxy_routes"`
			Enabled     *bool                     `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
		req.Domain = strings.TrimSpace(strings.ToLower(req.Domain))
		if req.Domain == "" || req.Root == "" {
			writeError(w, http.StatusBadRequest, "domain and root are required")
			return
		}
		ver := req.PHPVersion
		if ver == "" {
			ver = s.cfg.PHP.DefaultVersion
		}
		sock := req.PHPSocket
		if sock == "" {
			if pv, ok := s.cfg.PHP.Versions[ver]; ok {
				sock = pv.Socket
			}
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		site := &vhost.Site{
			Domain:      req.Domain,
			Aliases:     req.Aliases,
			Root:        req.Root,
			PHPVersion:  ver,
			PHPSocket:   sock,
			IndexFiles:  []string{"index.php", "index.html"},
			ProxyRoutes: req.ProxyRoutes,
			Enabled:     enabled,
		}
		s.vhosts.Add(site)
		writeJSON(w, http.StatusCreated, site)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleDomainByName(w http.ResponseWriter, r *http.Request) {
	domain := strings.TrimPrefix(r.URL.Path, "/api/domains/")
	if domain == "" {
		writeError(w, http.StatusBadRequest, "domain is required")
		return
	}
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.vhosts.Remove(domain) {
		writeError(w, http.StatusNotFound, "domain not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": domain})
}

func (s *Server) handlePHP(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.cfg.PHP)
}

func (s *Server) handleCache(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.cache.Stats())
}

func (s *Server) handleCachePurge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Domain string `json:"domain"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	purged := s.cache.Purge(strings.TrimSpace(strings.ToLower(req.Domain)))
	writeJSON(w, http.StatusOK, map[string]any{
		"purged": purged,
		"domain": req.Domain,
	})
}

func (s *Server) handleLogs(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": s.logger.Recent(100),
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.cfg)
}

func (s *Server) spaHandler() http.Handler {
	dist := s.cfg.Admin.DistDir
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dist == "" {
			http.NotFound(w, r)
			return
		}
		clean := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
		target := filepath.Join(dist, clean)
		if info, err := os.Stat(target); err == nil && !info.IsDir() {
			http.ServeFile(w, r, target)
			return
		}
		index := filepath.Join(dist, "index.html")
		if _, err := os.Stat(index); err == nil {
			http.ServeFile(w, r, index)
			return
		}
		http.Error(w, "Dashboard UI not built. Run npm run build in admin/dashboard.", http.StatusNotFound)
	})
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
