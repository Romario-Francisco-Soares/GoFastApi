package gofast

import (
	"bufio"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// testRunLogger descarta os logs automáticos para manter os testes silenciosos.
func testRunLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestRunHandlerSSEWithAccessLog garante que a cadeia real de Run (com
// AccessLog automático) preserva http.Flusher e entrega o primeiro evento SSE
// antes de o handler terminar.
func TestRunHandlerSSEWithAccessLog(t *testing.T) {
	app := New()
	release := make(chan struct{})

	app.GET("/events", func(ctx *Context) (any, error) {
		return SSE(func(w io.Writer) error {
			if _, err := io.WriteString(w, "data: first\n\n"); err != nil {
				return err
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-release
			_, err := io.WriteString(w, "data: second\n\n")
			return err
		}), nil
	})

	cfg := DefaultServerConfig()
	cfg.AccessLog = true
	srv := httptest.NewServer(app.buildRunHandler(cfg, testRunLogger()))
	defer srv.Close()
	defer close(release)

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(srv.URL + "/events")
	if err != nil {
		t.Fatalf("SSE não entregou headers com AccessLog ativo: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}

	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil {
		t.Fatalf("SSE não entregou o primeiro evento com AccessLog ativo: %v", err)
	}
	if line != "data: first\n" {
		t.Fatalf("primeira linha=%q, want %q", line, "data: first\n")
	}
}

// TestRunHandlerWebSocketWithAccessLog garante que o wrapper do AccessLog não
// esconde http.Hijacker e que o upgrade WebSocket funciona pela cadeia de Run.
func TestRunHandlerWebSocketWithAccessLog(t *testing.T) {
	app := New()
	app.WebSocket("/ws", func(conn *WebSocketConn) error {
		message, err := conn.ReadText()
		if err != nil {
			return err
		}
		return conn.WriteText("echo:" + message)
	})

	cfg := DefaultServerConfig()
	cfg.AccessLog = true
	srv := httptest.NewServer(app.buildRunHandler(cfg, testRunLogger()))
	defer srv.Close()

	client := dialWebSocketTestClient(t, srv.URL, nil)
	client.writeFrame(t, true, 1, []byte("hello"))

	_, opcode, payload := client.readFrame(t)
	if opcode != 1 || string(payload) != "echo:hello" {
		t.Fatalf("frame inesperado: opcode=%d payload=%q", opcode, payload)
	}
}

// TestRunHandlerRecovery cobre panic em handler e em middleware global pela
// cadeia de Run, documentando a intenção das duas camadas de Recovery.
func TestRunHandlerRecovery(t *testing.T) {
	t.Run("handler", func(t *testing.T) {
		app := New()
		app.GET("/panic", func(ctx *Context) (any, error) {
			panic("boom no handler")
		})

		rec := httptest.NewRecorder()
		app.buildRunHandler(DefaultServerConfig(), testRunLogger()).
			ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panic", nil))

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status=%d, want 500", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "erro interno do servidor") {
			t.Fatalf("corpo inesperado: %s", rec.Body.String())
		}
	})

	t.Run("middleware", func(t *testing.T) {
		app := New()
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				panic("boom no middleware")
			})
		})
		app.GET("/ok", func(ctx *Context) (any, error) {
			return OK("ok"), nil
		})

		rec := httptest.NewRecorder()
		app.buildRunHandler(DefaultServerConfig(), testRunLogger()).
			ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ok", nil))

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status=%d, want 500", rec.Code)
		}
	})
}
