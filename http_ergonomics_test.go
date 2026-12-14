package gofast

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSharedRateLimitRequiresStoreAtStartup(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected RateLimitWithStoreConfig to panic without a Store")
		}
	}()
	RateLimitWithStoreConfig(SharedRateLimitConfig{Rate: "10/minute"})
}

func TestSharedRateLimitAllowNilStoreForwards(t *testing.T) {
	mw := RateLimitWithStoreConfig(SharedRateLimitConfig{Rate: "10/minute", AllowNilStore: true})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status=%d, want 204", rec.Code)
	}
}

func TestTestClientPutPatchDeleteHelpers(t *testing.T) {
	app := New(DisableDocs())
	app.PUT("/items/{id}", func(ctx *Context) (any, error) {
		return OK(map[string]string{"method": ctx.Request().Method}), nil
	})
	app.PATCH("/items/{id}", func(ctx *Context) (any, error) {
		return OK(map[string]string{"method": ctx.Request().Method}), nil
	})
	app.DELETE("/items/{id}", func(ctx *Context) (any, error) {
		return OK(map[string]string{"method": ctx.Request().Method}), nil
	})
	client := NewTestClient(app)
	defer client.Close()

	cases := []struct {
		name string
		do   func() (*http.Response, error)
		want string
	}{
		{"put", func() (*http.Response, error) { return client.PutJSON("/items/1", []byte(`{"a":1}`)) }, "PUT"},
		{"patch", func() (*http.Response, error) { return client.PatchJSON("/items/1", []byte(`{"a":1}`)) }, "PATCH"},
		{"delete", func() (*http.Response, error) { return client.Delete("/items/1") }, "DELETE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := tc.do()
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d, want 200", resp.StatusCode)
			}
			var payload map[string]string
			if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if payload["method"] != tc.want {
				t.Fatalf("method=%q, want %q", payload["method"], tc.want)
			}
		})
	}
}

func TestSetStatusAfterCommitIsIgnored(t *testing.T) {
	app := New(DisableDocs())
	app.GET("/first", func(ctx *Context) (any, error) {
		ctx.SetStatus(http.StatusCreated)
		ctx.SetStatus(http.StatusAccepted)
		_, err := ctx.WriteString("created")
		return nil, err
	})
	app.GET("/late", func(ctx *Context) (any, error) {
		_, err := ctx.WriteString("body")
		ctx.SetStatus(http.StatusInternalServerError)
		return nil, err
	})
	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/first")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status=%d, want 201 (second SetStatus must be ignored)", resp.StatusCode)
	}

	resp, err = client.Get("/late")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200 (late SetStatus must be ignored)", resp.StatusCode)
	}
}

func TestHTTPErrorOmitsNilDetails(t *testing.T) {
	app := New(DisableDocs())
	app.GET("/plain", func(ctx *Context) (any, error) {
		return nil, NewHTTPError(http.StatusBadRequest, "bad", "plain error")
	})
	app.GET("/detail", func(ctx *Context) (any, error) {
		err := NewHTTPError(http.StatusBadRequest, "bad", "with details")
		err.Details = map[string]string{"field": "name"}
		return nil, err
	})
	client := NewTestClient(app)
	defer client.Close()

	decode := func(path string) map[string]any {
		resp, err := client.Get(path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var payload map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}

	plain := decode("/plain")
	if _, ok := plain["details"]; ok {
		t.Fatalf("details must be omitted when nil: %v", plain)
	}
	detail := decode("/detail")
	if detail["details"] == nil {
		t.Fatalf("details must be present when set: %v", detail)
	}
}

func TestHandlerWithConfigAppliesRunMiddleware(t *testing.T) {
	app := New(DisableDocs())
	app.GET("/", func(ctx *Context) (any, error) { return OK("ok"), nil })

	h := app.HandlerWithConfig(ServerConfig{ServerHeader: "gofast-test"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := rec.Header().Get("Server"); got != "gofast-test" {
		t.Fatalf("Server=%q, want gofast-test", got)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200", rec.Code)
	}
}
