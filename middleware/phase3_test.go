package middleware

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ---------- 503 com Content-Type ----------

func TestConcurrencyLimit503HasJSONContentType(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})

	handler := ConcurrencyLimit(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusOK)
	}))

	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	<-started

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type=%q, want application/json; charset=utf-8", got)
	}

	close(release)
	<-done
}

func TestMaxConnections503HasJSONContentType(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})

	handler := MaxConnections(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusOK)
	}))

	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	<-started

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type=%q, want application/json; charset=utf-8", got)
	}

	close(release)
	<-done
}

// ---------- Hijack no compression ----------

func TestCompressionPreservesHijacker(t *testing.T) {
	var hasHijacker bool
	handler := Compression()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hasHijacker = w.(http.Hijacker)
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if !hasHijacker {
		t.Fatal("Compression esconde http.Hijacker do handler")
	}
}

// ---------- TrustedHost ----------

func TestTrustedHostAllowsListedHost(t *testing.T) {
	handler := TrustedHost([]string{"api.example.com"})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "api.example.com:8443"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("host permitido: status=%d, want 200", rec.Code)
	}
}

func TestTrustedHostRejectsUnknownHost(t *testing.T) {
	handler := TrustedHost([]string{"api.example.com"})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "evil.example.com"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("host desconhecido: status=%d, want 403", rec.Code)
	}
}

func TestTrustedHostWildcardAllowsAnyHost(t *testing.T) {
	handler := TrustedHost([]string{"*"})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "anything.example.org"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("wildcard: status=%d, want 200", rec.Code)
	}
}

// ---------- HTTPSRedirect ----------

func TestHTTPSRedirectRedirectsPlainRequest(t *testing.T) {
	called := false
	handler := HTTPSRedirect()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/path?x=1", nil)
	req.Host = "example.com"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if called {
		t.Fatal("handler não deveria ser chamado em requisição HTTP")
	}
	if rec.Code != http.StatusPermanentRedirect {
		t.Fatalf("status=%d, want 308", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "https://example.com/path?x=1" {
		t.Fatalf("Location=%q", got)
	}
}

func TestHTTPSRedirectAllowsForwardedProto(t *testing.T) {
	handler := HTTPSRedirect()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("X-Forwarded-Proto=https: status=%d, want 200", rec.Code)
	}
}

func TestHTTPSRedirectAllowsTLS(t *testing.T) {
	handler := HTTPSRedirect()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "example.com"
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("TLS: status=%d, want 200", rec.Code)
	}
}
