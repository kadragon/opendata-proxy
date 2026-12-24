# Conventions

## Adding a New Proxied API

For direct access, add a reviewed agency/service prefix with leading and trailing
slashes to `DirectPrefixes` in `internal/services/registry.go` and cover it in
`TestWorkerRoutes`. Keep the README in sync. For a short alias only:

1. Create `internal/services/<name>.go` — one file, one var:
   ```go
   var MyServiceSpec = ServiceSpec{
       MountPath:    "/my-service",
       UpstreamPath: "/openapi/MyService",
       AllowedPaths: []string{"/getMyData"},
   }
   ```
2. Add `MyServiceSpec` to the `all` slice in `internal/services/registry.go`
   and cover its route in `TestWorkerRoutes`.
3. Done. No changes to `cmd/server/main.go` needed.

**Never** put two `ServiceSpec` vars in the same file.

## Error Handling

- Use `fmt.Errorf("context: %w", err)` for wrapping — never `errors.New` when wrapping.
- `golangci-lint` enforces `errorlint` (unwrapped errors in switch/if) and `nilerr` (returning nil error when err != nil).
- HTTP handler errors in `internal/proxy`: call `abortJSON(c, status, message)` and `return` immediately. It sets the title from the status.

## Context Usage

- All outbound HTTP calls must use a context. `golangci-lint noctx` enforces this.
- `fetchWithRetry` clones the request with the inbound context. Keep the client timeout active through body reads.

## Body Closing

- `golangci-lint bodyclose` enforces that every `http.Response.Body` is closed.
- Pattern: `defer resp.Body.Close()` immediately after error check.

## Logging

- Use structured `slog` events. Omit raw queries, headers, transport errors and panic values.
- **Never log secret values.** `DATAGOKR_SERVICEKEY` and `AUTH_API_KEY` must not appear in any log statement.

## Test Files

- Live alongside source: `internal/proxy/handler_test.go`, `internal/services/registry_test.go`
- Run with `-race` flag: `go test ./... -race`
- Test exclusions in `.golangci.yml`: `_test.go` files skip `errcheck`, `bodyclose`, `errchkjson`, `forcetypeassert`

## Naming

- Service spec vars: `<PascalCaseName>Spec` (e.g., `BidPublicInfoSpec`)
- Handler constructors: `NewHandler` (single factory, no per-service variants)
- Test helpers: unexported, scoped to `_test.go`
