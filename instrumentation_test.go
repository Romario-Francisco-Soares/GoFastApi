package gofast

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Romario-Francisco-Soares/GoFastApi/observability"
)

func drain(t *testing.T, resp *http.Response) {
	t.Helper()
	if resp == nil {
		t.Fatal("resposta nula")
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

func TestMetricsDisabledByDefault(t *testing.T) {
	app := New()
	if app.Metrics() == nil {
		t.Fatal("registro de métricas deve existir mesmo desabilitado")
	}

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status=%d, want 404 sem WithMetrics", resp.StatusCode)
	}
}

func TestAppPrometheusMetrics(t *testing.T) {
	app := New(WithMetrics())
	app.GET("/users/{id}", func(ctx *Context) (any, error) {
		return OK(map[string]string{"id": ctx.Param("id")}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	for i := 0; i < 2; i++ {
		resp, err := client.Get("/users/42")
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d", resp.StatusCode)
		}
		drain(t, resp)
	}

	resp, err := client.Get("/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metrics status=%d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("content-type=%q", ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)

	wants := []string{
		`http_requests_total{method="GET",route="/users/{id}",status="200"} 2`,
		`http_request_duration_seconds_count{method="GET",route="/users/{id}",status="200"} 2`,
		"# TYPE http_requests_total counter",
		"# TYPE http_request_duration_seconds histogram",
	}
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("métricas não contêm %q\n---\n%s", want, text)
		}
	}
}

func TestAppMetricsUnmatchedRoute(t *testing.T) {
	app := New(WithMetrics())
	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	drain(t, resp)

	resp, err = client.Get("/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)

	if !strings.Contains(text, `http_requests_total{method="GET",route="unmatched",status="404"} 1`) {
		t.Fatalf("rota não casada não foi normalizada:\n%s", text)
	}
}

func TestAppMetricsCustomPath(t *testing.T) {
	app := New(WithMetrics(), WithMetricsPath("/internal/metrics"))
	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/internal/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
}

func TestAppMetricsRouteDisabledButCollectionActive(t *testing.T) {
	app := New(WithMetrics(), WithMetricsPath(""))
	app.GET("/ping", func(ctx *Context) (any, error) {
		return OK(map[string]string{"status": "ok"}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/ping")
	if err != nil {
		t.Fatal(err)
	}
	drain(t, resp)

	resp, err = client.Get("/metrics")
	if err != nil {
		t.Fatal(err)
	}
	drain(t, resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("rota de métricas deveria estar desabilitada, status=%d", resp.StatusCode)
	}

	value, ok := app.Metrics().CounterValue(requestsTotalMetric, observability.Labels{
		"method": "GET",
		"route":  "/ping",
		"status": "200",
	})
	if !ok || value != 1 {
		t.Fatalf("coleta em memória inativa: value=%v ok=%v", value, ok)
	}
}

func TestAppTracingEndToEnd(t *testing.T) {
	recorder := NewSpanRecorder(0)
	app := New(WithSpanExporter(recorder))
	app.GET("/hello", func(ctx *Context) (any, error) {
		return OK(map[string]string{"trace_id": ctx.TraceID()}), nil
	})
	if !app.OTel().Enabled() {
		t.Fatal("tracing deveria estar habilitado com WithSpanExporter")
	}

	client := NewTestClient(app)
	defer client.Close()

	req, err := client.NewRequest(http.MethodGet, "/hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("traceparent", "00-"+phase4TraceID+"-"+phase4SpanID+"-01")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var payload map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload["trace_id"] != phase4TraceID {
		t.Fatalf("trace id no handler=%q, want %q", payload["trace_id"], phase4TraceID)
	}

	spans := recorder.Spans()
	if len(spans) != 1 {
		t.Fatalf("spans=%d, want 1", len(spans))
	}
	span := spans[0]
	if span.TraceID != phase4TraceID || span.ParentSpanID != phase4SpanID {
		t.Fatalf("propagação inesperada: %+v", span)
	}
	if span.Attributes["http.route"] != "/hello" || span.Attributes["http.status_code"] != http.StatusOK {
		t.Fatalf("atributos do span: %+v", span.Attributes)
	}
}

func TestAppTracingGeneratesTraceID(t *testing.T) {
	recorder := NewSpanRecorder(0)
	app := New(WithSpanExporter(recorder))
	app.GET("/trace", func(ctx *Context) (any, error) {
		return OK(map[string]string{"trace_id": ctx.TraceID()}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/trace")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var payload map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload["trace_id"]) != 32 {
		t.Fatalf("trace id inesperado: %q", payload["trace_id"])
	}
	if spans := recorder.Spans(); len(spans) != 1 || spans[0].TraceID != payload["trace_id"] {
		t.Fatalf("span exportado não corresponde ao trace do handler: %+v", spans)
	}
}

func TestAppLateSpanExporterEnablesInstrumentation(t *testing.T) {
	app := New()
	recorder := NewSpanRecorder(0)
	app.OTel().SetExporter(recorder)
	app.GET("/late", func(ctx *Context) (any, error) {
		return OK(map[string]string{"trace_id": ctx.TraceID()}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/late")
	if err != nil {
		t.Fatal(err)
	}
	drain(t, resp)

	if spans := recorder.Spans(); len(spans) != 1 {
		t.Fatalf("exporter definido após New não instrumentou: spans=%d", len(spans))
	}
}

func TestAppPanicRecordedInMetrics(t *testing.T) {
	app := New(WithMetrics())
	app.GET("/panic", func(ctx *Context) (any, error) {
		panic("boom")
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/panic")
	if err != nil {
		t.Fatal(err)
	}
	drain(t, resp)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500", resp.StatusCode)
	}

	resp, err = client.Get("/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)

	if !strings.Contains(text, `http_panics_total{method="GET"} 1`) {
		t.Fatalf("panic não contabilizado:\n%s", text)
	}
	if !strings.Contains(text, `http_requests_total{method="GET",route="/panic",status="500"} 1`) {
		t.Fatalf("resposta 500 não contabilizada:\n%s", text)
	}
}

func TestAppMetricsStreamingStillWorks(t *testing.T) {
	app := New(WithMetrics())
	app.GET("/stream", func(ctx *Context) (any, error) {
		return NewStreamResponse(func(w io.Writer) error {
			_, err := io.WriteString(w, "chunk-1\n")
			return err
		}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "chunk-1\n" {
		t.Fatalf("body=%q", body)
	}
}
