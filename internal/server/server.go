package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go/http3"
	"github.com/valyala/fasthttp"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"golitespeed/internal/cache"
	"golitespeed/internal/compression"
	"golitespeed/internal/config"
	"golitespeed/internal/logging"
	"golitespeed/internal/metrics"
	"golitespeed/internal/php"
	"golitespeed/internal/rewrite"
	"golitespeed/internal/security"
	"golitespeed/internal/static"
	"golitespeed/internal/vhost"
)

var (
	cacheHitSlice       = []string{"hit"}
	gzipEncodingSlice   = []string{"gzip"}
	acceptEncodingSlice = []string{"Accept-Encoding"}
	respBufPool         = sync.Pool{
		New: func() any {
			return &bufferedResponse{
				header: make(http.Header, 8),
				status: http.StatusOK,
			}
		},
	}
)

// Server is the GoLiteSpeed core HTTP/HTTPS/HTTP3 request pipeline.
type Server struct {
	cfg          *config.Config
	vhosts       *vhost.Manager
	phpBack      php.Backend
	cache        *cache.Store
	rewrite      *rewrite.Engine
	guard        *security.Guard
	metrics      *metrics.Collector
	logger       *logging.Logger
	servers      []*http.Server
	h3Servers    []*http3.Server
	fastServers  []*fasthttp.Server
	fastFallback fasthttp.RequestHandler
	fastACME     fasthttp.RequestHandler
	autocertMgr  *autocert.Manager
	fastCWD      string
	phpPaths     sync.Map // phpStatKey -> *phpStatEntry
	proxies      sync.Map // target string -> *httputil.ReverseProxy
	serverHdr    []string
}

// New constructs a core Server instance.
func New(
	cfg *config.Config,
	vhosts *vhost.Manager,
	phpBack php.Backend,
	cacheStore *cache.Store,
	collector *metrics.Collector,
	logger *logging.Logger,
) *Server {
	s := &Server{
		cfg:     cfg,
		vhosts:  vhosts,
		phpBack: phpBack,
		cache:   cacheStore,
		rewrite: rewrite.NewEngine(),
		guard: security.NewGuard(security.Config{
			AllowIPs:       cfg.Security.AllowIPs,
			DenyIPs:        cfg.Security.DenyIPs,
			RateLimitRPS:   cfg.Security.RateLimitRPS,
			RateLimitBurst: cfg.Security.RateLimitBurst,
		}),
		metrics:   collector,
		logger:    logger,
		serverHdr: []string{cfg.Server.Name},
	}
	if cfg.Server.TLS.AutoSSL.Enabled {
		cacheDir := cfg.Server.TLS.AutoSSL.CacheDir
		if cacheDir == "" {
			cacheDir = "./data/certs"
		}
		_ = os.MkdirAll(cacheDir, 0700)
		mgr := &autocert.Manager{
			Prompt: autocert.AcceptTOS,
			Email:  cfg.Server.TLS.AutoSSL.Email,
			Cache:  autocert.DirCache(cacheDir),
			HostPolicy: func(_ context.Context, host string) error {
				site := s.vhosts.Resolve(host)
				if site == nil || !site.Enabled {
					return errors.New("autocert: host not configured")
				}
				return nil
			},
		}
		if cfg.Server.TLS.AutoSSL.Staging {
			mgr.Client = &acme.Client{DirectoryURL: "https://acme-staging-v02.api.letsencrypt.org/directory"}
		}
		s.autocertMgr = mgr
	}
	s.initFastHTTP()
	return s
}

// Start launches HTTP/HTTPS listeners defined in config.
func (s *Server) Start() error {
	autoSSL := s.cfg.Server.TLS.AutoSSL.Enabled && s.autocertMgr != nil
	for _, addr := range s.cfg.Server.Listen {
		if !s.cfg.Server.TLS.Enabled || autoSSL {
			fsrv := &fasthttp.Server{
				Handler:            s.handleFastHTTP,
				Name:               s.cfg.Server.Name,
				ReadTimeout:        10 * time.Second,
				IdleTimeout:        60 * time.Second,
				DisableKeepalive:   false,
				ReduceMemoryUsage:  false,
				MaxConnsPerIP:      0,
				MaxRequestsPerConn: 0,
			}
			s.fastServers = append(s.fastServers, fsrv)
			go func(listenAddr string, srv *fasthttp.Server) {
				s.logger.Slog.Info("listening (fasthttp)", "addr", listenAddr, "tls", false, "autossl", autoSSL)
				if err := srv.ListenAndServe(listenAddr); err != nil {
					s.logger.Slog.Error("fasthttp listener stopped", "addr", listenAddr, "error", err)
				}
			}(addr, fsrv)
			if !autoSSL {
				continue
			}
		}

		httpsAddr := addr
		if autoSSL {
			httpsAddr = s.cfg.Server.TLS.HTTPSListen
			if httpsAddr == "" {
				httpsAddr = ":443"
			}
		}

		var tlsCfg *tls.Config
		if autoSSL {
			tlsCfg = s.autocertMgr.TLSConfig()
			tlsCfg.MinVersion = tls.VersionTLS12
		} else {
			tlsCfg = &tls.Config{
				MinVersion: tls.VersionTLS12,
			}
		}
		srv := &http.Server{
			Addr:              httpsAddr,
			Handler:           s,
			TLSConfig:         tlsCfg,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
		s.servers = append(s.servers, srv)

		go func(httpSrv *http.Server, useAutoSSL bool) {
			s.logger.Slog.Info("listening", "addr", httpSrv.Addr, "tls", true, "autossl", useAutoSSL, "http2", s.cfg.Server.Protocols.HTTP2)
			certFile, keyFile := s.cfg.Server.TLS.CertFile, s.cfg.Server.TLS.KeyFile
			if useAutoSSL {
				certFile, keyFile = "", ""
			}
			err := httpSrv.ListenAndServeTLS(certFile, keyFile)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.logger.Slog.Error("listener stopped", "addr", httpSrv.Addr, "error", err)
			}
		}(srv, autoSSL)

		if s.cfg.Server.Protocols.HTTP3 {
			h3Srv := &http3.Server{
				Addr:      httpsAddr,
				Handler:   s,
				TLSConfig: http3.ConfigureTLSConfig(tlsCfg),
			}
			s.h3Servers = append(s.h3Servers, h3Srv)
			go func(qSrv *http3.Server, useAutoSSL bool) {
				s.logger.Slog.Info("listening (http3/quic)", "addr", qSrv.Addr)
				certFile, keyFile := s.cfg.Server.TLS.CertFile, s.cfg.Server.TLS.KeyFile
				if useAutoSSL {
					certFile, keyFile = "", ""
				}
				if err := qSrv.ListenAndServeTLS(certFile, keyFile); err != nil && !errors.Is(err, http.ErrServerClosed) {
					s.logger.Slog.Error("http3 listener stopped", "addr", qSrv.Addr, "error", err)
				}
			}(h3Srv, autoSSL)
		}
	}
	return nil
}

// Shutdown gracefully stops all listeners.
func (s *Server) Shutdown(ctx context.Context) error {
	var firstErr error
	for _, h3 := range s.h3Servers {
		if err := h3.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, fsrv := range s.fastServers {
		if err := fsrv.ShutdownWithContext(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, srv := range s.servers {
		if err := srv.Shutdown(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ServeHTTP handles incoming web requests across virtual hosts, cache, static files, and PHP.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	s.metrics.IncActive()

	if allowed, reason := s.guard.Allow(r.RemoteAddr); !allowed {
		s.metrics.DecActive()
		s.metrics.IncRequest(0)
		if reason == "rate_limited" {
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
		} else {
			http.Error(w, "Forbidden", http.StatusForbidden)
		}
		return
	}

	if s.cfg.Server.TLS.Enabled && s.cfg.Server.Protocols.HTTP3 && r.ProtoMajor < 3 {
		w.Header().Set("Alt-Svc", `h3=":443"; ma=86400`)
	}

	site := s.vhosts.Resolve(r.Host)
	if site == nil || !site.Enabled {
		s.metrics.DecActive()
		s.metrics.IncRequest(0)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(vhostErrorHTML(r.Host, site != nil && !site.Enabled)))
		return
	}

	// 1. Reject path traversal attempts
	if strings.Contains(r.URL.Path, "..") {
		s.metrics.DecActive()
		s.metrics.IncRequest(0)
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// 1b. Reverse proxy routes (Node.js / Python / Go web applications)
	if target, ok := site.MatchProxy(r.URL.Path); ok {
		s.serveProxy(w, r, target, start)
		return
	}

	reqURI := r.RequestURI
	if reqURI == "" || reqURI[0] != '/' {
		reqURI = r.URL.RequestURI()
	}

	// 2. Fast-path cache hit (zero-alloc header map writes when uncompressed)
	cacheStatus := "BYPASS"
	if !s.cache.ShouldBypass(r) {
		if entry, ok := s.cache.GetPtr(site.Domain, reqURI); ok {
			hdr := w.Header()
			hdr["Server"] = s.serverHdr
			if len(entry.Headers) == 1 && entry.ContentType != "" {
				hdr["Content-Type"] = entry.CTSlice
			} else {
				for k, vals := range entry.Headers {
					for _, v := range vals {
						hdr.Add(k, v)
					}
				}
			}
			hdr["X-Golitespeed-Cache"] = cacheHitSlice
			body, length := entry.Body, entry.CLSlice
			if s.cfg.Compression.Gzip && entry.CanGzip() {
				if len(hdr["Vary"]) == 0 {
					hdr["Vary"] = acceptEncodingSlice
				} else {
					hdr.Add("Vary", "Accept-Encoding")
				}
				if compression.AcceptsGzip(r.Header.Get("Accept-Encoding")) {
					if gz, gzLength := s.cache.Gzip(entry); gz != nil {
						body, length = gz, gzLength
						hdr["Content-Encoding"] = gzipEncodingSlice
					}
				}
			}
			hdr["Content-Length"] = length
			w.WriteHeader(entry.Status)
			n := 0
			if r.Method != http.MethodHead {
				n, _ = w.Write(body)
			}

			s.metrics.DecActive()
			s.metrics.RecordCacheHit(0, int64(n))
			if s.logger.AccessEnabled {
				s.logger.RecordAccess(logging.AccessEntry{
					Timestamp:  start,
					Method:     r.Method,
					Host:       r.Host,
					Path:       r.URL.Path,
					Status:     entry.Status,
					DurationMs: float64(time.Since(start).Microseconds()) / 1000.0,
					Bytes:      int64(n),
					Cache:      "HIT",
					RemoteAddr: r.RemoteAddr,
				})
			}
			return
		}
		s.metrics.IncCacheMiss()
		cacheStatus = "MISS"
	}

	// 3. Slow path (cache miss / dynamic / static): wrap with compression & capture
	compW, finishComp := compression.Wrap(w, r, s.cfg.Compression.Gzip)
	rw := &captureWriter{ResponseWriter: compW, status: http.StatusOK}
	rw.Header().Set("Server", s.cfg.Server.Name)

	// Apply in-memory compiled .htaccess rewrite & Apache directives (with 1s mtime check)
	rwRes := s.rewrite.Apply(site.Root, r)
	for _, hop := range rwRes.Headers {
		if hop.Action == "set" {
			rw.Header().Set(hop.Name, hop.Value)
		} else {
			rw.Header().Add(hop.Name, hop.Value)
		}
	}
	if rwRes.Denied {
		http.Error(rw, "Forbidden", http.StatusForbidden)
		finishComp()
		s.metrics.DecActive()
		s.metrics.IncRequest(rw.bytes)
		return
	}
	if rwRes.CacheDisabled {
		cacheStatus = "BYPASS"
	}
	if rwRes.Modified {
		if rwRes.RedirectURL != "" {
			http.Redirect(rw, r, rwRes.RedirectURL, rwRes.StatusCode)
			finishComp()
			s.metrics.DecActive()
			s.metrics.IncRequest(rw.bytes)
			return
		}
		r.URL.Path = rwRes.Path
		r.URL.RawQuery = rwRes.Query
	}

	// 4. Resolve target file in document root
	targetPath, info, exists := static.ResolvePath(site.Root, r.URL.Path)

	// Directory -> look for index files (index.php, index.html)
	if exists && info.IsDir() {
		foundIndex := false
		for _, idx := range site.IndexFiles {
			cand := filepath.Join(targetPath, idx)
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				targetPath = cand
				info = st
				foundIndex = true
				break
			}
		}
		if !foundIndex {
			http.Error(rw, "Forbidden", http.StatusForbidden)
			finishComp()
			s.metrics.DecActive()
			s.metrics.IncRequest(rw.bytes)
			return
		}
	}

	// 5. Execute PHP if target is .php, or fallback to index.php for WordPress/Laravel pretty URLs
	if exists && strings.HasSuffix(strings.ToLower(targetPath), ".php") {
		s.servePHP(rw, r, site, targetPath, cacheStatus == "MISS")
	} else if !exists {
		frontController := filepath.Join(site.Root, "index.php")
		if _, err := os.Stat(frontController); err == nil && s.cfg.PHP.Enabled {
			s.servePHP(rw, r, site, frontController, cacheStatus == "MISS")
		} else {
			http.NotFound(rw, r)
		}
	} else if info.Size() <= 256*1024 && cacheStatus == "MISS" {
		if data, err := os.ReadFile(targetPath); err == nil {
			ct := http.DetectContentType(data)
			switch filepath.Ext(targetPath) {
			case ".html", ".htm":
				ct = "text/html; charset=utf-8"
			case ".css":
				ct = "text/css; charset=utf-8"
			case ".js":
				ct = "application/javascript; charset=utf-8"
			case ".json":
				ct = "application/json"
			case ".svg":
				ct = "image/svg+xml"
			}
			hdr := make(http.Header, 2)
			hdr.Set("Content-Type", ct)
			s.cache.Set(site.Domain, reqURI, http.StatusOK, hdr, data)
			rw.Header().Set("Content-Type", ct)
			rw.Header().Set("X-GoLiteSpeed-Cache", "miss")
			if rw.Header().Get("Content-Encoding") == "" {
				rw.Header().Set("Content-Length", strconv.Itoa(len(data)))
			}
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write(data)
		} else {
			static.ServeFile(rw, r, targetPath)
		}
	} else {
		static.ServeFile(rw, r, targetPath)
	}

	finishComp()
	s.metrics.DecActive()
	s.metrics.IncRequest(rw.bytes)
	if s.logger.AccessEnabled {
		s.logger.RecordAccess(logging.AccessEntry{
			Timestamp:  start,
			Method:     r.Method,
			Host:       r.Host,
			Path:       r.URL.Path,
			Status:     rw.status,
			DurationMs: float64(time.Since(start).Microseconds()) / 1000.0,
			Bytes:      rw.bytes,
			Cache:      cacheStatus,
			RemoteAddr: r.RemoteAddr,
		})
	}
}

func (s *Server) servePHP(rw *captureWriter, r *http.Request, site *vhost.Site, scriptPath string, canCache bool) {
	if !s.cfg.PHP.Enabled || s.phpBack == nil {
		http.Error(rw, "PHP is disabled", http.StatusServiceUnavailable)
		return
	}

	bufRW := respBufPool.Get().(*bufferedResponse)
	bufRW.reset()
	defer respBufPool.Put(bufRW)

	err := s.phpBack.Execute(r.Context(), bufRW, php.Request{
		Socket:       site.PHPSocket,
		ScriptFile:   scriptPath,
		DocumentRoot: site.Root,
		ScriptName:   "/" + strings.TrimPrefix(filepath.ToSlash(strings.TrimPrefix(scriptPath, site.Root)), "/"),
		HTTPRequest:  r,
	})
	if err != nil {
		s.metrics.IncPHPRequest(true)
		s.logger.Slog.Error("php execution failed", "domain", site.Domain, "script", scriptPath, "error", err)
		http.Error(rw, "Bad Gateway", http.StatusBadGateway)
		return
	}
	s.metrics.IncPHPRequest(false)

	for k, vals := range bufRW.header {
		for _, v := range vals {
			rw.Header().Add(k, v)
		}
	}
	if canCache && bufRW.status == http.StatusOK {
		// Honor LSCache response directives (X-LiteSpeed-Purge, X-LiteSpeed-Cache-Control).
		if purge := bufRW.header.Get("X-LiteSpeed-Purge"); purge != "" {
			if purge == "*" {
				s.cache.Purge(site.Domain)
			} else if strings.HasPrefix(purge, "tag=") {
				for _, t := range strings.Split(strings.TrimPrefix(purge, "tag="), ",") {
					s.cache.PurgeTag(site.Domain, t)
				}
			}
		}

		cc := strings.ToLower(bufRW.header.Get("X-LiteSpeed-Cache-Control"))
		if cc == "" {
			cc = strings.ToLower(bufRW.header.Get("X-GoLiteSpeed-Cache-Control"))
		}
		if r.Method == http.MethodGet && bufRW.header.Get("Content-Encoding") == "" &&
			!strings.Contains(cc, "no-cache") && !strings.Contains(cc, "private") {
			ttl := time.Duration(0)
			for _, part := range strings.Split(cc, ",") {
				part = strings.TrimSpace(part)
				if strings.HasPrefix(part, "max-age=") {
					if sec, err := strconv.Atoi(strings.TrimPrefix(part, "max-age=")); err == nil && sec > 0 {
						ttl = time.Duration(sec) * time.Second
					}
				}
			}
			// Strip Set-Cookie before storing in public L1 cache so guest pages cache safely.
			if bufRW.header.Get("Set-Cookie") != "" {
				bufRW.header.Del("Set-Cookie")
			}
			s.cache.SetWithTTL(site.Domain, r.URL.RequestURI(), bufRW.status, bufRW.header, bufRW.body.Bytes(), ttl)
			rw.Header().Set("X-GoLiteSpeed-Cache", "miss")
		}
	}
	rw.WriteHeader(bufRW.status)
	_, _ = rw.Write(bufRW.body.Bytes())
}

type captureWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *captureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *captureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *captureWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) WriteHeader(statusCode int)  { b.status = statusCode }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *bufferedResponse) reset() {
	clear(b.header)
	b.status = http.StatusOK
	b.body.Reset()
}

func (s *Server) serveProxy(w http.ResponseWriter, r *http.Request, target string, start time.Time) {
	defer s.metrics.DecActive()
	var proxy *httputil.ReverseProxy
	if v, ok := s.proxies.Load(target); ok {
		proxy = v.(*httputil.ReverseProxy)
	} else {
		u, err := url.Parse(target)
		if err != nil {
			s.metrics.IncRequest(0)
			http.Error(w, "Invalid upstream target", http.StatusBadGateway)
			return
		}
		p := httputil.NewSingleHostReverseProxy(u)
		origDirector := p.Director
		p.Director = func(req *http.Request) {
			origDirector(req)
			if req.Header.Get("X-Forwarded-Host") == "" {
				req.Header.Set("X-Forwarded-Host", r.Host)
			}
			if req.Header.Get("X-Forwarded-Proto") == "" {
				if r.TLS != nil {
					req.Header.Set("X-Forwarded-Proto", "https")
				} else {
					req.Header.Set("X-Forwarded-Proto", "http")
				}
			}
		}
		p.ErrorHandler = func(rw http.ResponseWriter, _ *http.Request, err error) {
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
			rw.WriteHeader(http.StatusBadGateway)
			_, _ = rw.Write([]byte("<!DOCTYPE html><html><body style='font-family:sans-serif;background:#0f172a;color:#e2e8f0;padding:48px;text-align:center'><h1>502 Bad Gateway</h1><p>Application upstream (" + target + ") is not responding.</p></body></html>"))
		}
		actual, _ := s.proxies.LoadOrStore(target, p)
		proxy = actual.(*httputil.ReverseProxy)
	}

	cw := &captureWriter{ResponseWriter: w, status: http.StatusOK}
	proxy.ServeHTTP(cw, r)
	s.metrics.IncRequest(cw.bytes)
	if s.logger.AccessEnabled {
		s.logger.RecordAccess(logging.AccessEntry{
			Timestamp:  start,
			Method:     r.Method,
			Host:       r.Host,
			Path:       r.URL.Path,
			Status:     cw.status,
			DurationMs: float64(time.Since(start).Microseconds()) / 1000.0,
			Bytes:      cw.bytes,
			Cache:      "PROXY",
			RemoteAddr: r.RemoteAddr,
		})
	}
}
