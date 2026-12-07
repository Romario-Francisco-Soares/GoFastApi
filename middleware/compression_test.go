package middleware

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func gzipHandler() http.Handler {
	return Compression()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"message":"hello"}`))
	}))
}

func TestCompressionGzipAccepted(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec := httptest.NewRecorder()
	gzipHandler().ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding=%q, want gzip", got)
	}
	if !headerContains(rec.Header(), "Vary", "Accept-Encoding") {
		t.Fatalf("Vary missing Accept-Encoding: %q", rec.Header().Values("Vary"))
	}
	if rec.Header().Get("Content-Length") != "" {
		t.Fatalf("Content-Length should be removed when compressing")
	}

	reader, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != `{"message":"hello"}` {
		t.Fatalf("body=%q", got)
	}
}

func TestCompressionSkippedWithoutGzip(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	gzipHandler().ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding=%q, want empty", got)
	}
	if got := rec.Body.String(); got != `{"message":"hello"}` {
		t.Fatalf("body=%q", got)
	}
	if !headerContains(rec.Header(), "Vary", "Accept-Encoding") {
		t.Fatalf("Vary missing Accept-Encoding: %q", rec.Header().Values("Vary"))
	}
}

func TestCompressionRespectsGzipQZero(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip;q=0, deflate")
	rec := httptest.NewRecorder()
	gzipHandler().ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding=%q, want empty for gzip;q=0", got)
	}
}

func TestCompressionSkipsNoContent(t *testing.T) {
	handler := Compression()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("204 must not be compressed, got %q", got)
	}
}

func TestCompressionSkipsSSE(t *testing.T) {
	handler := Compression()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: hello\n\n"))
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("SSE must not be compressed, got %q", got)
	}
	if got := rec.Body.String(); got != "data: hello\n\n" {
		t.Fatalf("body=%q", got)
	}
}

func TestCompressionSkipsHeadAndPreEncoded(t *testing.T) {
	handler := Compression()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "br")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if got := rec.Header().Get("Content-Encoding"); got != "br" {
		t.Fatalf("pre-encoded response changed: %q", got)
	}

	head := httptest.NewRequest(http.MethodHead, "/", nil)
	head.Header.Set("Accept-Encoding", "gzip")
	headRec := httptest.NewRecorder()
	gzipHandler().ServeHTTP(headRec, head)
	if got := headRec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("HEAD must not be compressed, got %q", got)
	}
}

func TestCompressionSkipsBinaryContentTypes(t *testing.T) {
	handler := Compression()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("fake-png"))
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("image/png must not be compressed, got %q", got)
	}
	if !strings.Contains(rec.Body.String(), "fake-png") {
		t.Fatalf("body=%q", rec.Body.String())
	}
}
