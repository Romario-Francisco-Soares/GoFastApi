package gofast

import (
	"net/http/httptest"
	"testing"
)

func queryBenchContext() *Context {
	req := httptest.NewRequest("GET", "/items?page=3&limit=50&q=abc&tags=a,b", nil)
	return NewContext(req.Context(), req, nil)
}

func BenchmarkQueryStdlibParse(b *testing.B) {
	req := httptest.NewRequest("GET", "/items?page=3&limit=50&q=abc&tags=a,b", nil)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = req.URL.Query()
	}
}

func BenchmarkQueryFastLookupOneField(b *testing.B) {
	ctx := queryBenchContext()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = ctx.queryParamValue("tags")
	}
}

func BenchmarkQueryFastLookupFourFields(b *testing.B) {
	ctx := queryBenchContext()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = ctx.queryParamValue("page")
		_, _ = ctx.queryParamValue("limit")
		_, _ = ctx.queryParamValue("q")
		_, _ = ctx.queryParamValue("tags")
	}
}
