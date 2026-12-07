# Resultados de Benchmark — GoFastAPI

Ambiente:
- OS: Windows, goos: windows, goarch: amd64
- CPU: 13th Gen Intel(R) Core(TM) i5-1334U
- Go: 1.26.11
- `GOMAXPROCS` padrão (12) para os benchmarks de transporte; `GOMAXPROCS=1` no A/B in-process

Comando: `go test -run='^$' -bench='Benchmark' -benchmem -benchtime=500ms -count=3 .`

## Benchmarks atuais

| Benchmark | ns/op (mediana) | B/op | allocs/op |
|-----------|-----------------|------|-----------|
| BenchmarkHTTPNetHTTP (TCP loopback) | 61,425 | 4,963 | 62 |
| BenchmarkHTTPStatic | 62,224 | 5,231 | 65 |
| BenchmarkHTTPDynamic | 109,815 | 5,270 | 65 |
| BenchmarkHTTPParallel | 24,108 | 5,390 | 64 |
| BenchmarkHTTPMiddlewareChain | 122,195 | 7,925 | 97 |
| BenchmarkServeStatic | 579.3 | 296 | 5 |
| BenchmarkServeDynamic | 712.1 | 328 | 6 |
| BenchmarkServeJSON | 2,548 | 832 | 20 |
| BenchmarkServeQueryParams | 4,126 | 1,368 | 33 |
| BenchmarkServeJSONBody | 4,269 | 1,657 | 26 |
| BenchmarkDI_Singleton | 219.1 | 32 | 1 |
| BenchmarkDI_Request | 166.2 | 32 | 1 |
| BenchmarkDI_Transient | 393.1 | 80 | 3 |
| BenchmarkRouterGroup | 118,080 | 5,280 | 65 |
| BenchmarkQueryStdlibParse | 641.1 | 464 | 6 |
| BenchmarkQueryFastLookupOneField | 6.2 | 0 | 0 |
| BenchmarkQueryFastLookupFourFields | 20.3 | 0 | 0 |

Os benchmarks `BenchmarkHTTP*` incluem o custo de cliente e servidor `net/http`; os `BenchmarkServe*` medem apenas o framework com um `ResponseWriter` nulo.

## A/B do hot path (Fase 5)

Mesmo harness, `GOMAXPROCS=1`, `-benchtime=500ms -count=5`. "Antes" reverte apenas as otimizações de hot path.

| Cenário in-process | Antes B/op | Depois B/op | Antes allocs | Depois allocs |
|--------------------|-----------:|------------:|-------------:|--------------:|
| Rota estática | 248 | 296 | 5 | 5 |
| Rota dinâmica | 1,032 | 328 | 11 | 6 |
| Query params (struct) | 2,936 | 1,368 | 53 | 33 |
| Corpo JSON (struct) | 1,608 | 1,656 | 26 | 26 |

Latência TCP em loopback (teste opt-in `GOFAST_BENCH_LATENCY=1`):

| Cenário | Resultado |
|---------|-----------|
| Estática, concorrência 1 | ~16 mil req/s, média 63 µs |
| Dinâmica, concorrência 1 | ~16 mil req/s, média 62 µs |
| Dinâmica, concorrência 8 | ~56–59 mil req/s, média 17 µs |

O relógio do SO nesta máquina tem resolução grosseira: o teste reporta a média como métrica confiável e avisa quando p50/p90 ficam quantizados.

## Observações

- **Alocações são a evidência principal**: são determinísticas; `ns/op` oscila com turbo/power state.
- **Rota estática vs dinâmica**: após as otimizações, a rota dinâmica custa 328 B/6 allocs contra 296 B/5 allocs da estática.
- **Query binding**: uma varredura cacheada por requisição evita reparsear `URL.Query()` para cada campo; o lookup isolado cai para 0 alocações.
- **JSON body**: o custo é dominado por `encoding/json`; o harness recria o reader do corpo a cada iteração (2 alocações) para manter o benchmark honesto.
- **DI**: Singleton e Request resolvem em 1 alocação; Transient cria instância nova (3 alocações).
- **Middleware chain**: ~122 µs/op no transporte TCP com 5 middlewares (Recovery, RequestID, CORS, Compression, Timeout).

Esses valores são o baseline para detecção de regressão em releases futuras. Regressões de alocação são tratadas como sinal mais forte que variações de `ns/op`.

## Carga TCP real (Fase 7)

Gerador `loadtest/` contra o alvo `loadtest/benchserver` (sem access log e sem métricas), aquecimento de 2 s e 10 s de medição:

| Cenário | Concorrência | req/s | p50 | p95 | p99 | Erros |
|---------|-------------:|------:|----:|----:|----:|------:|
| `GET /` | 64 | 54.021 | 0,58 ms | 4,42 ms | 7,21 ms | 0 |
| `GET /items/42?limit=50&q=abc` | 64 | 40.395 | 0,81 ms | 5,94 ms | 9,38 ms | 0 |
| `POST /items` (JSON) | 32 | 35.597 | 0,56 ms | 3,13 ms | 5,12 ms | 0 |
| `GET /` (saturação) | 256 | 46.466 | 2,60 ms | 22,24 ms | 36,97 ms | 0 |
| `GET /` (saturação) | 512 | 47.774 | 6,47 ms | 39,34 ms | 64,16 ms | 0 |

Ambiente: Windows 11, Intel Core i5-1334U (12 threads), Go 1.26.11, `GOMAXPROCS` padrão, loopback TCP. O throughput satura em ~47–54 mil req/s; acima disso a latência cresce sem erros. O servidor de exemplo com access log e métricas ativos entrega ~5 mil req/s nas mesmas condições — o logging por requisição domina o custo. RSS do alvo após a bateria: ~55 MB (working set).

O CI compara `allocs/op` (estrito) e `B/op` (tolerância de 10%) com `testdata/benchmarks/baseline.json` via `internal/benchcheck`.
