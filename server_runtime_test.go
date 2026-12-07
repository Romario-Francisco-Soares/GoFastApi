package gofast

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"
)

func TestNormalizeServerConfigDefaults(t *testing.T) {
	cfg := normalizeServerConfig(ServerConfig{})

	if cfg.ReadHeaderTimeout != defaultReadHeaderTimeout {
		t.Errorf("ReadHeaderTimeout=%v", cfg.ReadHeaderTimeout)
	}
	if cfg.IdleTimeout != defaultIdleTimeout {
		t.Errorf("IdleTimeout=%v", cfg.IdleTimeout)
	}
	if cfg.MaxHeaderBytes != defaultMaxHeaderBytes {
		t.Errorf("MaxHeaderBytes=%d", cfg.MaxHeaderBytes)
	}
	if cfg.GracefulTimeout != defaultGracefulTimeout {
		t.Errorf("GracefulTimeout=%v", cfg.GracefulTimeout)
	}
	if cfg.ShutdownHooksTimeout != defaultShutdownHooksTimeout {
		t.Errorf("ShutdownHooksTimeout=%v", cfg.ShutdownHooksTimeout)
	}
	if cfg.DrainTimeout != defaultDrainTimeout {
		t.Errorf("DrainTimeout=%v", cfg.DrainTimeout)
	}
	// Timeouts de streaming permanecem desabilitados por padrao.
	if cfg.ReadTimeout != 0 || cfg.WriteTimeout != 0 {
		t.Errorf("Read/WriteTimeout devem permanecer 0, obtido %v/%v", cfg.ReadTimeout, cfg.WriteTimeout)
	}
}

func TestNormalizeServerConfigKeepsExplicitValues(t *testing.T) {
	cfg := normalizeServerConfig(ServerConfig{
		ReadHeaderTimeout: 2 * time.Second,
		MaxHeaderBytes:    4096,
		GracefulTimeout:   time.Minute,
	})
	if cfg.ReadHeaderTimeout != 2*time.Second || cfg.MaxHeaderBytes != 4096 || cfg.GracefulTimeout != time.Minute {
		t.Fatalf("valores explicitos foram sobrescritos: %+v", cfg)
	}
}

func TestNewHTTPServerAppliesConfig(t *testing.T) {
	cfg := normalizeServerConfig(ServerConfig{MaxConnections: 10})
	srv := newHTTPServer(cfg, http.NewServeMux(), nil)

	if srv.ReadHeaderTimeout != defaultReadHeaderTimeout {
		t.Errorf("ReadHeaderTimeout=%v", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != defaultIdleTimeout {
		t.Errorf("IdleTimeout=%v", srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != defaultMaxHeaderBytes {
		t.Errorf("MaxHeaderBytes=%d", srv.MaxHeaderBytes)
	}
	if srv.ConnState == nil {
		t.Error("ConnState deveria ser configurado quando MaxConnections > 0")
	}
	if srv.ErrorLog == nil {
		t.Error("ErrorLog deveria usar o logger padrão")
	}
}

func TestClassifyServeError(t *testing.T) {
	if got := classifyServeError(nil); got != nil {
		t.Errorf("nil => %v", got)
	}
	if got := classifyServeError(http.ErrServerClosed); got != nil {
		t.Errorf("ErrServerClosed => %v", got)
	}
	if got := classifyServeError(net.ErrClosed); got != nil {
		t.Errorf("net.ErrClosed => %v", got)
	}
	fatal := errors.New("bind failed")
	if got := classifyServeError(fatal); !errors.Is(got, fatal) {
		t.Errorf("erro fatal perdido: %v", got)
	}
}

func TestHTTPServerRejectsOversizedHeaders(t *testing.T) {
	cfg := normalizeServerConfig(ServerConfig{MaxHeaderBytes: 1024})
	srv := newHTTPServer(cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), nil)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-serveDone
	})

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	request := "GET / HTTP/1.1\r\nHost: localhost\r\nX-Big: " + strings.Repeat("a", 8192) + "\r\n\r\n"
	if _, err := conn.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("reading status: %v", err)
	}
	if !strings.Contains(line, "431") {
		t.Fatalf("status line=%q, want 431", strings.TrimSpace(line))
	}
}

func newTestProductionServer(t *testing.T) (*ProductionServer, string) {
	t.Helper()
	app := New()
	app.GET("/ok", func(ctx *Context) (any, error) {
		return map[string]string{"status": "ok"}, nil
	})
	cfg := DefaultServerConfig()
	cfg.Addr = "127.0.0.1:0"
	cfg.HandleSignals = false
	cfg.Workers = 1
	srv := NewProductionServer(app, cfg)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		_ = srv.Stop()
	})
	return srv, "http://" + srv.Addr()
}

func TestProductionServerStartServeStop(t *testing.T) {
	srv, baseURL := newTestProductionServer(t)

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(baseURL + "/ok")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}

	if !srv.IsRunning() {
		t.Error("server should be running")
	}
	if err := srv.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitDone := make(chan struct{})
	go func() {
		srv.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait nao retornou apos Stop")
	}
	if srv.IsRunning() {
		t.Error("server should not be running after Stop")
	}
	// Idempotencia: Stop/Shutdown repetidos nao devem panicar nem bloquear.
	if err := srv.Stop(); err != nil {
		t.Errorf("segundo Stop: %v", err)
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown apos Stop: %v", err)
	}
}

func TestProductionServerStopBeforeStartUnblocksWait(t *testing.T) {
	app := New()
	cfg := DefaultServerConfig()
	cfg.Addr = "127.0.0.1:0"
	cfg.HandleSignals = false
	srv := NewProductionServer(app, cfg)

	if err := srv.Stop(); err != nil {
		t.Fatalf("Stop antes de Start: %v", err)
	}
	done := make(chan struct{})
	go func() {
		srv.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait bloqueou apos Stop sem Start")
	}
}

func TestProductionServerShutdownForcesCloseOnDeadline(t *testing.T) {
	app := New()
	started := make(chan struct{})
	app.GET("/slow", func(ctx *Context) (any, error) {
		close(started)
		time.Sleep(2 * time.Second)
		return map[string]string{"status": "late"}, nil
	})
	cfg := DefaultServerConfig()
	cfg.Addr = "127.0.0.1:0"
	cfg.HandleSignals = false
	srv := NewProductionServer(app, cfg)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get("http://" + srv.Addr() + "/slow")
		if err == nil {
			resp.Body.Close()
		}
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler nao iniciou")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	begin := time.Now()
	err := srv.Shutdown(ctx)
	elapsed := time.Since(begin)

	if err == nil {
		t.Error("Shutdown deveria reportar deadline excedido com requisicao em andamento")
	}
	if elapsed > time.Second {
		t.Fatalf("Shutdown demorou %v; force-close nao ocorreu", elapsed)
	}
	select {
	case <-requestDone:
	case <-time.After(2 * time.Second):
		t.Fatal("requisicao em andamento nao foi encerrada apos force-close")
	}
}

func TestAppServeShutsDownWithinGracefulTimeout(t *testing.T) {
	app := New()
	app.GET("/slow", func(ctx *Context) (any, error) {
		time.Sleep(time.Second)
		return map[string]string{"status": "late"}, nil
	})

	cfg := DefaultServerConfig()
	cfg.GracefulTimeout = 100 * time.Millisecond
	app.serverConfig = &cfg

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- app.Serve(ctx, ln)
	}()

	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get("http://" + ln.Addr().String() + "/slow")
		if err == nil {
			resp.Body.Close()
		}
	}()

	time.Sleep(150 * time.Millisecond)
	begin := time.Now()
	cancel()

	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve nao retornou apos cancelamento")
	}
	if elapsed := time.Since(begin); elapsed > 2*time.Second {
		t.Fatalf("shutdown demorou %v", elapsed)
	}

	select {
	case <-requestDone:
	case <-time.After(2 * time.Second):
		t.Fatal("requisicao nao foi encerrada")
	}
}

func TestRecoveryKeepsKeepAliveServing(t *testing.T) {
	app := New()
	app.GET("/panic", func(ctx *Context) (any, error) {
		panic("boom")
	})
	app.GET("/ok", func(ctx *Context) (any, error) {
		return map[string]string{"status": "ok"}, nil
	})

	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	client := ts.Client()

	resp, err := client.Get(ts.URL + "/panic")
	if err != nil {
		t.Fatalf("GET /panic: %v", err)
	}
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500", resp.StatusCode)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	var reused bool
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/ok", nil)
	if err != nil {
		t.Fatal(err)
	}
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))

	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("GET /ok: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}
	if !reused {
		t.Error("panic deveria ser isolado por request e preservar o keep-alive")
	}
}
