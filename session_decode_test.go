package gofast

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

type sessionProfile struct {
	Name  string   `json:"name"`
	Admin bool     `json:"admin"`
	Tags  []string `json:"tags"`
	Score float64  `json:"score"`
}

func TestSessionDecodeRoundTrip(t *testing.T) {
	cfg := SessionConfig{Secret: testSessionSecret, CookieName: "sid", MaxAge: time.Hour}
	rec := httptest.NewRecorder()
	s := newCookieSession(httptest.NewRequest(http.MethodGet, "/", nil), rec, cfg)

	wantProfile := sessionProfile{Name: "alice", Admin: true, Tags: []string{"a", "b"}, Score: 9.5}
	if err := s.Set("profile", wantProfile); err != nil {
		t.Fatalf("Set(profile): %v", err)
	}
	if err := s.Set("count", 42); err != nil {
		t.Fatalf("Set(count): %v", err)
	}

	// Antes do round-trip o valor ainda está tipado; Decode deve funcionar
	// igualmente via fronteira JSON.
	var sameRequest sessionProfile
	if err := s.Decode("profile", &sameRequest); err != nil {
		t.Fatalf("Decode same request: %v", err)
	}
	if !reflect.DeepEqual(sameRequest, wantProfile) {
		t.Fatalf("same request profile=%+v, want %+v", sameRequest, wantProfile)
	}

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies=%d, want 1", len(cookies))
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookies[0])
	s2 := newCookieSession(req, httptest.NewRecorder(), cfg)

	var gotProfile sessionProfile
	if err := s2.Decode("profile", &gotProfile); err != nil {
		t.Fatalf("Decode(profile) after round-trip: %v", err)
	}
	if !reflect.DeepEqual(gotProfile, wantProfile) {
		t.Fatalf("profile=%+v, want %+v", gotProfile, wantProfile)
	}

	// Get continua expondo o tipo genérico da fronteira JSON.
	if _, ok := s2.Get("profile"); !ok {
		t.Fatal("Get(profile) missing after round-trip")
	}

	var count int
	if err := s2.Decode("count", &count); err != nil {
		t.Fatalf("Decode(count): %v", err)
	}
	if count != 42 {
		t.Fatalf("count=%d, want 42", count)
	}
}

func TestSessionDecodeErrors(t *testing.T) {
	s := NewSession(httptest.NewRequest(http.MethodGet, "/", nil), nil)

	var dst int
	if err := s.Decode("missing", &dst); err == nil {
		t.Fatal("missing key must return an error")
	}

	if err := s.Set("name", "alice"); err != nil {
		t.Fatalf("Set(name): %v", err)
	}
	if err := s.Decode("name", dst); err == nil {
		t.Fatal("non-pointer destination must return an error")
	}
	if err := s.Decode("name", &dst); err == nil {
		t.Fatal("incompatible destination must return an error")
	}

	if err := s.Set("broken", make(chan int)); err != nil {
		t.Fatalf("Set(broken): %v", err)
	}
	var out any
	if err := s.Decode("broken", &out); err == nil {
		t.Fatal("value that cannot be encoded must return an error")
	}
}

func TestSessionMiddlewareIgnoresTamperedCookie(t *testing.T) {
	mw := SessionMiddleware(SessionConfig{Secret: testSessionSecret, CookieName: "sid"})
	called := false
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		sess, ok := r.Context().Value(sessionContextKey{}).(*Session)
		if !ok || sess == nil {
			t.Error("session missing from request context")
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "sid", Value: "not-a-valid-cookie"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if !called {
		t.Fatal("next handler was not called for tampered cookie")
	}
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status=%d, want %d", rec.Code, http.StatusNoContent)
	}
}
