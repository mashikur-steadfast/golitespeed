package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net"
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
	"golitespeed/internal/php"
	"golitespeed/internal/vhost"
)

type mockPHP struct {
	calls int
}

func (m *mockPHP) Execute(_ context.Context, w http.ResponseWriter, req php.Request) error {
	m.calls++
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write([]byte("PHP OK: " + filepath.Base(req.ScriptFile)))
	return err
}

func (m *mockPHP) Close() error { return nil }

func TestServerStaticPHPAndCache(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "hello.txt"), []byte("hello world"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "index.php"), []byte("<?php echo 'hi';"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.VHosts = []config.VHostConfig{
		{
			Domain:     "example.com",
			Root:       tmpDir,
			PHPVersion: "8.3",
			Enabled:    true,
		},
	}

	phpMock := &mockPHP{}
	cacheStore := cache.New(true, 30*time.Second, []string{"PHPSESSID"})
	srv := New(
		cfg,
		vhost.NewManager(cfg.VHosts, cfg.PHP),
		phpMock,
		cacheStore,
		metrics.New(),
		logging.New("error", 50),
	)

	// 1. Static file
	req := httptest.NewRequest(http.MethodGet, "http://example.com/hello.txt", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello world" {
		t.Fatalf("static failed: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// 2. Path traversal protection
	req = httptest.NewRequest(http.MethodGet, "http://example.com/../../etc/passwd", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("expected non-200 for traversal, got 200")
	}

	// 3. PHP execution (cache miss -> PHP called)
	req = httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "PHP OK: index.php" {
		t.Fatalf("php failed: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if phpMock.calls != 1 {
		t.Fatalf("expected 1 php call, got %d", phpMock.calls)
	}

	// 4. Second request -> Cache HIT (PHP not called again)
	req = httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("X-GoLiteSpeed-Cache") != "hit" {
		t.Fatalf("expected cache hit, got header=%q", rec.Header().Get("X-GoLiteSpeed-Cache"))
	}
	if phpMock.calls != 1 {
		t.Fatalf("expected php calls to stay 1 on cache hit, got %d", phpMock.calls)
	}
}

func TestCachedHTTP1Representations(t *testing.T) {
	cfg := config.Default()
	cfg.VHosts = []config.VHostConfig{{Domain: "example.test", Enabled: true}}
	store := cache.New(true, time.Minute, nil)
	srv := New(cfg, vhost.NewManager(cfg.VHosts, cfg.PHP), nil, store, metrics.New(), logging.New("error", 1))
	const uri = "/app.php?q=1"
	body := bytes.Repeat([]byte("<p>About the site</p>\n"), 256)
	store.Set("example.test", uri, http.StatusOK, http.Header{"Content-Type": {"text/html"}}, body)
	fallback := httptest.NewRequest(http.MethodGet, "http://example.test"+uri, nil)
	fallback.Header.Set("Accept-Encoding", "gzip")
	recorder := httptest.NewRecorder()
	srv.ServeHTTP(recorder, fallback)
	if recorder.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("net/http cache hit missed the gzip variant")
	}
	compressed := recorder.Body.Bytes()

	for _, tc := range []struct {
		name, method, accept string
		wantGzip             bool
	}{
		{"gzip", http.MethodGet, "br, gzip;q=0.8", true},
		{"identity", http.MethodGet, "gzip;q=0, *;q=1", false},
		{"gzip-head", http.MethodHead, "gzip", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client := net.Pipe()
			defer client.Close()
			defer server.Close()
			if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			fsrv := &fasthttp.Server{Handler: srv.handleFastHTTP}
			go func() { _ = fsrv.ServeConn(server) }()
			if _, err := fmt.Fprintf(client, "%s %s HTTP/1.1\r\nHost: example.test\r\nAccept-Encoding: %s\r\nConnection: close\r\n\r\n", tc.method, uri, tc.accept); err != nil {
				t.Fatal(err)
			}
			res, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: tc.method})
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != http.StatusOK || res.Header.Get("X-GoLiteSpeed-Cache") != "hit" || res.Header.Get("Vary") != "Accept-Encoding" {
				t.Fatalf("unexpected response: %d %v", res.StatusCode, res.Header)
			}
			want := body
			if tc.wantGzip {
				want = compressed
			}
			if (res.Header.Get("Content-Encoding") == "gzip") != tc.wantGzip || res.ContentLength != int64(len(want)) {
				t.Fatalf("unexpected encoding or length: %v", res.Header)
			}
			got, err := io.ReadAll(res.Body)
			if tc.method == http.MethodHead {
				want = nil
			}
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("response body: got %d bytes, want %d, error %v", len(got), len(want), err)
			}
		})
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if decoded, err := io.ReadAll(reader); err != nil || !bytes.Equal(decoded, body) {
		t.Fatalf("gzip payload does not decode to the original body: %v", err)
	}
}
