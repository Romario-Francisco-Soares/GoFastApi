package observability

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Labels identifica uma série temporal dentro de uma métrica.
type Labels map[string]string

type metricKind int

const (
	kindCounter metricKind = iota
	kindGauge
	kindHistogram
)

func (k metricKind) String() string {
	switch k {
	case kindCounter:
		return "counter"
	case kindGauge:
		return "gauge"
	default:
		return "histogram"
	}
}

// DefaultBuckets são os limites padrão (em segundos) para histogramas de
// latência. Use Histogram com limites próprios para outros tipos de medida.
var DefaultBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// series armazena o valor de uma combinação de labels.
type series struct {
	key    string
	labels Labels

	// value guarda um float64 como bits para permitir CAS lock-free em
	// contadores e gauges muito concorridos.
	value atomic.Uint64

	mu      sync.Mutex
	count   int64
	sum     float64
	buckets []int64
}

func (s *series) add(delta float64) {
	for {
		old := s.value.Load()
		next := math.Float64frombits(old) + delta
		if s.value.CompareAndSwap(old, math.Float64bits(next)) {
			return
		}
	}
}

func (s *series) store(value float64) {
	s.value.Store(math.Float64bits(value))
}

func (s *series) load() float64 {
	return math.Float64frombits(s.value.Load())
}

type family struct {
	name    string
	help    string
	kind    metricKind
	buckets []float64

	mu     sync.RWMutex
	series map[string]*series
	order  []string
}

func newFamily(name, help string, kind metricKind, buckets []float64) *family {
	if buckets == nil {
		buckets = DefaultBuckets
	}
	return &family{
		name:    name,
		help:    help,
		kind:    kind,
		buckets: append([]float64(nil), buckets...),
		series:  make(map[string]*series),
	}
}

func (f *family) get(labels Labels) *series {
	key := encodeLabels(labels)

	f.mu.RLock()
	existing := f.series[key]
	f.mu.RUnlock()
	if existing != nil {
		return existing
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if existing = f.series[key]; existing != nil {
		return existing
	}
	created := &series{key: key, labels: cloneLabels(labels)}
	if f.kind == kindHistogram {
		created.buckets = make([]int64, len(f.buckets))
	}
	f.series[key] = created
	f.order = append(f.order, key)
	return created
}

// Registry é um registro de métricas com labels e exposição no formato
// Prometheus. É seguro para uso concorrente.
type Registry struct {
	mu       sync.RWMutex
	families map[string]*family
	order    []string
}

// NewRegistry cria um registro vazio.
func NewRegistry() *Registry {
	return &Registry{families: make(map[string]*family)}
}

func (r *Registry) family(name, help string, kind metricKind, buckets []float64) *family {
	r.mu.RLock()
	existing := r.families[name]
	r.mu.RUnlock()
	if existing != nil {
		return existing
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if existing = r.families[name]; existing != nil {
		return existing
	}
	created := newFamily(name, help, kind, buckets)
	r.families[name] = created
	r.order = append(r.order, name)
	return created
}

// Counter registra (ou recupera) um contador. Ajuda e tipo são definidos na
// primeira chamada; chamadas seguintes com o mesmo nome são ignoradas.
func (r *Registry) Counter(name, help string) {
	r.family(name, help, kindCounter, nil)
}

// Gauge registra (ou recupera) um gauge.
func (r *Registry) Gauge(name, help string) {
	r.family(name, help, kindGauge, nil)
}

// Histogram registra (ou recupera) um histograma. Sem buckets informados usa
// DefaultBuckets (segundos).
func (r *Registry) Histogram(name, help string, buckets ...float64) {
	r.family(name, help, kindHistogram, buckets)
}

// Inc incrementa um contador em 1.
func (r *Registry) Inc(name string, labels Labels) {
	r.Add(name, labels, 1)
}

// Add incrementa um contador por delta.
func (r *Registry) Add(name string, labels Labels, delta float64) {
	f := r.family(name, "", kindCounter, nil)
	if f.kind != kindCounter {
		return
	}
	f.get(labels).add(delta)
}

// SetGauge define o valor de um gauge.
func (r *Registry) SetGauge(name string, labels Labels, value float64) {
	f := r.family(name, "", kindGauge, nil)
	if f.kind != kindGauge {
		return
	}
	f.get(labels).store(value)
}

// AddGauge soma delta a um gauge.
func (r *Registry) AddGauge(name string, labels Labels, delta float64) {
	f := r.family(name, "", kindGauge, nil)
	if f.kind != kindGauge {
		return
	}
	f.get(labels).add(delta)
}

// Observe registra uma medição em um histograma.
func (r *Registry) Observe(name string, labels Labels, value float64) {
	f := r.family(name, "", kindHistogram, nil)
	if f.kind != kindHistogram {
		return
	}
	s := f.get(labels)

	s.mu.Lock()
	s.count++
	s.sum += value
	for i, bound := range f.buckets {
		if value <= bound {
			s.buckets[i]++
		}
	}
	s.mu.Unlock()
}

// WritePrometheus escreve todas as métricas no formato de texto Prometheus.
func (r *Registry) WritePrometheus(w io.Writer) error {
	r.mu.RLock()
	families := make([]*family, 0, len(r.order))
	for _, name := range r.order {
		if f := r.families[name]; f != nil {
			families = append(families, f)
		}
	}
	r.mu.RUnlock()

	var b strings.Builder
	for _, f := range families {
		if f.help != "" {
			fmt.Fprintf(&b, "# HELP %s %s\n", f.name, escapeHelp(f.help))
		}
		fmt.Fprintf(&b, "# TYPE %s %s\n", f.name, f.kind)

		f.mu.RLock()
		keys := append([]string(nil), f.order...)
		f.mu.RUnlock()
		sort.Strings(keys)

		for _, key := range keys {
			f.mu.RLock()
			s := f.series[key]
			f.mu.RUnlock()
			if s == nil {
				continue
			}
			writeSeries(&b, f, s)
		}
	}

	_, err := io.WriteString(w, b.String())
	return err
}

func writeSeries(b *strings.Builder, f *family, s *series) {
	switch f.kind {
	case kindCounter, kindGauge:
		writeSample(b, f.name, s.labels, s.load())
	case kindHistogram:
		s.mu.Lock()
		count, sum := s.count, s.sum
		buckets := append([]int64(nil), s.buckets...)
		s.mu.Unlock()

		for i, bound := range f.buckets {
			le := formatFloat(bound)
			writeSample(b, f.name+"_bucket", withLabel(s.labels, "le", le), float64(buckets[i]))
		}
		writeSample(b, f.name+"_bucket", withLabel(s.labels, "le", "+Inf"), float64(count))
		writeSample(b, f.name+"_sum", s.labels, sum)
		writeSample(b, f.name+"_count", s.labels, float64(count))
	}
}

func writeSample(b *strings.Builder, name string, labels Labels, value float64) {
	b.WriteString(name)
	if len(labels) > 0 {
		b.WriteByte('{')
		keys := make([]string, 0, len(labels))
		for k := range labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(k)
			b.WriteString(`="`)
			b.WriteString(escapeLabel(labels[k]))
			b.WriteByte('"')
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(formatFloat(value))
	b.WriteByte('\n')
}

// Handler retorna um http.Handler que expõe o registro em formato Prometheus.
//
// O handler é endurecido para exposição: responde apenas GET/HEAD
// (405 com Allow nos demais métodos) e envia Cache-Control: no-store e
// X-Content-Type-Options: nosniff, evitando cache de métricas e sniffing.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if req.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_ = r.WritePrometheus(w)
	})
}

// MetricKind identifica o tipo de uma família de métricas em um snapshot.
type MetricKind string

const (
	MetricKindCounter   MetricKind = "counter"
	MetricKindGauge     MetricKind = "gauge"
	MetricKindHistogram MetricKind = "histogram"
)

// MetricPoint é o valor imutável de uma série em um snapshot.
type MetricPoint struct {
	Labels Labels
	// Value é usado por contadores e gauges.
	Value float64
	// Count, Sum e Buckets são usados por histogramas. Buckets está alinhado
	// com MetricFamily.Buckets e é cumulativo (observações <= limite).
	Count   int64
	Sum     float64
	Buckets []int64
}

// MetricFamily é o snapshot imutável de uma família de métricas. Ele permite
// exportar o registro para outros formatos (por exemplo, OTLP) sem expor as
// estruturas internas nem segurar os locks do registro durante a codificação.
type MetricFamily struct {
	Name    string
	Help    string
	Kind    MetricKind
	Buckets []float64
	Points  []MetricPoint
}

// Snapshot retorna uma cópia imutável de todas as métricas. A ordem das
// famílias e das séries é determinística (ordem de registro e chave ordenada).
func (r *Registry) Snapshot() []MetricFamily {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	names := append([]string(nil), r.order...)
	families := make(map[string]*family, len(r.families))
	for name, f := range r.families {
		families[name] = f
	}
	r.mu.RUnlock()

	out := make([]MetricFamily, 0, len(names))
	for _, name := range names {
		f := families[name]
		if f == nil {
			continue
		}
		snapshot := MetricFamily{
			Name: f.name,
			Help: f.help,
			Kind: exportedKind(f.kind),
		}
		if f.kind == kindHistogram {
			snapshot.Buckets = append([]float64(nil), f.buckets...)
		}

		f.mu.RLock()
		keys := append([]string(nil), f.order...)
		seriesList := make([]*series, 0, len(keys))
		for _, key := range keys {
			if s := f.series[key]; s != nil {
				seriesList = append(seriesList, s)
			}
		}
		f.mu.RUnlock()

		points := make([]MetricPoint, 0, len(seriesList))
		for _, s := range seriesList {
			point := MetricPoint{Labels: cloneLabels(s.labels)}
			if f.kind == kindHistogram {
				s.mu.Lock()
				point.Count = s.count
				point.Sum = s.sum
				point.Buckets = append([]int64(nil), s.buckets...)
				s.mu.Unlock()
			} else {
				point.Value = s.load()
			}
			points = append(points, point)
		}
		snapshot.Points = points
		out = append(out, snapshot)
	}
	return out
}

func exportedKind(kind metricKind) MetricKind {
	switch kind {
	case kindCounter:
		return MetricKindCounter
	case kindGauge:
		return MetricKindGauge
	default:
		return MetricKindHistogram
	}
}

// CounterValue retorna o valor de uma série de contador.
func (r *Registry) CounterValue(name string, labels Labels) (float64, bool) {
	return r.scalarValue(name, labels, kindCounter)
}

// GaugeValue retorna o valor de uma série de gauge.
func (r *Registry) GaugeValue(name string, labels Labels) (float64, bool) {
	return r.scalarValue(name, labels, kindGauge)
}

func (r *Registry) scalarValue(name string, labels Labels, kind metricKind) (float64, bool) {
	r.mu.RLock()
	f := r.families[name]
	r.mu.RUnlock()
	if f == nil || f.kind != kind {
		return 0, false
	}
	f.mu.RLock()
	s := f.series[encodeLabels(labels)]
	f.mu.RUnlock()
	if s == nil {
		return 0, false
	}
	return s.load(), true
}

// HistogramSnapshot retorna (count, sum) de uma série de histograma.
func (r *Registry) HistogramSnapshot(name string, labels Labels) (int64, float64, bool) {
	r.mu.RLock()
	f := r.families[name]
	r.mu.RUnlock()
	if f == nil || f.kind != kindHistogram {
		return 0, 0, false
	}
	f.mu.RLock()
	s := f.series[encodeLabels(labels)]
	f.mu.RUnlock()
	if s == nil {
		return 0, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count, s.sum, true
}

func cloneLabels(labels Labels) Labels {
	if len(labels) == 0 {
		return nil
	}
	out := make(Labels, len(labels))
	for k, v := range labels {
		out[k] = v
	}
	return out
}

func withLabel(labels Labels, key, value string) Labels {
	out := cloneLabels(labels)
	if out == nil {
		out = make(Labels, 1)
	}
	out[key] = value
	return out
}

// encodeLabels produz uma chave estável (ordem alfabética) para o mapa de
// séries. Os valores são separados por NUL para não colidirem com "=" ou ",".
func encodeLabels(labels Labels) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(0)
		}
		b.WriteString(k)
		b.WriteByte(0)
		b.WriteString(labels[k])
	}
	return b.String()
}

func formatFloat(value float64) string {
	switch {
	case math.IsNaN(value):
		return "NaN"
	case math.IsInf(value, 1):
		return "+Inf"
	case math.IsInf(value, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(value, 'g', -1, 64)
}

func escapeLabel(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return replacer.Replace(value)
}

func escapeHelp(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, "\n", `\n`)
	return replacer.Replace(value)
}
