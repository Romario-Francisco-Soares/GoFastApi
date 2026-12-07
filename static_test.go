package gofast

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestStaticFiles(t *testing.T, dir string) *StaticFiles {
	t.Helper()
	handler := NewStaticFiles(dir)
	t.Cleanup(func() { _ = handler.Close() })
	return handler
}

func TestStaticFilesServesWithNosniff(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}

	handler := newTestStaticFiles(t, dir)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app.js", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options=%q", got)
	}
	if got := rec.Body.String(); got != "console.log(1)" {
		t.Errorf("body=%q", got)
	}
}

func TestStaticFilesNoDirectoryListing(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "private"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "private", "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	handler := newTestStaticFiles(t, dir)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/private/", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("directory listing status=%d, want 404", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret.txt") {
		t.Fatal("directory listing leaked file names")
	}
}

func TestStaticFilesServesIndexHTML(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>home</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}

	handler := newTestStaticFiles(t, dir)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if got := rec.Body.String(); got != "<h1>home</h1>" {
		t.Errorf("body=%q", got)
	}
}

func TestStaticFilesBlocksTraversal(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	handler := newTestStaticFiles(t, root)
	for _, target := range []string{"/../secret.txt", "/%2e%2e/secret.txt", "/..%2fsecret.txt"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "top-secret") {
			t.Fatalf("traversal leaked secret via %q", target)
		}
	}
}

func TestStaticFilesBlocksSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(secret, link); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}

	handler := newTestStaticFiles(t, root)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/link.txt", nil))

	if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "top-secret") {
		t.Fatal("symlink escape served a file outside the root")
	}
}
