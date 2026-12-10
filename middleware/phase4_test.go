package middleware

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// TestTimeoutBypassesSSE garante que Timeout não bufferiza requisições SSE:
// o handler recebe http.Flusher e o primeiro evento chega antes do fim.
func TestTimeoutBypassesSSE(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	closeRelease := func() { once.Do(func() { close(release) }) }

	flusherCh := make(chan bool, 1)
	handler := Timeout(100 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		flusherCh <- ok
		if !ok {
			return
		}
		_, _ = io.WriteString(w, "data: first\n\n")
		flusher.Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
	}))

	srv := httptest.NewServer(handler)
	defer srv.Close()
	defer closeRelease()

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("SSE não entregou headers: %v", err)
	}
	defer resp.Body.Close()

	if ok := <-flusherCh; !ok {
		t.Fatal("Timeout escondeu http.Flusher da rota SSE")
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil {
		t.Fatalf("SSE não entregou o primeiro evento: %v", err)
	}
	if line != "data: first\n" {
		t.Fatalf("primeira linha=%q, want %q", line, "data: first\n")
	}
}

// hijackableRecorder simula um ResponseWriter que suporta upgrade.
type hijackableRecorder struct {
	*httptest.ResponseRecorder
}

func (h *hijackableRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, nil
}

// TestTimeoutBypassesUpgrade garante que Timeout não esconde http.Hijacker de
// requisições de upgrade (WebSocket).
func TestTimeoutBypassesUpgrade(t *testing.T) {
	var hasHijacker bool
	handler := Timeout(50 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hasHijacker = w.(http.Hijacker)
		w.WriteHeader(http.StatusOK)
	}))

	rec := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	handler.ServeHTTP(rec, req)

	if !hasHijacker {
		t.Fatal("Timeout escondeu http.Hijacker da rota de upgrade")
	}
}
