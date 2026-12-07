package gofast

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const (
	phase4TraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	phase4SpanID  = "00f067aa0ba902b7"
)

func TestParseTraceparentValid(t *testing.T) {
	tc, ok := ParseTraceparent("00-" + phase4TraceID + "-" + phase4SpanID + "-01")
	if !ok {
		t.Fatal("traceparent válido foi rejeitado")
	}
	if tc.TraceID != phase4TraceID || tc.SpanID != phase4SpanID || !tc.Sampled {
		t.Fatalf("contexto inesperado: %+v", tc)
	}
}

func TestParseTraceparentInvalid(t *testing.T) {
	cases := []string{
		"",
		"00",
		"00-" + phase4TraceID + "-" + phase4SpanID,
		"ff-" + phase4TraceID + "-" + phase4SpanID + "-01",
		"00-00000000000000000000000000000000-" + phase4SpanID + "-01",
		"00-" + phase4TraceID + "-0000000000000000-01",
		"00-" + phase4TraceID + "-" + phase4SpanID + "-zz",
		"00-" + phase4TraceID + "-" + phase4SpanID + "-011",
	}
	for _, value := range cases {
		if _, ok := ParseTraceparent(value); ok {
			t.Errorf("traceparent inválido aceito: %q", value)
		}
	}
}

func TestGenerateTraceIDRoundTrip(t *testing.T) {
	value := GenerateTraceID()
	tc, ok := ParseTraceparent(value)
	if !ok {
		t.Fatalf("GenerateTraceID gerou valor inválido: %q", value)
	}
	if len(tc.TraceID) != 32 || len(tc.SpanID) != 16 || !tc.Sampled {
		t.Fatalf("IDs inesperados: %+v", tc)
	}
	if (TraceContext{TraceID: tc.TraceID, SpanID: tc.SpanID, Sampled: tc.Sampled}).String() != value {
		t.Fatalf("roundtrip falhou: %q", value)
	}
}

func phase4Manager(t *testing.T) (*OTelManager, *SpanRecorder) {
	t.Helper()
	manager := NewOTelManager(TelemetryConfig{
		Tracer: TracerConfig{
			ServiceName:    "phase4-service",
			ServiceVersion: "1.2.3",
			Enabled:        true,
		},
	}, nil)
	recorder := NewSpanRecorder(0)
	manager.SetExporter(recorder)
	return manager, recorder
}

func TestSpanRecordsAttributesAndStatus(t *testing.T) {
	manager, recorder := phase4Manager(t)

	_, span := manager.StartSpan(context.Background(), "operation", SpanKindInternal)
	span.SetAttribute("custom.key", "value")
	span.SetAttributes(map[string]any{"custom.number": 7})
	span.SetStatus(SpanStatusOK, "")
	span.End()

	spans := recorder.Spans()
	if len(spans) != 1 {
		t.Fatalf("spans=%d, want 1", len(spans))
	}
	got := spans[0]
	if got.Name != "operation" || got.Kind != SpanKindInternal {
		t.Fatalf("span inesperado: %+v", got)
	}
	if got.Attributes["custom.key"] != "value" || got.Attributes["custom.number"] != 7 {
		t.Fatalf("atributos inesperados: %+v", got.Attributes)
	}
	if got.Attributes["service.name"] != "phase4-service" || got.Attributes["service.version"] != "1.2.3" {
		t.Fatalf("atributos de serviço ausentes: %+v", got.Attributes)
	}
	if got.Status != SpanStatusOK {
		t.Fatalf("status=%q", got.Status)
	}
	if got.Duration() < 0 {
		t.Fatalf("duração negativa: %v", got.Duration())
	}
}

func TestSpanParenting(t *testing.T) {
	manager, _ := phase4Manager(t)

	ctx, root := manager.StartSpan(context.Background(), "root", SpanKindInternal)
	_, child := manager.StartSpan(ctx, "child", SpanKindInternal)

	if child.TraceID() != root.TraceID() {
		t.Fatalf("trace ids divergentes: %s != %s", child.TraceID(), root.TraceID())
	}
	if child.Data().ParentSpanID != root.SpanID() {
		t.Fatalf("parent=%q, want %q", child.Data().ParentSpanID, root.SpanID())
	}
}

func TestStartSpanFromRequestPropagatesIncomingTrace(t *testing.T) {
	manager, recorder := phase4Manager(t)

	req := httptest.NewRequest(http.MethodGet, "/items", nil)
	req.Header.Set("traceparent", "00-"+phase4TraceID+"-"+phase4SpanID+"-01")

	_, span := manager.StartSpanFromRequest(context.Background(), req, "HTTP GET")
	if span.TraceID() != phase4TraceID {
		t.Fatalf("trace id=%q, want %q", span.TraceID(), phase4TraceID)
	}
	if span.Data().ParentSpanID != phase4SpanID {
		t.Fatalf("parent=%q, want %q", span.Data().ParentSpanID, phase4SpanID)
	}
	span.End()

	spans := recorder.Spans()
	if len(spans) != 1 || spans[0].TraceID != phase4TraceID || spans[0].ParentSpanID != phase4SpanID {
		t.Fatalf("span exportado inesperado: %+v", spans)
	}
}

func TestStartSpanHonorsUnsampledParent(t *testing.T) {
	manager, recorder := phase4Manager(t)

	req := httptest.NewRequest(http.MethodGet, "/items", nil)
	req.Header.Set("traceparent", "00-"+phase4TraceID+"-"+phase4SpanID+"-00")

	_, span := manager.StartSpanFromRequest(context.Background(), req, "HTTP GET")
	span.End()

	if len(recorder.Spans()) != 0 {
		t.Fatalf("span não amostrado foi exportado: %+v", recorder.Spans())
	}
}

func TestSpanRecorderLimit(t *testing.T) {
	recorder := NewSpanRecorder(2)
	base := time.Now()
	for i := 0; i < 3; i++ {
		recorder.ExportSpan(SpanData{Name: "span", Start: base, End: base})
	}
	spans := recorder.Spans()
	if len(spans) != 2 {
		t.Fatalf("spans=%d, want 2", len(spans))
	}
}

func TestTracerMiddlewareRecordsStatusAndRoute(t *testing.T) {
	manager, recorder := phase4Manager(t)
	handler := manager.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))

	spans := recorder.Spans()
	if len(spans) != 1 {
		t.Fatalf("spans=%d, want 1", len(spans))
	}
	span := spans[0]
	if span.Attributes["http.status_code"] != http.StatusInternalServerError {
		t.Fatalf("status attr=%v", span.Attributes["http.status_code"])
	}
	if span.Attributes["http.route"] != "/boom" {
		t.Fatalf("route attr=%v", span.Attributes["http.route"])
	}
	if span.Status != SpanStatusError {
		t.Fatalf("status=%q, want error", span.Status)
	}
}

func TestTraceContextHelpers(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	inject := map[string]string{
		"traceparent": "00-" + phase4TraceID + "-" + phase4SpanID + "-01",
		"tracestate":  "vendor=value",
	}
	InjectTraceContext(req, inject)

	extracted := ExtractTraceContext(req)
	if extracted["traceparent"] != inject["traceparent"] || extracted["tracestate"] != "vendor=value" {
		t.Fatalf("extract=%v", extracted)
	}
}

func TestTraceIDFromContext(t *testing.T) {
	manager, _ := phase4Manager(t)
	ctx, span := manager.StartSpan(context.Background(), "op", SpanKindInternal)
	if got := TraceIDFromContext(ctx); got != span.TraceID() {
		t.Fatalf("TraceIDFromContext=%q, want %q", got, span.TraceID())
	}
	if TraceIDFromContext(context.Background()) != "" {
		t.Fatal("contexto sem span deveria retornar trace id vazio")
	}
}
