package gofast

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/observability"
)

const (
	defaultOTLPEndpoint    = "http://localhost:4318"
	defaultOTLPTracesPath  = "/v1/traces"
	defaultOTLPMetricsPath = "/v1/metrics"
)

// OTLPExporterConfig configura um exportador OTLP/HTTP com codificação JSON.
// Ele é compatível com o OpenTelemetry Collector, Jaeger (via OTLP), Tempo e
// demais backends que aceitam OTLP/HTTP.
type OTLPExporterConfig struct {
	// Endpoint é a URL base do coletor (padrão http://localhost:4318).
	Endpoint string
	// TracesPath é anexado ao Endpoint (padrão /v1/traces).
	TracesPath string
	// MetricsPath é anexado ao Endpoint (padrão /v1/metrics).
	MetricsPath string
	// Headers são enviados em todas as requisições (ex.: autenticação).
	Headers map[string]string
	// ServiceName e ServiceVersion compõem o resource dos spans.
	ServiceName    string
	ServiceVersion string
	// Timeout limita cada tentativa de envio (padrão 10s).
	Timeout time.Duration
	// BatchSize dispara um envio ao acumular essa quantidade (padrão 512).
	BatchSize int
	// FlushInterval envia lotes periodicamente (padrão 5s).
	FlushInterval time.Duration
	// MaxQueueSize limita spans em memória; ao exceder, novos spans são
	// descartados (padrão BatchSize*4).
	MaxQueueSize int
	// RetryMax é o número de novas tentativas após a primeira falha (padrão 2).
	RetryMax int
	// HTTPClient permite personalizar transporte/TLS. Quando nil, um cliente
	// com Timeout é criado.
	HTTPClient *http.Client
	// Logger recebe falhas de exportação (padrão slog.Default()).
	Logger *slog.Logger
}

// OTLPExporterStats expõe contadores do exportador.
type OTLPExporterStats struct {
	Exported  uint64
	Dropped   uint64
	Failed    uint64
	LastError string
	// MetricsExported conta famílias de métricas enviadas com sucesso.
	MetricsExported uint64
	// MetricsFailed conta envios de métricas que falharam.
	MetricsFailed uint64
}

// OTLPExporter envia spans em lotes para um coletor OTLP/HTTP usando JSON.
// ExportSpan nunca bloqueia na rede; o envio ocorre em uma goroutine própria.
type OTLPExporter struct {
	cfg        OTLPExporterConfig
	tracesURL  string
	metricsURL string
	client     *http.Client
	logger     *slog.Logger

	mu            sync.Mutex
	buffer        []SpanData
	closed        bool
	lastErr       string
	metricsSource func() []observability.MetricFamily
	metricsStart  time.Time

	exported        atomic.Uint64
	dropped         atomic.Uint64
	failed          atomic.Uint64
	metricsExported atomic.Uint64
	metricsFailed   atomic.Uint64

	flushCh  chan struct{}
	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once
}

// NewOTLPExporter valida a configuração e inicia o exportador.
func NewOTLPExporter(cfg OTLPExporterConfig) (*OTLPExporter, error) {
	if cfg.Endpoint == "" {
		cfg.Endpoint = defaultOTLPEndpoint
	}
	parsed, err := url.Parse(cfg.Endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("otlp: invalid endpoint %q", cfg.Endpoint)
	}
	if cfg.TracesPath == "" {
		cfg.TracesPath = defaultOTLPTracesPath
	}
	if cfg.MetricsPath == "" {
		cfg.MetricsPath = defaultOTLPMetricsPath
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 512
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 5 * time.Second
	}
	if cfg.MaxQueueSize <= 0 {
		cfg.MaxQueueSize = cfg.BatchSize * 4
	}
	if cfg.MaxQueueSize < cfg.BatchSize {
		cfg.MaxQueueSize = cfg.BatchSize
	}
	if cfg.RetryMax < 0 {
		cfg.RetryMax = 0
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	cfg.Headers = cloneStringMap(cfg.Headers)

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout}
	}

	exporter := &OTLPExporter{
		cfg:          cfg,
		tracesURL:    otlpTracesURL(cfg.Endpoint, cfg.TracesPath),
		metricsURL:   otlpMetricsURL(cfg.Endpoint, cfg.MetricsPath),
		client:       client,
		logger:       cfg.Logger,
		metricsStart: time.Now(),
		flushCh:      make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
		doneCh:       make(chan struct{}),
	}
	go exporter.loop()
	return exporter, nil
}

// ExportSpan implementa SpanExporter. Quando a fila está cheia ou o exportador
// foi encerrado, o span é descartado e contabilizado em Stats.
func (e *OTLPExporter) ExportSpan(span SpanData) {
	if e == nil {
		return
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		e.dropped.Add(1)
		return
	}
	if len(e.buffer) >= e.cfg.MaxQueueSize {
		e.mu.Unlock()
		e.dropped.Add(1)
		return
	}
	e.buffer = append(e.buffer, span)
	full := len(e.buffer) >= e.cfg.BatchSize
	e.mu.Unlock()

	if full {
		select {
		case e.flushCh <- struct{}{}:
		default:
		}
	}
}

// SetMetricsSource registra a fonte de métricas. Quando definida, cada flush
// (periódico, manual ou no shutdown) envia um snapshot cumulativo para
// /v1/metrics usando temporariedade cumulative.
func (e *OTLPExporter) SetMetricsSource(source func() []observability.MetricFamily) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.metricsSource = source
	e.mu.Unlock()
}

// Flush envia imediatamente os spans e o snapshot de métricas pendentes.
func (e *OTLPExporter) Flush(ctx context.Context) error {
	if e == nil {
		return nil
	}
	return e.flush(ctx)
}

// Shutdown descarrega os spans pendentes e encerra a goroutine de envio. É
// seguro chamar mais de uma vez e compatível com LifecycleHook.
func (e *OTLPExporter) Shutdown(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	e.stopOnce.Do(func() { close(e.stopCh) })

	select {
	case <-e.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stats retorna os contadores acumulados.
func (e *OTLPExporter) Stats() OTLPExporterStats {
	if e == nil {
		return OTLPExporterStats{}
	}
	e.mu.Lock()
	last := e.lastErr
	e.mu.Unlock()
	return OTLPExporterStats{
		Exported:        e.exported.Load(),
		Dropped:         e.dropped.Load(),
		Failed:          e.failed.Load(),
		LastError:       last,
		MetricsExported: e.metricsExported.Load(),
		MetricsFailed:   e.metricsFailed.Load(),
	}
}

func (e *OTLPExporter) loop() {
	ticker := time.NewTicker(e.cfg.FlushInterval)
	defer ticker.Stop()
	defer close(e.doneCh)
	for {
		select {
		case <-ticker.C:
			_ = e.flush(context.Background())
		case <-e.flushCh:
			_ = e.flush(context.Background())
		case <-e.stopCh:
			_ = e.flush(context.Background())
			return
		}
	}
}

func (e *OTLPExporter) flush(ctx context.Context) error {
	spanErr := e.flushSpans(ctx)
	metricsErr := e.flushMetrics(ctx)
	if spanErr != nil {
		return spanErr
	}
	return metricsErr
}

func (e *OTLPExporter) flushSpans(ctx context.Context) error {
	e.mu.Lock()
	if len(e.buffer) == 0 {
		e.mu.Unlock()
		return nil
	}
	batch := e.buffer
	e.buffer = nil
	e.mu.Unlock()

	if err := e.sendBatch(ctx, batch); err != nil {
		e.failed.Add(1)
		e.mu.Lock()
		e.lastErr = err.Error()
		e.mu.Unlock()
		e.logger.Warn("otlp: failed to export spans", "error", err, "spans", len(batch))
		return err
	}
	e.exported.Add(uint64(len(batch)))
	return nil
}

func (e *OTLPExporter) flushMetrics(ctx context.Context) error {
	e.mu.Lock()
	source := e.metricsSource
	start := e.metricsStart
	e.mu.Unlock()
	if source == nil {
		return nil
	}
	families := source()
	if len(families) == 0 {
		return nil
	}
	payload := buildOTLPMetricsPayload(e.cfg, start, time.Now(), families)
	exported := 0
	if len(payload.ResourceMetrics) > 0 && len(payload.ResourceMetrics[0].ScopeMetrics) > 0 {
		exported = len(payload.ResourceMetrics[0].ScopeMetrics[0].Metrics)
	}
	if exported == 0 {
		return nil
	}
	body, err := json.Marshal(payload)
	if err != nil {
		e.metricsFailed.Add(1)
		e.mu.Lock()
		e.lastErr = err.Error()
		e.mu.Unlock()
		e.logger.Warn("otlp: encode metrics payload", "error", err)
		return err
	}
	if err := e.sendWithRetry(ctx, e.metricsURL, body); err != nil {
		e.metricsFailed.Add(1)
		e.mu.Lock()
		e.lastErr = err.Error()
		e.mu.Unlock()
		e.logger.Warn("otlp: failed to export metrics", "error", err, "metrics", exported)
		return err
	}
	e.metricsExported.Add(uint64(exported))
	return nil
}

func (e *OTLPExporter) sendBatch(ctx context.Context, spans []SpanData) error {
	body, err := json.Marshal(buildOTLPPayload(e.cfg, spans))
	if err != nil {
		return fmt.Errorf("otlp: encode payload: %w", err)
	}
	return e.sendWithRetry(ctx, e.tracesURL, body)
}

func (e *OTLPExporter) sendWithRetry(ctx context.Context, target string, body []byte) error {
	var lastErr error
	for attempt := 0; attempt <= e.cfg.RetryMax; attempt++ {
		if attempt > 0 {
			delay := time.Duration(100<<uint(attempt-1)) * time.Millisecond
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		if err := e.post(ctx, target, body); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

func (e *OTLPExporter) post(ctx context.Context, target string, body []byte) error {
	reqCtx, cancel := context.WithTimeout(ctx, e.cfg.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "gofast-otlp-exporter/"+FrameworkVersion)
	for key, value := range e.cfg.Headers {
		req.Header.Set(key, value)
	}

	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("otlp: server returned %d", resp.StatusCode)
	}
	return nil
}

func otlpTracesURL(endpoint, path string) string {
	return otlpSignalURL(endpoint, path, defaultOTLPTracesPath)
}

func otlpMetricsURL(endpoint, path string) string {
	return otlpSignalURL(endpoint, path, defaultOTLPMetricsPath)
}

func otlpSignalURL(endpoint, path, defaultPath string) string {
	endpoint = strings.TrimRight(endpoint, "/")
	if path == "" {
		path = defaultPath
	}
	if strings.HasSuffix(endpoint, defaultPath) {
		return endpoint
	}
	return endpoint + "/" + strings.TrimLeft(path, "/")
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// Estruturas do OTLP/HTTP JSON (opentelemetry-proto).
type otlpPayload struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	Resource   otlpResource     `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}

type otlpResource struct {
	Attributes []otlpAttribute `json:"attributes,omitempty"`
}

type otlpScopeSpans struct {
	Scope otlpScope  `json:"scope"`
	Spans []otlpSpan `json:"spans"`
}

type otlpScope struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

type otlpSpan struct {
	TraceID           string          `json:"traceId"`
	SpanID            string          `json:"spanId"`
	ParentSpanID      string          `json:"parentSpanId,omitempty"`
	Name              string          `json:"name"`
	Kind              int             `json:"kind,omitempty"`
	StartTimeUnixNano string          `json:"startTimeUnixNano"`
	EndTimeUnixNano   string          `json:"endTimeUnixNano"`
	Attributes        []otlpAttribute `json:"attributes,omitempty"`
	Events            []otlpEvent     `json:"events,omitempty"`
	Status            *otlpStatus     `json:"status,omitempty"`
}

type otlpEvent struct {
	TimeUnixNano string          `json:"timeUnixNano"`
	Name         string          `json:"name"`
	Attributes   []otlpAttribute `json:"attributes,omitempty"`
}

type otlpStatus struct {
	Code    int    `json:"code"`
	Message string `json:"message,omitempty"`
}

type otlpAttribute struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

type otlpValue struct {
	StringValue *string          `json:"stringValue,omitempty"`
	BoolValue   *bool            `json:"boolValue,omitempty"`
	IntValue    *string          `json:"intValue,omitempty"`
	DoubleValue *float64         `json:"doubleValue,omitempty"`
	BytesValue  *string          `json:"bytesValue,omitempty"`
	ArrayValue  *otlpArrayValue  `json:"arrayValue,omitempty"`
	KvlistValue *otlpKvlistValue `json:"kvlistValue,omitempty"`
}

type otlpArrayValue struct {
	Values []otlpValue `json:"values"`
}

type otlpKvlistValue struct {
	Values []otlpAttribute `json:"values"`
}

func buildOTLPPayload(cfg OTLPExporterConfig, spans []SpanData) otlpPayload {
	resourceAttrs := otlpResourceAttributes(cfg)

	otlpSpans := make([]otlpSpan, 0, len(spans))
	for _, span := range spans {
		otlpSpans = append(otlpSpans, otlpSpanFromData(span))
	}

	return otlpPayload{
		ResourceSpans: []otlpResourceSpans{{
			Resource: otlpResource{Attributes: resourceAttrs},
			ScopeSpans: []otlpScopeSpans{{
				Scope: otlpScope{Name: "gofast", Version: FrameworkVersion},
				Spans: otlpSpans,
			}},
		}},
	}
}

func otlpResourceAttributes(cfg OTLPExporterConfig) []otlpAttribute {
	serviceName := cfg.ServiceName
	if serviceName == "" {
		serviceName = "gofast"
	}
	resourceAttrs := []otlpAttribute{
		otlpStringAttr("service.name", serviceName),
		otlpStringAttr("telemetry.sdk.name", "gofast"),
		otlpStringAttr("telemetry.sdk.language", "go"),
		otlpStringAttr("telemetry.sdk.version", FrameworkVersion),
	}
	if cfg.ServiceVersion != "" {
		resourceAttrs = append(resourceAttrs, otlpStringAttr("service.version", cfg.ServiceVersion))
	}
	return resourceAttrs
}

// Estruturas OTLP/HTTP JSON para métricas (opentelemetry-proto). Valores
// uint64 são codificados como string, conforme o mapeamento JSON do protobuf.
const otlpAggregationCumulative = 2

type otlpMetricsPayload struct {
	ResourceMetrics []otlpResourceMetrics `json:"resourceMetrics"`
}

type otlpResourceMetrics struct {
	Resource     otlpResource       `json:"resource"`
	ScopeMetrics []otlpScopeMetrics `json:"scopeMetrics"`
}

type otlpScopeMetrics struct {
	Scope   otlpScope    `json:"scope"`
	Metrics []otlpMetric `json:"metrics"`
}

type otlpMetric struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Unit        string         `json:"unit,omitempty"`
	Sum         *otlpSum       `json:"sum,omitempty"`
	Gauge       *otlpGauge     `json:"gauge,omitempty"`
	Histogram   *otlpHistogram `json:"histogram,omitempty"`
}

type otlpSum struct {
	DataPoints             []otlpNumberDataPoint `json:"dataPoints"`
	AggregationTemporality int                   `json:"aggregationTemporality"`
	IsMonotonic            bool                  `json:"isMonotonic"`
}

type otlpGauge struct {
	DataPoints []otlpNumberDataPoint `json:"dataPoints"`
}

type otlpHistogram struct {
	DataPoints             []otlpHistogramDataPoint `json:"dataPoints"`
	AggregationTemporality int                      `json:"aggregationTemporality"`
}

type otlpNumberDataPoint struct {
	Attributes        []otlpAttribute `json:"attributes,omitempty"`
	StartTimeUnixNano string          `json:"startTimeUnixNano,omitempty"`
	TimeUnixNano      string          `json:"timeUnixNano"`
	AsDouble          *float64        `json:"asDouble,omitempty"`
	AsInt             *string         `json:"asInt,omitempty"`
}

type otlpHistogramDataPoint struct {
	Attributes        []otlpAttribute `json:"attributes,omitempty"`
	StartTimeUnixNano string          `json:"startTimeUnixNano,omitempty"`
	TimeUnixNano      string          `json:"timeUnixNano"`
	Count             string          `json:"count"`
	Sum               *float64        `json:"sum,omitempty"`
	BucketCounts      []string        `json:"bucketCounts"`
	ExplicitBounds    []float64       `json:"explicitBounds,omitempty"`
}

func buildOTLPMetricsPayload(cfg OTLPExporterConfig, start, now time.Time, families []observability.MetricFamily) otlpMetricsPayload {
	startNano := strconv.FormatInt(start.UnixNano(), 10)
	nowNano := strconv.FormatInt(now.UnixNano(), 10)

	metrics := make([]otlpMetric, 0, len(families))
	for _, family := range families {
		if len(family.Points) == 0 {
			continue
		}
		metric := otlpMetric{
			Name:        family.Name,
			Description: family.Help,
		}
		switch family.Kind {
		case observability.MetricKindCounter:
			points := make([]otlpNumberDataPoint, 0, len(family.Points))
			for _, point := range family.Points {
				value := point.Value
				points = append(points, otlpNumberDataPoint{
					Attributes:        otlpAttributesFromLabels(point.Labels),
					StartTimeUnixNano: startNano,
					TimeUnixNano:      nowNano,
					AsDouble:          &value,
				})
			}
			metric.Sum = &otlpSum{
				DataPoints:             points,
				AggregationTemporality: otlpAggregationCumulative,
				IsMonotonic:            true,
			}
		case observability.MetricKindGauge:
			points := make([]otlpNumberDataPoint, 0, len(family.Points))
			for _, point := range family.Points {
				value := point.Value
				points = append(points, otlpNumberDataPoint{
					Attributes:   otlpAttributesFromLabels(point.Labels),
					TimeUnixNano: nowNano,
					AsDouble:     &value,
				})
			}
			metric.Gauge = &otlpGauge{DataPoints: points}
		case observability.MetricKindHistogram:
			bounds := append([]float64(nil), family.Buckets...)
			points := make([]otlpHistogramDataPoint, 0, len(family.Points))
			for _, point := range family.Points {
				sum := point.Sum
				points = append(points, otlpHistogramDataPoint{
					Attributes:        otlpAttributesFromLabels(point.Labels),
					StartTimeUnixNano: startNano,
					TimeUnixNano:      nowNano,
					Count:             strconv.FormatInt(point.Count, 10),
					Sum:               &sum,
					BucketCounts:      otlpBucketCounts(point.Buckets, point.Count),
					ExplicitBounds:    bounds,
				})
			}
			metric.Histogram = &otlpHistogram{
				DataPoints:             points,
				AggregationTemporality: otlpAggregationCumulative,
			}
		}
		metrics = append(metrics, metric)
	}

	return otlpMetricsPayload{
		ResourceMetrics: []otlpResourceMetrics{{
			Resource: otlpResource{Attributes: otlpResourceAttributes(cfg)},
			ScopeMetrics: []otlpScopeMetrics{{
				Scope:   otlpScope{Name: "gofast", Version: FrameworkVersion},
				Metrics: metrics,
			}},
		}},
	}
}

func otlpAttributesFromLabels(labels observability.Labels) []otlpAttribute {
	if len(labels) == 0 {
		return nil
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]otlpAttribute, 0, len(keys))
	for _, key := range keys {
		out = append(out, otlpStringAttr(key, labels[key]))
	}
	return out
}

// otlpBucketCounts converte os buckets cumulativos do Registry em contagens
// por intervalo, incluindo o bucket +Inf exigido pelo OTLP.
func otlpBucketCounts(cumulative []int64, total int64) []string {
	out := make([]string, 0, len(cumulative)+1)
	previous := int64(0)
	for _, count := range cumulative {
		delta := count - previous
		if delta < 0 {
			delta = 0
		}
		out = append(out, strconv.FormatInt(delta, 10))
		previous = count
	}
	last := total - previous
	if last < 0 {
		last = 0
	}
	out = append(out, strconv.FormatInt(last, 10))
	return out
}

func otlpSpanFromData(span SpanData) otlpSpan {
	out := otlpSpan{
		TraceID:           span.TraceID,
		SpanID:            span.SpanID,
		ParentSpanID:      span.ParentSpanID,
		Name:              span.Name,
		Kind:              otlpSpanKind(span.Kind),
		StartTimeUnixNano: strconv.FormatInt(span.Start.UnixNano(), 10),
		EndTimeUnixNano:   strconv.FormatInt(span.End.UnixNano(), 10),
		Attributes:        otlpAttributes(span.Attributes),
	}
	if span.Status != SpanStatusUnset || span.StatusMessage != "" {
		out.Status = &otlpStatus{Code: otlpStatusCode(span.Status), Message: span.StatusMessage}
	}
	if len(span.Events) > 0 {
		out.Events = make([]otlpEvent, 0, len(span.Events))
		for _, event := range span.Events {
			timestamp := event.Timestamp
			if timestamp.IsZero() {
				timestamp = span.Start
			}
			out.Events = append(out.Events, otlpEvent{
				TimeUnixNano: strconv.FormatInt(timestamp.UnixNano(), 10),
				Name:         event.Name,
				Attributes:   otlpAttributes(event.Attributes),
			})
		}
	}
	return out
}

func otlpSpanKind(kind SpanKind) int {
	switch kind {
	case SpanKindInternal:
		return 1
	case SpanKindServer:
		return 2
	case SpanKindClient:
		return 3
	case SpanKindProducer:
		return 4
	case SpanKindConsumer:
		return 5
	default:
		return 0
	}
}

func otlpStatusCode(status SpanStatus) int {
	switch status {
	case SpanStatusOK:
		return 1
	case SpanStatusError:
		return 2
	default:
		return 0
	}
}

func otlpAttributes(attrs map[string]any) []otlpAttribute {
	if len(attrs) == 0 {
		return nil
	}
	keys := make([]string, 0, len(attrs))
	for key := range attrs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]otlpAttribute, 0, len(keys))
	for _, key := range keys {
		out = append(out, otlpAttribute{Key: key, Value: otlpValueFromAny(attrs[key])})
	}
	return out
}

func otlpStringAttr(key, value string) otlpAttribute {
	return otlpAttribute{Key: key, Value: otlpStringValue(value)}
}

func otlpStringValue(value string) otlpValue {
	return otlpValue{StringValue: &value}
}

func otlpIntValue(value int64) otlpValue {
	encoded := strconv.FormatInt(value, 10)
	return otlpValue{IntValue: &encoded}
}

func otlpValueFromAny(value any) otlpValue {
	if value == nil {
		return otlpStringValue("")
	}
	switch v := value.(type) {
	case string:
		return otlpStringValue(v)
	case bool:
		return otlpValue{BoolValue: &v}
	case int:
		return otlpIntValue(int64(v))
	case int8:
		return otlpIntValue(int64(v))
	case int16:
		return otlpIntValue(int64(v))
	case int32:
		return otlpIntValue(int64(v))
	case int64:
		return otlpIntValue(v)
	case uint:
		return otlpIntValue(int64(v))
	case uint8:
		return otlpIntValue(int64(v))
	case uint16:
		return otlpIntValue(int64(v))
	case uint32:
		return otlpIntValue(int64(v))
	case uint64:
		encoded := strconv.FormatUint(v, 10)
		return otlpValue{IntValue: &encoded}
	case float32:
		return otlpValue{DoubleValue: float64Ptr(float64(v))}
	case float64:
		return otlpValue{DoubleValue: float64Ptr(v)}
	case time.Time:
		return otlpStringValue(v.Format(time.RFC3339Nano))
	case time.Duration:
		return otlpIntValue(int64(v))
	case []byte:
		return otlpValue{BytesValue: stringPtr(base64.StdEncoding.EncodeToString(v))}
	case error:
		return otlpStringValue(v.Error())
	}

	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface:
		if rv.IsNil() {
			return otlpStringValue("")
		}
		return otlpValueFromAny(rv.Elem().Interface())
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 {
			return otlpValue{BytesValue: stringPtr(base64.StdEncoding.EncodeToString(rv.Bytes()))}
		}
		values := make([]otlpValue, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			values = append(values, otlpValueFromAny(rv.Index(i).Interface()))
		}
		return otlpValue{ArrayValue: &otlpArrayValue{Values: values}}
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return otlpStringValue(fmt.Sprint(value))
		}
		keys := rv.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		attrs := make([]otlpAttribute, 0, len(keys))
		for _, key := range keys {
			attrs = append(attrs, otlpAttribute{
				Key:   key.String(),
				Value: otlpValueFromAny(rv.MapIndex(key).Interface()),
			})
		}
		return otlpValue{KvlistValue: &otlpKvlistValue{Values: attrs}}
	}
	return otlpStringValue(fmt.Sprint(value))
}

func stringPtr(value string) *string { return &value }

func float64Ptr(value float64) *float64 { return &value }
