# Evolução arquitetural: camada de cache nativa

> **Status:** proposta de evolução (documento apenas). Nenhum código de framework
> foi alterado nesta fase. O comportamento atual permanece inalterado.
>
> **Escopo:** análise da arquitetura atual, inventário completo do Cashews,
> matriz de paridade, arquitetura nativa proposta, roadmap em 4 fases e backlog
> técnico detalhado.
>
> **Fontes consultadas:**
> - Código-fonte real do GoFastAPI (este repositório, `HEAD` local).
> - Código-fonte real do Cashews: `https://github.com/Krukov/cashews`,
>   branch `master`, commit
>   `5790733d7a260d16d34bf45b6e659c9441e5effb` (2026-11-28).
> - Documentação do Cashews (`Readme.md` do mesmo commit).

---

## 1. Esclarecimento importante: Go, não Python

O pedido original menciona "FastAPI/Uvicorn". O GoFastAPI **é um framework Go**,
não um projeto Python. As referências a FastAPI e Uvicorn neste repositório são
de **paridade conceitual de API e de operação**, não de integração de runtime:

| Termo no pedido | O que significa neste projeto |
| --- | --- |
| FastAPI | Paridade de ergonomia: rotas declarativas, `Context`, DI, OpenAPI, validação, middlewares. |
| Uvicorn | Paridade operacional: `ServerConfig` em `server.go`, supervisor multiprocesso em `supervisor.go`, graceful shutdown, workers. |
| Cashews + FastAPI | O Cashews tem `contrib/fastapi.py` e `contrib/_starlette.py`. No GoFastAPI isso vira **middleware HTTP + opções de rota**, não um sidecar Python. |

Consequências diretas:

1. **Não** haverá dependência de Python, asyncio, `redis-py`, `pickle` ou `dill`.
2. Recursos do Cashews que dependem de `pickle` (serialização de objetos
   arbitrários) **não devem ser portados**. Em Go, o equivalente seguro é
   `encoding/json` (padrão) e `encoding/gob` (opt-in, tipos Go registrados).
3. Recursos que dependem de semântica de decorator Python são traduzidos para
   **wrappers tipados em Go** (`GetOrLoad`, `Early`, `Soft`, `Failover`) e/ou
   **middlewares HTTP**.
4. O Cashews é uma referência de **comportamento e cobertura de features**, não
   um alvo de compatibilidade binária.

---

## 2. Arquitetura atual do GoFastAPI

### 2.1 Visão de componentes

| Camada | Arquivos | Responsabilidade |
| --- | --- | --- |
| Aplicação / runtime | `app.go`, `server.go`, `server_runtime.go`, `supervisor.go`, `cli.go` | Ciclo de vida, opções, servidor, workers, shutdown. |
| Roteamento | `router.go`, `openapi_ops.go`, `openapi_schema.go` | Trie/estática, grupos, mounts, `HandlerPlan`, OpenAPI. |
| Contexto / binding | `context.go`, `params.go`, `binding.go`, `reflect_helpers.go` | Query, path, headers, cookies, JSON, formulários, uploads. |
| Injeção de dependência | `di.go`, `context.go` | Escopos singleton/request/transient, `Resolve`, cleanup. |
| Respostas | `response.go`, `streaming.go`, `websocket.go` | JSON, HTML, texto, streaming/SSE, WebSocket. |
| Segurança | `security.go`, `jwt.go`, `oauth2.go`, `oidc.go`, `oidc_consent.go`, `oidc_registration.go`, `session.go`, `shared_oidc.go`, `shared_store.go` | JWT, OAuth2/OIDC, consentimento, sessão AES-GCM. |
| Estado compartilhado | `sharedstate/store.go`, `sharedstate/redis.go` | KV com TTL, `MemoryStore`, `RedisStore` (RESP mínimo). |
| Observabilidade | `observability/*`, `otel.go`, `otlp.go`, `telemetry.go`, `instrumentation.go`, `pprof.go` | Métricas, tracing, OTLP, pprof. |
| Middleware | `middleware/*`, `middleware_root.go`, `ratelimit_shared.go` | CORS, compressão, limites, proxy, rate limit, recovery. |
| Tarefas pós-resposta | `background.go` | Tarefas in-process (sem durabilidade). |
| Testes | `testclient*.go`, `testing/testing.go` | Cliente HTTP/WS/SSE e helpers. |

### 2.2 Pontos de extensão reais (verificados no código)

- `type Option func(*App)` (`app.go:139`) e `func New(opts ...Option) *App`
  (`app.go:183`).
- `func (a *App) Use(mw ...Middleware)` (`app.go:302`) e
  `type Middleware func(http.Handler) http.Handler` (`app.go:1317`).
- `func (a *App) Group(prefix string, opts ...GroupOption) *Router`
  (`app.go:350`).
- `func (a *App) Provide(provider any, opts ...ProvideOption)`
  (`app.go:355`), com `ScopeSingleton`, `ScopeRequest`, `ScopeTransient`.
- `func (a *App) OnStart(hook LifecycleHook)` / `OnStop`
  (`app.go:412`, `app.go:419`), `type LifecycleHook func(context.Context) error`
  (`app.go:1323`).
- `func (r *Router) AddRoute(method, path string, handler any, opts ...any)`
  (`router.go:327`) aceita `RouteOption` e `Middleware` por rota.
- `type Route` (`router.go:49`) guarda `compiledHandler routeHTTPHandler`,
  compilado no registro (`router.go:399`) e despachado em `executeRoute`
  (`router.go:1212`).
- `Context` expõe `State()`, `Session()`, `BackgroundTasks()`, `Resolve()`,
  `JSON()`, `SetHeader()`, `SetStatus()`, `Write()`, `WriteString()`.
- `sharedstate.Store` (`sharedstate/store.go:26`): `Get`, `Set`, `Delete`,
  `Take`, `Increment`. Só isso.
- `observability.Registry` (`observability/registry.go:131`): `Counter`,
  `Gauge`, `Histogram`, `Inc`, `Add`, `SetGauge`, `AddGauge`, `Observe`,
  `WritePrometheus`, `Handler`, `Snapshot`, `CounterValue`, `GaugeValue`,
  `HistogramSnapshot`; `MergeRegistries` em `observability/merge.go:40`.
- `OTLPExporter` (`otlp.go`): batching, retry, `FlushInterval` padrão 5s,
  `Shutdown`, exporta `/v1/traces` e `/v1/metrics`.
- `ServerConfig` (`server.go:17`): endereço, TLS/mTLS, HTTP/2/h2c, reload,
  workers, timeouts, limites.
- `HealthManager` (`health.go:33`): checkers e readiness.

### 2.3 O que já existe relacionado a cache (e o que **não** existe)

O repositório **não possui uma API geral de cache**. O que existe é:

1. **`Depends.UseCache`** (`app.go:1328`): cache de resolução de dependência no
   escopo da requisição (`Context.diCache`, `context.go:33`). Não é cache de
   aplicação, não tem TTL, não é compartilhado.
2. **`sharedstate.Store`**: KV de bytes com TTL, usado por OAuth2/OIDC e por
   `RateLimitWithStoreConfig` (`ratelimit_shared.go:55`).
3. **`Session`**: cookie AES-GCM stateless. Não é cache.
4. **Headers ad hoc**: `Cache-Control` aparece pontualmente em `oauth2.go`,
   `oidc.go`, `oidc_registration.go` e `router.go:1120`, sem middleware de
   resposta HTTP.
5. **Métricas**: `observability.Registry` já suporta contadores, gauges,
   histogramas e `Snapshot`/`Merge`, o que é suficiente para instrumentar cache.

Lacunas objetivas:

- Sem backend em memória com LRU/TTL para cache de aplicação.
- Sem codec (serialização) de valores.
- Sem `GetOrLoad`, stampede protection, early refresh, soft TTL, failover.
- Sem tags/invalidação por grupo.
- Sem `ETag`/`If-None-Match`/`Age`/`Vary`/`Clear-Site-Data` para respostas.
- `RedisStore` é um cliente RESP mínimo: **não** expõe `SCAN`, `SET`, `ZSET`,
  `PUBLISH`, `SUBSCRIBE`; só `GET`, `SET`, `DEL`, `GETDEL`/`EVAL` (via
  `Increment`) e `PING`.

> **Armadilha de nomenclatura:** `Depends.UseCache` **não** deve ser reutilizado
> como API de cache. Ele é específico do container DI por requisição.

---

## 3. Inventário completo do Cashews (fonte real)

Commit fixado: `5790733d7a260d16d34bf45b6e659c9441e5effb`.

### 3.1 Backends

| Backend | Arquivo | Comportamento observado | Limitações |
| --- | --- | --- | --- |
| Interface | `cashews/backends/interface.py` | `_BackendInterface` + `Backend`; `NOT_EXIST = -2`, `UNLIMITED = -1`; operações `get/set/delete/exists/scan/incr/expire/get_expire/clear/set_lock/unlock/is_locked/get_bits/incr_bits/slice_incr/set_add/...`. | Contrato Python/asyncio. |
| Memória | `cashews/backends/memory.py` | `OrderedDict` como LRU, TTL por item, `size` (padrão 1000), `check_interval` (padrão 1s), task periódica de remoção de expirados. | Processo único; `size` é limite de itens; não é sharded. |
| Redis | `cashews/backends/redis/backend.py` | Implementa todas as operações sobre Redis, incluindo scripts Lua `_UNLOCK` e `_INCR_SLICE`; `SafeRedis`, `SafePipeline`, cluster. | Depende de `redis.asyncio`, `BlockingConnectionPool`; operações de padrão fazem `SCAN`. |
| Cliente Redis | `cashews/backends/redis/client.py` | `Redis`, `RedisCluster`, wrappers `Safe*`. | Acoplado ao `redis-py`. |
| Client-side | `cashews/backends/redis/client_side.py` | Híbrido L1 memória + L2 Redis; invalidação por canal pub/sub. | Comentários no próprio arquivo listam contras: mensagens perdidas, apenas o primeiro `SET`, sem controle, requer Redis >= 6. |
| Diskcache | `cashews/backends/diskcache.py` | Backend em disco via `diskcache`. | Dependência externa; I/O local. |
| Transação | `cashews/backends/transaction.py` | `TransactionBackend`, `LockTransactionBackend`. | Semântica de lock por chave/global. |

### 3.2 Comandos e pipeline

`cashews/commands.py` define o enum `Command`:

```
GET, GET_MANY, GET_RAW, GET_MATCH, SET, SET_RAW, SET_MANY,
DELETE, DELETE_MANY, DELETE_MATCH, EXISTS/EXIST, SCAN, INCR,
EXPIRE, GET_EXPIRE, CLEAR, SET_LOCK, UNLOCK, IS_LOCKED,
GET_BITS, INCR_BITS, SLICE_INCR, SET_ADD, SET_REMOVE, SET_POP,
PING, GET_SIZE, GET_KEYS_COUNT
```

Conjuntos relevantes:
- `PATTERN_CMDS = {GET_MATCH, DELETE_MATCH, SCAN}`
- `RETRIEVE_CMDS = {GET, INCR, GET_MANY, GET_MATCH}`

`cashews/wrapper/wrapper.py` implementa um pipeline de middlewares
(`_middlewares`, `_with_middlewares`). Middlewares padrão: `auto_init` e
`validation._invalidate_middleware`.

### 3.3 Composição do wrapper

`cashews/wrapper/__init__.py:23`:

```python
class Cache(TransactionWrapper, ControlWrapper, CallbackWrapper,
            CommandsTagsWrapper, DecoratorsWrapper, _BackendInterface):
```

Componentes:

| Componente | Arquivo | Função |
| --- | --- | --- |
| `CommandsWrapper` | `wrapper/commands.py` | API tipada de comandos, conversão de TTL. |
| `DecoratorsWrapper` | `wrapper/decorators.py` | Fábrica dos decorators (`cache`, `early`, `soft`, `failover`, `hit`, `locked`, `rate_limit`, `circuit_breaker`, `bloom`). |
| `CommandsTagsWrapper` | `wrapper/tags.py` | Registro de tags, indexação e `delete_tags`. |
| `CallbackWrapper` | `wrapper/callback.py` | Callbacks por operação. |
| `ControlWrapper` | `wrapper/disable_control.py` | Desabilita comandos por prefixo. |
| `TransactionWrapper` | `wrapper/transaction.py` | `TransactionMode.FAST/LOCKED/SERIALIZABLE`. |
| `auto_init` | `wrapper/auto_init.py` | Inicialização lazy do backend com lock. |
| `backend_settings` | `wrapper/backend_settings.py` | URIs `mem://`, `redis://`, `disk://`, `register_backend`, `client_side=True`. |

### 3.4 Estratégias (decorators)

| Estratégia | Arquivo | Semântica | Parâmetros relevantes |
| --- | --- | --- | --- |
| `cache` | `decorators/cache/simple.py` | GET → miss → executa → condição → SET com TTL/tags. | `ttl`, `key`, `condition`, `prefix`, `tags`. |
| `early` | `decorators/cache/early.py` | Serve cache e recalcula em background antes de expirar. | `ttl`, `early_ttl`, `background`, lock interno (`:lock`). |
| `soft` | `decorators/cache/soft.py` | Serve valor "soft-expired" e tenta atualizar; fallback em exceção. | `soft_ttl`, `exceptions`. |
| `failover` | `decorators/cache/fail.py` | Em exceção, serve cache antigo/stale. | `exceptions`, TTL. |
| `hit` | `decorators/cache/hit.py` | Invalida após N hits; `update_after`. | `cache_hits`, `update_after`, `background`. |
| `iterator` | `decorators/cache/iterator.py` | Cacheia iteradores assíncronos por chunk. | `ttl`, `condition`. |
| `locked` / `thunder_protection` | `decorators/locked.py` | Lock distribuído / singleflight contra stampede. | `key`, `ttl`, `wait`, `check_interval`. |
| `rate_limit` | `decorators/rate.py` | Janela fixa via `INCR`. | `limit`, `period`, `action`. |
| `slice_rate_limit` | `decorators/rate_slide.py` | Janela deslizante via sorted set e Lua `_INCR_SLICE`. | `limit`, `period`. |
| `circuit_breaker` | `decorators/circuit_breaker.py` | Abre após taxa de erro; half-open. | `errors_rate`, `period`, `ttl`, `half_open_ttl`, `min_calls`. |
| `bloom` / `dual_bloom` | `decorators/bloom.py` | Filtro Bloom sobre bits; reduz misses. | `capacity`, `false_positives`, `check_false_positives`. |

Condições de cache (`cashews/cache_condition.py`):
`NOT_NONE`/`"skip_none"`, `"all"/"any"/None`, `only_exceptions`,
`with_exceptions`, `get_cache_condition`.

### 3.5 Chaves, templates e contexto

| Recurso | Arquivo | Detalhe |
| --- | --- | --- |
| Geração de chave | `key.py` | `get_cache_key`, `get_cache_key_template`, `noself`; prefixo padrão módulo+função; defaults de kwargs. |
| Formatação | `formatter.py` | `{param}`, `{param:hash}`, `{param:path}`, `{param:repr}`, `{param:lower}`, etc.; `template_to_re_pattern`; escape de caracteres. |
| Contexto de template | `key_context.py` | `context(**values)` via `ContextVar`, notação `@`, `register`. |
| TTL | `ttl.py` | `int`, `float`, `str` (`"2h5m"`), `timedelta`, callable; `_ttl_from_str`. |

### 3.6 Serialização, compressão e assinatura

| Recurso | Arquivo | Detalhe |
| --- | --- | --- |
| Serializer | `serialize.py` | Pickler + compressor + assinatura opcional; `DEFAULT_SERIALIZER`; `simple_sign`, HMAC (`hmac.new`), xxhash opcional. |
| Picklers | `picklers.py` | `pickle` (padrão), `dill`, `sqlalchemy` serializer. **Inseguro para dados não confiáveis.** |
| Compressores | `compresors.py` | `null`, `gzip`, `zlib`. |

### 3.7 Tags e invalidação

| Recurso | Arquivo | Detalhe |
| --- | --- | --- |
| Registro de tags | `wrapper/tags.py` | `TagsRegistry.register_tag`, `get_key_tags`, padrões via regex. |
| Invalidação por tag | `wrapper/tags.py` | `delete_tags`; Redis usa `SET` para índice. |
| Invalidação declarativa | `validation.py` | Decorator `invalidate` com `args_map` e `defaults`. |
| Invalidação contextual | `validation.py` | `invalidate_further()` (context manager). |
| Custo | `Readme.md` linhas 792-796 | Pattern/SCAN em Redis varre o banco; tags evitam isso, mas exigem backend de tags. |

### 3.8 Locks, transações e callbacks

| Recurso | Arquivo | Detalhe |
| --- | --- | --- |
| Lock | `backends/redis/backend.py` | `SET NX` + Lua `_UNLOCK` com comparação de token. |
| Transações | `wrapper/transaction.py` | `FAST` (perde updates), `LOCKED` (lock por chave), `SERIALIZABLE` (lock global); `transaction_timeout` padrão 10s. |
| Callbacks | `wrapper/callback.py` | Executa callbacks após operações; chave `key` ou `pattern`. |
| Desabilitar comandos | `wrapper/disable_control.py` | `disable(*cmds, prefix=...)`. |

### 3.9 Integrações

| Integração | Arquivo | Recurso |
| --- | --- | --- |
| FastAPI/Starlette | `contrib/fastapi.py`, `contrib/_starlette.py` | `CacheDeleteMiddleware` (`Clear-Site-Data`), `CacheEtagMiddleware` (`ETag`, `If-None-Match`, `Age`), `CacheRequestControlMiddleware` (`Cache-Control: no-cache`/`no-store` via `ContextVar`), `cache_control_ttl(default=...)`. |
| Prometheus | `contrib/prometheus.py` | Histograma `cashews_operations_latency_seconds{operation,backend_class,tag}`; contador `cashews_get_operation{result,backend_class,tag}`. |

### 3.10 Erros

`cashews/exceptions.py`:
`CacheError`, `BackendNotAvailableError`, `NotConfiguredError`,
`UnsupportedPicklerError`, `UnsupportedDigestmod`,
`UnsupportedCompressorError`, `DecompressionError`, `UnSecureDataError`,
`SignIsMissingError`, `WrongKeyError`, `TagNotRegisteredError`, `LockedError`,
`CacheBackendInteractionError`, `CircuitBreakerOpen`, `RateLimitError`.

### 3.11 Limitações do Cashews que **não** devem ser copiadas

1. **Pickle/dill**: execução de código arbitrário na desserialização. Em Go,
   usar JSON (padrão) ou gob com tipos registrados explicitamente.
2. **Pattern/SCAN em produção**: `GET_MATCH`/`DELETE_MATCH`/`SCAN` varrem o
   keyspace. O próprio `Readme.md` alerta. Preferir tags e índices explícitos.
3. **Client-side cache**: invalidação best-effort; mensagens podem ser perdidas.
   Se implementado, documentar como L1 com TTL curto e tolerância a staleness.
4. **Assinatura simples** (`simple_sign = sum(secret) + sum(value)`): não é
   criptográfica. Em Go, usar HMAC-SHA256 ou não assinar.
5. **Acoplamento a `redis-py`**: o GoFastAPI deve manter cliente RESP próprio.
6. **Semântica de decorator**: não traduzir 1:1; usar wrappers tipados.

---

## 4. Arquitetura nativa proposta

### 4.1 Princípios

1. **Sem dependências externas novas** (preferir stdlib; `golang.org/x/net` já é
   usado apenas para HTTP/2).
2. **Camadas explícitas**: `Backend` (bytes) → `Codec` (tipos) → `Cache`
   (fachada tipada) → `Strategy` (políticas) → `HTTP` (middleware).
3. **Compatibilidade retroativa**: `sharedstate.Store` e
   `RateLimitWithStoreConfig` permanecem intactos.
4. **Segurança por padrão**: JSON, sem desserialização arbitrária, sem
   `unsafe`, chaves com namespace e versão.
5. **Opt-in**: cache desabilitado por padrão; sem mudança no hot path atual.
6. **Observável**: métricas integradas ao `observability.Registry` existente.
7. **Multi-worker consciente**: memória é por processo; Redis é o caminho para
   estado compartilhado.

### 4.2 Diagrama de camadas

```
┌──────────────────────────────────────────────────────────────┐
│ Aplicação: App.Option / Router / Middleware / RouteOption    │
└───────────────┬──────────────────────────────────────────────┘
                │
┌───────────────▼──────────────────────────────────────────────┐
│ HTTP: CacheResponse (ETag, If-None-Match, Age, Vary,         │
│       Cache-Control, Clear-Site-Data)                        │
└───────────────┬──────────────────────────────────────────────┘
                │
┌───────────────▼──────────────────────────────────────────────┐
│ Strategy: GetOrLoad, Early, Soft, Failover, Hit, Locked,     │
│           Bloom, CircuitBreaker, RateLimit                   │
└───────────────┬──────────────────────────────────────────────┘
                │
┌───────────────▼──────────────────────────────────────────────┐
│ Cache[T]: fachada tipada + codec + key builder + métricas    │
└───────────────┬──────────────────────────────────────────────┘
                │
┌───────────────▼──────────────────────────────────────────────┐
│ Backend: Memory (LRU+TTL) | Redis (RESP) | Disk (opcional)   │
│ Opcionais: Tagger, Scanner, Locker, Counter, SetOps          │
└──────────────────────────────────────────────────────────────┘
```

### 4.3 Interfaces propostas

#### Backend de bytes

```go
// Package cache define a camada de cache nativa do GoFastAPI.
package cache

import (
    "context"
    "errors"
    "time"
)

var (
    ErrNotFound = errors.New("cache: key not found")
    ErrClosed   = errors.New("cache: closed")
)

// Backend é o contrato mínimo de armazenamento. Implementações devem ser
// seguras para uso concorrente. TTL <= 0 significa "sem expiração".
type Backend interface {
    Get(ctx context.Context, key string) ([]byte, error) // ErrNotFound
    Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
    Delete(ctx context.Context, key string) error
    Exists(ctx context.Context, key string) (bool, error)
    Expire(ctx context.Context, key string, ttl time.Duration) error
    TTL(ctx context.Context, key string) (time.Duration, error)
    Clear(ctx context.Context) error
    Close() error
}
```

Capacidades opcionais (type assertions, sem inflar a interface base):

```go
type MultiDeleter interface {
    DeleteMany(ctx context.Context, keys ...string) error
}

type Scanner interface {
    // Scan itera chaves por cursor; nunca use em hot path sem limite.
    Scan(ctx context.Context, cursor uint64, match string, count int) ([]string, uint64, error)
}

type Tagger interface {
    AddTags(ctx context.Context, key string, tags ...string) error
    DeleteTags(ctx context.Context, tags ...string) error
    Tags(ctx context.Context, key string) ([]string, error)
}

type Locker interface {
    // TryLock adquire um lock com token; retorna false se ocupado.
    TryLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error)
    // Unlock só remove se o token coincidir (compare-and-delete atômico).
    Unlock(ctx context.Context, key, token string) error
}

type Counter interface {
    Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
    SlidingIncrement(ctx context.Context, key string, limit int64, window time.Duration) (int64, error)
}
```

#### Codec

```go
// Codec converte valores tipados em bytes. O padrão é JSON.
type Codec interface {
    Marshal(v any) ([]byte, error)
    Unmarshal(data []byte, v any) error
    Name() string // "json", "gob", ...
}

// JSONCodec usa encoding/json. É o padrão seguro.
type JSONCodec struct{}

func (JSONCodec) Name() string { return "json" }
func (JSONCodec) Marshal(v any) ([]byte, error)   { return json.Marshal(v) }
func (JSONCodec) Unmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
```

`GobCodec` é opt-in e exige `gob.Register` explícito para tipos de interface.

#### Fachada tipada

```go
// Cache é a fachada tipada. T é o tipo de valor esperado.
type Cache[T any] struct {
    backend Backend
    codec   Codec
    prefix  string
    metrics *Metrics
}

func New[T any](b Backend, opts ...Option) *Cache[T]

func (c *Cache[T]) Get(ctx context.Context, key string) (T, bool, error)
func (c *Cache[T]) Set(ctx context.Context, key string, v T, ttl time.Duration) error
func (c *Cache[T]) Delete(ctx context.Context, keys ...string) error
func (c *Cache[T]) GetOrLoad(
    ctx context.Context,
    key string,
    ttl time.Duration,
    load func(context.Context) (T, error),
    opts ...LoadOption,
) (T, error)
```

Alternativa sem generics para valores heterogêneos (mapa de caches por tipo) é
possível, mas generics dão segurança de tipo em tempo de compilação. Para
respostas HTTP, usar `Cache[[]byte]` ou `Cache[cache.Record]`.

#### Builder de chaves

```go
// KeyBuilder evita concatenação manual e colisões.
type KeyBuilder struct {
    prefix  string
    version string
}

func (k KeyBuilder) Key(parts ...string) string
func (k KeyBuilder) Keyf(template string, args ...any) string
// Hash substitui partes longas por SHA-256 truncado.
func Hash(s string) string
```

Formato recomendado: `{prefix}:v{version}:{hash?}:{parts...}`.

Exemplos:
```go
keys := cache.NewKeyBuilder("app", "v1")
k := keys.Key("user", strconv.Itoa(id))       // app:v1:user:42
k2 := keys.Keyf("page:{n}", 3)                 // app:v1:page:3
```

#### TTL

```go
// ParseTTL aceita "2h5m", "30s", "1d" para paridade conceitual com Cashews.
func ParseTTL(s string) (time.Duration, error)
```

O tipo canônico é `time.Duration`. Strings são apenas açúcar de configuração.

### 4.4 Estratégias (wrappers)

```go
// GetOrLoad com singleflight in-process e opção distribuída.
type LoadOption func(*loadConfig)

func WithSingleflight() LoadOption
func WithDistributedLock(l Locker, ttl time.Duration) LoadOption
func WithFailover(ttl time.Duration) LoadOption
func WithSoftTTL(soft time.Duration) LoadOption
func WithEarlyRefresh(early time.Duration) LoadOption
```

Semântica:

| Estratégia | Comportamento | Equivalente Cashews |
| --- | --- | --- |
| `GetOrLoad` | Get → miss → singleflight → load → Set. | `cache` |
| `WithFailover` | Em erro de `load`, serve último valor (stale) se existir. | `failover` |
| `WithSoftTTL` | Valor servido após `soft` até expirar; atualização em background. | `soft` |
| `WithEarlyRefresh` | Recalcula em background a partir de `ttl-early`. | `early` |
| `WithSingleflight` | Uma execução por chave no processo. | `locked` (parte local) |
| `WithDistributedLock` | `SET NX PX` + unlock por token. | `locked` (parte distribuída) |
| `Hit` | Contador de hits invalida após N. | `hit` |
| `Bloom` | Filtro Bloom antes do backend. | `bloom` |
| `CircuitBreaker` | Abre após taxa de erro. | `circuit_breaker` |

### 4.5 Backends propostos

#### Memória (P0)

- `map[string]entry` + `container/list` para LRU.
- TTL por item (`expiresAt`), janela de limpeza (`janitor`) configurável.
- `MaxItems` e `MaxBytes` opcionais.
- `now func() time.Time` injetável para testes determinísticos.
- `Clear`, `Close` idempotentes.
- Sem lock global em leitura? Usar `sync.RWMutex`; para alta concorrência,
  shards por hash (ex.: 16 shards) — decidir na Fase 15.

#### Redis (P0/P1)

- Evoluir o cliente RESP atual (`sharedstate/redis.go`) ou criar
  `cache/redis` com um cliente interno reutilizável.
- Comandos necessários por fase:
  - P0: `GET`, `SET` (PX), `DEL`, `EXISTS`, `PEXPIRE`, `PTTL`, `PING`.
  - P1: `SADD`, `SMEMBERS`, `SREM`, `SET NX PX`, `EVAL` (unlock).
  - P2: `ZADD`, `ZREMRANGEBYSCORE`, `ZCOUNT` (sliding window),
    `SCAN` (explícito e limitado), `PUBLISH`/`SUBSCRIBE` (L1/L2).
- Pool, TLS, AUTH, `SELECT`, `KeyPrefix` já existem em `sharedstate`.
- **Decisão:** não alterar a interface `sharedstate.Store`; adicionar um
  cliente estendido separado para cache (ver §9, D2).

#### Disco (P2, opcional)

- `os` + arquivo append-only ou um diretório com um arquivo por chave.
- Evitar dependência externa. Não é prioridade.

### 4.6 Integração com a aplicação

```go
// Opções de aplicação propostas (não implementadas nesta fase).
func WithCache(b cache.Backend, opts ...cache.Option) Option
func WithCacheMetrics(reg *observability.Registry) Option
func WithResponseCache(cfg ResponseCacheConfig) Option
```

Uso em handler:

```go
app := gofast.New(gofast.WithCache(memcache.New(memcache.Config{
    MaxItems: 10_000,
    Janitor:  time.Minute,
})))

users := cache.New[User](app.Cache(), cache.WithPrefix("users", "v1"))

app.GET("/users/{id}", func(ctx *gofast.Context) (any, error) {
    id := ctx.Param("id")
    u, err := users.GetOrLoad(ctx.Context(), users.Key(id), 5*time.Minute,
        func(ctx context.Context) (User, error) {
            return repo.Find(ctx, id)
        },
        cache.WithSingleflight(),
    )
    if err != nil {
        return nil, err
    }
    return u, nil
})
```

Middleware de resposta HTTP (P1/P2):

```go
app.Use(gofast.CacheResponse(gofast.ResponseCacheConfig{
    Cache:  httpCache,          // cache.Backend
    TTL:    30 * time.Second,
    Vary:   []string{"Accept-Encoding", "Authorization"},
    Methods: []string{"GET", "HEAD"},
    KeyFunc: func(ctx *gofast.Context) string {
        return ctx.Request().URL.RequestURI()
    },
}))
```

Comportamento:
- Só cacheia `GET`/`HEAD` com status cacheável (200, 203, 204, 300, 301, 404,
  410 — configurável).
- Respeita `Cache-Control: no-store`/`no-cache` e `Authorization` por padrão.
- Gera `ETag` forte (SHA-256 do corpo) e responde `304` a `If-None-Match`.
- Emite `Age` e `Vary`.
- `CacheDeleteMiddleware` equivalente: `Clear-Site-Data` em logout.
- Não cacheia streaming/SSE/WebSocket.

### 4.7 Integração com DI e contexto

```go
// Registrar o cache como singleton e resolver no handler.
app.Provide(func() *cache.Cache[User] {
    return cache.New[User](app.Cache(), cache.WithPrefix("users", "v1"))
}, gofast.Singleton())
```

```go
app.GET("/me", func(ctx *gofast.Context, users *cache.Cache[User]) (any, error) {
    // ...
})
```

`Context` pode ganhar `func (c *Context) Cache() cache.Backend` (P1), mas isso
não deve acoplar o pacote raiz ao pacote `cache` de forma circular. Alternativa:
um campo opcional em `App` e um helper em `cache` que resolve via DI.

### 4.8 Métricas

Nomes propostos (Prometheus/OTLP):

```
cache_operations_total{op="get|set|delete|load", backend="memory|redis", result="hit|miss|error"}
cache_operation_duration_seconds{op, backend}
cache_items{backend}            # gauge, quando suportado
cache_evictions_total{backend, reason="ttl|lru|size"}
cache_stampede_suppressed_total{backend}
```

Integração:
- `cache.Metrics` recebe `*observability.Registry` e registra as famílias uma vez.
- `Registry.Snapshot()`/`MergeRegistries` já permitem agregação multi-worker.
- Evitar labels de alta cardinalidade (nunca usar a chave crua).

### 4.9 Segurança

- **Nunca** desserializar `gob`/JSON em tipos controlados pelo usuário sem
  validação.
- Namespace e versão na chave para permitir invalidação em deploy.
- Opção de assinatura HMAC-SHA256 (`WithSigningKey`) apenas para integridade,
  nunca para autorização.
- Limite de tamanho por valor (ex.: `MaxValueBytes`) para evitar abuso.
- TLS obrigatório para Redis remoto; `KeyPrefix` para isolar aplicações.
- Não cachear respostas com `Set-Cookie`, `Authorization` ou dados por usuário
  sem `Vary`/chave explícita.

---

## 5. Matriz de paridade

Legenda de prioridade: **P0** = base indispensável; **P1** = paridade
relevante; **P2** = avançado/opcional.

| Recurso Cashews | Evidência (arquivo) | GoFastAPI hoje | Proposta | Fase | Prioridade |
| --- | --- | --- | --- | --- | --- |
| Backend memória LRU+TTL | `backends/memory.py` | Ausente | `cache/memory` com LRU, TTL, janitor, limites | 15 | P0 |
| Backend Redis | `backends/redis/backend.py` | Só KV mínimo (`sharedstate`) | `cache/redis` com comandos por fase | 15 | P0 |
| Backend disco | `backends/diskcache.py` | Ausente | Opcional, sem dependência externa | 18 | P2 |
| Client-side L1+L2 | `backends/redis/client_side.py` | Ausente | L1 memória + invalidação pub/sub | 18 | P2 |
| `cache` (get/set/ttl) | `decorators/cache/simple.py` | Ausente | `Cache.Get/Set` + `GetOrLoad` | 15 | P0 |
| TTL string/int/duration | `ttl.py` | `time.Duration` apenas | `ParseTTL` | 15 | P0 |
| Chaves/templates | `key.py`, `formatter.py` | Ausente | `KeyBuilder`, `Keyf`, `Hash` | 15 | P0 |
| Codec/serialização | `serialize.py`, `picklers.py` | Ausente | `Codec` JSON padrão, gob opt-in | 15 | P0 |
| Compressão | `compresors.py` | Ausente | `WithCompression` (gzip/zlib) opcional | 16 | P1 |
| Assinatura | `serialize.py` | Ausente | HMAC-SHA256 opt-in | 17 | P2 |
| Tags/invalidação | `wrapper/tags.py`, `validation.py` | Ausente | `Tagger` + `DeleteTags` | 16 | P1 |
| Invalidação por contexto | `validation.py` | Ausente | Helper `InvalidateAfter` | 16 | P1 |
| `failover` | `decorators/cache/fail.py` | Ausente | `WithFailover` | 16 | P1 |
| `soft` | `decorators/cache/soft.py` | Ausente | `WithSoftTTL` | 16 | P1 |
| `early` | `decorators/cache/early.py` | Ausente | `WithEarlyRefresh` | 16 | P1 |
| `hit` | `decorators/cache/hit.py` | Ausente | `Hit` wrapper | 17 | P1 |
| `locked`/stampede | `decorators/locked.py` | Ausente | Singleflight + lock distribuído | 16 | P1 |
| `rate_limit` fixo | `decorators/rate.py` | `RateLimitWithStore` | Reutilizar; unificar API | 17 | P1 |
| `slice_rate_limit` | `decorators/rate_slide.py` | Ausente | Sliding window no Redis | 18 | P2 |
| `circuit_breaker` | `decorators/circuit_breaker.py` | Ausente | Middleware/wrapper genérico | 18 | P2 |
| `bloom`/`dual_bloom` | `decorators/bloom.py` | Ausente | Filtro Bloom em memória/Redis | 18 | P2 |
| `iterator` | `decorators/cache/iterator.py` | Ausente | Não prioritário (streaming) | 18 | P2 |
| Transações | `wrapper/transaction.py` | Ausente | Opcional; evitar no P0 | 18 | P2 |
| Callbacks | `wrapper/callback.py` | Ausente | Hook de métricas/log | 17 | P2 |
| Disable control | `wrapper/disable_control.py` | Ausente | `Cache.Disable(op...)` | 17 | P2 |
| Auto-init | `wrapper/auto_init.py` | Não aplicável | Inicialização explícita | — | — |
| URIs (`mem://`, `redis://`) | `wrapper/backend_settings.py` | Ausente | `cache.Open(uri)` opcional | 17 | P2 |
| ETag/If-None-Match | `contrib/fastapi.py` | Ausente | `CacheResponse` | 17 | P1 |
| `Cache-Control` request | `contrib/fastapi.py` | Headers ad hoc | Middleware de controle | 17 | P1 |
| `Clear-Site-Data` | `contrib/fastapi.py` | Ausente | `CacheDelete` middleware | 17 | P1 |
| Prometheus | `contrib/prometheus.py` | Registry próprio | `cache.Metrics` no Registry | 15 | P0 |
| OTLP | — (Cashews não tem) | Já existe | Reutilizar `/v1/metrics` | 15 | P0 |
| Assinatura simples | `serialize.py` | Ausente | **Não portar** (insegura) | — | — |
| Pickle/dill | `picklers.py` | — | **Não portar** (RCE) | — | — |
| Pattern/SCAN | `commands.py`, `Readme.md` | — | Apenas explícito/limitado | 18 | P2 |

---

## 6. Fichas técnicas P0/P1

### 6.1 CACHE-001 — Pacote `cache` e backend de memória (P0)

**Objetivo:** permitir cache local com TTL e LRU sem dependências.

**Entregáveis:**
- `cache/cache.go`: `Backend`, `ErrNotFound`, `ErrClosed`.
- `cache/memory/memory.go`: `New(Config)`, `Config{MaxItems, MaxBytes, Janitor}`.
- `cache/memory/memory_test.go`: TTL, LRU, concorrência, `Close`, `Clear`.
- Benchmarks: `Get`/`Set` paralelos.

**Critérios de aceite:**
- `go test -race ./cache/...` verde no CI Linux.
- `Get` concorrente não causa data race.
- Itens expirados não são retornados após o TTL (tolerância do janitor
  documentada).
- `Close` idempotente e sem panic.
- Zero dependências externas.

**Riscos:** contenção do `RWMutex`; mitigar com shards se o benchmark indicar.

### 6.2 CACHE-002 — Codec e chaves (P0)

**Objetivo:** serialização segura e chaves determinísticas.

**Entregáveis:**
- `cache/codec.go`: `Codec`, `JSONCodec`, `GobCodec` (opt-in).
- `cache/key.go`: `KeyBuilder`, `Keyf`, `Hash`, `ParseTTL`.
- Testes de colisão, escaping e TTL (`"2h5m"`, `"1d"`, inválido).

**Critérios de aceite:**
- JSON é o padrão.
- `GobCodec` exige tipos registrados e retorna erro claro caso contrário.
- `KeyBuilder` nunca produz chave vazia; prefixo/versão sempre presentes.
- `ParseTTL` rejeita unidades desconhecidas com erro.

### 6.3 CACHE-003 — Backend Redis (P0)

**Objetivo:** cache compartilhado entre workers/réplicas.

**Entregáveis:**
- `cache/redis/redis.go` com `Get/Set/Delete/Exists/Expire/TTL/Clear/Close`.
- Reuso de configuração (`Addr`, `Username`, `Password`, `DB`, `TLSConfig`,
  `DialTimeout`, `IOTimeout`, `PoolSize`, `KeyPrefix`).
- Testes com Redis real no CI (serviço) e `t.Skip` quando ausente.

**Critérios de aceite:**
- `SET` com `PX`; `TTL` via `PTTL`.
- `ErrNotFound` mapeado de resposta nula.
- `Close` fecha o pool sem vazar conexões.
- Falha de conexão retorna erro tipado, não panic.
- Nenhuma mudança em `sharedstate.Store`.

### 6.4 CACHE-004 — Fachada tipada e métricas (P0)

**Objetivo:** API ergonômica e observável.

**Entregáveis:**
- `cache.New[T]`, `Get`, `Set`, `Delete`, `GetOrLoad`.
- `cache.Metrics` integrado a `observability.Registry`.
- Registro único das famílias de métricas (evitar duplicação em `Merge`).
- Testes de hit/miss/erro e labels.

**Critérios de aceite:**
- `GetOrLoad` chama `load` exatamente uma vez por chave no processo com
  `WithSingleflight`.
- Métricas não usam a chave como label.
- `Registry.Snapshot()` reflete contadores/histogramas.

### 6.5 CACHE-010 — Tags e invalidação (P1)

**Objetivo:** invalidar grupos sem `SCAN`.

**Entregáveis:**
- `Tagger` no backend de memória (mapa tag→set) e Redis (`SADD`/`SMEMBERS`).
- `Cache.SetWithTags`, `Cache.DeleteTags`.
- Helper `InvalidateAfter(ctx, fn, tags...)`.

**Critérios de aceite:**
- `DeleteTags` remove apenas chaves associadas.
- Tags órfãs são limpas.
- Nenhum `SCAN` no caminho normal.
- Documentar custo de `SMEMBERS` em conjuntos grandes.

### 6.6 CACHE-011 — Stampede e locks (P1)

**Objetivo:** evitar thundering herd.

**Entregáveis:**
- Singleflight in-process (implementação nativa com `map` + `sync.Cond` ou
  `golang.org/x/sync/singleflight` — decidir; preferir nativo).
- `Locker` Redis com `SET NX PX` + Lua compare-and-delete.
- `WithDistributedLock`.
- Testes de concorrência e expiração de lock.

**Critérios de aceite:**
- N chamadas concorrentes para a mesma chave resultam em 1 `load` (singleflight)
  e no máximo 1 `load` entre processos (lock distribuído).
- Lock expira e não fica preso após crash.
- `Unlock` com token errado é no-op.

### 6.7 CACHE-012 — Estratégias de resiliência (P1)

**Objetivo:** paridade com `failover`, `soft`, `early`, `hit`.

**Entregáveis:**
- `WithFailover`, `WithSoftTTL`, `WithEarlyRefresh`, `Hit`.
- Actualização em background usando o `BackgroundTasks` existente ou goroutine
  controlada (documentar durabilidade).
- Testes com relógio injetável.

**Critérios de aceite:**
- `Failover` serve stale apenas em erro e dentro do TTL de failover.
- `SoftTTL` nunca serve valor além do TTL absoluto.
- `EarlyRefresh` dispara uma única atualização concorrente.
- `Hit` invalida após N hits exatos.

### 6.8 CACHE-020 — Cache HTTP de resposta (P1)

**Objetivo:** paridade com `contrib/fastapi.py`.

**Entregáveis:**
- `CacheResponse(ResponseCacheConfig)`.
- `ETag` forte, `If-None-Match` → `304`, `Age`, `Vary`, `Cache-Control`.
- `CacheDelete` (`Clear-Site-Data`).
- Exclusões: streaming, SSE, WebSocket, `Set-Cookie`, `Authorization` (config).
- Opção de rota `RouteOption{ResponseCache: ...}` (evolução futura).

**Critérios de aceite:**
- `GET` cacheado retorna `304` com `If-None-Match` correspondente.
- `no-store` do cliente impede leitura e escrita.
- `Vary` muda a chave.
- Respostas grandes/streaming não são bufferizadas.
- Testes E2E com `TestClient`.

---

## 7. Alternativas consideradas

| Alternativa | Prós | Contras | Decisão |
| --- | --- | --- | --- |
| **A. Dependência direta do Cashews** | Cobertura imediata. | Python; impossível em Go. | Rejeitada. |
| **B. Sidecar Python (Cashews via RPC)** | Reuso literal. | Latência, operação, nova stack, ponto de falha. | Rejeitada. |
| **C. Implementação nativa em Go (proposta)** | Zero dependências, tipos Go, integração real com `App`/DI/métricas. | Esforço de engenharia; paridade incremental. | **Escolhida.** |
| **D. Dependência de lib Go de cache (ex.: `ristretto`, `bigcache`)** | Performance comprovada. | Dependência externa, API não cobre estratégias/Redis/tags. | Rejeitada para o núcleo; pode inspirar benchmarks. |
| **E. Só `sharedstate.Store`** | Já existe. | Sem codec, LRU, estratégias, HTTP. | Insuficiente. |

**Justificativa da opção C:** mantém a filosofia atual (stdlib, poucas
dependências), permite evolução incremental por fases e evita reimplementar o
que já existe (`sharedstate`, `observability`, `BackgroundTasks`).

---

## 8. Roadmap em 4 fases

### Fase 15 — Núcleo (P0)

**Escopo:** `cache` (interfaces, codec, chaves, TTL), `cache/memory`,
`cache/redis`, fachada tipada, `GetOrLoad`, métricas.

**Dependências:** nenhuma além do código atual.

**Entregáveis:**
- Pacotes `cache`, `cache/memory`, `cache/redis`.
- Benchmarks e testes de concorrência.
- Documentação de uso e segurança.

**Aceite:**
- `go test ./...` verde; `-race` no CI.
- Benchmarks sem regressão no hot path HTTP (cache é opt-in).
- Nenhuma mudança de comportamento padrão.

**Riscos:** contenção de lock; mitigar com shards.

### Fase 16 — Estratégias e invalidação (P1)

**Escopo:** tags, `failover`, `soft`, `early`, `hit`, singleflight, lock
distribuído, compressão opcional.

**Dependências:** Fase 15 (backend/codec) e comandos Redis (`SADD`, `EVAL`).

**Aceite:**
- Testes de concorrência para stampede.
- Invalidação por tag sem `SCAN`.
- Relógio injetável nos testes de TTL.

**Riscos:** staleness e locks presos; documentar TTLs e recuperação.

### Fase 17 — HTTP e operação (P1)

**Escopo:** `CacheResponse`, `CacheDelete`, `Cache-Control`, `ETag`,
`If-None-Match`, `Age`, `Vary`; integração com `RouteOption`; métricas HTTP de
cache; `cache.Open(uri)`.

**Dependências:** Fases 15 e 16.

**Aceite:**
- E2E com `TestClient` cobrindo `304`, `no-store`, `Vary`.
- Nenhuma resposta streaming/SSE/WS cacheada.
- Documentação em `docs/index.html` e `README.md`.

**Riscos:** cachear dados sensíveis; exigir opt-in e defaults conservadores.

### Fase 18 — Avançado (P2)

**Escopo:** Bloom, circuit breaker, sliding-window rate limit, L1+L2
client-side, transações, backend de disco, `SCAN` limitado.

**Dependências:** Fase 16 (locks/contadores) e Redis com `ZSET`/pub-sub.

**Aceite:**
- Testes de integração com Redis real.
- Documentação de trade-offs de consistência.
- Feature flags/opt-in para cada item.

**Riscos:** complexidade operacional; manter tudo desabilitado por padrão.

### Grafo de dependências

```
Fase 15 (núcleo)
   ├──> Fase 16 (estratégias)
   │        ├──> Fase 17 (HTTP)
   │        └──> Fase 18 (avançado)
   └──> (métricas/documentação contínuas)
```

---

## 9. Decisões abertas

| ID | Decisão | Opções | Recomendação |
| --- | --- | --- | --- |
| D1 | Local do pacote | `cache/` novo vs. dentro de `sharedstate` | **`cache/` novo**, sem tocar `sharedstate`. |
| D2 | Cliente Redis | Estender `sharedstate.RedisStore` vs. novo `cache/redis` | **Novo cliente interno reutilizando config**, para não inflar `Store`. |
| D3 | Codec padrão | JSON vs. gob | **JSON** (seguro, interoperável). |
| D4 | Generics vs. `any` | `Cache[T]` vs. `Cache` | **Generics** para handlers; `Cache` sem generics para HTTP. |
| D5 | Singleflight | Nativo vs. `x/sync` | **Nativo** (evitar dependência); reavaliar se necessário. |
| D6 | Índice de tags | Sets Redis vs. `SCAN` | **Sets**; `SCAN` apenas utilitário explícito. |
| D7 | Namespace/versão | Prefixo fixo vs. versão por deploy | **Versão configurável**; default `v1`. |
| D8 | Invalidação em deploy | TTL curto vs. versão na chave | **Versão na chave** + TTL. |
| D9 | L1/L2 | Sem L1 vs. L1 com pub/sub | **Fase 18**, opt-in, TTL curto. |
| D10 | Assinatura | Sem vs. HMAC | **HMAC-SHA256 opt-in**; nunca autorização. |
| D11 | Cache HTTP default | Opt-in vs. ligado | **Opt-in**. |
| D12 | Compressão | Sempre vs. threshold | **Opt-in com threshold** (ex.: >1 KiB). |

---

## 10. Riscos e trade-offs

| Risco | Impacto | Mitigação |
| --- | --- | --- |
| Desserialização insegura | RCE/lock-in | JSON padrão; gob opt-in com registro explícito; nunca pickle. |
| Dados stale | Correção | TTLs explícitos, `failover` limitado, invalidação por tag, versão de chave. |
| Thundering herd | Latência/picos | Singleflight + lock distribuído + jitter de TTL. |
| `SCAN` em produção | Latência no Redis | Proibir no caminho normal; tags/índices. |
| Cardinalidade de métricas | Custo de observabilidade | Nunca usar chave como label; labels fixos. |
| Divergência multi-worker | Consistência | Memória é L1 por processo; Redis para compartilhado; documentar. |
| Locks presos | Indisponibilidade | TTL no lock + token + unlock atômico. |
| Vazamento de memória | OOM | `MaxItems`/`MaxBytes`, janitor, `Close`. |
| Quebra de compatibilidade | Adoção | Nada muda por padrão; `sharedstate` intacto. |
| Dependência de Redis >= 6 | Compatibilidade | L1/L2 e pub/sub só na Fase 18, opt-in. |
| Cache de dados sensíveis | Privacidade | Opt-in, `Vary`, exclusão de `Set-Cookie`/`Authorization`. |

### Trade-offs centrais

1. **Consistência vs. latência:** cache local é rápido, mas por processo; Redis é
   consistente, mas tem latência de rede. A arquitetura separa L1/L2.
2. **Segurança vs. flexibilidade:** JSON é seguro e interoperável, mas não
   preserva todos os tipos Go; gob preserva, mas exige registro e cuidado.
3. **Simplicidade vs. paridade:** implementar todas as estratégias do Cashews
   aumenta muito o escopo; o roadmap prioriza o que tem uso real.
4. **Transparência vs. controle:** cache HTTP automático é conveniente, mas
   arriscado; por isso é opt-in e conservador.

---

## 11. Dependências técnicas

| Dependência | Necessidade | Fase |
| --- | --- | --- |
| `container/list`, `container/heap` | LRU/expiração | 15 |
| `encoding/json` | Codec padrão | 15 |
| `encoding/gob` | Codec opt-in | 15 |
| `crypto/sha256`, `crypto/hmac` | Hash de chave/assinatura | 15/17 |
| `compress/gzip`, `compress/zlib` | Compressão | 16 |
| Redis `GET/SET/PX/DEL/EXISTS/PEXPIRE/PTTL` | Backend | 15 |
| Redis `SADD/SMEMBERS/SREM` | Tags | 16 |
| Redis `SET NX PX` + `EVAL` | Lock | 16 |
| Redis `ZADD/ZREMRANGEBYSCORE/ZCOUNT` | Sliding window | 18 |
| Redis `PUBLISH/SUBSCRIBE` | L1/L2 | 18 |
| `observability.Registry` | Métricas | 15 |
| `OTLPExporter` | Exportação | 15 |
| `TestClient` | E2E HTTP | 17 |
| `BackgroundTasks` | Refresh assíncrono | 16 |

---

## 12. Backlog técnico

### Núcleo (P0)

| ID | Item | Fase |
| --- | --- | --- |
| CACHE-001 | Interfaces `Backend`, erros, capacidades opcionais | 15 |
| CACHE-002 | `Codec`, `JSONCodec`, `GobCodec` | 15 |
| CACHE-003 | `KeyBuilder`, `Keyf`, `Hash`, `ParseTTL` | 15 |
| CACHE-004 | Backend de memória com LRU/TTL/janitor | 15 |
| CACHE-005 | Backend Redis (GET/SET/PX/DEL/EXISTS/PTTL) | 15 |
| CACHE-006 | Fachada `Cache[T]` (`Get/Set/Delete`) | 15 |
| CACHE-007 | `GetOrLoad` + singleflight | 15 |
| CACHE-008 | Métricas no `observability.Registry` | 15 |
| CACHE-009 | Benchmarks e testes de concorrência | 15 |

### Estratégias e invalidação (P1)

| ID | Item | Fase |
| --- | --- | --- |
| CACHE-010 | `Tagger` + `DeleteTags` (memória/Redis) | 16 |
| CACHE-011 | Lock distribuído (`SET NX PX` + Lua) | 16 |
| CACHE-012 | `WithFailover` | 16 |
| CACHE-013 | `WithSoftTTL` | 16 |
| CACHE-014 | `WithEarlyRefresh` | 16 |
| CACHE-015 | `Hit` (invalidação após N) | 16 |
| CACHE-016 | Compressão gzip/zlib opt-in | 16 |
| CACHE-017 | `InvalidateAfter`/invalidação contextual | 16 |
| CACHE-018 | Testes com relógio injetável | 16 |

### HTTP e operação (P1)

| ID | Item | Fase |
| --- | --- | --- |
| CACHE-020 | `CacheResponse` (ETag/If-None-Match/304) | 17 |
| CACHE-021 | `Age`, `Vary`, `Cache-Control` | 17 |
| CACHE-022 | `CacheDelete` (`Clear-Site-Data`) | 17 |
| CACHE-023 | Exclusões (streaming/SSE/WS/Set-Cookie/Auth) | 17 |
| CACHE-024 | Métricas HTTP de cache | 17 |
| CACHE-025 | `cache.Open(uri)` (`mem://`, `redis://`) | 17 |
| CACHE-026 | Integração com `RouteOption` | 17 |
| CACHE-027 | Testes E2E com `TestClient` | 17 |

### Avançado (P2)

| ID | Item | Fase |
| --- | --- | --- |
| CACHE-030 | Bloom/dual Bloom | 18 |
| CACHE-031 | Circuit breaker genérico | 18 |
| CACHE-032 | Sliding-window rate limit | 18 |
| CACHE-033 | L1+L2 client-side com pub/sub | 18 |
| CACHE-034 | Transações (`FAST/LOCKED/SERIALIZABLE`) | 18 |
| CACHE-035 | Backend de disco | 18 |
| CACHE-036 | `SCAN` limitado/utilitário | 18 |
| CACHE-037 | Assinatura HMAC-SHA256 | 18 |
| CACHE-038 | Callbacks/hooks de operação | 18 |
| CACHE-039 | `Disable(op...)` | 18 |

### Documentação e qualidade (contínuo)

| ID | Item |
| --- | --- |
| CACHE-040 | Atualizar `README.md`, `docs/index.html`, `CHANGELOG.md`. |
| CACHE-041 | Guia de segurança (codecs, segredos, TTLs). |
| CACHE-042 | Guia de migração de `sharedstate` para `cache`. |
| CACHE-043 | Matriz de compatibilidade Redis. |
| CACHE-044 | Benchmarks vs. memória/Redis e comparação conceitual com Cashews. |
| CACHE-045 | Exemplo executável em `cmd/`. |

---

## 13. Critérios de aceite transversais

1. **Sem regressão:** `go test -count=1 ./...` verde; benchmark gate atual
   inalterado (cache é opt-in).
2. **Concorrência:** CI Linux com `-race` para os novos pacotes.
3. **Compatibilidade:** `sharedstate.Store`, `RateLimitWithStoreConfig`,
   OAuth2/OIDC e `Depends.UseCache` inalterados.
4. **Segurança:** nenhum codec inseguro por padrão; documentação explícita.
5. **Observabilidade:** métricas sem labels de alta cardinalidade.
6. **Documentação:** `docs/index.html`, `README.md` e `CHANGELOG.md` atualizados
   ao fim de cada fase de implementação.
7. **Qualidade de arquivo:** UTF-8, LF, sem BOM; HTML válido.

---

## 14. Resumo executivo

- O GoFastAPI **não tem** uma API de cache de aplicação; tem apenas
  `sharedstate.Store` (KV com TTL) e o cache de DI por requisição
  (`Depends.UseCache`), que são coisas diferentes.
- O Cashews cobre um espectro amplo (backends, estratégias, tags, locks,
  serialização, HTTP), mas é Python/asyncio e depende de `pickle`, o que **não
  deve** ser portado.
- A proposta é uma **camada nativa em Go**, em 4 fases, começando por um núcleo
  pequeno e seguro (memória + Redis + JSON + métricas), evoluindo para
  estratégias, HTTP e recursos avançados.
- Nada muda no comportamento atual nesta fase: este documento é apenas o
  registro da evolução proposta.
