package gofast

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/observability"
)

func sampleMetricsRegistry() *observability.Registry {
	registry := observability.NewRegistry()
	registry.Counter("http_requests_total", "Total number of HTTP requests.")
	labels := observability.Labels{"method": "GET", "status": "200"}
	registry.Inc("http_requests_total", labels)
	registry.Add("http_requests_total", labels, 2)

	registry.Gauge("http_requests_in_flight", "Current in-flight requests.")
	registry.SetGauge("http_requests_in_flight", nil, 5)

	registry.Histogram("http_request_duration_seconds", "Request duration.", 0.1, 0.5, 1)
	route := observability.Labels{"route": "/items"}
	registry.Observe("http_request_duration_seconds", route, 0.05)
	registry.Observe("http_request_duration_seconds", route, 0.2)
	registry.Observe("http_request_duration_seconds", route, 2)
	return registry
}

func otlpMetricsFromPayload(t *testing.T, payload map[string]any) []map[string]any {
	t.Helper()
	resourceMetrics, ok := payload["resourceMetrics"].([]any)
	if !ok || len(resourceMetrics) != 1 {
		t.Fatalf("resourceMetrics=%v", payload["resourceMetrics"])
	}
	scopeMetrics := resourceMetrics[0].(map[string]any)["scopeMetrics"].([]any)
	if len(scopeMetrics) != 1 {
		t.Fatalf("scopeMetrics=%v", scopeMetrics)
	}
	rawMetrics := scopeMetrics[0].(map[string]any)["metrics"].([]any)
	out := make([]map[string]any, 0, len(rawMetrics))
	for _, raw := range rawMetrics {
		out = append(out, raw.(map[string]any))
	}
	return out
}

func metricByName(metrics []map[string]any, name string) map[string]any {
	for _, metric := range metrics {
		if metric["name"] == name {
			return metric
		}
	}
	return nil
}

func TestOTLPMetricsPayloadConversion(t *testing.T) {
	start := time.Unix(1700000000, 0)
	now := start.Add(30 * time.Second)
	families := sampleMetricsRegistry().Snapshot()
	payload := buildOTLPMetricsPayload(OTLPExporterConfig{ServiceName: "checkout", ServiceVersion: "1.2.3"}, start, now, families)

	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(encoded, &doc); err != nil {
		t.Fatal(err)
	}

	resourceMetrics := doc["resourceMetrics"].([]any)[0].(map[string]any)
	resourceAttrs := otlpAttrsToMap(resourceMetrics["resource"].(map[string]any)["attributes"])
	if resourceAttrs["service.name"]["stringValue"] != "checkout" {
		t.Fatalf("service.name=%v", resourceAttrs["service.name"])
	}
	if resourceAttrs["service.version"]["stringValue"] != "1.2.3" {
		t.Fatalf("service.version=%v", resourceAttrs["service.version"])
	}

	metrics := otlpMetricsFromPayload(t, doc)

	counter := metricByName(metrics, "http_requests_total")
	if counter == nil {
		t.Fatal("contador ausente")
	}
	sum := counter["sum"].(map[string]any)
	if sum["aggregationTemporality"] != float64(2) || sum["isMonotonic"] != true {
		t.Fatalf("sum=%v", sum)
	}
	counterPoints := sum["dataPoints"].([]any)
	if len(counterPoints) != 1 {
		t.Fatalf("counter points=%d", len(counterPoints))
	}
	counterPoint := counterPoints[0].(map[string]any)
	if counterPoint["asDouble"] != float64(3) {
		t.Fatalf("counter valor=%v", counterPoint["asDouble"])
	}
	if counterPoint["startTimeUnixNano"] != "1700000000000000000" {
		t.Fatalf("counter start=%v", counterPoint["startTimeUnixNano"])
	}
	counterAttrs := otlpAttrsToMap(counterPoint["attributes"])
	if counterAttrs["method"]["stringValue"] != "GET" || counterAttrs["status"]["stringValue"] != "200" {
		t.Fatalf("counter labels=%v", counterAttrs)
	}

	gauge := metricByName(metrics, "http_requests_in_flight")
	if gauge == nil {
		t.Fatal("gauge ausente")
	}
	gaugePoints := gauge["gauge"].(map[string]any)["dataPoints"].([]any)
	if len(gaugePoints) != 1 || gaugePoints[0].(map[string]any)["asDouble"] != float64(5) {
		t.Fatalf("gauge=%v", gaugePoints)
	}
	if _, hasStart := gaugePoints[0].(map[string]any)["startTimeUnixNano"]; hasStart {
		t.Fatal("gauge não deveria ter startTimeUnixNano")
	}

	histogram := metricByName(metrics, "http_request_duration_seconds")
	if histogram == nil {
		t.Fatal("histograma ausente")
	}
	hist := histogram["histogram"].(map[string]any)
	if hist["aggregationTemporality"] != float64(2) {
		t.Fatalf("histogram temporality=%v", hist["aggregationTemporality"])
	}
	histPoints := hist["dataPoints"].([]any)
	if len(histPoints) != 1 {
		t.Fatalf("histogram points=%d", len(histPoints))
	}
	point := histPoints[0].(map[string]any)
	if point["count"] != "3" {
		t.Fatalf("count=%v", point["count"])
	}
	if point["sum"] != 2.25 {
		t.Fatalf("sum=%v", point["sum"])
	}
	bounds := point["explicitBounds"].([]any)
	if len(bounds) != 3 || bounds[0] != 0.1 || bounds[1] != 0.5 || bounds[2] != 1.0 {
		t.Fatalf("explicitBounds=%v", bounds)
	}
	counts := point["bucketCounts"].([]any)
	want := []string{"1", "1", "0", "1"}
	if len(counts) != len(want) {
		t.Fatalf("bucketCounts=%v", counts)
	}
	for i, expected := range want {
		if counts[i] != expected {
			t.Fatalf("bucketCounts[%d]=%v, want %s", i, counts[i], expected)
		}
	}
}

func TestOTLPExporterSendsMetrics(t *testing.T) {
	server := newOTLPTestServer(t, 0)
	exporter, err := NewOTLPExporter(OTLPExporterConfig{
		Endpoint:      server.URL,
		FlushInterval: time.Hour,
		RetryMax:      0,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer exporter.Shutdown(context.Background())

	registry := observability.NewRegistry()
	registry.Counter("requests_total", "Requests.")
	registry.Inc("requests_total", nil)
	exporter.SetMetricsSource(func() []observability.MetricFamily { return registry.Snapshot() })

	if err := exporter.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	requests := server.Requests()
	if len(requests) != 1 {
		t.Fatalf("requisições=%d, want 1", len(requests))
	}
	if requests[0].path != "/v1/metrics" {
		t.Fatalf("path=%q, want /v1/metrics", requests[0].path)
	}
	if requests[0].contentType != "application/json" {
		t.Fatalf("content-type=%q", requests[0].contentType)
	}

	metrics := otlpMetricsFromPayload(t, mustUnmarshalJSON(t, requests[0].body))
	counter := metricByName(metrics, "requests_total")
	if counter == nil {
		t.Fatal("contador ausente no payload exportado")
	}
	points := counter["sum"].(map[string]any)["dataPoints"].([]any)
	if len(points) != 1 || points[0].(map[string]any)["asDouble"] != float64(1) {
		t.Fatalf("points=%v", points)
	}

	stats := exporter.Stats()
	if stats.MetricsExported != 1 || stats.MetricsFailed != 0 {
		t.Fatalf("stats=%+v", stats)
	}
}

func TestWithOTLPMetricsExportsAppMetrics(t *testing.T) {
	server := newOTLPTestServer(t, 0)
	exporter, err := NewOTLPExporter(OTLPExporterConfig{
		Endpoint:      server.URL,
		ServiceName:   "app",
		FlushInterval: time.Hour,
		RetryMax:      0,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer exporter.Shutdown(context.Background())

	// WithOTLPMetrics coleta métricas sem expor a rota Prometheus.
	app := New(WithOTLPMetrics(exporter))
	app.GET("/hello", func(ctx *Context) (any, error) {
		return OK(map[string]string{"ok": "yes"}), nil
	})

	client := NewTestClient(app)
	defer client.Close()
	resp, err := client.Get("/hello")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}

	metricsRoute, err := client.Get("/metrics")
	if err != nil {
		t.Fatal(err)
	}
	metricsRoute.Body.Close()
	if metricsRoute.StatusCode != http.StatusNotFound {
		t.Fatalf("/metrics status=%d, want 404 sem WithMetrics()", metricsRoute.StatusCode)
	}

	if err := exporter.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	var metricsRequest *otlpRequest
	for _, request := range server.Requests() {
		if request.path == "/v1/metrics" {
			copied := request
			metricsRequest = &copied
			break
		}
	}
	if metricsRequest == nil {
		t.Fatal("nenhum envio para /v1/metrics")
	}

	metrics := otlpMetricsFromPayload(t, mustUnmarshalJSON(t, metricsRequest.body))
	requests := metricByName(metrics, requestsTotalMetric)
	if requests == nil {
		t.Fatalf("%s ausente", requestsTotalMetric)
	}
	points := requests["sum"].(map[string]any)["dataPoints"].([]any)
	var hello map[string]any
	for _, raw := range points {
		point := raw.(map[string]any)
		attrs := otlpAttrsToMap(point["attributes"])
		if attrs["route"]["stringValue"] == "/hello" && attrs["status"]["stringValue"] == "200" {
			hello = point
			break
		}
	}
	if hello == nil {
		t.Fatalf("série de /hello ausente: %v", points)
	}
	if hello["asDouble"] != float64(1) {
		t.Fatalf("asDouble=%v", hello["asDouble"])
	}
}

func TestOTLPMetricsURL(t *testing.T) {
	cases := map[string]string{
		"http://localhost:4318":                "http://localhost:4318/v1/metrics",
		"http://localhost:4318/":               "http://localhost:4318/v1/metrics",
		"https://collector.example/otlp":       "https://collector.example/otlp/v1/metrics",
		"https://collector.example/v1/metrics": "https://collector.example/v1/metrics",
	}
	for endpoint, want := range cases {
		if got := otlpMetricsURL(endpoint, ""); got != want {
			t.Fatalf("otlpMetricsURL(%q)=%q, want %q", endpoint, got, want)
		}
	}
}

func TestOTLPExporterSkipsEmptyMetrics(t *testing.T) {
	server := newOTLPTestServer(t, 0)
	exporter, err := NewOTLPExporter(OTLPExporterConfig{
		Endpoint:      server.URL,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer exporter.Shutdown(context.Background())

	registry := observability.NewRegistry()
	registry.Counter("declared_without_points", "Declared but never incremented.")
	exporter.SetMetricsSource(func() []observability.MetricFamily { return registry.Snapshot() })

	if err := exporter.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(server.Requests()) != 0 {
		t.Fatalf("requisições=%d, want 0 para métricas sem séries", len(server.Requests()))
	}
	if stats := exporter.Stats(); stats.MetricsExported != 0 {
		t.Fatalf("MetricsExported=%d", stats.MetricsExported)
	}
}

func TestOTLPExporterMetricsSourceCanBeCleared(t *testing.T) {
	server := newOTLPTestServer(t, 0)
	exporter, err := NewOTLPExporter(OTLPExporterConfig{
		Endpoint:      server.URL,
		FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer exporter.Shutdown(context.Background())

	exporter.SetMetricsSource(nil)
	if err := exporter.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(server.Requests()) != 0 {
		t.Fatalf("requisições=%d, want 0", len(server.Requests()))
	}
}
