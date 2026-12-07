package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxyStripsUntrustedForwardingHeaders(t *testing.T) {
	var seen http.Header
	handler := Proxy(ProxyConfig{
		ProxyHeaders:     true,
		TrustedProxies:   []string{"10.0.0.1"},
		ForwardedHeaders: []string{"x-forwarded-for", "x-forwarded-proto"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.0.2.10:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.5")
	req.Header.Set("X-Forwarded-Proto", "https")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if got := seen.Get("X-Forwarded-For"); got != "" {
		t.Fatalf("X-Forwarded-For não deve sobreviver de cliente não confiável: %q", got)
	}
	if got := seen.Get("X-Forwarded-Proto"); got != "" {
		t.Fatalf("X-Forwarded-Proto não deve sobreviver de cliente não confiável: %q", got)
	}
	if req.RemoteAddr != "192.0.2.10:1234" {
		t.Fatalf("RemoteAddr=%q", req.RemoteAddr)
	}
}

func TestProxyAcceptsHeadersFromTrustedProxy(t *testing.T) {
	handler := Proxy(ProxyConfig{
		ProxyHeaders:     true,
		TrustedProxies:   []string{"127.0.0.1"},
		ForwardedHeaders: []string{"x-forwarded-for"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Remote", r.RemoteAddr)
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-For", "203.0.113.5, 127.0.0.1")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("X-Seen-Remote"); got != "203.0.113.5:0" {
		t.Fatalf("RemoteAddr=%q, want 203.0.113.5:0", got)
	}
}

func TestProxyParsesIPv6ForwardedFor(t *testing.T) {
	handler := Proxy(ProxyConfig{
		ProxyHeaders:     true,
		TrustedProxies:   []string{"127.0.0.1"},
		ForwardedHeaders: []string{"x-forwarded-for"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Remote", r.RemoteAddr)
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-For", "2001:db8::1, 127.0.0.1")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("X-Seen-Remote"); got != "[2001:db8::1]:0" {
		t.Fatalf("RemoteAddr=%q, want [2001:db8::1]:0", got)
	}
}

func TestProxyIgnoresInvalidForwardedIP(t *testing.T) {
	handler := Proxy(ProxyConfig{
		ProxyHeaders:     true,
		TrustedProxies:   []string{"127.0.0.1"},
		ForwardedHeaders: []string{"x-forwarded-for"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Remote", r.RemoteAddr)
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-For", "not-an-ip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("X-Seen-Remote"); got != "127.0.0.1:5000" {
		t.Fatalf("RemoteAddr=%q, want unchanged", got)
	}
}
