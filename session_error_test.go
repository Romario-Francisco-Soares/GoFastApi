package gofast

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testSessionSecret = "0123456789abcdef0123456789abcdef"

func newTestSession(t *testing.T, cfg SessionConfig) (*Session, *httptest.ResponseRecorder) {
	t.Helper()
	rec := httptest.NewRecorder()
	s, err := newCookieSession(httptest.NewRequest(http.MethodGet, "/", nil), rec, cfg)
	if err != nil {
		t.Fatalf("newCookieSession: %v", err)
	}
	return s, rec
}

func TestSessionSetReportsOversizeCookieAndKeepsDirty(t *testing.T) {
	s, rec := newTestSession(t, SessionConfig{Secret: testSessionSecret, CookieName: "sid", MaxAge: time.Hour})

	if err := s.Set("blob", strings.Repeat("x", 6000)); err == nil {
		t.Fatal("expected error for an oversize session payload")
	}
	if values := rec.Header().Values("Set-Cookie"); len(values) != 0 {
		t.Fatalf("no cookie should be written on failure, got %d", len(values))
	}

	// A falha não pode limpar dirty: um valor menor deve ser persistido numa
	// nova tentativa, sem perder a alteração.
	if err := s.Set("blob", "small"); err != nil {
		t.Fatalf("retry after failure: %v", err)
	}
	if values := rec.Header().Values("Set-Cookie"); len(values) != 1 {
		t.Fatalf("Set-Cookie values=%d, want 1", len(values))
	}
}

func TestSessionSetAndDeleteReturnSaveStatus(t *testing.T) {
	s, _ := newTestSession(t, SessionConfig{Secret: testSessionSecret})

	if err := s.Set("user", "alice"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got, ok := s.Get("user"); !ok || got != "alice" {
		t.Fatalf("Get=%v, %v", got, ok)
	}
	if err := s.Delete("user"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := s.Get("user"); ok {
		t.Fatal("Delete must remove the key")
	}
}

func TestSessionSecretRequires32Bytes(t *testing.T) {
	for _, secret := range []string{"", strings.Repeat("a", 31)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("secret with %d bytes must panic at startup", len(secret))
				}
			}()
			SessionMiddleware(SessionConfig{Secret: secret})
		}()
	}
}

func TestSessionSecretAccepts32Bytes(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("32-byte secret must be accepted, got panic: %v", r)
		}
	}()
	SessionMiddleware(SessionConfig{Secret: testSessionSecret})
}

func TestSessionMaxAgeZeroRequestsBrowserCookie(t *testing.T) {
	s, rec := newTestSession(t, SessionConfig{Secret: testSessionSecret, CookieName: "sid", MaxAge: 0})
	if err := s.Set("user", "alice"); err != nil {
		t.Fatal(err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies=%d, want 1", len(cookies))
	}
	cookie := cookies[0]
	if cookie.MaxAge != 0 {
		t.Fatalf("MaxAge=%d, want 0 (browser session cookie)", cookie.MaxAge)
	}
	if !cookie.Expires.IsZero() {
		t.Fatalf("Expires=%v, want zero", cookie.Expires)
	}
	if s.ttl != defaultSessionTTL {
		t.Fatalf("server ttl=%v, want %v", s.ttl, defaultSessionTTL)
	}
}

func TestSessionNegativeMaxAgeUsesDefault(t *testing.T) {
	s, rec := newTestSession(t, SessionConfig{Secret: testSessionSecret, CookieName: "sid", MaxAge: -time.Second})
	if err := s.Set("user", "alice"); err != nil {
		t.Fatal(err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies=%d, want 1", len(cookies))
	}
	cookie := cookies[0]
	if cookie.MaxAge != int(defaultSessionTTL.Seconds()) {
		t.Fatalf("MaxAge=%d, want %d", cookie.MaxAge, int(defaultSessionTTL.Seconds()))
	}
	if s.ttl != defaultSessionTTL {
		t.Fatalf("server ttl=%v, want %v", s.ttl, defaultSessionTTL)
	}
}
