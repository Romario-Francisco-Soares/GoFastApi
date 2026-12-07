package gofast

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type otlpRequest struct {
	path        string
	contentType string
	header      http.Header
	body        []byte
}

type otlpTestServer struct {
	*httptest.Server
	mu        sync.Mutex
	requests  []otlpRequest
	failFirst int32
	status    int
	count     atomic.Int32
}

func newOTLPTestServer(t *testing.T, status int) *otlpTestServer {
	t.Helper()
	s := &otlpTestServer{status: status}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.Close)
	return s
}

func (s *otlpTestServer) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests = append(s.requests, otlpRequest{
		path:        r.URL.Path,
		contentType: r.Header.Get("Content-Type"),
		header:      r.Header.Clone(),
		body:        body,
	})
	s.mu.Unlock()

	n := s.count.Add(1)
	status := s.status
	if status == 0 {
		status = http.StatusOK
	}
	if int(n) <= int(atomic.LoadInt32(&s.failFirst)) {
		status = http.StatusInternalServerError
	}
	w.WriteHeader(status)
}

func (s *otlpTestServer) Requests() []otlpRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]otlpRequest(nil), s.requests...)
}

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condição não satisfeita dentro do timeout")
}

func sampleOTLPSpan(name string) SpanData {
	start := time.Unix(1700000000, 123)
	return SpanData{
		TraceID:      strings.Repeat("ab", 16),
		SpanID:       strings.Repeat("cd", 8),
		ParentSpanID: strings.Repeat("ef", 8),
		Name:         name,
		Kind:         SpanKindServer,
		Start:        start,
		End:          start.Add(1500 * time.Millisecond),
		Attributes: map[string]any{
			"http.method": "GET",
		},
		Status: SpanStatusUnset,
	}
}

func TestOTLPExporterSendsBatch(t *testing.T) {
	server := newOTLPTestServer(t, 0)
	exporter, err := NewOTLPExporter(OTLPExporterConfig{
		Endpoint:      server.URL,
		ServiceName:   "checkout",
		BatchSize:     2,
		FlushInterval: time.Hour,
		RetryMax:      0,
		Headers:       map[string]string{"X-Api-Key": "secret"},
	})
	if err != nil {
		t.Fatal(err)
	}

	exporter.ExportSpan(sampleOTLPSpan("one"))
	exporter.ExportSpan(sampleOTLPSpan("two"))
	waitForCondition(t, 2*time.Second, func() bool { return len(server.Requests()) >= 1 })

	requests := server.Requests()
	req := requests[0]
	if req.path != "/v1/traces" {
		t.Fatalf("path=%q, want /v1/traces", req.path)
	}
	if req.contentType != "application/json" {
		t.Fatalf("content-type=%q", req.contentType)
	}
	if got := req.header.Get("X-Api-Key"); got != "secret" {
		t.Fatalf("X-Api-Key=%q", got)
	}

	var payload map[string]any
	if err := json.Unmarshal(req.body, &payload); err != nil {
		t.Fatal(err)
	}
	spans := otlpSpansFromPayload(t, payload)
	if len(spans) != 2 {
		t.Fatalf("spans=%d, want 2", len(spans))
	}
	if spans[0]["name"] != "one" || spans[1]["name"] != "two" {
		t.Fatalf("nomes=%v/%v", spans[0]["name"], spans[1]["name"])
	}

	if err := exporter.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stats := exporter.Stats(); stats.Exported != 2 || stats.Failed != 0 || stats.Dropped != 0 {
		t.Fatalf("stats=%+v", stats)
	}
}

func TestOTLPExporterFlushOnShutdown(t *testing.T) {
	server := newOTLPTestServer(t, 0)
	exporter, err := NewOTLPExporter(OTLPExporterConfig{
		Endpoint:      server.URL,
		BatchSize:     100,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	exporter.ExportSpan(sampleOTLPSpan("pending"))

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := exporter.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if len(server.Requests()) != 1 {
		t.Fatalf("requisições=%d, want 1", len(server.Requests()))
	}
	if stats := exporter.Stats(); stats.Exported != 1 {
		t.Fatalf("exported=%d, want 1", stats.Exported)
	}

	// Exportar após shutdown apenas contabiliza descarte.
	exporter.ExportSpan(sampleOTLPSpan("late"))
	if stats := exporter.Stats(); stats.Dropped != 1 {
		t.Fatalf("dropped=%d, want 1", stats.Dropped)
	}
}

func TestOTLPExporterRetries(t *testing.T) {
	server := newOTLPTestServer(t, 0)
	atomic.StoreInt32(&server.failFirst, 1)
	exporter, err := NewOTLPExporter(OTLPExporterConfig{
		Endpoint:      server.URL,
		BatchSize:     1,
		FlushInterval: time.Hour,
		RetryMax:      2,
	})
	if err != nil {
		t.Fatal(err)
	}

	exporter.ExportSpan(sampleOTLPSpan("retry"))
	waitForCondition(t, 3*time.Second, func() bool { return len(server.Requests()) >= 2 })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := exporter.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	stats := exporter.Stats()
	if stats.Exported != 1 || stats.Failed != 0 {
		t.Fatalf("stats=%+v", stats)
	}
}

func TestOTLPExporterFailureStats(t *testing.T) {
	server := newOTLPTestServer(t, http.StatusInternalServerError)
	exporter, err := NewOTLPExporter(OTLPExporterConfig{
		Endpoint:      server.URL,
		BatchSize:     1,
		FlushInterval: time.Hour,
		RetryMax:      0,
	})
	if err != nil {
		t.Fatal(err)
	}
	exporter.ExportSpan(sampleOTLPSpan("fail"))
	waitForCondition(t, 2*time.Second, func() bool { return exporter.Stats().Failed >= 1 })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = exporter.Shutdown(ctx)
	stats := exporter.Stats()
	if stats.Failed != 1 || stats.Exported != 0 || stats.LastError == "" {
		t.Fatalf("stats=%+v", stats)
	}
}

func TestOTLPExporterInvalidEndpoint(t *testing.T) {
	for _, endpoint := range []string{"not-a-url", "ftp://collector:4318", "http://"} {
		if _, err := NewOTLPExporter(OTLPExporterConfig{Endpoint: endpoint}); err == nil {
			t.Fatalf("endpoint %q deveria falhar", endpoint)
		}
	}
}

func TestOTLPPayloadConversion(t *testing.T) {
	start := time.Unix(1700000000, 123)
	span := SpanData{
		TraceID:      strings.Repeat("ab", 16),
		SpanID:       strings.Repeat("cd", 8),
		ParentSpanID: strings.Repeat("ef", 8),
		Name:         "GET /items",
		Kind:         SpanKindServer,
		Start:        start,
		End:          start.Add(1500 * time.Millisecond),
		Attributes: map[string]any{
			"http.method":      "GET",
			"http.status_code": 200,
			"ok":               true,
			"ratio":            1.5,
			"count":            int64(7),
			"tags":             []string{"a", "b"},
			"nested":           map[string]any{"k": "v"},
			"payload":          []byte{1, 2, 3},
		},
		Status:        SpanStatusError,
		StatusMessage: "boom",
		Events: []SpanEvent{{
			Name:      "exception",
			Timestamp: start.Add(time.Millisecond),
			Attributes: map[string]any{
				"exception.message": "falhou",
			},
		}},
	}

	payload := buildOTLPPayload(OTLPExporterConfig{ServiceName: "checkout", ServiceVersion: "1.2.3"}, []SpanData{span})
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(encoded, &doc); err != nil {
		t.Fatal(err)
	}

	resourceSpans := doc["resourceSpans"].([]any)[0].(map[string]any)
	resourceAttrs := otlpAttrsToMap(resourceSpans["resource"].(map[string]any)["attributes"])
	if resourceAttrs["service.name"]["stringValue"] != "checkout" {
		t.Fatalf("service.name=%v", resourceAttrs["service.name"])
	}
	if resourceAttrs["service.version"]["stringValue"] != "1.2.3" {
		t.Fatalf("service.version=%v", resourceAttrs["service.version"])
	}

	spans := otlpSpansFromPayload(t, doc)
	if len(spans) != 1 {
		t.Fatalf("spans=%d", len(spans))
	}
	got := spans[0]
	if got["traceId"] != span.TraceID || got["spanId"] != span.SpanID || got["parentSpanId"] != span.ParentSpanID {
		t.Fatalf("ids=%v/%v/%v", got["traceId"], got["spanId"], got["parentSpanId"])
	}
	if got["name"] != span.Name || got["kind"] != float64(2) {
		t.Fatalf("name/kind=%v/%v", got["name"], got["kind"])
	}
	if got["startTimeUnixNano"] != strconv.FormatInt(start.UnixNano(), 10) {
		t.Fatalf("start=%v", got["startTimeUnixNano"])
	}
	status := got["status"].(map[string]any)
	if status["code"] != float64(2) || status["message"] != "boom" {
		t.Fatalf("status=%v", status)
	}

	attrs := otlpAttrsToMap(got["attributes"])
	if attrs["http.method"]["stringValue"] != "GET" {
		t.Fatalf("http.method=%v", attrs["http.method"])
	}
	if attrs["http.status_code"]["intValue"] != "200" {
		t.Fatalf("http.status_code=%v", attrs["http.status_code"])
	}
	if attrs["ok"]["boolValue"] != true {
		t.Fatalf("ok=%v", attrs["ok"])
	}
	if attrs["ratio"]["doubleValue"] != 1.5 {
		t.Fatalf("ratio=%v", attrs["ratio"])
	}
	if attrs["count"]["intValue"] != "7" {
		t.Fatalf("count=%v", attrs["count"])
	}
	if attrs["payload"]["bytesValue"] != base64.StdEncoding.EncodeToString([]byte{1, 2, 3}) {
		t.Fatalf("payload=%v", attrs["payload"])
	}
	tags := attrs["tags"]["arrayValue"].(map[string]any)["values"].([]any)
	if len(tags) != 2 || tags[0].(map[string]any)["stringValue"] != "a" {
		t.Fatalf("tags=%v", tags)
	}
	nested := attrs["nested"]["kvlistValue"].(map[string]any)["values"].([]any)
	if len(nested) != 1 || nested[0].(map[string]any)["key"] != "k" {
		t.Fatalf("nested=%v", nested)
	}

	events := got["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("events=%v", events)
	}
	event := events[0].(map[string]any)
	if event["name"] != "exception" || event["timeUnixNano"] != strconv.FormatInt(start.Add(time.Millisecond).UnixNano(), 10) {
		t.Fatalf("event=%v", event)
	}
}

func TestOTLPTracesURL(t *testing.T) {
	cases := map[string]string{
		"http://localhost:4318":               "http://localhost:4318/v1/traces",
		"http://localhost:4318/":              "http://localhost:4318/v1/traces",
		"https://collector.example/otlp":      "https://collector.example/otlp/v1/traces",
		"https://collector.example/v1/traces": "https://collector.example/v1/traces",
	}
	for endpoint, want := range cases {
		if got := otlpTracesURL(endpoint, ""); got != want {
			t.Fatalf("otlpTracesURL(%q)=%q, want %q", endpoint, got, want)
		}
	}
}

func TestWithOTLPExporterFlushesOnAppShutdown(t *testing.T) {
	server := newOTLPTestServer(t, 0)
	exporter, err := NewOTLPExporter(OTLPExporterConfig{
		Endpoint:      server.URL,
		ServiceName:   "app",
		BatchSize:     100,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}

	app := New(WithOTLPExporter(exporter))
	if !app.OTel().Enabled() {
		t.Fatal("tracing deveria estar habilitado com WithOTLPExporter")
	}
	app.GET("/trace", func(ctx *Context) (any, error) {
		return OK(map[string]string{"trace_id": ctx.TraceID()}), nil
	})

	client := NewTestClient(app)
	defer client.Close()
	resp, err := client.Get("/trace")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := app.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if len(server.Requests()) != 1 {
		t.Fatalf("requisições=%d, want 1", len(server.Requests()))
	}
	spans := otlpSpansFromPayload(t, mustUnmarshalJSON(t, server.Requests()[0].body))
	if len(spans) != 1 || spans[0]["name"] != "GET /trace" {
		t.Fatalf("spans=%v", spans)
	}
}

func mustUnmarshalJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func otlpSpansFromPayload(t *testing.T, payload map[string]any) []map[string]any {
	t.Helper()
	resourceSpans, ok := payload["resourceSpans"].([]any)
	if !ok || len(resourceSpans) != 1 {
		t.Fatalf("resourceSpans=%v", payload["resourceSpans"])
	}
	scopeSpans := resourceSpans[0].(map[string]any)["scopeSpans"].([]any)
	if len(scopeSpans) != 1 {
		t.Fatalf("scopeSpans=%v", scopeSpans)
	}
	rawSpans := scopeSpans[0].(map[string]any)["spans"].([]any)
	out := make([]map[string]any, 0, len(rawSpans))
	for _, raw := range rawSpans {
		out = append(out, raw.(map[string]any))
	}
	return out
}

func otlpAttrsToMap(raw any) map[string]map[string]any {
	out := make(map[string]map[string]any)
	items, _ := raw.([]any)
	for _, item := range items {
		attr := item.(map[string]any)
		out[attr["key"].(string)] = attr["value"].(map[string]any)
	}
	return out
}
