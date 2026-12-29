# Architecture

## Stack

| Layer | Technology |
|-------|-----------|
| Language | Go 1.26 |
| Framework | gin v1.12 |
| Build | `go build ./...` |
| CI/CD | GitHub Actions checks, timer-driven Compose deployment of verified `main` commits on k-server |
| Runtime | distroless/static-debian12:nonroot |

## Source Layout

```
cmd/server/main.go          gin engine, env validation, route registration, graceful shutdown
internal/
  proxy/
    upstream.go             Upstream — owns the data.go.kr host, service key, HTTP client policy and UpstreamBudget; forwards requests
    handler.go              NewHandler — proxies a route to one fixed upstream path
    catchall.go             NewCatchAllHandler — NoRoute fallback proxying allowed paths unchanged
    filter.go               keyMatcher — finds the service key in any encoded form while a body streams
    retry.go                Upstream.fetchWithRetry — one retry + backoff
    auth.go                 AuthMiddleware — x-api-key constant-time compare
    response.go             abortJSON — the only builder of {error, message} bodies
    limits.go               RequestLimits — URI, body and concurrency limits
    useragent.go            randomUA() — random User-Agent from curated pool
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

- `internal/proxy/` holds no service-specific logic
- Only `Upstream` names the data.go.kr host the service key is sent to. Routes and specs name paths starting with `/`
- `internal/services/` is config-only — no HTTP client logic, only service declarations and direct prefixes
- Auth, request limits and retry logic live exclusively in `internal/proxy/`; no duplicates elsewhere
- Secret values are never globals: `Upstream` holds `serviceKey` unexported, `AuthMiddleware` receives `AUTH_API_KEY`

## Proxy Flow

1. Cloudflare Tunnel forwards to the unpublished proxy port on the Compose network.
2. Gin serves public `GET /health`. All other routes require `x-api-key`.
   Browser CORS is disabled. The two Workers share 32 in-flight slots.
3. `RegisterAll` binds exact alias operations. `NoRoute` permits only GETs
   below `services.DirectPrefixes`, checking path syntax and traversal.
4. A malformed query string returns 400. Both routes inject the configured
   service key and a random User-Agent. The shared HTTP client rejects redirects and bounds dial and TLS to 3s
   each within a 10s attempt including body reads.
5. `fetchWithRetry` retries network errors before streaming and 5xx once
   after 1s. Caller cancellation interrupts backoff. The total upstream
   budget is 21s (`UpstreamBudget`), and the server write timeout is derived
   from it plus 2s. Shutdown waits as long as the write timeout, within the
   30s Compose `stop_grace_period`. HTTP 4xx is never retried. A retried
   request logs one `upstream retry outcome` event.
6. Only Content-Type is copied. Oversized or key-reflecting 4xx payloads
   are replaced with a generic error, whichever way the key is encoded. Every
   forwarded body streams through the same matcher, holding back at most 16 KiB
   while a match is possible. A match or a stream failure before output returns
   502 or 504. A partial response aborts the connection.
