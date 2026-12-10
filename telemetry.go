package gofast

import (
	"bytes"
	"log/slog"

	"github.com/Romario-Francisco-Soares/GoFastApi/observability"
)

// WithMetrics habilita a coleta de métricas HTTP e a rota de exposição no
// formato Prometheus.
func WithMetrics() Option {
	return func(a *App) {
		a.metricsEnabled = true
		a.metricsRouteEnabled = true
	}
}

// WithMetricsPath define o caminho da rota de métricas (padrão "/metrics").
// O caminho vazio desabilita a rota, mantendo a coleta em memória.
func WithMetricsPath(path string) Option {
	return func(a *App) {
		a.metricsPath = path
		a.metricsPathSet = true
	}
}

// WithTracing habilita spans de tracing para cada requisição.
func WithTracing() Option {
	return func(a *App) { a.tracingEnabled = true }
}

// WithSpanExporter define o exportador de spans e habilita o tracing.
func WithSpanExporter(exporter SpanExporter) Option {
	return func(a *App) {
		if exporter == nil {
			return
		}
		a.spanExporter = exporter
		a.tracingEnabled = true
	}
}

// WithOTLPExporter instala um exportador OTLP/HTTP e registra o flush dos spans
// pendentes no shutdown da aplicação.
func WithOTLPExporter(exporter *OTLPExporter) Option {
	return func(a *App) {
		if exporter == nil {
			return
		}
		a.spanExporter = exporter
		a.tracingEnabled = true
		a.OnStop(exporter.Shutdown)
	}
}

// WithOTLPMetrics exporta snapshots do registro de métricas para um coletor
// OTLP/HTTP (/v1/metrics) e registra o flush no shutdown. Habilita a coleta de
// métricas; use WithMetricsPath("") para não expor também a rota Prometheus.
func WithOTLPMetrics(exporter *OTLPExporter) Option {
	return func(a *App) {
		if exporter == nil {
			return
		}
		a.otlpMetricsExporter = exporter
		a.metricsEnabled = true
		a.OnStop(exporter.Shutdown)
	}
}

// Metrics retorna o registro de métricas da aplicação.
func (a *App) Metrics() *observability.Registry {
	return a.metrics
}

// initObservability cria o registro de métricas e o gerenciador de tracing.
// Deve ser chamado depois de aplicar as opções e antes de setup().
func (a *App) initObservability() {
	if !a.metricsPathSet && a.metricsPath == "" {
		a.metricsPath = "/metrics"
	}
	if a.metrics == nil {
		a.metrics = observability.NewRegistry()
	}
	a.registerHTTPMetrics()
	if a.otlpMetricsExporter != nil {
		a.otlpMetricsExporter.SetMetricsSource(func() []observability.MetricFamily {
			return a.metrics.Snapshot()
		})
	}

	config := TelemetryConfig{
		Tracer: TracerConfig{
			ServiceName:    a.title,
			ServiceVersion: a.version,
			Enabled:        a.tracingEnabled,
		},
		Meter: MeterConfig{Enabled: a.metricsEnabled},
	}
	a.otel = NewOTelManager(config, slog.Default())
	if a.spanExporter != nil {
		a.otel.SetExporter(a.spanExporter)
	}
}

// registerHTTPMetrics declara as métricas padrão da aplicação.
func (a *App) registerHTTPMetrics() {
	if a.metrics == nil {
		return
	}
	a.metrics.Counter(requestsTotalMetric, "Total number of HTTP requests.")
	a.metrics.Gauge(inFlightMetric, "Current number of in-flight HTTP requests.")
	a.metrics.Counter(panicsTotalMetric, "Total number of recovered panics.")
	a.metrics.Histogram(requestDurationMetric, "HTTP request duration in seconds.")
	a.metrics.Histogram(
		responseSizeMetric,
		"HTTP response size in bytes.",
		64, 256, 1024, 4096, 16384, 65536, 262144, 1048576,
	)
	a.metrics.SetGauge(inFlightMetric, nil, 0)
}

// setupMetrics registra a rota Prometheus quando as métricas estão habilitadas.
func (a *App) setupMetrics() {
	if !a.metricsRouteEnabled || a.metricsPath == "" || a.metrics == nil {
		return
	}
	a.GET(a.metricsPath, func(ctx *Context) (any, error) {
		var buf bytes.Buffer
		if err := a.metrics.WritePrometheus(&buf); err != nil {
			return nil, err
		}
		resp := NewBaseResponse(
			StatusOK,
			"text/plain; version=0.0.4; charset=utf-8",
			buf.Bytes(),
		)
		// Hardening: métricas não devem ser cacheadas por proxies/clientes e o
		// corpo não deve ser interpretado como outro tipo.
		resp.SetHeader("Cache-Control", "no-store")
		resp.SetHeader("X-Content-Type-Options", "nosniff")
		return resp, nil
	}, RouteOption{ExcludeInSchema: true})
}
