package observability

import (
	"strings"
	"testing"
)

func TestRegistryMergeScalarsAndHistograms(t *testing.T) {
	first := NewRegistry()
	first.Counter("requests_total", "Total requests.")
	first.Gauge("in_flight", "In-flight requests.")
	first.Histogram("duration_seconds", "Duration.", 0.1, 1)

	second := NewRegistry()
	second.Counter("requests_total", "Total requests.")
	second.Gauge("in_flight", "In-flight requests.")
	second.Histogram("duration_seconds", "Duration.", 0.1, 1)

	labels := Labels{"method": "GET", "status": "200"}
	first.Add("requests_total", labels, 2)
	first.Add("requests_total", Labels{"method": "POST", "status": "200"}, 1)
	second.Add("requests_total", labels, 3)
	first.SetGauge("in_flight", nil, 4)
	second.SetGauge("in_flight", nil, 3)
	first.Observe("duration_seconds", Labels{"route": "/x"}, 0.05)
	first.Observe("duration_seconds", Labels{"route": "/x"}, 0.5)
	second.Observe("duration_seconds", Labels{"route": "/x"}, 2)

	if err := first.Merge(second); err != nil {
		t.Fatal(err)
	}

	if value, ok := first.CounterValue("requests_total", labels); !ok || value != 5 {
		t.Fatalf("contador=%v ok=%v, want 5", value, ok)
	}
	if value, ok := first.CounterValue("requests_total", Labels{"method": "POST", "status": "200"}); !ok || value != 1 {
		t.Fatalf("contador POST=%v ok=%v", value, ok)
	}
	if value, ok := first.GaugeValue("in_flight", nil); !ok || value != 7 {
		t.Fatalf("gauge=%v ok=%v, want 7", value, ok)
	}
	count, sum, ok := first.HistogramSnapshot("duration_seconds", Labels{"route": "/x"})
	if !ok || count != 3 {
		t.Fatalf("histograma count=%d ok=%v", count, ok)
	}
	if sum < 2.549 || sum > 2.551 {
		t.Fatalf("histograma sum=%f, want ~2.55", sum)
	}

	var output strings.Builder
	if err := first.WritePrometheus(&output); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, want := range []string{
		`duration_seconds_bucket{le="0.1",route="/x"} 1`,
		`duration_seconds_bucket{le="1",route="/x"} 2`,
		`duration_seconds_bucket{le="+Inf",route="/x"} 3`,
		`duration_seconds_sum{route="/x"} 2.55`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("saída Prometheus não contém %q:\n%s", want, text)
		}
	}
	// A segunda instância não pode ser mutada pelo merge.
	if value, ok := second.CounterValue("requests_total", labels); !ok || value != 3 {
		t.Fatalf("origem mutada: value=%v ok=%v", value, ok)
	}
}

func TestRegistryMergeNewFamilies(t *testing.T) {
	target := NewRegistry()
	target.Counter("existing_total", "Existing.")
	target.Inc("existing_total", nil)

	source := NewRegistry()
	source.Counter("new_total", "New counter.")
	source.Inc("new_total", Labels{"kind": "a"})
	source.Histogram("new_duration", "New histogram.", 0.01)
	source.Observe("new_duration", nil, 0.005)

	if err := target.Merge(source); err != nil {
		t.Fatal(err)
	}
	if value, ok := target.CounterValue("new_total", Labels{"kind": "a"}); !ok || value != 1 {
		t.Fatalf("new_total=%v ok=%v", value, ok)
	}
	if count, _, ok := target.HistogramSnapshot("new_duration", nil); !ok || count != 1 {
		t.Fatalf("new_duration count=%d ok=%v", count, ok)
	}
	// Famílias existentes continuam intactas.
	if value, ok := target.CounterValue("existing_total", nil); !ok || value != 1 {
		t.Fatalf("existing_total=%v ok=%v", value, ok)
	}
}

func TestRegistryMergeIncompatible(t *testing.T) {
	t.Run("kind", func(t *testing.T) {
		target := NewRegistry()
		target.Counter("metric", "Counter.")
		source := NewRegistry()
		source.Gauge("metric", "Gauge.")
		if err := target.Merge(source); err == nil {
			t.Fatal("esperava erro de tipo incompatível")
		}
	})

	t.Run("buckets", func(t *testing.T) {
		target := NewRegistry()
		target.Histogram("latency", "Latency.", 0.1, 1)
		source := NewRegistry()
		source.Histogram("latency", "Latency.", 0.1, 2)
		if err := target.Merge(source); err == nil {
			t.Fatal("esperava erro de buckets incompatíveis")
		}
	})
}

func TestRegistryMergeNilAndSelf(t *testing.T) {
	registry := NewRegistry()
	registry.Counter("total", "Total.")
	registry.Inc("total", nil)

	if err := registry.Merge(nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.Merge(registry); err != nil {
		t.Fatal(err)
	}
	if value, ok := registry.CounterValue("total", nil); !ok || value != 1 {
		t.Fatalf("self merge alterou valor: %v ok=%v", value, ok)
	}
}

func TestMergeRegistries(t *testing.T) {
	registries := make([]*Registry, 3)
	for index := range registries {
		registry := NewRegistry()
		registry.Counter("total", "Total.")
		registry.Add("total", Labels{"worker": "x"}, float64(index+1))
		registries[index] = registry
	}

	merged, err := MergeRegistries(registries[0], nil, registries[1], registries[2])
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := merged.CounterValue("total", Labels{"worker": "x"}); !ok || value != 6 {
		t.Fatalf("total=%v ok=%v, want 6", value, ok)
	}
	for _, registry := range registries {
		if value, _ := registry.CounterValue("total", Labels{"worker": "x"}); value == 6 {
			t.Fatal("merge mutou um registro de origem")
		}
	}
}
