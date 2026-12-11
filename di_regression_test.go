package gofast

import (
	"reflect"
	"strings"
	"testing"
)

type diCtxService struct{ ctx *Context }
type diRequestDep struct{ label string }
type diValueService struct{ Name string }
type diSingletonService struct{ dep *diRequestDep }

func TestSingletonProviderRejectsRequestContext(t *testing.T) {
	di := NewDIContainer()
	err := di.Register(func(ctx *Context) *diCtxService {
		return &diCtxService{ctx: ctx}
	}, Singleton())
	if err == nil {
		t.Fatal("singleton provider must not accept *Context")
	}
	if !strings.Contains(err.Error(), "*gofast.Context") {
		t.Fatalf("error should mention *gofast.Context, got %v", err)
	}
}

func TestRequestProviderMayUseContext(t *testing.T) {
	di := NewDIContainer()
	if err := di.Register(func(ctx *Context) *diCtxService {
		return &diCtxService{ctx: ctx}
	}, Request()); err != nil {
		t.Fatalf("request provider: %v", err)
	}
}

func TestSingletonCannotResolveRequestScopedDependency(t *testing.T) {
	di := NewDIContainer()
	if err := di.Register(func(ctx *Context) *diRequestDep {
		return &diRequestDep{label: "request"}
	}, Request()); err != nil {
		t.Fatal(err)
	}
	if err := di.Register(func(dep *diRequestDep) *diSingletonService {
		return &diSingletonService{dep: dep}
	}, Singleton()); err != nil {
		t.Fatal(err)
	}
	_, err := di.ResolveE(reflect.TypeOf((*diSingletonService)(nil)), nil)
	if err == nil {
		t.Fatal("expected singleton resolution to fail")
	}
	if !strings.Contains(err.Error(), "requires a request Context") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestProvideReturnsRegistrationError(t *testing.T) {
	app := New(DisableDocs())
	if err := app.Provide("not a function"); err == nil {
		t.Fatal("expected Provide to return an error")
	}
	if err := app.Provide(func() *diValueService { return &diValueService{Name: "ok"} }, Singleton()); err != nil {
		t.Fatalf("valid Provide: %v", err)
	}
}

func TestOverridePreservesSingletonScope(t *testing.T) {
	di := NewDIContainer()
	typ := reflect.TypeOf((*diValueService)(nil))
	calls := 0
	if err := di.Register(func() *diValueService {
		calls++
		return &diValueService{Name: "original"}
	}, Singleton()); err != nil {
		t.Fatal(err)
	}

	first, err := di.ResolveE(typ, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("factory calls=%d, want 1", calls)
	}

	if err := di.Override(typ, &diValueService{Name: "override"}); err != nil {
		t.Fatalf("Override: %v", err)
	}
	a, err := di.ResolveE(typ, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := di.ResolveE(typ, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.(*diValueService).Name != "override" {
		t.Fatalf("override not applied: %#v", a)
	}
	if a != b {
		t.Fatal("Override changed the singleton scope")
	}
	_ = first
}

func TestOverrideRejectsIncompatibleReplacement(t *testing.T) {
	di := NewDIContainer()
	typ := reflect.TypeOf((*diValueService)(nil))
	if err := di.Register(func() *diValueService { return &diValueService{} }, Singleton()); err != nil {
		t.Fatal(err)
	}
	if err := di.Override(typ, "wrong type"); err == nil {
		t.Fatal("expected Override to reject an incompatible value")
	}
}
