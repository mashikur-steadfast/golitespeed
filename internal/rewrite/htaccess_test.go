package rewrite

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestHtaccessWordPressRewrite(t *testing.T) {
	dir := t.TempDir()
	ht := `
RewriteEngine On
RewriteCond %{REQUEST_FILENAME} !-f
RewriteCond %{REQUEST_FILENAME} !-d
RewriteRule ^(.*)$ index.php?q=$1 [L,QSA]
`
	if err := os.WriteFile(filepath.Join(dir, ".htaccess"), []byte(ht), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "logo.png"), []byte("png"), 0644); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine()

	// Existing file should NOT be rewritten
	r1 := httptest.NewRequest(http.MethodGet, "http://example.com/logo.png", nil)
	res1 := eng.Apply(dir, r1)
	if res1.Modified || res1.Path != "/logo.png" {
		t.Fatalf("expected /logo.png untouched, got %+v", res1)
	}

	// Non-existent path should rewrite to /index.php?q=blog/hello&page=2
	r2 := httptest.NewRequest(http.MethodGet, "http://example.com/blog/hello?page=2", nil)
	res2 := eng.Apply(dir, r2)
	if !res2.Modified || res2.Path != "/index.php" || res2.Query != "q=blog/hello&page=2" {
		t.Fatalf("unexpected rewrite result: %+v", res2)
	}
}
