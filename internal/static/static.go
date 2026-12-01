package static

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ResolvePath safely resolves a URL path under docRoot, preventing directory traversal.
func ResolvePath(docRoot, urlPath string) (string, os.FileInfo, bool) {
	cleanURL := path.Clean("/" + urlPath)
	rel := strings.TrimPrefix(cleanURL, "/")
	fullPath := filepath.Join(docRoot, filepath.FromSlash(rel))

	absRoot, err := filepath.Abs(docRoot)
	if err != nil {
		return "", nil, false
	}
	absTarget, err := filepath.Abs(fullPath)
	if err != nil {
		return "", nil, false
	}
	if absTarget != absRoot && !strings.HasPrefix(absTarget, absRoot+string(filepath.Separator)) {
		return "", nil, false
	}

	info, err := os.Stat(absTarget)
	if err != nil {
		return absTarget, nil, false
	}
	return absTarget, info, true
}

// ServeFile serves a verified static file safely using http.ServeFile.
func ServeFile(w http.ResponseWriter, r *http.Request, filePath string) {
	http.ServeFile(w, r, filePath)
}
