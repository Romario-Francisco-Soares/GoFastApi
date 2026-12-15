<p align="center">
  <img src="docs/LogoGoFastApi.png" alt="GoFastAPI" width="100%">
</p>

<p align="center">
  <a href="https://github.com/Romario-Francisco-Soares/GoFastApi/actions/workflows/ci.yml"><img src="https://github.com/Romario-Francisco-Soares/GoFastApi/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://pkg.go.dev/github.com/Romario-Francisco-Soares/GoFastApi"><img src="https://pkg.go.dev/badge/github.com/Romario-Francisco-Soares/GoFastApi.svg" alt="Go Reference"></a>
  <a href="https://github.com/Romario-Francisco-Soares/GoFastApi/releases"><img src="https://img.shields.io/github/v/release/Romario-Francisco-Soares/GoFastApi?include_prereleases&sort=semver" alt="Release"></a>
  <a href="LICENSE.md"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="License: MIT"></a>
</p>

<p align="center"><strong>The Go web framework with FastAPI feature parity + a Uvicorn-class production server, in a single binary.</strong></p>

GoFastAPI brings FastAPI's developer ergonomics and Uvicorn's operational robustness to the Go ecosystem — no ASGI, no decorators, no asyncio. Just idiomatic Go code, a tailored `net/http`, and production-grade performance from the very first request.

---

## Why GoFastAPI?

| FastAPI | Uvicorn | GoFastAPI |
|---------|---------|-----------|
| Developer ergonomics | Built-in production server | **Everything in a single Go binary** |
| Declarative routes | Multi-process workers | **O(M) segment trie + native supervisor** |
| Scoped DI | Graceful shutdown | **Per-instance DI, graceful shutdown, signals** |
| Automatic OpenAPI 3.1 | TLS, timeouts, limits | **OpenAPI 3.1, TLS/mTLS, Workers > 1, graceful** |
| Python (interpreter) | Python (interpreter) | **Native Go: ~12–17 MB RSS, zero cold start** |

---

## Installation

Requires Go 1.26.11 or newer.

```bash
go get github.com/Romario-Francisco-Soares/GoFastApi@latest
```

To run the example server:

```bash
go install github.com/Romario-Francisco-Soares/GoFastApi/cmd/server@latest
```

The current release is `v0.3.2`. Pin a version in production with `@v0.3.x`.

---

## Quick start

```go
package main

import (
    "log"
    gofast "github.com/Romario-Francisco-Soares/GoFastApi"
)

func main() {
    app := gofast.New(
        gofast.Title("My API"),
        gofast.Version("1.0.0"),
        gofast.Description("A production API in Go, without boilerplate"),
    )

    // Production middleware in one line
    app.Use(gofast.Recovery(nil))                    // panic → 500, no stack exposed
    app.Use(gofast.RequestID(""))                    // X-Request-ID for tracing
    app.Use(gofast.CORS(gofast.CORSConfig{           // CORS with preflight
        AllowOrigins: []string{"*"},
        AllowMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
    }))
    app.Use(gofast.Compression())                    // automatic gzip
    app.Use(gofast.Timeout(10 * time.Second))        // per-request timeout

    // Routes with grouping (prefix, tags, shared dependencies)
    users := app.Group("/users", gofast.GroupTags("users"))
    users.GET("/{id}", func(ctx *gofast.Context) (any, error) {
        return gofast.OK(map[string]string{"id": ctx.Param("id")}), nil
    })
    users.POST("/", func(ctx *gofast.Context) (any, error) {
        return gofast.Created(map[string]string{"status": "created"}), nil
    })

    // Arbitrary HTTP method
    app.Route("PROPFIND", "/files/{id}", func(ctx *gofast.Context) (any, error) {
        return gofast.OK(map[string]string{"method": "PROPFIND"}), nil
    })

    // Scoped DI: Singleton, Request, Transient
    app.Provide(newDatabase, gofast.Singleton())

    // Background tasks run after the response is flushed
    app.POST("/emails", func(ctx *gofast.Context) (any, error) {
        ctx.BackgroundTasks().Add(func() {
            // send the e-mail after the response reaches the client
        })
        return gofast.OK(map[string]bool{"accepted": true}), nil
    })

    cfg := gofast.DefaultServerConfig()
    cfg.Addr = ":8000"
    cfg.Workers = 4          // native multi-process supervisor
    cfg.GracefulTimeout = 30 * time.Second

    log.Fatal(app.Run(cfg))
}
```

Run:

```bash
go run ./cmd/server
```

Built-in endpoints enabled by default:

| Endpoint | Purpose |
|----------|---------|
| `/openapi.json` | OpenAPI 3.1 contract |
| `/docs` | Swagger UI |
| `/redoc` | ReDoc |
| `/health/live` | Liveness |
| `/health/ready` | Readiness with checkers |

---

## Library features

### 1. Routes and groups

Register routes with standard or arbitrary HTTP methods. Group routes with a prefix, tags, and shared dependencies.

```go
app.GET("/", handler)
app.POST("/items/{id}", handler)
app.Route("PROPFIND", "/files/{id}", handler)

users := app.Group("/users", gofast.GroupTags("users"))
users.GET("/{id}", handler)
users.POST("/", handler)

app.Include(router, gofast.IncludeOption{Prefix: "/v1"})
app.Mount("/static", gofast.NewStaticFiles("./public"))
```

- Static routes: O(1) lookup via a map.
- Dynamic routes: O(M) per-segment lookup through a trie — no linear regex scans.
- Registering the same method + path pattern twice panics at startup; parameter names do not matter (`/users/{id}` and `/users/{name}` conflict), and user routes cannot shadow built-ins such as `/docs` or `/health/ready`. Repeating `Include` with the same router is idempotent.
- `{id}` captures a single segment; `{filepath:path}` captures the rest (including slashes).
- `OPTIONS` is answered automatically (`204` + `Allow`) for existing paths without an explicit `OPTIONS` route; an explicit route wins.
- Per-route middleware is pre-compiled at registration time.

### 2. Context and binding

`Context` is the request wrapper. It provides `Param`, `Query`, `Header`, `Cookie`, `Session`, `State`, `Resolve`, `JSON`, `Body`, `FormValue`, `FormValues`, `FormFile`, `Principal`, `JWTClaims`, `RemoteAddr`, `SetHeader`, `SetStatus`, `Write`, `WriteString`, and helper methods.

```go
app.POST("/items", func(ctx *gofast.Context, input CreateItem) (any, error) {
    return gofast.Created(map[string]string{"name": input.Name}), nil
})
```

Structs can also declare request parameters with `query`, `path`, `header`, `cookie`, `form` and `file` tags. A struct without those tags is treated as a JSON body.

```go
type ListItemsQuery struct {
    Limit int      `query:"limit" default:"20" min:"1" max:"100"`
    Tags  []string `query:"tag"`
    Sort  string   `query:"sort" default:"asc" enum:"asc,desc"`
    Trace string   `header:"X-Trace"`
    Token string   `cookie:"token" required:"true"`
}

app.GET("/items/{id}", func(ctx *gofast.Context, id int, q ListItemsQuery) (any, error) {
    return gofast.OK(map[string]any{"id": id, "limit": q.Limit}), nil
})

type UploadRequest struct {
    Title  string               `form:"title" required:"true" minlength:"3"`
    Tags   []string             `form:"tags"`
    Avatar gofast.UploadFile    `file:"avatar" required:"true"`
    Docs   []*gofast.UploadFile `file:"docs" required:"false"`
}

app.POST("/upload", func(ctx *gofast.Context, input UploadRequest) (any, error) {
    return gofast.OK(map[string]any{
        "title": input.Title,
        "file":  input.Avatar.Filename,
        "docs":  len(input.Docs),
    }), nil
})
```

The same tags validate JSON bodies. Non-pointer fields are required by default; mark optional fields with `required:"false"` or make them pointers.

```go
type CreateItem struct {
    Name   string   `json:"name" required:"true" minlength:"3" maxlength:"80"`
    Qty    int      `json:"qty" minimum:"1" maximum:"100"`
    Status string   `json:"status" required:"false" enum:"draft,published"`
    Tags   []string `json:"tags" required:"false" maxlength:"5"`
}
```

Supported tags: `default`, `required`, `enum`, `min`/`minimum`, `max`/`maximum`, `minlength`, `maxlength`, `doc`/`description`. Query slices accept repeated values (`?tag=a&tag=b`) or a comma-separated value. Missing required/invalid values return `422` with FastAPI-style `{"detail": [...]}`; JSON bodies use the same rules recursively for nested structs, slices and maps, and a body that is not valid JSON also fails with `422`. A malformed body is never echoed back in the error.

Forms use `application/x-www-form-urlencoded` or `multipart/form-data`. `file` fields accept `UploadFile`, `*UploadFile`, `[]UploadFile` and `[]*UploadFile`; files are closed automatically at the end of the request and multipart temporary files are removed. OpenAPI emits a `requestBody` with `format: binary` for uploads. Non-pointer slices are required by default; set `required:"false"` to make them optional.

### 3. Dependency injection (DI)

Each application has its own DI container (not global). Scopes: `Singleton`, `Request`, `Transient`.

```go
app.Provide(NewUserService, gofast.Singleton())

app.GET("/me", func(ctx *gofast.Context, svc *UserService) (any, error) {
    return gofast.OK(map[string]string{"state": "ready"}), nil
}, gofast.RouteOption{
    Dependencies: []gofast.Depends{{Dependency: (*UserService)(nil)}},
})
```

Providers may return `T`, `(T, error)`, `(T, func())`, or `(T, func() error)`. Circular dependencies are detected. Request/transient cleanups run at the end of the request; singleton cleanups run when the application shuts down. `app.Provide` returns the registration error instead of hiding it; singleton providers cannot take `*gofast.Context` or resolve request-scoped dependencies. `DependencyOverride` returns an error and preserves the previous scope.

### 4. Responses and errors

Available types: `OK`, `Created`, `NewJSONResponse`, `NewTextResponse`, `NewHTMLResponse`, `NewFileResponse`, `NewRedirectResponse`, `NewStreamResponse`, `NewEmptyResponse`.

Declare typed response schemas for OpenAPI with `gofast.ResponseModel(T{})` (success status), `gofast.ResponseFor(status, T{})` (a specific status) or `gofast.ResponseModels(map[int]any{...})` (several statuses). The JSON Schema is generated from the Go type.

Errors can be handled with `HTTPError`, `ValidationError`, and `app.OnError(typeOrPredicate, handler)`. An `HTTPError` with nil `Details` omits the `details` field from the JSON body.

### 5. Middleware

The base type is `func(http.Handler) http.Handler`. Register global middleware with `app.Use(...)`.

Available middleware: `AccessLog`, `Compression`, `CORS`, `SecurityHeaders`, `BodyLimit`, `ConcurrencyLimit`, `MaxConnections`, `Proxy`, `TrustedHost`, `HTTPSRedirect`, `Recovery`, `RequestID`, `Timeout`, `RateLimit`, `RateLimitWithStore`.

```go
app.Use(gofast.Recovery(nil))
app.Use(gofast.RequestID(""))
app.Use(gofast.CORS(gofast.CORSConfig{
    AllowOrigins: []string{"*"},
    AllowMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
}))
app.Use(gofast.Compression())
app.Use(gofast.SecurityHeaders(gofast.SecurityHeadersConfig{}))
app.Use(gofast.Timeout(10 * time.Second))
```

`Timeout` buffers normal responses to return a `503` JSON when the deadline expires, but bypasses SSE (`Accept: text/event-stream`) and WebSocket upgrades so `Flush`/`Hijack` keep working. `MaxConnections` limits in-flight requests (including active WebSocket handlers); use `ServerConfig.MaxConnections` to limit real server connections.

`RateLimit` is a per-process token bucket. When multiple workers or replicas must share the same counter, use `RateLimitWithStore` with a `sharedstate` backend. It applies a fixed window per client and defaults to fail-open when the store is unavailable (`FailClosed: true` rejects instead):

```go
store, err := sharedstate.NewRedisStore(sharedstate.RedisConfig{Addr: "redis:6379"})
if err != nil {
    log.Fatal(err)
}
app.Use(gofast.RateLimitWithStore("100/minute", store))
```

Responses include `X-RateLimit-Limit`/`X-RateLimit-Remaining`, and blocked requests include `Retry-After`. Use `RateLimitWithStoreConfig` to customize the key function, prefix, logger or failure mode. A nil `Store` panics at construction unless `AllowNilStore: true` is explicit. The default key is `RemoteAddr`; behind a proxy, configure `ServerConfig.ProxyHeaders`/`TrustedProxies` so the `Proxy` middleware rewrites the client address, otherwise every client shares one bucket.

`AccessLog` redacts sensitive query values (`token`, `api_key`, `password`, `secret`, `code`, …) and writes to stderr when no logger or writer is configured.

Limits can be scoped to a route or group. `RateLimitRoute` isolates the counter with an explicit scope, so each route keeps its own budget per client:

```go
app.POST("/login", handleLogin, gofast.RateLimitRoute("10/minute", store, "POST /login"))
app.GET("/search", handleSearch, gofast.RateLimitRoute("60/minute", store, "GET /search"))

api := app.Group("/api")
api.Use(gofast.ConcurrencyLimit(4)) // independent concurrency budget for the group
```

`SharedRateLimitConfig.Scope` is the underlying field; `ConcurrencyLimit`/`MaxConnections` are also available from the root package and can be applied per route, group or globally.

> CORS is fail-closed: an empty `AllowOrigins` allows no origin, and `"*"` is ignored when `AllowCredentials` is true — list explicit origins in that case. Allowed origins are reflected with `Vary: Origin`.

`Compression` only compresses compressible responses: it skips `HEAD`, `204`/`304`, SSE (`text/event-stream`), WebSocket upgrades, already-encoded bodies and binary types, and honors `gzip;q=0`. It always sends `Vary: Accept-Encoding`.

`SecurityHeaders` defaults to `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY` and `Referrer-Policy: no-referrer`. HSTS (`HSTS`, `HSTSIncludeSubdomains`, `HSTSPreload`) and CSP (`ContentSecurityPolicy`) are opt-in and should be enabled behind HTTPS.

### 6. Security

AES-GCM session cookie, APIKey (header/query/cookie), HTTPBearer, HTTPBasic, OAuth2Bearer, JWTAuth and OAuth2PasswordBearer. Authenticated user data is available at `ctx.Principal()`; validated JWT claims are available at `ctx.JWTClaims()`. Sessions carry a server-side `iat`, so expiry is enforced by the server even if a client keeps an old cookie.

```go
app.Use(gofast.SessionMiddleware(gofast.SessionConfig{ // panics if Secret < 32 bytes
    Secret:   os.Getenv("SESSION_SECRET"),
    CookieName: "session",
    HTTPOnly: true,
    Secure: true,
    SameSite: http.SameSiteLaxMode,
}))

app.GET("/login", func(ctx *gofast.Context) (any, error) {
    if err := ctx.Session().Set("user_id", 42); err != nil {
        return nil, err // cookie not written; session stays dirty for Save()
    }
    return gofast.OK(nil), nil
})

app.Use(gofast.HTTPBearer(gofast.BearerConfig{
    Secret: "test-token",
}))
```

`MaxAge` negative uses the 24h default; `MaxAge == 0` requests a browser-session cookie (no `Max-Age`/`Expires`) while the server still enforces a 24h absolute lifetime. `Session.Set` and `Session.Delete` return an error when the cookie cannot be written (for example, payload above 3.8 KB); the session remains dirty so a later `Save()` can retry.

Session data is serialized as JSON inside the encrypted cookie, so compound values read with `Get` come back as generic types (`map[string]any`, `[]any`, `float64`). Use `Session.Decode(key, &dst)` to restore a typed value explicitly; it returns an error when the key is missing or the stored value cannot be encoded/decoded into `dst`.

```go
var profile Profile
if err := ctx.Session().Decode("profile", &profile); err != nil {
    return nil, err
}
```

JWT is dependency-free and supports HS256/384/512 and RS256/384/512, including signature, `exp`, `nbf`, `iss` and `aud` validation, scopes and extra claims. Use `SignJWT`/`ParseJWT` to issue and validate tokens, and `ParseRSAPrivateKeyPEM`/`ParseRSAPublicKeyPEM` for RSA keys.

```go
cfg := gofast.JWTConfig{
    Algorithm: gofast.HS256,
    Secret:    []byte(os.Getenv("JWT_SECRET")),
    Issuer:    "my-api",
}

app.Use(gofast.JWTAuth(gofast.JWTAuthConfig{Config: cfg}))

token, err := gofast.SignJWT(gofast.JWTClaims{
    Subject:   "user-1",
    Scopes:    []string{"read"},
    ExpiresAt: time.Now().Add(time.Hour).Unix(),
}, cfg)

app.AddSecurityScheme("OAuth2Password",
    gofast.OAuth2PasswordBearerScheme("/token", map[string]string{"read": "Read access"}))
```

OpenAPI schemes: `JWTSecurityScheme`, `OAuth2PasswordBearerScheme`, `OAuth2ClientCredentialsScheme`, `OAuth2AuthorizationCodeScheme` and `OAuth2ImplicitScheme`.

The optional OAuth2 token endpoint implements the `password`, `client_credentials`, `authorization_code` and `refresh_token` grants, signs access tokens with `JWTConfig`, accepts client authentication via Basic or form fields, and rotates opaque refresh tokens. With `IDToken` configured it also issues OpenID Connect ID tokens:

```go
app.POST("/token", gofast.OAuth2TokenEndpoint(gofast.OAuth2TokenConfig{
    JWT:             gofast.JWTConfig{Algorithm: gofast.HS256, Secret: jwtSecret, Issuer: "my-api"},
    AccessTokenTTL:  time.Hour,
    RefreshTokenTTL: 24 * time.Hour,
    Scopes:          []string{"read", "write"},
    PasswordGrant: func(ctx *gofast.Context, username, password string) (*gofast.Principal, error) {
        // validate credentials and return the principal
    },
    ClientCredentialsGrant: func(ctx *gofast.Context, clientID, clientSecret string) (*gofast.Principal, error) {
        // validate the client and return the principal
    },
}))
```

The in-memory refresh store is the default. For multiple workers or replicas, back refresh tokens with a shared store; the token endpoint detects the adapter automatically and reports backend failures as `500` instead of `invalid_grant`:

```go
store, err := sharedstate.NewRedisStore(sharedstate.RedisConfig{
    Addr:      "redis:6379",
    Password:  os.Getenv("REDIS_PASSWORD"),
    KeyPrefix: "checkout:",
})
if err != nil {
    log.Fatal(err)
}

app.POST("/token", gofast.OAuth2TokenEndpoint(gofast.OAuth2TokenConfig{
    // ...
    RefreshTokens: gofast.NewSharedRefreshTokenStore(store),
}))
```

`sharedstate.NewMemoryStore()` implements the same interface for tests. `NewSharedOIDCAuthorizationCodeStore(store)` shares authorization codes using atomic single-use `Take`; you can also implement `OAuth2RefreshTokenContextStore`/`OIDCAuthorizationCodeContextStore` directly to surface context and backend errors. `RedisStore` uses a minimal RESP client and requires Redis 6.2+ (`GETDEL`) for atomic single-use reads.

`OIDCProvider` implements the complete OpenID Connect Authorization Code flow: authorization endpoint with consent, PKCE (`S256`/`plain`), ID tokens, userinfo, revocation (RFC 7009), introspection (RFC 7662), discovery and JWKS. Register clients, mount the handlers, and supply the authentication/consent callbacks:

```go
key, _ := rsa.GenerateKey(rand.Reader, 2048)
provider := gofast.NewOIDCProvider(gofast.OIDCProviderConfig{
    Issuer: "https://api.example",
    JWT:    gofast.JWTConfig{Algorithm: gofast.RS256, PrivateKey: key, KeyID: "kid-1"},
    Clients: []gofast.OIDCClient{{
        ID:           "web",
        Secret:       "s3cr3t",
        RedirectURIs: []string{"https://app.example/callback"},
        Scopes:       []string{"openid", "profile", "email"},
    }},
    Authenticate: func(ctx *gofast.Context) (*gofast.Principal, bool) {
        return principalFromSession(ctx)
    },
    Consent: func(ctx *gofast.Context, req gofast.OIDCAuthorizationRequest) (bool, error) {
        return renderConsentPage(ctx, req)
    },
    JWKS: gofast.NewJSONWebKeySet(gofast.RSAJSONWebKey(&key.PublicKey, "kid-1", "RS256")),
})

app.GET("/authorize", provider.AuthorizationHandler())
app.POST("/authorize", provider.AuthorizationHandler()) // consent form POST
app.POST("/token", provider.TokenHandler())
app.GET("/userinfo", provider.UserInfoHandler())
app.POST("/revoke", provider.RevocationHandler())
app.POST("/introspect", provider.IntrospectionHandler())
app.GET("/jwks", provider.JWKSHandler())
app.GET("/.well-known/openid-configuration", provider.DiscoveryHandler())
```

Public clients must use PKCE. `Login` handles unauthenticated browsers (usually redirecting to your login page), `Consent` renders/returns the consent decision, and `EndpointAuth` optionally protects revocation/introspection. `VerifyIDToken` validates signature, audience, nonce and `token_use`.

Set `RequireConsent: true` to use the built-in consent page instead of writing your own. It renders requested scopes, protects the POST with a double-submit CSRF cookie, and remembers approvals when a `ConsentStore` is configured:

```go
provider := gofast.NewOIDCProvider(gofast.OIDCProviderConfig{
    // ...
    RequireConsent: true,
    ConsentStore:   gofast.NewMemoryOIDCConsentStore(),
    ConsentTTL:     30 * 24 * time.Hour, // default
})
```

`prompt=consent` forces the page; `prompt=none` returns `consent_required` when no prior approval exists. Register both `GET` and `POST` on the authorization path so the embedded form can submit.

Dynamic client registration (RFC 7591) is enabled by a non-nil `Registration`. Registration access tokens are issued for RFC 7592 read/delete management:

```go
provider := gofast.NewOIDCProvider(gofast.OIDCProviderConfig{
    // ...
    Registration: &gofast.OIDCRegistrationConfig{
        InitialAccessToken: os.Getenv("OIDC_REGISTRATION_TOKEN"),
        AllowPublicClients: true,
        DefaultScopes:      []string{"openid", "profile"},
        ClientSecretTTL:    90 * 24 * time.Hour,
    },
    RegistrationEndpoint: "https://api.example/register",
})

app.POST("/register", provider.RegistrationHandler())
app.GET("/register/{client_id}", provider.RegistrationManagementHandler())
app.DELETE("/register/{client_id}", provider.RegistrationManagementHandler())
```

Redirect URIs must be absolute, fragment-free and use `https` by default; `http` is accepted for loopback hosts. The registration endpoint is advertised in discovery, and management requires `Authorization: Bearer <registration_access_token>`.

For multiple instances, point the provider at shared stores so a code issued by one worker can be redeemed by another and refresh rotation/revocation stay consistent:

```go
provider := gofast.NewOIDCProvider(gofast.OIDCProviderConfig{
    // ...
    AuthorizationCodes: gofast.NewSharedOIDCAuthorizationCodeStore(store),
    RefreshTokens:      gofast.NewSharedRefreshTokenStore(store),
    ClientStore:        gofast.NewSharedOIDCClientStore(store),
    ConsentStore:       gofast.NewSharedOIDCConsentStore(store),
})
```

To validate tokens issued by an external provider, `JWKSHandler`/`RSAJSONWebKey` publish keys, and `NewJWKSProvider` with `JWTConfig.KeyFunc` validates RS* tokens by `kid` with caching. `FetchOIDCDiscovery` fetches and validates an issuer document, and `JWTConfig.KeyID` includes the `kid` in signed tokens.

```go
key, _ := rsa.GenerateKey(rand.Reader, 2048)
set := gofast.NewJSONWebKeySet(gofast.RSAJSONWebKey(&key.PublicKey, "kid-1", "RS256"))

app.GET("/jwks", gofast.JWKSHandler(set))
app.GET("/.well-known/openid-configuration", gofast.OIDCDiscoveryEndpoint(gofast.OIDCDiscoveryConfig{
    Issuer:        "https://api.example",
    TokenEndpoint: "https://api.example/token",
    JWKSURI:       "https://api.example/jwks",
}))

provider := gofast.NewJWKSProvider("https://issuer.example/jwks")
claims, err := gofast.ParseJWT(token, gofast.JWTConfig{
    Algorithm: gofast.RS256,
    KeyFunc:   provider.KeyFunc(),
})
```

### 7. OpenAPI and documentation

`app.OpenAPI()` generates an OpenAPI 3.1 document. Built-in routes: `/openapi.json`, `/docs`, `/redoc`. Disable them in production with `gofast.DisableDocs()`, or customize the paths with `OpenAPIURL`, `DocsURL` and `RedocURL`.

Schemas are inferred from Go types: request parameters (query/path/header/cookie) become `parameters`, body structs become `requestBody`, and `ResponseModel`/`ResponseFor` become `responses`. Structs with `form`/`file` tags produce `application/x-www-form-urlencoded` or `multipart/form-data` bodies, with `format: binary` for files. Named types are registered in `components.schemas` and referenced with `$ref`; routes with parameters or a body also get the `422` `HTTPValidationError` response.

```go
app.AddSecurityScheme("BearerAuth", gofast.SecurityScheme{
    Type:             "http",
    Scheme:           "bearer",
    BearerFormat:     "JWT",
    Description:      "Bearer JWT token authentication",
})
```

Disable the docs routes in production:

```go
app := gofast.New(gofast.DisableDocs())
// or customize: gofast.New(gofast.OpenAPIURL("/api/schema.json"), gofast.DocsURL("/api/docs"))
```

### 8. WebSocket and streaming

WebSocket with handshake/upgrade, text/binary/JSON frames, ping/pong, close codes and reasons (`*WebSocketDisconnect`), fragmented-message reassembly, subprotocol negotiation, limits and deadlines. Upgrades are same-origin by default: requests with an `Origin` that does not match `Host` are rejected with `403`, which blocks cross-site WebSocket hijacking. Non-browser clients (no `Origin`) are accepted. Override with `gofast.WebSocketOptions{CheckOrigin: ...}`. Compression extensions such as `permessage-deflate` are not supported. WebSocket routes are intentionally excluded from OpenAPI 3.1 and remain visible in `RoutePaths` and the `routes` CLI command. SSE and generic streaming are available with `SSE`, `SSEWithHeartbeat`, `WriteEvent`, `Stream`, `StreamWithContentType`.

```go
app.WebSocket("/ws", func(conn *gofast.WebSocketConn) error {
    for {
        msg, err := conn.ReadText()
        if err != nil {
            var disconnect *gofast.WebSocketDisconnect
            if errors.As(err, &disconnect) {
                log.Printf("close %d: %s", disconnect.Code, disconnect.Reason)
            }
            return err
        }
        if err := conn.WriteText(msg); err != nil {
            return err
        }
    }
}, gofast.WebSocketOptions{Subprotocols: []string{"chat"}})
```

### 9. Background tasks

In-process tasks, executed **synchronously and sequentially** after the response is flushed. They keep the handler goroutine (and the concurrency slot) busy until they finish, so keep them short; the task context survives client disconnects and handler return (`context.WithoutCancel`), but it is not a durable queue. Task errors and panics are logged through the app logger.

```go
app.POST("/emails", func(ctx *gofast.Context) (any, error) {
    ctx.BackgroundTasks().Add(func() {
        // send the e-mail after the response
    })
    return gofast.OK(map[string]bool{"queued": true}), nil
})
```

### 10. Health checks

`/health/live` and `/health/ready` with registered checkers. Checks run in parallel with a 2s per-check timeout, and a panicking checker becomes an error instead of crashing the request. Building a handler (`Handler()`/`TestClient`) marks the app ready; `Run` does the same.

```go
app.Health().RegisterChecker("database", func() error {
    return db.PingContext(context.Background())
})

// Optional: override the per-check timeout.
results := app.Health().CheckWithTimeout(500 * time.Millisecond)
```

### 11. Production server (Uvicorn-like)

`app.Run()` takes on Uvicorn's operational role. It supports TLS/mTLS, timeouts, limits, proxy handling, graceful shutdown with signals, and Workers > 1 through a native supervisor (listener inherited via FD), plus HTTP/2 and h2c.

```go
cfg := gofast.DefaultServerConfig()
cfg.Addr = ":8000"
cfg.Workers = 4
cfg.GracefulTimeout = 30 * time.Second
cfg.CertFile = "cert.pem"
cfg.KeyFile = "key.pem"

log.Fatal(app.Run(cfg))
```

Reliability defaults, applied when the field is zero: `ReadHeaderTimeout` 5s, `IdleTimeout` 75s, `MaxHeaderBytes` 1 MiB, `GracefulTimeout` 30s, `ShutdownHooksTimeout` 10s and `DrainTimeout` 5s. `ReadTimeout`/`WriteTimeout` stay `0` (no limit) so SSE, streaming and WebSocket keep working; set them explicitly for non-streaming APIs.

On shutdown the server stops accepting connections and drains in-flight requests. If `GracefulTimeout` expires, remaining connections are force-closed so the process cannot hang. `MaxConnections`, keep-alive toggling and server error logging use the same configuration in `Run`, `Serve`, `ProductionServer` and workers. Panics are isolated per request: before the response starts the client gets `500` JSON; after a partial write the connection is aborted instead of delivering a truncated body.

### 12. Observability

Enable Prometheus metrics and W3C tracing with options:

```go
app := gofast.New(
    gofast.WithMetrics(),                 // GET /metrics (Prometheus text)
    gofast.WithTracing(),                 // span per request
    gofast.WithSpanExporter(recorder),    // pluggable exporter
)
```

`WithMetrics()` instruments every request with `http_requests_total`, `http_request_duration_seconds`, `http_response_size_bytes`, `http_requests_in_flight` and `http_panics_total`. Labels use the resolved route pattern (for example `/items/{id}`) instead of the concrete URL, keeping cardinality low. Customize or disable the endpoint with `WithMetricsPath("/internal/metrics")` or `WithMetricsPath("")`; the in-memory registry remains available via `app.Metrics()`. The endpoint is served with `Cache-Control: no-store` and `X-Content-Type-Options: nosniff`; `observability.Registry.Handler()` accepts only GET/HEAD (`405` with `Allow` otherwise).

Tracing propagates W3C `traceparent`/`tracestate`. Incoming trace IDs are reused, and every exported span carries `http.method`, `http.route`, `http.status_code`, `service.name` and `service.version`. Handlers can read the active trace ID with `ctx.TraceID()`. Exporters implement `gofast.SpanExporter`; `gofast.NewSpanRecorder(n)` is an in-memory exporter useful for tests and diagnostics.

```go
recorder := gofast.NewSpanRecorder(0)
app := gofast.New(gofast.WithSpanExporter(recorder))

app.GET("/hello", func(ctx *gofast.Context) (any, error) {
    return gofast.OK(map[string]string{"trace_id": ctx.TraceID()}), nil
})
```

The lower-level `observability` package still exposes `Counter`, `Gauge`, `Histogram`, `Registry` and `Observability` for custom metrics. `Registry.Merge`/`observability.MergeRegistries` consolidate metrics from multiple workers or replicas: counters and gauges are summed, histograms add count/sum/buckets, and incompatible types or buckets return an error. OTLP traces from each worker are naturally correlated by `trace_id` in the backend.

```go
merged, err := observability.MergeRegistries(workerA, workerB)
if err != nil {
    log.Fatal(err)
}
http.Handle("/metrics", merged.Handler())
```

For production, `NewOTLPExporter` ships spans to any OTLP/HTTP backend (OpenTelemetry Collector, Jaeger via OTLP, Tempo) using JSON and no external dependencies. Export is asynchronous and batched, with retries, a bounded queue and a flush on shutdown:

```go
exporter, err := gofast.NewOTLPExporter(gofast.OTLPExporterConfig{
    Endpoint:      "http://localhost:4318", // collector base URL
    ServiceName:   "checkout",
    BatchSize:     512,
    FlushInterval: 5 * time.Second,
    Headers:       map[string]string{"Authorization": "Bearer " + token},
})
if err != nil {
    log.Fatal(err)
}

app := gofast.New(gofast.WithOTLPExporter(exporter))
```

`WithOTLPExporter` enables tracing and registers the exporter's flush in the app shutdown. Call `exporter.Shutdown(ctx)` yourself when the app is not stopped through `Shutdown`. `Stats()` reports exported, dropped and failed batches, and `Flush(ctx)` forces an immediate send.

The same exporter can also ship metrics. `WithOTLPMetrics` snapshots the in-memory registry and sends cumulative counters, gauges and histograms to `/v1/metrics` (OTLP/HTTP JSON) on the same batching/flush cycle:

```go
app := gofast.New(
    gofast.WithOTLPMetrics(exporter), // export to /v1/metrics
)
```

`WithOTLPMetrics` enables metric collection without exposing the Prometheus route; add `WithMetrics()` when you also want `GET /metrics`. Histograms are exported with cumulative temporality and OTLP bucket counts derived from the registry snapshots. `Stats().MetricsExported`/`MetricsFailed` report metric batches.

For incident profiling, `pprof` endpoints are disabled by default and must be enabled explicitly. Keep them on an internal network or behind authentication:

```go
app := gofast.New(gofast.WithPprof("/debug/pprof")) // opt-in; default path is /debug/pprof
```

### 13. Configuration

The `config` package loads settings by precedence: defaults > JSON file > `GOFAST_*` environment variables > CLI.

```go
import "github.com/Romario-Francisco-Soares/GoFastApi/config"

cfg := config.MustLoad(
    config.WithEnvPrefix("GOFAST_"),
    config.WithConfigFile("config.json"),
    config.WithCLIOverrides(map[string]any{"Workers": 4}),
)
app.Run(*cfg)
```

### 14. Hot Reload

When `cfg.Reload = true`, the server watches `.go` files in the configured directories. On a change it rebuilds the application with `go build`, shuts the running server down gracefully, and starts the new binary in a fresh process. If compilation fails, the current server keeps running and the error is logged. `gofast dev` enables reload by default; use `--no-reload` to disable it.

```go
cfg.Reload = true
cfg.ReloadDirs = []string{"."}
cfg.ReloadDelay = 1 * time.Second
cfg.ReloadPackage = "./cmd/server" // optional; auto-detected from ./... when empty
```

---

## Testing and quality

```bash
go test ./...
go test -race ./...
go vet ./...
go test ./... -cover
go test -run=^$ -bench=. -benchmem
go test -run=^$ -fuzz=FuzzTrieLookup -fuzztime=10s
```

Included fuzz targets: parameter extraction, RateLimit parser, and trie lookup.

`gofast.NewTestClient(app)` starts a real `httptest.Server` in loopback, keeps cookies between requests, and offers `Get`, `PostJSON`, `PutJSON`, `PatchJSON`, `Delete`, `JSON(method, path, body)`, `PostForm`, `PostMultipart`, `PostMultipartFiles`, `NewRequest`, `Do`, `WebSocket` and `SSE`. The WebSocket client masks frames like a browser, supports text/binary/JSON messages, subprotocols and close codes; the SSE reader returns parsed events and `io.EOF` at the end of the stream.

`TestClient` wraps `Handler()`, so it exercises the router stack but not the automatic layers derived from `ServerConfig` (access log, proxy, trusted hosts, body/concurrency limits, server headers). Use `app.HandlerWithConfig(cfg)` when a test needs production parity.

```go
client := gofast.NewTestClient(app)
defer client.Close()

ws, err := client.WebSocket("/ws")
if err != nil {
    log.Fatal(err)
}
defer ws.Close()
_ = ws.WriteText("hello")
msg, _ := ws.ReadText()

events, err := client.SSE("/events")
if err != nil {
    log.Fatal(err)
}
defer events.Close()
for {
    event, err := events.Next()
    if errors.Is(err, io.EOF) {
        break
    }
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(event.Event, event.Data)
}
```

---

## Performance and benchmarks

All measurements are reproducible with `go test`, without an external load generator:

- **In-process** (`BenchmarkServe*`): router, `Context`, binding and JSON serialization with a no-op `ResponseWriter`. Isolates the framework cost per request.
- **TCP loopback** (`BenchmarkHTTP*`): real `httptest.Server` with a tuned keep-alive client. Includes the `net/http` client and server stacks.
- **Latency percentiles** (opt-in): `GOFAST_BENCH_LATENCY=1 go test -run TestHTTPLatencyPercentiles -v .`, with optional `GOFAST_BENCH_LATENCY_N` (samples) and `GOFAST_BENCH_LATENCY_C` (concurrency).

Allocations per request are deterministic and are the primary evidence here. `ns/op` varies with CPU frequency and power state, especially on laptops.

| Scenario (in-process) | Before B/op | After B/op | Before allocs | After allocs |
|---|---:|---:|---:|---:|
| Static route | 248 | 296 | 5 | 5 |
| Dynamic route | 1,032 | 328 | 11 | 6 |
| Query params (struct binding) | 2,936 | 1,368 | 53 | 33 |
| JSON body binding | 1,608 | 1,656 | 26 | 26 |

"Before" is the previous hot path: route key built by string concatenation, trie cloning a `map[string]string` per segment, `URL.Query()` re-parsed for every bound field, and a `JSONResponse`/`BaseResponse` allocated just to render raw handler results. "After" removes those allocations: struct route keys, an index-based trie with a `[]pathParam` list, a single query scan cached per request, direct JSON serialization to the writer, and a fast route path that skips `context.WithValue` when the route has no middleware. The static route grew slightly (48 B) because `Context` now carries the query/path caches.

| Query lookup | ns/op | B/op | allocs/op |
|---|---:|---:|---:|
| `net/url` `URL.Query()` parse (4 fields) | ~320–650 | 464 | 6 |
| Fast lookup, 1 field | ~2–19 | 0 | 0 |
| Fast lookup, 4 fields | ~12–44 | 0 | 0 |

Environment for these numbers: Windows/AMD64, Intel Core i5-1334U, Go 1.26.11, `GOMAXPROCS=1`, `-benchtime=500ms -count=5`. On this machine `time.Now()` has coarse resolution, so the gated latency test reports mean latency as the reliable figure and warns when percentiles are quantized: ~63 µs mean at ~16k req/s (concurrency 1) and ~17 µs mean at ~56k req/s (concurrency 8) over TCP loopback.

> These microbenchmarks are not a substitute for load tests with an external generator on production-like hardware. The comparative Go vs GoFastAPI vs FastAPI throughput table lives in [docs/index.html](docs/index.html#performance).

### Real TCP load

The repository ships a dependency-free load generator (`loadtest/`) and a reproducible target (`loadtest/benchserver`) without access log or metrics:

```bash
go run ./loadtest/benchserver -addr 127.0.0.1:18080
go run ./loadtest -url http://127.0.0.1:18080/ -c 64 -d 10s
go run ./loadtest -url http://127.0.0.1:18080/items -method POST \
  -body-file body.json -header 'Content-Type: application/json' -c 32 -n 50000
go run ./loadtest -url http://127.0.0.1:18080/upload -method POST \
  -upload payload.bin -c 32 -d 10s
```

For TLS and multi-process scenarios, start the target with `-tls-cert`/`-tls-key` (plus `-http2`) and/or `-workers N` (multi-process requires Unix), then point the generator at `https://` with `-insecure` for self-signed certificates. For multiple instances, shared state (OIDC, refresh tokens, rate limit) must live in a `sharedstate` backend; aggregate `/metrics` with `observability.MergeRegistries`.

Reference run on Windows 11 / Intel i5-1334U / Go 1.26.11 (loopback, 2s warmup, 10s measurement): static `GET /` at 64 connections sustained ~54k req/s (p50 0.58 ms, p99 7.21 ms), dynamic `GET /items/42?...` ~40k req/s, JSON `POST /items` ~36k req/s, all with zero errors. At 256 and 512 connections throughput plateaus around 47–54k req/s while latency grows, showing clean backpressure instead of failures. With the demo server's access log and metrics enabled, the same load yields ~5k req/s — per-request logging dominates.

### Allocation regression gate

CI runs `go test -bench 'BenchmarkServe|BenchmarkDI' -benchmem` and compares the result with [`testdata/benchmarks/baseline.json`](testdata/benchmarks/baseline.json) through `internal/benchcheck`: `allocs/op` must not increase at all, `B/op` has a 10% tolerance, and `ns/op` is ignored. Update the baseline intentionally with:

```bash
go test -run '^$' -bench 'BenchmarkServe|BenchmarkDI' -benchmem -count=3 . \
  | go run ./internal/benchcheck -update
```

See [`loadtest/README.md`](loadtest/README.md) for flags, scenarios and optional `hey`/`k6` equivalents.

---

## Contributing and community

- [Contributing guide](CONTRIBUTING.md): local workflow, validation commands, commit style and release process.
- [Security policy](SECURITY.md): private vulnerability reporting and supported versions.
- [Code of conduct](CODE_OF_CONDUCT.md): expected behavior in project spaces.
- [Changelog](CHANGELOG.md): release notes and unreleased changes.
- [Technical documentation](https://romario-francisco-soares.github.io/GoFastApi/): full reference, guides and benchmarks.
- [Discussions](https://github.com/Romario-Francisco-Soares/GoFastApi/discussions): usage questions and ideas.

---

## Architecture documentation

- Software Design Document: internal specification (not distributed with the module)
- [HTML documentation](docs/index.html): complete technical reference and comparative benchmarks vs FastAPI
- [Runnable example](cmd/server/main.go): a complete application with middleware, DI, groups, and the server

---

## License

See [LICENSE.md](LICENSE.md).
