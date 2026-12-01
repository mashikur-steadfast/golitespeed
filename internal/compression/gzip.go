package compression

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

var gzipPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

// Wrap returns a gzip-compressing ResponseWriter when the client accepts gzip and content is compressible.
func Wrap(w http.ResponseWriter, r *http.Request, enabled bool) (http.ResponseWriter, func()) {
	if !enabled || !AcceptsGzip(r.Header.Get("Accept-Encoding")) {
		return w, func() {}
	}
	// Avoid double-compressing WebSocket upgrades or Range requests.
	if r.Header.Get("Upgrade") != "" || r.Header.Get("Range") != "" {
		return w, func() {}
	}

	gw := gzipPool.Get().(*gzip.Writer)
	gw.Reset(w)

	grw := &gzipResponseWriter{
		ResponseWriter: w,
		gw:             gw,
	}
	return grw, func() {
		grw.Close()
		gw.Reset(io.Discard)
		gzipPool.Put(gw)
	}
}

// AcceptsGzip tests the encoding token and quality, including an optional wildcard.
func AcceptsGzip(value string) bool {
	if value == "gzip" {
		return true
	}
	var explicit, wildcard bool
	for value != "" {
		var item string
		item, value, _ = strings.Cut(value, ",")
		name, params, _ := strings.Cut(item, ";")
		name = strings.TrimSpace(name)
		gzip := strings.EqualFold(name, "gzip")
		if !gzip && name != "*" {
			continue
		}
		allowed := true
		for params != "" {
			var param string
			param, params, _ = strings.Cut(params, ";")
			key, q, ok := strings.Cut(param, "=")
			if ok && strings.EqualFold(strings.TrimSpace(key), "q") {
				quality, err := strconv.ParseFloat(strings.TrimSpace(q), 64)
				allowed = err == nil && quality > 0 && quality <= 1
				break
			}
		}
		if gzip {
			if allowed {
				return true
			}
			explicit = true
		} else {
			wildcard = allowed
		}
	}
	return !explicit && wildcard
}

// GzipBytes builds a complete gzip representation using a pooled compressor.
func GzipBytes(body []byte) []byte {
	var out bytes.Buffer
	w := gzipPool.Get().(*gzip.Writer)
	w.Reset(&out)
	_, _ = w.Write(body)
	_ = w.Close()
	w.Reset(io.Discard)
	gzipPool.Put(w)
	return out.Bytes()
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gw          *gzip.Writer
	wroteHeader bool
	passthrough bool
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true

	// Skip compression if already encoded or non-compressible status.
	if g.Header().Get("Content-Encoding") != "" || code == http.StatusNoContent || code == http.StatusNotModified {
		g.passthrough = true
		g.ResponseWriter.WriteHeader(code)
		return
	}

	ct := g.Header().Get("Content-Type")
	if !IsCompressible(ct) {
		g.passthrough = true
		g.ResponseWriter.WriteHeader(code)
		return
	}

	g.Header().Del("Content-Length")
	g.Header().Set("Content-Encoding", "gzip")
	g.Header().Add("Vary", "Accept-Encoding")
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(p))
		}
		g.WriteHeader(http.StatusOK)
	}
	if g.passthrough {
		return g.ResponseWriter.Write(p)
	}
	return g.gw.Write(p)
}

func (g *gzipResponseWriter) Close() {
	if g.wroteHeader && !g.passthrough {
		_ = g.gw.Close()
	}
}

// IsCompressible reports whether a media type is suitable for gzip.
func IsCompressible(ct string) bool {
	ct = strings.ToLower(ct)
	return ct == "" || strings.HasPrefix(ct, "text/") ||
		strings.Contains(ct, "application/json") ||
		strings.Contains(ct, "application/javascript") ||
		strings.Contains(ct, "application/xml") ||
		strings.Contains(ct, "image/svg+xml")
}
