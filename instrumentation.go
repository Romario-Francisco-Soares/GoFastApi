package gofast

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/observability"
)

// Nomes das métricas HTTP expostas no formato Prometheus.
const (
	requestsTotalMetric   = "http_requests_total"
	inFlightMetric        = "http_requests_in_flight"
	panicsTotalMetric     = "http_panics_total"
	requestDurationMetric = "http_request_duration_seconds"
	responseSizeMetric    = "http_response_size_bytes"
)

// routeInfoKey é a chave do holder de rota por requisição. O middleware cria o
// holder; o router preenche o padrão da rota resolvida. Isso mantém o label
// "route" com baixa cardinalidade (padrão da rota, não a URL concreta).
type routeInfoKey struct{}

type routeInfo struct {
	mu      sync.Mutex
	method  string
	pattern string
	matched bool
}

func (r *routeInfo) set(method, pattern string) {
	r.mu.Lock()
	r.method = method
	r.pattern = pattern
	r.matched = true
	r.mu.Unlock()
}

func (r *routeInfo) snapshot() (method, pattern string, matched bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.method, r.pattern, r.matched
}

// withRouteInfo cria o holder e o associa ao contexto da requisição.
func withRouteInfo(ctx context.Context) (context.Context, *routeInfo) {
	info := &routeInfo{}
	return context.WithValue(ctx, routeInfoKey{}, info), info
}

// setRouteInfo registra a rota resolvida pelo router no holder da requisição.
// É uma operação no-op quando a instrumentação está desabilitada.
func setRouteInfo(req *http.Request, method, pattern string) {
	if req == nil {
		return
	}
	if info, ok := req.Context().Value(routeInfoKey{}).(*routeInfo); ok {
		info.set(method, pattern)
	}
}

// instrumentationMiddleware coleta métricas e spans para cada requisição.
// Quando ambos estão desabilitados ele não é aplicado.
func (a *App) instrumentationMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			metricsEnabled := a.metricsEnabled && a.metrics != nil
			tracingEnabled := a.otel != nil && a.otel.Enabled()

			ctx, info := withRouteInfo(r.Context())

			if metricsEnabled {
				a.metrics.AddGauge(inFlightMetric, nil, 1)
			}

			var span *Span
			if tracingEnabled {
				ctx, span = a.otel.StartSpanFromRequest(ctx, r, "HTTP "+r.Method)
				span.SetAttributes(map[string]any{
					"http.method": r.Method,
					"http.target": r.URL.RequestURI(),
					"http.host":   r.Host,
					"http.scheme": requestScheme(r),
					"http.flavor": r.Proto,
				})
			}

			start := time.Now()
			rw := &instrumentationWriter{ResponseWriter: w, status: http.StatusOK}

			defer func() {
				rec := recover()

				_, pattern, matched := info.snapshot()
				if !matched || pattern == "" {
					pattern = "unmatched"
				}
				status := rw.status
				if rec != nil {
					status = http.StatusInternalServerError
				}

				if metricsEnabled {
					a.metrics.AddGauge(inFlightMetric, nil, -1)
					labels := observability.Labels{
						"method": r.Method,
						"route":  pattern,
						"status": strconv.Itoa(status),
					}
					a.metrics.Inc(requestsTotalMetric, labels)
					a.metrics.Observe(requestDurationMetric, labels, time.Since(start).Seconds())
					a.metrics.Observe(responseSizeMetric, observability.Labels{
						"method": r.Method,
						"route":  pattern,
					}, float64(rw.bytes))
					if rec != nil {
						a.metrics.Inc(panicsTotalMetric, observability.Labels{"method": r.Method})
					}
				}

				if span != nil {
					span.SetName(r.Method + " " + pattern)
					span.SetAttribute("http.route", pattern)
					span.SetAttribute("http.status_code", status)
					span.SetAttribute("http.response_content_length", rw.bytes)
					if status >= http.StatusInternalServerError {
						span.SetStatus(SpanStatusError, "")
					}
					if rec != nil {
						span.RecordError(errorFromPanic(rec))
					}
					span.End()
				}

				if rec != nil {
					panic(rec)
				}
			}()

			next.ServeHTTP(rw, r.WithContext(ctx))
		})
	}
}

// errorFromPanic converte o valor de um panic em error para o span.
func errorFromPanic(value any) error {
	if err, ok := value.(error); ok {
		return err
	}
	return &panicError{value: value}
}

type panicError struct{ value any }

func (e *panicError) Error() string { return fmt.Sprintf("panic: %v", e.value) }

// instrumentationWriter captura status, bytes e preserva as interfaces
// opcionais usadas por streaming, HTTP/2 e WebSocket.
type instrumentationWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
}

func (w *instrumentationWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *instrumentationWriter) Write(data []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(data)
	w.bytes += int64(n)
	return n, err
}

// Unwrap permite que http.ResponseController acesse o writer original.
func (w *instrumentationWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *instrumentationWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *instrumentationWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *instrumentationWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		n, err := rf.ReadFrom(src)
		w.bytes += n
		return n, err
	}
	n, err := io.Copy(w.ResponseWriter, src)
	w.bytes += n
	return n, err
}

func (a *App) instrumentationEnabled() bool {
	metrics := a.metricsEnabled && a.metrics != nil
	tracing := a.otel != nil && a.otel.Enabled()
	return metrics || tracing
}
