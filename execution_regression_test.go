package gofast

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealthCheckTimeoutAndPanicIsolation(t *testing.T) {
	h := NewHealthManager()
	h.RegisterChecker("slow", func() error {
		time.Sleep(2 * time.Second)
		return nil
	})
	h.RegisterChecker("panic", func() error {
		panic("boom")
	})
	h.RegisterChecker("ok", func() error { return nil })

	start := time.Now()
	results := h.CheckWithTimeout(50 * time.Millisecond)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("CheckWithTimeout blocked for %v", elapsed)
	}
	if err := results["ok"]; err != nil {
		t.Fatalf("ok checker: %v", err)
	}
	if err := results["slow"]; err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("slow checker error=%v, want timeout", err)
	}
	if err := results["panic"]; err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("panic checker error=%v, want panic isolation", err)
	}
}

func TestBackgroundTasksIgnoreCanceledRequestContext(t *testing.T) {
	app := New(DisableDocs())
	got := make(chan error, 1)
	app.GET("/task", func(ctx *Context) (any, error) {
		ctx.BackgroundTasks().AddTask(func(taskCtx context.Context) error {
			got <- taskCtx.Err()
			return nil
		})
		return OK("ok"), nil
	})

	reqCtx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/task", nil).WithContext(reqCtx)
	app.Handler().ServeHTTP(httptest.NewRecorder(), req)

	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("background task saw canceled context: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("background task did not run")
	}
}

func TestHandlerMarksAppReady(t *testing.T) {
	app := New()
	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/health/ready")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200 (Handler must mark readiness)", resp.StatusCode)
	}
}

func TestConfiguredLoggerReceivesHandlerAndTaskErrors(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	app := New(DisableDocs())
	app.GET("/error", func(ctx *Context) (any, error) {
		return nil, errors.New("handler boom")
	})
	app.GET("/task", func(ctx *Context) (any, error) {
		ctx.BackgroundTasks().AddTask(func(context.Context) error {
			return errors.New("task boom")
		})
		return OK("ok"), nil
	})

	handler := app.handlerWithLogger(logger)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/error", nil))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/task", nil))

	out := buf.String()
	if !strings.Contains(out, "GoFastAPI handler error") {
		t.Fatalf("handler error was not logged to the configured logger: %q", out)
	}
	if !strings.Contains(out, "GoFastAPI background task failed") {
		t.Fatalf("background task error was not logged to the configured logger: %q", out)
	}
}
