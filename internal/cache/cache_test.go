package cache

import (
	"bytes"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestDiskCacheAndTagPurge(t *testing.T) {
	dir := t.TempDir()
	store := NewWithDisk(true, 30*time.Second, nil, dir)

	h := make(http.Header)
	h.Set("Content-Type", "text/html")
	h.Set("X-GoLiteSpeed-Tag", "post-42, home")

	store.Set("example.com", "/post-42", http.StatusOK, h, []byte("cached html"))

	// Recreate store pointing at same disk dir to verify L2 disk persistence
	store2 := NewWithDisk(true, 30*time.Second, nil, dir)
	e, ok := store2.Get("example.com", "/post-42")
	if !ok || string(e.Body) != "cached html" {
		t.Fatalf("expected disk cache hit, got ok=%v body=%q", ok, string(e.Body))
	}

	// Tag purge should remove it
	removed := store2.PurgeTag("example.com", "post-42")
	if removed != 1 {
		t.Fatalf("expected 1 entry purged by tag, got %d", removed)
	}
	if _, ok := store2.Get("example.com", "/post-42"); ok {
		t.Fatal("expected entry to be gone after tag purge")
	}
}

func TestLRUMaxSizeEviction(t *testing.T) {
	if got := ParseSize("2MB"); got != 2*1024*1024 {
		t.Fatalf("ParseSize(2MB) = %d", got)
	}
	store := NewWithLimits(true, 60*time.Second, nil, "", 10)
	h := make(http.Header)
	store.Set("d", "/a", http.StatusOK, h, []byte("123456")) // 6 bytes
	store.Set("d", "/b", http.StatusOK, h, []byte("123456")) // 6 bytes -> evicts /a

	if _, ok := store.GetPtr("d", "/a"); ok {
		t.Fatal("expected /a to be LRU-evicted")
	}
	if _, ok := store.GetPtr("d", "/b"); !ok {
		t.Fatal("expected /b to remain in cache")
	}
}

func TestGzipVariantRespectsBudgetAndPurge(t *testing.T) {
	body := bytes.Repeat([]byte("cacheable HTML\n"), 256)
	store := NewWithLimits(true, time.Minute, nil, "", int64(len(body)+256))
	headers := http.Header{"Content-Type": {"text/html"}, "X-Litespeed-Tag": {"page"}}
	store.Set("d", "/a", http.StatusOK, headers, body)
	e, ok := store.GetPtr("d", "/a")
	if !ok {
		t.Fatal("expected cached identity response")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			gz, _ := store.Gzip(e)
			if len(gz) == 0 || len(gz) >= len(body) {
				t.Errorf("expected a smaller shared gzip body, got %d bytes", len(gz))
			}
		})
	}
	wg.Wait()
	stats := store.Stats()
	if stats.Bytes <= int64(len(body)) || stats.Bytes > stats.MaxBytes {
		t.Fatalf("gzip variant not accounted for within capacity: %+v", stats)
	}
	if n := store.PurgeTag("d", "page"); n != 1 || store.Stats().Bytes != 0 {
		t.Fatalf("tag purge left cached bytes (removed %d, stats %+v)", n, store.Stats())
	}
	store = NewWithLimits(true, time.Minute, nil, "", int64(len(body)))
	store.Set("d", "/a", http.StatusOK, headers, body)
	e, ok = store.GetPtr("d", "/a")
	if !ok {
		t.Fatal("expected an identity response at the byte limit")
	}
	if gz, _ := store.Gzip(e); gz != nil || store.Stats().Bytes != int64(len(body)) {
		t.Fatal("gzip variant exceeded the byte limit")
	}
}

func BenchmarkGetPtr(b *testing.B) {
	store := New(true, time.Minute, nil)
	const domain, uri = "example.test", "/wp-admin/install.php?step=1"
	store.Set(domain, uri, http.StatusOK, http.Header{"Content-Type": {"text/html"}}, []byte("cached HTML"))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, ok := store.GetPtr(domain, uri); !ok {
				b.Error("expected cache hit")
				return
			}
		}
	})
}
