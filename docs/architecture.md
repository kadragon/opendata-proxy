# Architecture

## Stack

| Layer | Technology |
|-------|-----------|
| Language | Go 1.26 |
| Framework | gin v1.12 |
| Build | `go build ./...` |
| CI/CD | GitHub Actions checks, manual Compose deployment on k-server |
| Runtime | distroless/static-debian12:nonroot |

## Source Layout

```
cmd/server/main.go          gin engine, env validation, route registration, graceful shutdown
internal/
  proxy/
    handler.go              NewHandler — builds gin.HandlerFunc for a proxied route; proxyTarget — shared forwarding core; NewClient() — default HTTP client constructor
    catchall.go             NewCatchAllHandler — NoRoute fallback proxying allowed paths to apis.data.go.kr
    retry.go                fetchWithRetry — HTTP client with one retry + backoff
    auth.go                 AuthMiddleware — x-api-key constant-time compare
    limits.go               RequestLimits — URI, body and concurrency limits
    useragent.go            RandomUA() — random User-Agent from curated pool
  services/
    registry.go             ServiceSpec struct, HandlerFactory type, all slice, RegisterAll()
    *.go                    one ServiceSpec per file (one var per file)
```

## Layer Rules

### Dependency Direction

```
cmd/server → internal/services
           → internal/proxy
```

`internal/proxy` knows nothing about `internal/services`. `cmd/server` wires them.

### Boundaries

- `internal/proxy/` is reusable — no service-specific logic
- `internal/services/` is config-only — no HTTP client logic, only service declarations and direct prefixes
- Auth, request limits and retry logic live exclusively in `internal/proxy/`; no duplicates elsewhere
- Secret values (`serviceKey`, `AUTH_API_KEY`) flow only through function parameters, never globals

## Proxy Flow

1. Cloudflare Tunnel forwards to the unpublished proxy port on the Compose network.
2. Gin serves public `GET /health`. All other routes require `x-api-key`.
   Browser CORS is disabled. The two Workers share 32 in-flight slots.
3. `RegisterAll` binds exact alias operations. `NoRoute` permits only GETs
   below `services.DirectPrefixes`, checking path syntax and traversal.
4. Both routes inject the configured service key and a random User-Agent.
   The shared HTTP client rejects redirects and bounds dial and TLS to 3s
   each within a 10s attempt including body reads.
5. `fetchWithRetry` retries network errors before streaming and 5xx once
   after 1s. Caller cancellation interrupts backoff. The total upstream
   budget is 21s. HTTP 4xx is never retried.
6. Only Content-Type is copied. Oversized or key-reflecting 4xx payloads
   are replaced with a generic error. Stream failures before output return
   502 or 504. A partial response aborts the connection.
