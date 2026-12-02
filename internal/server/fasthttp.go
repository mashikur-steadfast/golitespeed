package server

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttpadaptor"

	"golitespeed/internal/compression"
	"golitespeed/internal/logging"
	"golitespeed/internal/lsapi"
	"golitespeed/internal/static"
)

type phpStatKey struct{ root, script string }

type phpStatEntry struct {
	file, root string
	expires    int64
}

var (
	hdrCacheKey       = []byte("X-Golitespeed-Cache")
	hdrCacheHit       = []byte("hit")
	hdrPathDots       = []byte("..")
	hdrCookieName     = []byte("Cookie")
	hdrAcceptEncoding = []byte("Accept-Encoding")
	hdrAuthorization  = []byte("Authorization")
	hdrRange          = []byte("Range")
)

func b2s(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(b), len(b))
}

func (s *Server) initFastHTTP() {
	s.fastFallback = fasthttpadaptor.NewFastHTTPHandler(s)
	if s.autocertMgr != nil {
		s.fastACME = fasthttpadaptor.NewFastHTTPHandler(s.autocertMgr.HTTPHandler(nil))
	}
	// Relative document roots are relative to the server's working directory.
	// Resolve that directory once rather than calling Getwd for each script.
	s.fastCWD, _ = os.Getwd()
}

func (s *Server) handleFastHTTP(ctx *fasthttp.RequestCtx) {
	if s.fastACME != nil && bytes.HasPrefix(ctx.Path(), []byte("/.well-known/acme-challenge/")) {
		s.fastACME(ctx)
		return
	}
	if s.guard.Enabled() {
		if allowed, reason := s.guard.Allow(ctx.RemoteIP().String()); !allowed {
			s.metrics.IncRequest(0)
			if reason == "rate_limited" {
				ctx.Error("Too Many Requests", http.StatusTooManyRequests)
			} else {
				ctx.Error("Forbidden", http.StatusForbidden)
			}
			return
		}
	}

	h := &ctx.Request.Header
	uri, host := h.RequestURI(), h.Host()
	originForm := len(uri) > 0 && uri[0] == '/' && (len(uri) == 1 || uri[1] != '/')
	if !originForm || len(host) == 0 {
		host = ctx.Host()
		if !originForm {
			uri = ctx.RequestURI()
		}
	}
	site := s.vhosts.Resolve(b2s(host))
	if site == nil || !site.Enabled {
		s.metrics.IncRequest(0)
		ctx.SetStatusCode(http.StatusNotFound)
		ctx.SetContentType("text/html; charset=utf-8")
		ctx.SetBodyString(vhostErrorHTML(b2s(host), site != nil && !site.Enabled))
		return
	}

	// Normal origin-form hits use the request target directly. Parse unusual
	// targets before lookup so they still pass the normalized path check.
	var pathBytes []byte
	if !originForm || bytes.IndexByte(uri, '%') >= 0 || bytes.Contains(uri, hdrPathDots) {
		pathBytes = ctx.Path()
		if bytes.Contains(pathBytes, hdrPathDots) {
			s.metrics.IncRequest(0)
			ctx.Error("Forbidden", http.StatusForbidden)
			return
		}
	}

	if len(site.ProxyRoutes) > 0 {
		if _, ok := site.MatchProxy(b2s(ctx.Path())); ok {
			s.fastFallback(ctx)
			return
		}
	}

	canUseCache := s.cache.Enabled() && (ctx.IsGet() || ctx.IsHead()) &&
		len(h.PeekCanonical(hdrCookieName)) == 0 && len(h.PeekCanonical(hdrAuthorization)) == 0 &&
		len(h.PeekCanonical(hdrRange)) == 0
	if canUseCache {
		if entry, ok := s.cache.GetPtr(site.Domain, b2s(uri)); ok {
			resp := &ctx.Response
			resp.SetStatusCode(entry.Status)
			if entry.ContentType != "" {
				resp.Header.SetContentType(entry.ContentType)
			}
			if len(entry.Headers) > 1 || (len(entry.Headers) == 1 && entry.ContentType == "") {
				for key, values := range entry.Headers {
					switch key {
					case "Content-Type", "Content-Length", "Connection", "Transfer-Encoding", "Trailer", "Set-Cookie":
						continue
					}
					for _, value := range values {
						resp.Header.Add(key, value)
					}
				}
			}
			resp.Header.SetCanonical(hdrCacheKey, hdrCacheHit)
			body := entry.Body
			if s.cfg.Compression.Gzip && entry.CanGzip() {
				resp.Header.Add("Vary", "Accept-Encoding")
				if compression.AcceptsGzip(b2s(h.PeekCanonical(hdrAcceptEncoding))) {
					if gz, _ := s.cache.Gzip(entry); gz != nil {
						body = gz
						resp.Header.Set("Content-Encoding", "gzip")
					}
				}
			}
			resp.SetBodyRaw(body)

			n := int64(len(body))
			head := ctx.IsHead()
			if head {
				n = 0
			}
			s.metrics.RecordCacheHit(ctx.ConnID(), n)
			if s.logger.AccessEnabled {
				// Prefer strings owned by the vhost/cache to copying request buffers.
				start := ctx.Time()
				method, logHost := http.MethodGet, site.Domain
				if head {
					method = http.MethodHead
				}
				if b2s(host) != logHost {
					logHost = string(host)
				}
				logPath, _, _ := strings.Cut(entry.URI, "?")
				if path := ctx.Path(); b2s(path) != logPath {
					logPath = string(path)
				}
				s.logger.RecordAccessFrom(logging.AccessEntry{
					Timestamp:  start,
					Method:     method,
					Host:       logHost,
					Path:       logPath,
					Status:     entry.Status,
					DurationMs: float64(time.Since(start).Microseconds()) / 1000.0,
					Bytes:      n,
					Cache:      "HIT",
				}, ctx.RemoteAddr())
			}
			return
		}
	}

	// Direct fasthttp -> LSAPI fast path for .php scripts (skips fasthttpadaptor & net/http)
	if pathBytes == nil {
		pathBytes = ctx.Path()
	}
	pathStr := b2s(pathBytes)
	if len(pathStr) >= 4 && strings.EqualFold(pathStr[len(pathStr)-4:], ".php") {
		if lsClient, ok := s.phpBack.(*lsapi.Client); ok && s.cfg.PHP.Enabled {
			if script := s.resolveFastPHP(site.Root, pathStr); script != nil {
				if canUseCache {
					s.metrics.IncCacheMiss()
				}
				err := lsClient.ExecuteFastHTTP(ctx, site.PHPSocket, script.file, script.root, pathStr)
				if err != nil {
					s.metrics.IncPHPRequest(true)
					s.metrics.IncRequest(0)
					s.logger.Slog.Error("php execution failed", "domain", site.Domain, "script", script.file, "error", err)
					ctx.Response.Reset()
					ctx.Error("Bad Gateway", http.StatusBadGateway)
					return
				}
				s.metrics.IncPHPRequest(false)
				if canUseCache && ctx.IsGet() && ctx.Response.StatusCode() == http.StatusOK &&
					len(ctx.Response.Header.Peek("Content-Encoding")) == 0 {
					ccBytes := ctx.Response.Header.Peek("X-LiteSpeed-Cache-Control")
					if len(ccBytes) == 0 {
						ccBytes = ctx.Response.Header.Peek("X-GoLiteSpeed-Cache-Control")
					}
					cacheable := true
					if len(ccBytes) > 0 {
						cc := strings.ToLower(b2s(ccBytes))
						cacheable = !strings.Contains(cc, "no-cache") && !strings.Contains(cc, "private")
					}
					if cacheable {
						hdr := http.Header{"Content-Type": {string(ctx.Response.Header.ContentType())}}
						s.cache.Set(site.Domain, b2s(uri), http.StatusOK, hdr, ctx.Response.Body())
						ctx.Response.Header.Set("X-GoLiteSpeed-Cache", "miss")
					}
				}
				s.metrics.IncRequest(int64(len(ctx.Response.Body())))
				return
			}
		}
	}

	s.fastFallback(ctx)
}

func (s *Server) resolveFastPHP(root, scriptName string) *phpStatEntry {
	k := phpStatKey{root, scriptName}
	now := time.Now().UnixNano()
	old, ok := s.phpPaths.Load(k)
	if ok && now < old.(*phpStatEntry).expires {
		return old.(*phpStatEntry)
	}
	var file, absRoot string
	var info os.FileInfo
	if filepath.Separator != '/' || (!filepath.IsAbs(root) && s.fastCWD == "") {
		absRoot, _ = filepath.Abs(root)
		file, info, _ = static.ResolvePath(root, scriptName)
	} else {
		absRoot = filepath.Clean(root)
		if !filepath.IsAbs(root) {
			absRoot = filepath.Join(s.fastCWD, root)
		}
		// scriptName has been normalized and checked before script resolution.
		file = strings.TrimSuffix(absRoot, "/") + scriptName
		info, _ = os.Stat(file)
	}
	if info == nil || info.IsDir() {
		if ok {
			s.phpPaths.CompareAndDelete(k, old)
		}
		return nil
	}
	entry := &phpStatEntry{
		file: file, root: absRoot,
		expires: now + int64(2*time.Second),
	}
	k.script = strings.Clone(scriptName)
	s.phpPaths.Store(k, entry)
	return entry
}
