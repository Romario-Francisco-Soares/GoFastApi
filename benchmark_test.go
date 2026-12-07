package gofast

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

// ---------- Setup helpers ----------

// benchResponse mantém o corpo do benchmark realista sem o custo de montar um
// map, que é ruído do handler e não do framework.
type benchResponse struct {
	Status string `json:"status"`
}

func benchHandler(ctx *Context) (any, error) {
	return OK(benchResponse{Status: "ok"}), nil
}

// benchClient devolve um client HTTP configurado para benchmarks de transporte:
// keep-alive explícito, sem compressão automática e com folga de conexões ociosas.
func benchClient() *http.Client {
	transport := &http.Transport{
		MaxIdleConns:        512,
		MaxIdleConnsPerHost: 512,
		MaxConnsPerHost:     0,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
		ForceAttemptHTTP2:   false,
	}
	return &http.Client{Transport: transport}
}

// benchHTTP executa um handler real via TCP em loopback, reaproveitando a
// conexão keep-alive e drenando o corpo por completo (sem medir lixo de socket).
func benchHTTP(b *testing.B, handler http.Handler, method, target string) {
	b.Helper()

	server := httptest.NewServer(handler)
	defer server.Close()

	client := benchClient()
	defer client.CloseIdleConnections()

	req, err := http.NewRequest(method, server.URL+target, nil)
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		resp, err := client.Do(req)
		if err != nil {
			b.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

// benchHTTPParallel mede a vazão agregada com várias goroutines de client.
func benchHTTPParallel(b *testing.B, handler http.Handler, method, target string) {
	b.Helper()

	server := httptest.NewServer(handler)
	defer server.Close()

	client := benchClient()
	defer client.CloseIdleConnections()

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		req, err := http.NewRequest(method, server.URL+target, nil)
		if err != nil {
			b.Error(err)
			return
		}
		for pb.Next() {
			resp, err := client.Do(req)
			if err != nil {
				b.Error(err)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	})
}

// nopResponseWriter descarta o corpo e evita as alocações do httptest.Recorder,
// isolando o custo do framework (roteamento, binding, serialização).
type nopResponseWriter struct {
	header http.Header
	status int
	bytes  int
}

func newNopResponseWriter() *nopResponseWriter {
	return &nopResponseWriter{header: make(http.Header)}
}

func (w *nopResponseWriter) Header() http.Header { return w.header }

func (w *nopResponseWriter) Write(p []byte) (int, error) {
	w.bytes += len(p)
	return len(p), nil
}

func (w *nopResponseWriter) WriteHeader(code int) { w.status = code }

// benchInProcess executa o handler completo sem TCP, reutilizando request e
// writer entre iterações.
func benchInProcess(b *testing.B, app *App, method, target string, body []byte) {
	b.Helper()

	handler := app.Handler()
	req := httptest.NewRequest(method, target, nil)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
	}
	w := newNopResponseWriter()

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		if body != nil {
			// O corpo é consumido pelo handler: recria o reader a cada iteração.
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
		handler.ServeHTTP(w, req)
	}
}

// ---------- Benchmarks de transporte (TCP loopback + keep-alive) ----------

func BenchmarkHTTPNetHTTP(b *testing.B) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	benchHTTP(b, handler, http.MethodGet, "/")
}

func BenchmarkHTTPStatic(b *testing.B) {
	app := New()
	app.GET("/static", benchHandler)
	benchHTTP(b, app.Handler(), http.MethodGet, "/static")
}

func BenchmarkHTTPDynamic(b *testing.B) {
	app := New()
	app.GET("/usuarios/{id}", benchHandler)
	benchHTTP(b, app.Handler(), http.MethodGet, "/usuarios/12345")
}

func BenchmarkHTTPParallel(b *testing.B) {
	app := New()
	app.GET("/usuarios/{id}", benchHandler)
	benchHTTPParallel(b, app.Handler(), http.MethodGet, "/usuarios/12345")
}

func BenchmarkHTTPMiddlewareChain(b *testing.B) {
	app := New()
	app.Use(Recovery(nil))
	app.Use(RequestID(""))
	app.Use(CORS(CORSConfig{
		AllowOrigins: []string{"*"},
		AllowMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
	}))
	app.Use(Compression())
	app.Use(Timeout(10 * time.Second))
	app.GET("/chain", benchHandler)
	benchHTTP(b, app.Handler(), http.MethodGet, "/chain")
}

// ---------- Benchmarks in-process (custo do framework por requisição) ----------

func BenchmarkServeStatic(b *testing.B) {
	app := New()
	app.GET("/static", benchHandler)
	benchInProcess(b, app, http.MethodGet, "/static", nil)
}

func BenchmarkServeDynamic(b *testing.B) {
	app := New()
	app.GET("/usuarios/{id}", benchHandler)
	benchInProcess(b, app, http.MethodGet, "/usuarios/12345", nil)
}

func BenchmarkServeJSON(b *testing.B) {
	data := map[string]any{
		"status":  "ok",
		"message": "operacao realizada com sucesso",
		"data": map[string]any{
			"id":    12345,
			"nome":  "usuario-teste",
			"ativo": true,
			"email": "usuario@exemplo.com",
			"tags":  []string{"a", "b", "c"},
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp := NewJSONResponse(data, StatusOK)
		_ = resp
	}
}

type benchQueryParams struct {
	Page  int      `query:"page" min:"1"`
	Limit int      `query:"limit" default:"20" max:"100"`
	Q     string   `query:"q"`
	Tags  []string `query:"tags"`
}

func BenchmarkServeQueryParams(b *testing.B) {
	app := New()
	app.GET("/items", func(ctx *Context, query benchQueryParams) (any, error) {
		return OK(map[string]int{"page": query.Page, "limit": query.Limit}), nil
	})
	benchInProcess(b, app, http.MethodGet, "/items?page=3&limit=50&q=abc&tags=a,b", nil)
}

type benchBodyPayload struct {
	Name  string   `json:"name"`
	Email string   `json:"email"`
	Tags  []string `json:"tags"`
}

func BenchmarkServeJSONBody(b *testing.B) {
	app := New()
	app.POST("/items", func(ctx *Context, payload benchBodyPayload) (any, error) {
		return Created(benchResponse{Status: payload.Name}), nil
	})
	body := []byte(`{"name":"usuario","email":"user@example.com","tags":["a","b","c"]}`)
	benchInProcess(b, app, http.MethodPost, "/items", body)
}

// ---------- Benchmarks de componentes ----------

func BenchmarkDI_Singleton(b *testing.B) {
	d := NewDIContainer()
	d.Provide(func() *benchService { return &benchService{} }, Singleton())
	t := reflect.TypeOf((*benchService)(nil))

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = d.Resolve(t, nil)
	}
}

func BenchmarkDI_Request(b *testing.B) {
	d := NewDIContainer()
	d.Provide(func() *benchService { return &benchService{} }, Request())
	t := reflect.TypeOf((*benchService)(nil))

	ctx := NewContext(nil, &http.Request{}, nil)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = d.Resolve(t, ctx)
	}
}

func BenchmarkDI_Transient(b *testing.B) {
	d := NewDIContainer()
	d.Provide(func() *benchService { return &benchService{} }, Transient())
	t := reflect.TypeOf((*benchService)(nil))

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = d.Resolve(t, nil)
	}
}

func BenchmarkRouterGroup(b *testing.B) {
	app := New()
	grupo := app.Group("/api/v1", GroupOption{Tags: []string{"api"}})
	grupo.GET("/usuarios/{id}", benchHandler)
	benchHTTP(b, app.Handler(), http.MethodGet, "/api/v1/usuarios/12345")
}

// ---------- Test helper ----------

type benchService struct {
	ID   int
	Nome string
}
