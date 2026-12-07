package gofast

import (
	"errors"
	"io"
	"net/http"
	"testing"
)

func TestTestClientSSEReader(t *testing.T) {
	app := New()
	app.GET("/events", func(ctx *Context) (any, error) {
		if ctx.Header("Authorization") != "Bearer test" {
			return nil, errors.New("missing authorization")
		}
		return SSE(func(w io.Writer) error {
			_, _ = io.WriteString(w, ": heartbeat\n\n")
			if err := WriteEvent(w, Event{ID: "1", Event: "greeting", Data: "hello"}); err != nil {
				return err
			}
			if err := WriteEvent(w, Event{Data: "line one\nline two"}); err != nil {
				return err
			}
			return WriteEvent(w, Event{Retry: 1500, Data: "retry"})
		}), nil
	})
	client := NewTestClient(app)
	defer client.Close()

	reader, err := client.SSE("/events", http.Header{"Authorization": {"Bearer test"}})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	first, err := reader.Next()
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != "1" || first.Event != "greeting" || first.Data != "hello" {
		t.Fatalf("primeiro evento=%+v", first)
	}

	second, err := reader.Next()
	if err != nil {
		t.Fatal(err)
	}
	if second.Data != "line one\nline two" {
		t.Fatalf("segundo evento=%+v", second)
	}

	third, err := reader.Next()
	if err != nil {
		t.Fatal(err)
	}
	if third.Retry != 1500 || third.Data != "retry" {
		t.Fatalf("terceiro evento=%+v", third)
	}

	if _, err := reader.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("erro=%v, want io.EOF", err)
	}
}

func TestTestClientSSEStatusError(t *testing.T) {
	app := New()
	app.GET("/events", func(ctx *Context) (any, error) {
		return NewJSONResponse(map[string]string{"error": "nope"}, http.StatusUnauthorized), nil
	})
	client := NewTestClient(app)
	defer client.Close()

	if _, err := client.SSE("/events"); err == nil {
		t.Fatal("esperava erro para status 401")
	}
}
