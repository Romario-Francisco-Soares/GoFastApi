package gofast

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSessionExpiresServerSide(t *testing.T) {
	cfg := SessionConfig{
		Secret:     "this-is-a-long-test-secret-123-456",
		CookieName: "sid",
		MaxAge:     40 * time.Millisecond,
		HTTPOnly:   true,
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	s, err := newCookieSession(req, rec, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set("user", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := s.saveCookie(); err != nil {
		t.Fatal(err)
	}

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies=%d, want 1", len(cookies))
	}
	cookie := cookies[0]

	// Ainda dentro da validade: a sessÃ£o Ã© restaurada.
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.AddCookie(cookie)
	s2, err := newCookieSession(req2, httptest.NewRecorder(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := s2.Get("user"); !ok || got != "alice" {
		t.Fatalf("session not restored: %v %v", got, ok)
	}

	// Depois do MaxAge, o servidor rejeita o cookie mesmo que o cliente o envie.
	time.Sleep(120 * time.Millisecond)
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.AddCookie(cookie)
	s3, err := newCookieSession(req3, httptest.NewRecorder(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s3.Get("user"); ok {
		t.Fatal("expired session must not be restored")
	}
}

func TestSessionRoundTripWithIssuedAt(t *testing.T) {
	cfg := SessionConfig{
		Secret:     "this-is-a-long-test-secret-123-456",
		CookieName: "sid",
		MaxAge:     time.Hour,
	}
	rec := httptest.NewRecorder()
	s, err := newCookieSession(httptest.NewRequest(http.MethodGet, "/", nil), rec, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.data = map[string]any{"user": "alice"}
	s.dirty = true
	if err := s.saveCookie(); err != nil {
		t.Fatal(err)
	}

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies=%d, want 1", len(cookies))
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookies[0])
	s2, err := newCookieSession(req, httptest.NewRecorder(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := s2.Get("user"); !ok || got != "alice" {
		t.Fatalf("valid session not restored: %v %v", got, ok)
	}
	if s2.issuedAt == 0 {
		t.Fatal("issuedAt should be set after decode")
	}
}
