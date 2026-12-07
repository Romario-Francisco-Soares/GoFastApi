package gofast

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestHTTPLatencyPercentiles mede latência de ponta a ponta em loopback e
// imprime p50/p90/p95/p99. Fica desabilitado por padrão (CI) e é acionado com:
//
//	set GOFAST_BENCH_LATENCY=1
//	go test -run TestHTTPLatencyPercentiles -v .
//
// Variáveis opcionais: GOFAST_BENCH_LATENCY_N (amostras, padrão 3000) e
// GOFAST_BENCH_LATENCY_C (concorrência, padrão 1).
func TestHTTPLatencyPercentiles(t *testing.T) {
	if os.Getenv("GOFAST_BENCH_LATENCY") != "1" {
		t.Skip("defina GOFAST_BENCH_LATENCY=1 para executar a medição de latência")
	}

	samples := envInt("GOFAST_BENCH_LATENCY_N", 3000)
	concurrency := envInt("GOFAST_BENCH_LATENCY_C", 1)
	if samples < 1 {
		samples = 1
	}
	if concurrency < 1 {
		concurrency = 1
	}

	app := New()
	app.GET("/static", benchHandler)
	app.GET("/usuarios/{id}", func(ctx *Context) (any, error) {
		return OK(map[string]string{"id": ctx.Param("id")}), nil
	})

	server := httptest.NewServer(app.Handler())
	defer server.Close()

	client := benchClient()
	defer client.CloseIdleConnections()

	do := func(target string) time.Duration {
		req, err := http.NewRequest(http.MethodGet, server.URL+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return time.Since(start)
	}

	// Aquecimento: conexão keep-alive, pools e page cache.
	for i := 0; i < 200; i++ {
		do("/usuarios/12345")
	}

	type targetResult struct {
		name string
		rps  float64
		mean time.Duration
		p50  time.Duration
		p90  time.Duration
		p95  time.Duration
		p99  time.Duration
		max  time.Duration
		// coarse indica que o relógio do SO tem resolução maior que a mediana,
		// tornando os percentis baixos pouco confiáveis (comum no Windows).
		coarse bool
	}

	measure := func(name, target string) targetResult {
		durations := make([]time.Duration, samples)
		var wg sync.WaitGroup
		start := time.Now()
		next := make(chan int, samples)
		for i := 0; i < samples; i++ {
			next <- i
		}
		close(next)

		for worker := 0; worker < concurrency; worker++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for index := range next {
					durations[index] = do(target)
				}
			}()
		}
		wg.Wait()
		elapsed := time.Since(start)

		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		percentile := func(p float64) time.Duration {
			index := int(float64(len(durations)) * p)
			if index >= len(durations) {
				index = len(durations) - 1
			}
			return durations[index]
		}

		return targetResult{
			name:   name,
			rps:    float64(samples) / elapsed.Seconds(),
			mean:   time.Duration(int64(elapsed) / int64(samples)),
			p50:    percentile(0.50),
			p90:    percentile(0.90),
			p95:    percentile(0.95),
			p99:    percentile(0.99),
			max:    durations[len(durations)-1],
			coarse: durations[0] == 0 && durations[len(durations)/2] == 0,
		}
	}

	results := []targetResult{
		measure("static", "/static"),
		measure("dynamic", "/usuarios/12345"),
	}

	for _, r := range results {
		t.Logf("%s: n=%d c=%d rps=%.0f mean=%s p50=%s p90=%s p95=%s p99=%s max=%s",
			r.name, samples, concurrency, r.rps, micros(r.mean),
			micros(r.p50), micros(r.p90), micros(r.p95), micros(r.p99), micros(r.max))
		if r.coarse {
			t.Logf("%s: relógio do SO com resolução grosseira nesta máquina; use mean e p95+ como referência", r.name)
		}
	}
}

func envInt(name string, fallback int) int {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return value
}

func micros(d time.Duration) string {
	if d < time.Millisecond {
		return strconv.FormatFloat(float64(d.Nanoseconds())/1000, 'f', 1, 64) + "µs"
	}
	return strconv.FormatFloat(float64(d.Microseconds())/1000, 'f', 2, 64) + "ms"
}
