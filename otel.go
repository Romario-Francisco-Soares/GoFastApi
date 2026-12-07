package gofast

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TracerConfig configura o rastreamento de requisições.
type TracerConfig struct {
	ServiceName    string
	ServiceVersion string
	Enabled        bool
	// SampleRatio define a fração de traces raiz amostrados (0 < ratio < 1).
	// Valores <= 0 ou >= 1 amostram todas as requisições. Spans filhos sempre
	// herdam a decisão de amostragem do pai (W3C Trace Context).
	SampleRatio float64
}

// MeterConfig configura a coleta de métricas.
type MeterConfig struct {
	Enabled bool
}

// TelemetryConfig configura tracing e métricas.
type TelemetryConfig struct {
	Tracer TracerConfig
	Meter  MeterConfig
}

// SpanKind segue os valores de OpenTelemetry.
type SpanKind string

const (
	SpanKindServer   SpanKind = "server"
	SpanKindClient   SpanKind = "client"
	SpanKindProducer SpanKind = "producer"
	SpanKindConsumer SpanKind = "consumer"
	SpanKindInternal SpanKind = "internal"
)

// SpanStatus representa o resultado de um span.
type SpanStatus string

const (
	SpanStatusUnset SpanStatus = "unset"
	SpanStatusOK    SpanStatus = "ok"
	SpanStatusError SpanStatus = "error"
)

// SpanEvent é um evento pontual dentro de um span.
type SpanEvent struct {
	Name       string
	Timestamp  time.Time
	Attributes map[string]any
}

// SpanData é o instantâneo imutável de um span finalizado. É o tipo entregue
// aos exportadores, evitando compartilhar o span mutável entre goroutines.
type SpanData struct {
	TraceID       string
	SpanID        string
	ParentSpanID  string
	Name          string
	Kind          SpanKind
	Start         time.Time
	End           time.Time
	Attributes    map[string]any
	Status        SpanStatus
	StatusMessage string
	Events        []SpanEvent
}

// Duration retorna a duração total do span.
func (s SpanData) Duration() time.Duration { return s.End.Sub(s.Start) }

// SpanExporter recebe spans finalizados e amostrados.
type SpanExporter interface {
	ExportSpan(SpanData)
}

// SpanExporterFunc adapta uma função a SpanExporter.
type SpanExporterFunc func(SpanData)

// ExportSpan implementa SpanExporter.
func (f SpanExporterFunc) ExportSpan(span SpanData) {
	if f != nil {
		f(span)
	}
}

// SpanRecorder guarda spans em memória. É útil para testes e diagnósticos sem
// depender de um backend externo.
type SpanRecorder struct {
	mu    sync.Mutex
	spans []SpanData
	limit int
}

// NewSpanRecorder cria um recorder com limite de spans (<=0 usa 1000).
func NewSpanRecorder(limit int) *SpanRecorder {
	if limit <= 0 {
		limit = 1000
	}
	return &SpanRecorder{limit: limit}
}

// ExportSpan implementa SpanExporter.
func (r *SpanRecorder) ExportSpan(span SpanData) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.spans) >= r.limit {
		r.spans = append(r.spans[:0], r.spans[1:]...)
	}
	r.spans = append(r.spans, span)
}

// Spans retorna uma cópia dos spans gravados.
func (r *SpanRecorder) Spans() []SpanData {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SpanData(nil), r.spans...)
}

// Len retorna quantos spans estão gravados.
func (r *SpanRecorder) Len() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.spans)
}

// Reset descarta todos os spans gravados.
func (r *SpanRecorder) Reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.spans = nil
	r.mu.Unlock()
}

// TraceContext representa o contexto W3C Trace Context.
type TraceContext struct {
	TraceID    string
	SpanID     string
	Sampled    bool
	TraceState string
}

// String formata o contexto como um header traceparent.
func (tc TraceContext) String() string {
	flags := "00"
	if tc.Sampled {
		flags = "01"
	}
	return "00-" + tc.TraceID + "-" + tc.SpanID + "-" + flags
}

// ParseTraceparent valida e interpreta um header traceparent W3C.
func ParseTraceparent(value string) (TraceContext, bool) {
	parts := strings.Split(strings.TrimSpace(value), "-")
	if len(parts) != 4 {
		return TraceContext{}, false
	}
	if len(parts[0]) != 2 || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
		return TraceContext{}, false
	}
	version, err := strconv.ParseUint(parts[0], 16, 8)
	if err != nil || version == 0xff {
		return TraceContext{}, false
	}
	if !isHexString(parts[1]) || !isHexString(parts[2]) || !isHexString(parts[3]) {
		return TraceContext{}, false
	}
	if isZeroHex(parts[1]) || isZeroHex(parts[2]) {
		return TraceContext{}, false
	}
	flags, _ := strconv.ParseUint(parts[3], 16, 8)
	return TraceContext{
		TraceID: strings.ToLower(parts[1]),
		SpanID:  strings.ToLower(parts[2]),
		Sampled: flags&0x01 == 0x01,
	}, true
}

func isHexString(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}

func isZeroHex(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] != '0' {
			return false
		}
	}
	return true
}

type spanContextKey struct{}
type traceContextKey struct{}

// TraceFromContext retorna o span ativo no contexto, ou nil.
func TraceFromContext(ctx context.Context) *Span {
	if ctx == nil {
		return nil
	}
	if span, ok := ctx.Value(spanContextKey{}).(*Span); ok {
		return span
	}
	return nil
}

// TraceIDFromContext retorna o trace ID ativo no contexto.
func TraceIDFromContext(ctx context.Context) string {
	if span := TraceFromContext(ctx); span != nil {
		return span.TraceID()
	}
	if ctx != nil {
		if tc, ok := ctx.Value(traceContextKey{}).(TraceContext); ok {
			return tc.TraceID
		}
	}
	return ""
}

// Span é um span em andamento. Todos os métodos são seguros para uso concorrente.
type Span struct {
	mu      sync.Mutex
	data    SpanData
	manager *OTelManager
	sampled bool
	ended   bool
}

// TraceID retorna o trace ID do span.
func (s *Span) TraceID() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.TraceID
}

// SpanID retorna o span ID.
func (s *Span) SpanID() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.SpanID
}

// SetName altera o nome do span (por exemplo, após resolver a rota).
func (s *Span) SetName(name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.data.Name = name
	s.mu.Unlock()
}

// SetAttribute adiciona um atributo ao span.
func (s *Span) SetAttribute(key string, value any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.data.Attributes == nil {
		s.data.Attributes = make(map[string]any)
	}
	s.data.Attributes[key] = value
	s.mu.Unlock()
}

// SetAttributes adiciona vários atributos.
func (s *Span) SetAttributes(attrs map[string]any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.data.Attributes == nil {
		s.data.Attributes = make(map[string]any, len(attrs))
	}
	for k, v := range attrs {
		s.data.Attributes[k] = v
	}
	s.mu.Unlock()
}

// SetStatus define o status do span.
func (s *Span) SetStatus(status SpanStatus, message string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.data.Status != SpanStatusError || status == SpanStatusError {
		s.data.Status = status
		s.data.StatusMessage = message
	}
	s.mu.Unlock()
}

// RecordError registra um erro como evento e marca o span como erro.
func (s *Span) RecordError(err error) {
	if s == nil || err == nil {
		return
	}
	s.SetStatus(SpanStatusError, err.Error())
	s.AddEvent("exception", map[string]any{
		"exception.type":    fmt.Sprintf("%T", err),
		"exception.message": err.Error(),
	})
}

// AddEvent registra um evento pontual.
func (s *Span) AddEvent(name string, attrs map[string]any) {
	if s == nil {
		return
	}
	event := SpanEvent{Name: name, Timestamp: time.Now()}
	if len(attrs) > 0 {
		event.Attributes = make(map[string]any, len(attrs))
		for k, v := range attrs {
			event.Attributes[k] = v
		}
	}
	s.mu.Lock()
	s.data.Events = append(s.data.Events, event)
	s.mu.Unlock()
}

// End finaliza o span e o entrega ao exportador quando amostrado.
func (s *Span) End() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	if s.data.End.IsZero() {
		s.data.End = time.Now()
	}
	data := s.snapshotLocked()
	sampled := s.sampled
	manager := s.manager
	s.mu.Unlock()

	if manager == nil || !sampled {
		return
	}
	if exporter := manager.Exporter(); exporter != nil {
		exporter.ExportSpan(data)
	}
}

// Data retorna um instantâneo do estado atual do span.
func (s *Span) Data() SpanData {
	if s == nil {
		return SpanData{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *Span) snapshotLocked() SpanData {
	data := s.data
	if len(s.data.Attributes) > 0 {
		data.Attributes = make(map[string]any, len(s.data.Attributes))
		for k, v := range s.data.Attributes {
			data.Attributes[k] = v
		}
	}
	data.Events = append([]SpanEvent(nil), s.data.Events...)
	return data
}

func (s *Span) traceContext() TraceContext {
	s.mu.Lock()
	defer s.mu.Unlock()
	return TraceContext{TraceID: s.data.TraceID, SpanID: s.data.SpanID, Sampled: s.sampled}
}

// Tracer cria spans e propaga o contexto W3C.
type Tracer struct {
	manager *OTelManager
}

// Start inicia um span filho do span ativo no contexto, se houver.
func (t *Tracer) Start(ctx context.Context, name string, kind SpanKind) (context.Context, *Span) {
	if t == nil || t.manager == nil {
		return ctx, &Span{data: SpanData{Name: name, Kind: kind, Start: time.Now(), Status: SpanStatusUnset}}
	}
	return t.manager.startSpan(ctx, name, kind)
}

// OTelManager gerencia tracing e exportação de spans.
type OTelManager struct {
	mu       sync.RWMutex
	config   TelemetryConfig
	exporter SpanExporter
	logger   *slog.Logger
	enabled  bool
	tracer   *Tracer
}

// NewOTelManager cria um gerenciador de telemetria.
func NewOTelManager(config TelemetryConfig, logger *slog.Logger) *OTelManager {
	if logger == nil {
		logger = slog.Default()
	}
	manager := &OTelManager{
		config:  config,
		logger:  logger,
		enabled: config.Tracer.Enabled,
	}
	manager.tracer = &Tracer{manager: manager}
	return manager
}

// SetExporter define o exportador de spans e habilita o tracing.
func (o *OTelManager) SetExporter(exporter SpanExporter) {
	if o == nil {
		return
	}
	o.mu.Lock()
	o.exporter = exporter
	if exporter != nil {
		o.enabled = true
	}
	o.mu.Unlock()
}

// Exporter retorna o exportador configurado.
func (o *OTelManager) Exporter() SpanExporter {
	if o == nil {
		return nil
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.exporter
}

// Tracer retorna o tracer do gerenciador.
func (o *OTelManager) Tracer() *Tracer {
	if o == nil {
		return nil
	}
	return o.tracer
}

// Enabled indica se o tracing está ativo.
func (o *OTelManager) Enabled() bool {
	if o == nil {
		return false
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.enabled
}

// StartSpan inicia um span a partir de um contexto arbitrário.
func (o *OTelManager) StartSpan(ctx context.Context, name string, kind SpanKind) (context.Context, *Span) {
	if o == nil {
		return ctx, &Span{data: SpanData{Name: name, Kind: kind, Start: time.Now(), Status: SpanStatusUnset}}
	}
	return o.startSpan(ctx, name, kind)
}

// StartSpanFromRequest extrai o traceparent/tracestate da requisição e inicia
// um span de servidor filho do contexto recebido.
func (o *OTelManager) StartSpanFromRequest(ctx context.Context, r *http.Request, name string) (context.Context, *Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	if tc, ok := ParseTraceparent(r.Header.Get("traceparent")); ok {
		tc.TraceState = r.Header.Get("tracestate")
		ctx = context.WithValue(ctx, traceContextKey{}, tc)
	}
	return o.StartSpan(ctx, name, SpanKindServer)
}

func (o *OTelManager) startSpan(ctx context.Context, name string, kind SpanKind) (context.Context, *Span) {
	if ctx == nil {
		ctx = context.Background()
	}

	parent, hasParent := TraceContext{}, false
	if span := TraceFromContext(ctx); span != nil {
		parent = span.traceContext()
		parent.SpanID = span.SpanID()
		hasParent = true
	} else if tc, ok := ctx.Value(traceContextKey{}).(TraceContext); ok && tc.TraceID != "" {
		parent = tc
		hasParent = true
	}

	traceID := parent.TraceID
	if traceID == "" {
		traceID = newTraceID()
	}
	spanID := newSpanID()
	sampled := o.shouldSample(parent, hasParent)

	span := &Span{
		manager: o,
		sampled: sampled,
		data: SpanData{
			TraceID:      traceID,
			SpanID:       spanID,
			ParentSpanID: parent.SpanID,
			Name:         name,
			Kind:         kind,
			Start:        time.Now(),
			Attributes:   make(map[string]any),
			Status:       SpanStatusUnset,
		},
	}
	if service := o.config.Tracer.ServiceName; service != "" {
		span.SetAttribute("service.name", service)
	}
	if version := o.config.Tracer.ServiceVersion; version != "" {
		span.SetAttribute("service.version", version)
	}

	ctx = context.WithValue(ctx, spanContextKey{}, span)
	ctx = context.WithValue(ctx, traceContextKey{}, TraceContext{TraceID: traceID, SpanID: spanID, Sampled: sampled})
	return ctx, span
}

func (o *OTelManager) shouldSample(parent TraceContext, hasParent bool) bool {
	if hasParent {
		return parent.Sampled
	}
	ratio := o.config.Tracer.SampleRatio
	if ratio > 0 && ratio < 1 {
		return sampleRandom() < ratio
	}
	return true
}

// Middleware instrumenta requisições com spans de servidor.
func (o *OTelManager) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !o.Enabled() {
				next.ServeHTTP(w, r)
				return
			}

			ctx, span := o.StartSpanFromRequest(r.Context(), r, "HTTP "+r.Method)
			span.SetAttributes(map[string]any{
				"http.method": r.Method,
				"http.target": r.URL.RequestURI(),
				"http.host":   r.Host,
				"http.scheme": requestScheme(r),
				"http.flavor": r.Proto,
			})

			rw := &instrumentationWriter{ResponseWriter: w, status: http.StatusOK}
			defer func() {
				rec := recover()
				status := rw.status
				if rec != nil {
					status = http.StatusInternalServerError
				}
				span.SetAttribute("http.route", r.URL.Path)
				span.SetAttribute("http.status_code", status)
				span.SetAttribute("http.response_content_length", rw.bytes)
				if status >= http.StatusInternalServerError {
					span.SetStatus(SpanStatusError, "")
				}
				if rec != nil {
					span.RecordError(fmt.Errorf("panic: %v", rec))
				}
				span.End()
				if rec != nil {
					panic(rec)
				}
			}()

			next.ServeHTTP(rw, r.WithContext(ctx))
		})
	}
}

// TraceMiddleware cria um middleware de tracing independente.
func TraceMiddleware(config TelemetryConfig, logger *slog.Logger) func(http.Handler) http.Handler {
	return NewOTelManager(config, logger).Middleware()
}

// ExtractTraceContext extrai os headers de trace de uma requisição.
func ExtractTraceContext(r *http.Request) map[string]string {
	ctx := make(map[string]string)
	if traceparent := r.Header.Get("traceparent"); traceparent != "" {
		ctx["traceparent"] = traceparent
	}
	if tracestate := r.Header.Get("tracestate"); tracestate != "" {
		ctx["tracestate"] = tracestate
	}
	return ctx
}

// InjectTraceContext injeta os headers de trace em uma requisição.
func InjectTraceContext(r *http.Request, ctx map[string]string) {
	if v, ok := ctx["traceparent"]; ok {
		r.Header.Set("traceparent", v)
	}
	if v, ok := ctx["tracestate"]; ok {
		r.Header.Set("tracestate", v)
	}
}

// GenerateTraceID gera um header traceparent válido com IDs aleatórios.
func GenerateTraceID() string {
	return TraceContext{TraceID: newTraceID(), SpanID: newSpanID(), Sampled: true}.String()
}

func newTraceID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	if isZeroBytes(buf[:]) {
		buf[15] = 1
	}
	return hex.EncodeToString(buf[:])
}

func newSpanID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	if isZeroBytes(buf[:]) {
		buf[7] = 1
	}
	return hex.EncodeToString(buf[:])
}

func isZeroBytes(buf []byte) bool {
	for _, b := range buf {
		if b != 0 {
			return false
		}
	}
	return true
}

func sampleRandom() float64 {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0
	}
	return float64(binary.BigEndian.Uint64(buf[:])>>11) / float64(1<<53)
}

// requestScheme infere o esquema da requisição considerando TLS e proxies.
func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		if idx := strings.IndexByte(proto, ','); idx >= 0 {
			proto = proto[:idx]
		}
		return strings.ToLower(strings.TrimSpace(proto))
	}
	return "http"
}
