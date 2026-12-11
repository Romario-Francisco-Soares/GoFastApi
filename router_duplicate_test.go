package gofast

import (
	"strings"
	"testing"
)

func okHandler(ctx *Context) (any, error) { return OK(nil), nil }

func expectStartupPanic(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic at startup")
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, "duplicate route") {
			t.Fatalf("unexpected panic value: %v", r)
		}
	}()
	fn()
}

func TestDuplicateStaticRoutePanics(t *testing.T) {
	app := New(DisableDocs())
	app.GET("/items", okHandler)
	expectStartupPanic(t, func() { app.GET("/items", okHandler) })
}

func TestDuplicateDynamicRoutePatternPanics(t *testing.T) {
	app := New(DisableDocs())
	app.GET("/users/{id}", okHandler)
	expectStartupPanic(t, func() { app.GET("/users/{name}", okHandler) })
	expectStartupPanic(t, func() { app.GET("/users/{id:int}", okHandler) })
}

func TestSamePathDifferentMethodsIsAllowed(t *testing.T) {
	app := New(DisableDocs())
	app.GET("/items", okHandler)
	app.POST("/items", okHandler)
	app.DELETE("/items", okHandler)
}

func TestBuiltInRouteConflictPanics(t *testing.T) {
	app := New() // docs e health registrados no setup()
	expectStartupPanic(t, func() { app.GET("/docs", okHandler) })
	expectStartupPanic(t, func() { app.GET("/health/ready", okHandler) })
}

func TestIncludeIsIdempotent(t *testing.T) {
	app := New(DisableDocs())
	sub := NewRouter()
	sub.GET("/included", okHandler)

	before := app.RoutesCount()
	app.Include(sub)
	app.Include(sub)
	app.Include(sub)

	if got, want := app.RoutesCount(), before+1; got != want {
		t.Fatalf("routes=%d, want %d (Include must not duplicate)", got, want)
	}
}
