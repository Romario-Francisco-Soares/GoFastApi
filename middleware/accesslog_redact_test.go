package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAccessLogRedactsSensitiveQueryValues(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	handler := AccessLog(AccessLogConfig{Logger: logger})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/login?token=supersecret&q=abc&password=xyz", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	out := buf.String()
	for _, secret := range []string{"supersecret", "xyz"} {
		if strings.Contains(out, secret) {
			t.Fatalf("access log leaked %q: %s", secret, out)
		}
	}
	if !strings.Contains(out, "q=abc") {
		t.Fatalf("non-sensitive query was lost: %s", out)
	}
	if !strings.Contains(out, "REDACTED") {
		t.Fatalf("sensitive query was not marked: %s", out)
	}
}

func TestAccessLogInvalidQueryIsNotEchoed(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	handler := AccessLog(AccessLogConfig{Logger: logger})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/x?bad=%zz", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	out := buf.String()
	if strings.Contains(out, "%zz") {
		t.Fatalf("invalid query was echoed: %s", out)
	}
	if !strings.Contains(out, "<invalid>") {
		t.Fatalf("invalid query marker missing: %s", out)
	}
}
