# Changelog

Todas as mudanças relevantes deste projeto são documentadas neste arquivo.

O formato segue [Keep a Changelog](https://keepachangelog.com/pt-BR/1.1.0/) e o
versionamento segue [Semantic Versioning](https://semver.org/lang/pt-BR/).
Enquanto o projeto estiver em `0.y.z`, a API pública pode mudar em releases
menores; mudanças incompatíveis serão sempre destacadas aqui.

## [Unreleased]

## [0.3.2] - 2026-12-15

### Adicionado

- `Session.Decode(key, dst)` desserializa o valor armazenado na sessão para um
  tipo concreto via fronteira JSON, retornando erro para chave ausente, destino
  incompatível ou valor não codificável. A fronteira JSON da sessão foi
  documentada no README e em `docs/index.html`.

### Removido

- **Breaking:** removida a API legada de binding (`binding.go`): tipos/funções
  exportados `Binding`, `CompileBinding` e `BindRequest`, além do container
  global `diContainerGlobal`. A API era quebrada (panic com handler nil,
  index out of range com `*Context`, `int` inválido virando `0` silencioso) e
  não era usada pelo roteador; handlers devem ser registrados via `App`/rotas.

### Corrigido

- Sessão: validação/normalização de configuração agora causa panic direto no
  startup (`normalizeSessionConfig`) e o branch de erro inalcançável que
  respondia JSON com `Content-Type: text/plain` foi removido; cookies inválidos
  ou adulterados continuam sendo ignorados sem falhar a requisição.

## [0.3.1] - 2026-12-14

Release de correções de contrato e hardening, sem novas dependências. As
mudanças abaixo cobrem os achados da auditoria interna e são compatíveis com a
série `0.3.x`, exceto onde indicado como **breaking**.

### Adicionado

- Validação de corpo JSON por padrão a partir das tags de validação da struct de
  entrada; erros retornam `ValidationError` com campos e mensagens, e o schema
  OpenAPI passa a marcar como obrigatório apenas o que não tem `required:"false"`.
- `App.HandlerWithConfig(cfg)` monta o mesmo stack automático de `App.Run`
  (access log, proxy, trusted host, limites, headers e recovery) sem abrir
  listener, permitindo testes com paridade de produção sem usar `httptest`.
- `TestClient` ganha `PutJSON`, `PatchJSON`, `Delete` e `JSON(method, path, body)`.

### Corrigido

- `Session.Set`/`Session.Delete` agora retornam `error` e preservam o estado
  `dirty` quando a persistência falha, em vez de engolir o erro silenciosamente.
- Rotas duplicadas (incluindo colisão com rotas embutidas e parâmetros
  normalizados equivalentes) causam panic no startup, evitando handlers
  sobrescritos em silêncio.
- `Include` de grupo tornou-se idempotente: incluir o mesmo grupo duas vezes não
  duplica rotas nem entra em panic indevido.
- DI rejeita `*gofast.Context` em escopos `Singleton`; `Provide`/`Override`
  retornam `error`, e `Override` preserva o escopo registrado anteriormente.
- Health checks: checkers executam em paralelo com timeout padrão de 2s
  (`CheckWithTimeout` permite outro valor), panic em um checker vira erro
  isolado e um componente travado não bloqueia os demais.
- Background tasks usam `context.WithoutCancel`, preservando valores do request
  sem depender do cancelamento do handler; logs de handlers e tarefas passam a
  usar o logger configurado no app.
- `TestClient`/`Handler()` marcam o app como pronto, evitando 503 espúrio em
  `/health/ready` nos testes.
- `AccessLog` mascara valores sensíveis na query (`token`, `api_key`,
  `password`, `secret`, `code`, …) e grava em stderr por padrão em vez de
  descartar a saída.
- `HTTPError` com `Details` nil omite o campo `details` no JSON de resposta.
- `Context.SetStatus` ignora chamadas depois que o cabeçalho já foi escrito,
  eliminando o `superfluous WriteHeader` do `net/http`.
- `RateLimitWithStoreConfig` causa panic quando `Store` é nil, a menos que
  `AllowNilStore: true` seja explícito; evita rate limit global acidental quando
  o store não é injetado.

### Segurança

- Segredo de sessão exige no mínimo 32 bytes, com panic no startup, e
  `SessionConfig.MaxAge` foi documentado (`< 0` usa 24h; `0` vira cookie de
  sessão com validade absoluta de 24h no servidor).

### Alterado

- **Breaking:** `Session.Set` e `Session.Delete` passaram a retornar `error`;
  chamadas que ignoravam o retorno continuam compilando, mas o código deve
  tratar a falha. Segredos de sessão com menos de 32 bytes agora falham no
  startup em vez de apenas logar.
- **Breaking:** `Provider.Provide`/`Override` retornam `error`; `Override`
  mantém o escopo anterior. Consumidores que ignoravam o retorno continuam
  compilando.

## [0.3.0] - 2026-12-10

### Adicionado

- `NewStaticFilesChecked` retorna `(*StaticFiles, error)` para detectar diretório
  inválido; `NewStaticFiles` permanece compatível e responde 404 em caso de erro.
- `OPTIONS` automático: caminhos existentes sem rota `OPTIONS` explícita
  respondem `204 No Content` com `Allow` (GET, HEAD, OPTIONS). Rotas `OPTIONS`
  explícitas continuam tendo precedência, inclusive com mount catch-all.
- `OnError` aceita predicado `func(error) bool` e passa a ter ordem
  determinística (o último registro compatível vence).
- Testes de regressão cobrindo a cadeia real de `App.Run`, SSE/WebSocket,
  `TrustedHost`, `HTTPSRedirect`, `MaxConnections` e os contratos de
  `EmptyResponse`/`RouteOption`.

### Corrigido

- SSE e WebSocket voltam a funcionar com `DefaultServerConfig()`: o wrapper do
  `AccessLog` agora preserva `http.Flusher`, `http.Hijacker`, `Unwrap` e
  `io.ReaderFrom`.
- 405 é preservado quando existe mount catch-all; um `Mount("/")` não converte
  mais um 405 legítimo em 404.
- Corpo acima de `MaxBodyBytes` retorna 413 (via `*http.MaxBytesError`) em vez
  de 422.
- `SignJWT` preenche `iss`/`aud` a partir de `JWTConfig` quando as claims estão
  vazias, permitindo validar o token com `ParseJWT` e a mesma configuração.
- Rotas criadas via `Group` aparecem em `RoutePaths`, `RoutesCount` e no comando
  `routes` da CLI.
- `OnError` deixou de causar panic ao registrar predicados e não depende mais da
  ordem aleatória de um map.
- `Timeout` não bufferiza SSE (`Accept: text/event-stream`) nem upgrade de
  WebSocket, preservando `Flush`/`Hijack`; o 503 JSON continua para handlers
  normais que excedem o prazo.

### Alterado

- `Compression` preserva `http.Hijacker` no wrapper de gzip.
- `ConcurrencyLimit` e `MaxConnections` respondem 503 com
  `Content-Type: application/json; charset=utf-8`.
- Rotas WebSocket continuam intencionalmente fora do OpenAPI 3.1, mas aparecem
  em `RoutePaths` e na CLI.

### Segurança

- `/metrics` e `observability.Registry.Handler()` enviam
  `Cache-Control: no-store` e `X-Content-Type-Options: nosniff`; o handler
  exportado aceita apenas GET/HEAD (405 com `Allow` nos demais métodos).

## [0.2.2] - 2026-12-09

### Corrigido

- Página `/docs` (Swagger UI) voltou a renderizar: o HTML agora carrega
  `swagger-ui-standalone-preset.js` depois do bundle e inclui
  `SwaggerUIStandalonePreset` em `presets`, eliminando o erro
  `No layout defined for "StandaloneLayout"`. Adicionado teste de regressão em
  `docs_security_test.go`.

## [0.2.1] - 2026-12-08

### Corrigido

- `SECURITY.md` alinhado às séries suportadas (`0.2.x` atual e `0.1.x`
  anterior), removendo a referência desatualizada apenas a `0.1.x`.
- Removido o workflow `Docs`, incompatível com o GitHub Pages configurado para
  deploy nativo a partir de `main` (`/docs`); o site continua sendo publicado
  pelo Pages a cada push em `main`.
- `README.md` e `docs/index.html` atualizados para `v0.2.1`.

## [0.2.0] - 2026-12-07

### Adicionado

- Fonte única de versão em `gofast.FrameworkVersion`, usada pelo App (OpenAPI e
  `service.version` no tracing) e pelo comando `version` da CLI, com suporte a
  sobrescrita via `-ldflags`.
- Benchmarks in-process e de transporte TCP em loopback, teste de latência com
  percentis opt-in (`GOFAST_BENCH_LATENCY=1`) e microbenchmarks do fast path de
  query string.
- Teste de paridade semântica entre o fast path de query e `net/url`
  (valores repetidos, `+`, `%XX`, `;` e escapes inválidos).
- Automação de release por tag (`v*`), deploy da documentação no GitHub Pages,
  Dependabot, `CHANGELOG.md`, `SECURITY.md`, `CONTRIBUTING.md`, código de
  conduta e templates de issue/PR.
- Seção de versionamento e releases em `docs/index.html`.
- `WithPprof(path)` habilita endpoints `net/http/pprof` opt-in (desabilitados por
  padrão, fora do OpenAPI) para profiling em incidentes.
- `loadtest/`: gerador de carga HTTP sem dependências, com throughput,
  percentis, status e erros em texto ou JSON, além do alvo reproduzível
  `loadtest/benchserver`.
- Gate de regressão de alocação no CI (`internal/benchcheck` +
  `testdata/benchmarks/baseline.json`): `allocs/op` estrito e `B/op` com
  tolerância de 10%, ignorando `ns/op`.
- Testes de limites de body, concorrência e conexões em `middleware/limits_test.go`.
- Seção de produção e resultados de carga em `docs/index.html`.
- Binding declarativo de formulários com tags `form:"name"` e `file:"name"`,
  incluindo `UploadFile`, `*UploadFile`, `[]UploadFile` e `[]*UploadFile`,
  fechamento automático de arquivos, limpeza de temporários multipart e
  `requestBody` OpenAPI para `application/x-www-form-urlencoded` e
  `multipart/form-data` com `format: binary`.
- JWT sem dependências externas: HS256/384/512 e RS256/384/512, validação de
  assinatura, `exp`, `nbf`, `iss` e `aud`, scopes e claims extras; helpers
  `SignJWT`/`ParseJWT`, middleware `JWTAuth`, `OAuth2PasswordBearer`, schemes
  OpenAPI OAuth2/JWT e carregamento de chaves RSA em PEM.
- WebSocket com remontagem de mensagens fragmentadas, negociação de
  subprotocolos (`WebSocketOptions.Subprotocols` e `conn.Subprotocol()`), close
  tipado com código/motivo via `*WebSocketDisconnect` e resposta automática a
  frames close/ping.
- TestClient com client WebSocket (`client.WebSocket`, frames mascarados,
  mensagens text/binary/JSON, subprotocolos, close codes e remontagem de
  fragmentos) e leitor SSE (`client.SSE`, `SSEReader.Next` retornando `*Event`
  ou `io.EOF`).
- `TestClient.PostMultipartFiles` para múltiplos arquivos por campo multipart e
  `TestFile.ContentType` para controlar o `Content-Type` de cada parte.
- Endpoint de token OAuth2 (`OAuth2TokenEndpoint`) com grants `password`,
  `client_credentials` e `refresh_token`, autenticação de cliente via Basic ou
  formulário, validação de scopes, access tokens JWT e refresh tokens opacos
  com rotação. Inclui `OAuth2TokenResponse`, `OAuth2RefreshTokenStore` e
  `MemoryRefreshTokenStore`.
- OIDC/JWKS: `JSONWebKey`/`JSONWebKeySet` e conversão de chaves RSA
  (`RSAJSONWebKey`), `JWKSHandler`, `JWKSProvider` com cache e `KeyFunc` para
  `JWTConfig`, além de `OIDCDiscovery`/`OIDCDiscoveryEndpoint`,
  `OIDCDiscoveryURL` e `FetchOIDCDiscovery`.
- Fluxo OpenID Connect Authorization Code completo em `OIDCProvider`:
  authorization endpoint com consentimento, PKCE (`S256`/`plain`), ID tokens,
  userinfo, revogação (RFC 7009), introspecção (RFC 7662), descoberta e JWKS.
  Inclui `OIDCClient`/`MemoryOIDCClientStore`,
  `OIDCAuthorizationCode`/`MemoryOIDCAuthorizationCodeStore`, `PKCEChallenge`,
  `VerifyPKCE` e `VerifyIDToken`.
- Grant `authorization_code` no `OAuth2TokenEndpoint`, com autenticação de
  cliente, validação de `redirect_uri`/PKCE e emissão opcional de ID tokens via
  `OAuth2TokenConfig.IDToken`.
- Exportador OpenTelemetry OTLP/HTTP (JSON) sem dependências externas:
  `NewOTLPExporter`/`OTLPExporterConfig` com batching, retry, fila limitada,
  headers, flush no shutdown e estatísticas (`Stats`, `Flush`). A opção
  `WithOTLPExporter` habilita tracing e registra o flush no ciclo de vida da
  aplicação; compatível com Collector, Jaeger (OTLP) e Tempo.
- Estado compartilhado multi-instância em `sharedstate`: interface `Store`
  (`Get`, `Set`, `Delete`, `Take`, `Increment`), `MemoryStore` e `RedisStore`
  com cliente RESP mínimo da biblioteca padrão (TLS, AUTH, SELECT, pool e
  prefixo de chaves).
- Adaptadores `SharedRefreshTokenStore` e `SharedOIDCAuthorizationCodeStore`
  sobre `sharedstate.Store`, com interfaces context-aware
  (`OAuth2RefreshTokenContextStore`/`OIDCAuthorizationCodeContextStore`).
  OAuth2/OIDC detectam os adaptadores automaticamente e devolvem `500` em falha
  de backend; códigos continuam de uso único via `Take` atômico.
- `RateLimitWithStore`/`RateLimitWithStoreConfig`: rate limit de janela fixa com
  contador compartilhado, headers `X-RateLimit-*`, `Retry-After` e modos
  fail-open (padrão) ou fail-closed.
- `observability.Registry.Merge` e `observability.MergeRegistries` para agregar
  contadores, gauges e histogramas de múltiplos workers/réplicas, com validação
  de tipo e compatibilidade de buckets.
- Exportação OTLP de métricas: `observability.Registry.Snapshot()` e
  `WithOTLPMetrics(exporter)` publicam contadores, gauges e histogramas
  cumulativos em `/v1/metrics` (OTLP/HTTP JSON), reutilizando o batching, retry
  e flush no shutdown do `OTLPExporter`; `Stats()` inclui
  `MetricsExported`/`MetricsFailed`.
- Limites por rota/grupo: `RateLimitRoute` e `SharedRateLimitConfig.Scope`
  isolam o orçamento por destino, e `ConcurrencyLimit`/`MaxConnections` ficam
  disponíveis no pacote raiz para aplicação em rotas, grupos ou globalmente.
- `loadtest` com upload multipart (`-upload`, `-upload-field`,
  `-upload-filename`, `-upload-type`) e `benchserver` com TLS, HTTP/2, workers e
  endpoint `POST /upload`.
- Consentimento OIDC embutido: `OIDCProviderConfig.RequireConsent` renderiza uma
  página de consentimento no próprio `AuthorizationHandler`, com CSRF
  double-submit, `prompt=consent`/`prompt=none` e memória via `OIDCConsentStore`
  (`MemoryOIDCConsentStore` e `SharedOIDCConsentStore`).
- Registro dinâmico de clientes (RFC 7591) em `POST /register`, com
  `OIDCRegistrationConfig` (initial access token, clientes públicos, redirect
  URIs, scopes e TTL do segredo) e gerenciamento RFC 7592
  (`GET`/`DELETE /register/{client_id}`) protegido por
  `registration_access_token`. `registration_endpoint` é publicado na descoberta.
- `SharedOIDCClientStore` sobre `sharedstate.Store` para registro e autenticação
  de clientes entre instâncias.
- `JWTConfig.KeyID` inclui o `kid` no header dos tokens assinados e
  `JWTConfig.KeyFunc` resolve chaves RS* pelo `kid` durante a validação.
- CLI: comandos `help`/`--help`/`-h`, `openapi --indent`/`--pretty` e
  `routes --json`/`--out` para inspeção de rotas em texto ou JSON.

### Alterado

- Hot path de roteamento: chave de rota estática como struct (sem concatenar
  strings), trie indexada por segmento acumulando `[]pathParam` em vez de clonar
  mapas e caminho rápido que dispensa `context.WithValue` quando a rota não tem
  middleware.
- `Context` parseia a query string uma única vez por requisição e resolve
  parâmetros de path em slice, reduzindo alocações.
- Handlers que retornam dados brutos serializam JSON direto no
  `ResponseWriter`, sem alocar `BaseResponse`/`JSONResponse`.
- O comando `version` da CLI passa a reportar `gofast.FrameworkVersion` em vez de um
  valor fixo.
- `Context.FormValue`, `FormValues` e `FormFile` passam a parsear o formulário de
  forma lazy e a registrar a limpeza de arquivos temporários multipart.
- `WebSocketConn.ReadMessage` agora retorna `*WebSocketDisconnect` em frames
  close (com `Unwrap() io.EOF` para compatibilidade) em vez de `io.EOF` puro.
- `ParseJWT` resolve chaves RS* via `JWTConfig.KeyFunc` quando
  `PublicKey`/`PrivateKey` não são informados.
- `PostMultipart` passa a delegar para `PostMultipartFiles`, mantendo o
  comportamento anterior e aceitando múltiplos arquivos por campo.
- Ajuda da CLI corrigida (o comando `dev` inicia com hot reload) e saída de
  `openapi`/`routes` padronizada para arquivo ou stdout.

### Corrigido

- Texto com encoding corrompido em `middleware/cors_test.go`.

### Segurança

- `govulncheck` permanece no CI, junto com race detector, `go vet` e checagem
  de formatação.

## [0.1.0] - 2026-11-19

Primeira release pública.

### Adicionado

- Roteamento com índice estático O(1) e trie dinâmica O(M) por segmento,
  grupos, mounts, rotas WebSocket e parâmetro catch-all.
- `Context` com binding declarativo (path, query, header, cookie e corpo JSON),
  validação, defaults e respostas padronizadas.
- Injeção de dependência por instância com escopos Singleton, Request e
  Transient, detecção de ciclo e cleanup.
- Middleware de produção: Recovery, RequestID, CORS, Compression, Timeout,
  RateLimit, SecurityHeaders e Proxy.
- OpenAPI 3.1 gerado a partir de structs e metadados, com `/docs`, `/redoc` e
  `/openapi.json`.
- Servidor de produção inspirado em Uvicorn: workers multiprocesso, TLS/mTLS,
  HTTP/2 e h2c, timeouts, limites, graceful shutdown e supervisor.
- Sessões assinadas, CSRF, rate limiting e utilitários de segurança.
- WebSocket, SSE/streaming, background tasks e health checks (live/ready).
- Observabilidade opt-in com métricas Prometheus e tracing W3C
  (`traceparent`), spans por requisição e exportador plugável.
- Pacotes `config` (defaults → arquivo → env → CLI) e `hotreload` (polling de
  arquivos `.go`).
- `NewTestClient` com cookies, formulários, multipart e requisições cruas.
- Suíte de testes, fuzz targets e documentação técnica em `docs/index.html`.

[Unreleased]: https://github.com/Romario-Francisco-Soares/GoFastApi/compare/v0.3.2...HEAD
[0.3.2]: https://github.com/Romario-Francisco-Soares/GoFastApi/releases/tag/v0.3.2
[0.3.1]: https://github.com/Romario-Francisco-Soares/GoFastApi/releases/tag/v0.3.1
[0.3.0]: https://github.com/Romario-Francisco-Soares/GoFastApi/releases/tag/v0.3.0
[0.2.2]: https://github.com/Romario-Francisco-Soares/GoFastApi/releases/tag/v0.2.2
[0.2.1]: https://github.com/Romario-Francisco-Soares/GoFastApi/releases/tag/v0.2.1
[0.2.0]: https://github.com/Romario-Francisco-Soares/GoFastApi/releases/tag/v0.2.0
[0.1.0]: https://github.com/Romario-Francisco-Soares/GoFastApi/releases/tag/v0.1.0
