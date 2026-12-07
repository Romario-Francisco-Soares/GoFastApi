package observability

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestRegistryCounterWithLabels(t *testing.T) {
	r := NewRegistry()
	r.Counter("requests_total", "Total requests.")

	labels := Labels{"method": "GET", "status": "200"}
	r.Inc("requests_total", labels)
	r.Add("requests_total", labels, 2)

	value, ok := r.CounterValue("requests_total", labels)
	if !ok || value != 3 {
		t.Fatalf("contador=%v ok=%v, want 3", value, ok)
	}

	other, ok := r.CounterValue("requests_total", Labels{"method": "POST", "status": "200"})
	if ok || other != 0 {
		t.Fatalf("série inexistente deveria ser ausente/0, got %v ok=%v", other, ok)
	}
}

func TestRegistryGauge(t *testing.T) {
	r := NewRegistry()
	r.SetGauge("in_flight", nil, 5)
	r.AddGauge("in_flight", nil, -2)

	value, ok := r.GaugeValue("in_flight", nil)
	if !ok || value != 3 {
		t.Fatalf("gauge=%v ok=%v, want 3", value, ok)
	}
}

func TestRegistryHistogram(t *testing.T) {
	r := NewRegistry()
	r.Histogram("duration_seconds", "Duration.", 0.1, 1)
	r.Observe("duration_seconds", Labels{"route": "/x"}, 0.05)
	r.Observe("duration_seconds", Labels{"route": "/x"}, 0.5)
	r.Observe("duration_seconds", Labels{"route": "/x"}, 2)

	count, sum, ok := r.HistogramSnapshot("duration_seconds", Labels{"route": "/x"})
	if !ok || count != 3 {
		t.Fatalf("count=%d ok=%v, want 3", count, ok)
	}
	if sum < 2.549 || sum > 2.551 {
		t.Fatalf("sum=%f, want ~2.55", sum)
	}
}

func TestRegistryPrometheusOutput(t *testing.T) {
	r := NewRegistry()
	r.Counter("requests_total", "Total requests.")
	r.Histogram("duration_seconds", "Duration.", 0.1, 1)
	r.Gauge("in_flight", "In flight.")

	r.Inc("requests_total", Labels{"method": "GET", "route": "/x"})
	r.Observe("duration_seconds", Labels{"route": "/x"}, 0.05)
	r.SetGauge("in_flight", nil, 2)

	var b strings.Builder
	if err := r.WritePrometheus(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	checks := []string{
		"# TYPE requests_total counter",
		`requests_total{method="GET",route="/x"} 1`,
		"# TYPE duration_seconds histogram",
		`duration_seconds_bucket{le="0.1",route="/x"} 1`,
		`duration_seconds_bucket{le="1",route="/x"} 1`,
		`duration_seconds_bucket{le="+Inf",route="/x"} 1`,
		`duration_seconds_sum{route="/x"} 0.05`,
		`duration_seconds_count{route="/x"} 1`,
		"# TYPE in_flight gauge",
		"in_flight 2",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("saída Prometheus não contém %q\n---\n%s", want, out)
		}
	}
}

func TestRegistryEscapesLabelValues(t *testing.T) {
	r := NewRegistry()
	r.Counter("c", "")
	r.Inc("c", Labels{"value": "a\"b\\c\nd"})

	var b strings.Builder
	if err := r.WritePrometheus(&b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `value="a\"b\\c\nd"`) {
		t.Fatalf("escape de label incorreto: %s", b.String())
	}
}

func TestRegistryHandler(t *testing.T) {
	r := NewRegistry()
	r.Counter("c", "Help.")
	r.Inc("c", nil)

	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "text/plain") {
		t.Fatalf("content-type=%q", got)
	}
	if !strings.Contains(rec.Body.String(), "c 1") {
		t.Fatalf("corpo=%q", rec.Body.String())
	}
}

func TestRegistrySnapshot(t *testing.T) {
	r := NewRegistry()
	r.Counter("requests", "Help.")
	r.Inc("requests", Labels{"method": "GET"})
	r.Gauge("inflight", "")
	r.SetGauge("inflight", nil, 3)
	r.Histogram("duration", "", 0.1, 1)
	r.Observe("duration", Labels{"route": "/x"}, 0.05)
	r.Observe("duration", Labels{"route": "/x"}, 2)

	families := r.Snapshot()
	if len(families) != 3 {
		t.Fatalf("famílias=%d, want 3", len(families))
	}

	byName := make(map[string]MetricFamily, len(families))
	for _, family := range families {
		byName[family.Name] = family
	}

	counter := byName["requests"]
	if counter.Kind != MetricKindCounter || len(counter.Points) != 1 {
		t.Fatalf("counter=%+v", counter)
	}
	if counter.Points[0].Value != 1 || counter.Points[0].Labels["method"] != "GET" {
		t.Fatalf("counter point=%+v", counter.Points[0])
	}

	gauge := byName["inflight"]
	if gauge.Kind != MetricKindGauge || gauge.Points[0].Value != 3 {
		t.Fatalf("gauge=%+v", gauge)
	}

	histogram := byName["duration"]
	if histogram.Kind != MetricKindHistogram || len(histogram.Buckets) != 2 {
		t.Fatalf("histogram=%+v", histogram)
	}
	point := histogram.Points[0]
	if point.Count != 2 || point.Sum != 2.05 {
		t.Fatalf("histogram point=%+v", point)
	}
	if len(point.Buckets) != 2 || point.Buckets[0] != 1 || point.Buckets[1] != 1 {
		t.Fatalf("histogram buckets=%v", point.Buckets)
	}

	// O snapshot é uma cópia: alterar o registro não muda o snapshot.
	r.Inc("requests", Labels{"method": "GET"})
	if counter.Points[0].Value != 1 {
		t.Fatalf("snapshot foi mutado: %+v", counter.Points[0])
	}
}

func TestRegistrySnapshotNilAndEmpty(t *testing.T) {
	var nilRegistry *Registry
	if got := nilRegistry.Snapshot(); got != nil {
		t.Fatalf("snapshot de registry nil=%v", got)
	}
	if got := NewRegistry().Snapshot(); len(got) != 0 {
		t.Fatalf("snapshot vazio=%v", got)
	}
}

func TestRegistryConcurrentUse(t *testing.T) {
	r := NewRegistry()
	r.Counter("c", "")
	r.Histogram("h", "")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				r.Inc("c", Labels{"k": "v"})
				r.Observe("h", Labels{"k": "v"}, 0.01)
			}
		}()
	}
	wg.Wait()

	value, _ := r.CounterValue("c", Labels{"k": "v"})
	if value != 800 {
		t.Fatalf("contador=%v, want 800", value)
	}
	count, _, _ := r.HistogramSnapshot("h", Labels{"k": "v"})
	if count != 800 {
		t.Fatalf("histograma count=%d, want 800", count)
	}
}
