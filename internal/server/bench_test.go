package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/valyala/fasthttp"

	"golitespeed/internal/cache"
	"golitespeed/internal/config"
	"golitespeed/internal/logging"
	"golitespeed/internal/metrics"
	"golitespeed/internal/vhost"
)

func setupBenchServer(b *testing.B) *Server {
	b.Helper()
	tmpDir := b.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "index.html"), []byte("<h1>GoLiteSpeed</h1>"), 0644); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "app.php"), []byte("<?php echo 'ok';"), 0644); err != nil {
		b.Fatal(err)
	}

	cfg := config.Default()
	cfg.Compression.Gzip = false
	cfg.VHosts = []config.VHostConfig{
		{
			Domain:     "bench.local",
			Root:       tmpDir,
			PHPVersion: "8.3",
			Enabled:    true,
		},
	}

	return New(
		cfg,
		vhost.NewManager(cfg.VHosts, cfg.PHP),
		&mockPHP{},
		cache.New(true, 60*time.Second, nil),
		metrics.New(),
		logging.New("error", 50),
	)
}

func BenchmarkStaticFile(b *testing.B) {
	srv := setupBenchServer(b)
	req := httptest.NewRequest(http.MethodGet, "http://bench.local/index.html", nil)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
	}
}

func BenchmarkPHPCacheHit(b *testing.B) {
	srv := setupBenchServer(b)
	req := httptest.NewRequest(http.MethodGet, "http://bench.local/app.php", nil)
	// Warm cache once
	srv.ServeHTTP(httptest.NewRecorder(), req)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
	}
}

func BenchmarkFastPHPCacheHit(b *testing.B) {
	html := bytes.Repeat([]byte(`<section class="article"><h1>GoLiteSpeed</h1><p>A sample page from PHP.</p></section>`), 384)
	for _, tc := range []struct {
		name      string
		body      []byte
		gzip      bool
		accessLog bool
	}{
		{"Raw", []byte("hello from PHP"), false, false},
		{"HTML", html, false, false},
		{"HTMLGzip", html, true, false},
		{"HTMLAccessLog", html, false, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			srv := setupBenchServer(b)
			srv.cfg.Compression.Gzip = true
			srv.logger.AccessEnabled = tc.accessLog
			srv.cache.Set("bench.local", "/app.php", http.StatusOK, http.Header{"Content-Type": {"text/html"}}, tc.body)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				var ctx fasthttp.RequestCtx
				ctx.Request.Header.SetHost("bench.local:8080")
				if tc.gzip {
					ctx.Request.Header.Set("Accept-Encoding", "gzip")
				}
				for pb.Next() {
					ctx.Request.SetRequestURI("/app.php")
					srv.handleFastHTTP(&ctx)
					if len(ctx.Response.Body()) == 0 {
						b.Error("expected cache hit")
						return
					}
					ctx.Response.Reset()
				}
			})
		})
	}
}

func BenchmarkPHPUncachedMock(b *testing.B) {
	srv := setupBenchServer(b)
	req := httptest.NewRequest(http.MethodPost, "http://bench.local/app.php", nil)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
	}
}
