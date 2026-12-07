package gofast

import (
	"net/http"
	"net/url"
	"reflect"
	"testing"
)

func newQueryContext(rawQuery string) *Context {
	// Construído manualmente para aceitar escapes inválidos no teste.
	req := &http.Request{
		Method: "GET",
		URL:    &url.URL{Path: "/search", RawQuery: rawQuery},
	}
	return NewContext(req.Context(), req, nil)
}

func TestQueryParamValuesMatchesNetURL(t *testing.T) {
	queries := []string{
		"",
		"a=1",
		"a=1&a=2",
		"a=hello+world",
		"a=%E2%9C%93",
		"a=1&b=2&a=3",
		"a=&a=",
		"a",
		"a=1&&b=2",
		"a=1;b=2",
		"a=%zz",
		"x=%zz&a=1",
		"a=1&a=%zz&a=2",
		"%61=encoded-key",
	}

	for _, raw := range queries {
		ctx := newQueryContext(raw)
		want, wantOK := ctx.req.URL.Query()["a"]
		got, gotOK := ctx.queryParamValues("a")
		if gotOK != wantOK || !reflect.DeepEqual(got, want) {
			t.Errorf("raw=%q: got %v ok=%v, want %v ok=%v", raw, got, gotOK, want, wantOK)
		}

		// Depois de popular o cache via Query, o resultado deve ser o mesmo.
		_ = ctx.Query("a")
		got, gotOK = ctx.queryParamValues("a")
		if gotOK != wantOK || !reflect.DeepEqual(got, want) {
			t.Errorf("raw=%q (cache): got %v ok=%v, want %v ok=%v", raw, got, gotOK, want, wantOK)
		}
	}
}

func TestQueryArrayUsesCache(t *testing.T) {
	ctx := newQueryContext("tag=a&tag=b&q=x")
	if got := ctx.QueryArray("tag"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("QueryArray=%v", got)
	}
	if got := ctx.Query("q"); got != "x" {
		t.Fatalf("Query=%q", got)
	}
	if got := ctx.Query("missing"); got != "" {
		t.Fatalf("Query(missing)=%q", got)
	}
	if got := ctx.QueryArray("missing"); got != nil {
		t.Fatalf("QueryArray(missing)=%v", got)
	}
}
