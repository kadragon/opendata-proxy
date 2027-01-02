# Runbook

## Quick Start

### Prerequisites

- Go matching the `golang` tag in `Dockerfile`, which CI also uses (`go version`)
- golangci-lint v2 (`golangci-lint --version`)
- lefthook (`lefthook --version`) — pre-commit hooks
- Docker with Compose on k-server (owner's production deployment only)

If you installed golangci-lint with `go install` but get `command not found`,
add Go's install directory to the current Bash session and check the version.

```bash
gobin=$(go env GOBIN)
export PATH="$PATH:${gobin:-$(go env GOPATH | cut -d: -f1)/bin}"
golangci-lint --version
```

### Setup

```bash
git clone https://github.com/kadragon/opendata-proxy
cd opendata-proxy
lefthook install                # install pre-commit hooks

# set required env vars
export AUTH_API_KEY="your-key"
export DATAGOKR_SERVICEKEY="your-servicekey"

go run ./cmd/server             # starts on :3000
```

### Verify

```bash
curl http://localhost:3000/health          # expect: 200 OK
curl -H "x-api-key: $AUTH_API_KEY" http://localhost:3000/BidPublicInfoService/getBidPblancListInfoServc
```

## Build

| Command | Purpose |
|---------|---------|
| `go build ./...` | Compile check |
| `go run ./cmd/server` | Run locally (PORT=3000) |
| `PORT=8080 go run ./cmd/server` | Run on specific port |

## Test

| Command | Purpose |
|---------|---------|
| `go test ./... -race` | Full test suite with race detector |
| `go test ./internal/proxy/... -race -v` | Proxy tests verbose |
| `go test ./internal/services/... -race -v` | Service registry tests verbose |

Test files: `*_test.go` alongside source. No external test DB needed — all tests are unit tests with httptest.

## Lint & Format

| Command | Purpose |
|---------|---------|
| `golangci-lint run ./...` | Full lint check |
| `goimports -w .` | Format + organize imports |
| `gofumpt -w .` | Strict Go formatting |

Pre-commit hook (lefthook) runs lint + test + build automatically on `git commit`.

## Production on k-server

This section covers the owner's private deployment. To run your own instance,
follow the [README](../README.md#docker로-실행) instead. The production URL
below serves only the owner's Workers. It is not a public service, and
`AUTH_API_KEY` is not issued to anyone else. The tracked `docker-compose.yaml`
and `deploy/` assume this host's layout, journald logging and tunnel.

A systemd timer checks `main` every 15 minutes and deploys new commits that
passed CI. Changes to `docker-compose.yaml` need a manual deployment.

Run manual Docker commands as `kadragon`. Select the rootless context in
each shell with `export DOCKER_CONTEXT=rootless`. The deployment service
sets this variable automatically.

Run all deployment commands from `~/services/opendata-proxy`. The checkout is
`src/`. Install the tracked Compose file **one level above the checkout** so
`build: ./src` resolves correctly. The proxy listens on port 8080 inside the
Compose network. Compose publishes it only on the host loopback address
`127.0.0.1:18081` for local health checks. The remotely managed Cloudflare
Tunnel `opendata-proxy` routes `https://opendata-proxy.kadragon.work` to
`http://opendata-proxy:8080`. Both festival-cf and bid-lens send `x-api-key`.

Keep the same project directory and default project name `opendata-proxy`
so Compose reuses `opendata-proxy_default`. Do not start a second project
from `src/` or override the project name.

Both containers run with a read-only root filesystem, all capabilities
dropped and privilege escalation disabled. Each has a 256 MiB memory cap
and 128 PID limit. The proxy uses a 192 MiB Go soft memory limit. Check
`docker stats --no-stream` and container restart counts after a rollout.

### First installation only

On a fresh host with Docker Compose and Git, prepare the following layout.
Skip this step on an existing installation to preserve its credentials.

```bash
mkdir -p ~/services/opendata-proxy
cd ~/services/opendata-proxy
git clone https://github.com/kadragon/opendata-proxy.git src
cp src/docker-compose.yaml .
install -m 600 src/proxy.env.example proxy.env
install -m 600 src/tunnel.env.example tunnel.env
```

Fill in the files privately before starting. Keep both outside Git at mode
`600`. Avoid printing resolved Compose configuration or container environments.

| File | Values |
|---|---|
| `proxy.env` | `AUTH_API_KEY` shared with the Workers, decoded `DATAGOKR_SERVICEKEY` for data.go.kr, `PORT=8080` |
| `tunnel.env` | `TUNNEL_TOKEN` for the remotely managed tunnel |

### Automatic deployment on k-server

The user timer polls at minutes 00, 15, 30 and 45, catching up after downtime.
It uses the existing GitHub CLI login, Python 3, Git, curl and Docker Compose.
Check that `loginctl show-user "$USER" -p Linger` reports `yes` so the user
manager stays up after logout. Test changes with
`python3 -B -m unittest discover -s deploy` from the repository root.

Install from a reviewed release. Repeat the copy and reload steps after changes
to the deployment files. Installed copies stay separate from the checkout.

```bash
cd ~/services/opendata-proxy
gh auth status >/dev/null 2>&1 && echo "gh ready"
mkdir -p ~/.config/systemd/user
install -m 644 src/deploy/auto_deploy.py .
install -m 644 src/deploy/opendata-proxy-deploy.{service,timer} ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now opendata-proxy-deploy.timer
systemctl --user start opendata-proxy-deploy.service
systemctl --user list-timers opendata-proxy-deploy.timer
journalctl --user -u opendata-proxy-deploy.service -n 30 --no-pager
```

Each run locks `.deploy.lock` and fetches `origin/main`. An unchanged checkout
logs `no change`. A new SHA needs a successful main push CI workflow, the
`ci` job, all reported checks and any commit statuses to pass. API errors
block deployment. The script pulls only that fetched SHA, rebuilds and
checks the loopback endpoint and the public tunnel for HTTP 200
and `{"status":"ok"}`. A build or health failure triggers a detached checkout
of the previous SHA, a rebuild and the same health checks.

Disable before manual changes, including Compose updates and rollback.
Wait for any running service to finish before touching the checkout.

```bash
systemctl --user disable --now opendata-proxy-deploy.timer
systemctl --user status opendata-proxy-deploy.service
```

When a run stops for manual action, the script uses the host's
`~/.local/bin/hermes send` to alert Telegram. Red or pending CI is only logged.
Under the deployment lock, the script replaces `.deploy-alerted` atomically.
Each line tracks one reason.

- A plain reason was sent. A successful run clears these entries.
- `unsent: ` marks the first transient error before checkout changes. Only a
  consecutive error triggers delivery.
- `retry: ` queues delivery. If Hermes cannot start, the script restores the
  queue from a temporary hard link and retries even on a successful run.
- `unknown: ` is written before starting Hermes. A timeout, nonzero exit,
  interruption or failed final write can leave this marker. The script
  will not send that reason again during the incident.
- `past unknown: ` retains unresolved outcomes after recovery. These entries
  never trigger a retry. A new stop after recovery can alert for the same reason.

For an alert state error, check the journal and local storage. If the initial
record could not be saved, no send was attempted and the journal may be the
only record of the stop. To reconcile an unknown result, disable the timer
and wait for the service to finish. Check Telegram and the journal. If delivery
is confirmed, remove only the `unknown: ` prefix to mark the reason sent.
If non-delivery is confirmed, replace that prefix with `retry: `. For a past
incident, remove its `past unknown: ` line once reconciled. Leave unresolved
entries intact. Preserve other lines and re-enable the timer.

If `.deploy-pending` exists, it records the previous SHA. Inspect the journal
and checkout, recover using the rollback steps below, and remove the marker
only after verifying the running version and both health endpoints. A detached
checkout blocks deployment until manual recovery. To resume after a fix,
verify the new main SHA and checks, perform a manual redeploy, then enable
the timer again. For a Compose change, review the manifest as described below.

### Redeploy after merge

Confirm a clean checkout on `main` and record the currently deployed commit
for rollback. Use this procedure with the timer disabled.

```bash
cd ~/services/opendata-proxy
git -C src status --short --branch
git -C src rev-parse HEAD
git -C src pull --ff-only && docker compose up -d --build
```

When the release changes Compose, split the last command after the pull.
Compare `diff -u docker-compose.yaml src/docker-compose.yaml`, keep a copy
of the previous manifest outside `src/`, and apply reviewed changes before
running `docker compose config --quiet && docker compose up -d --build`.
For first installation, run just the validation and startup commands.

### Upgrade the tunnel connector

The manifest pins `cloudflare/cloudflared:2026.12.2`. To upgrade, review
the release notes, change the tag in the tracked manifest through a PR,
then apply the merged manifest in the project directory as described above.
Run `docker compose pull cloudflared` followed by
`docker compose up -d --no-deps cloudflared` and verify connectivity.
To revert, restore the previous manifest and rerun those two commands.

### Check health and logs

```bash
docker compose ps
docker logs opendata-proxy --tail 100
docker logs opendata-proxy-tunnel --tail 100
curl -fsS --max-time 10 http://127.0.0.1:18081/health
curl -fsS --max-time 10 https://opendata-proxy.kadragon.work/health
```

Expect HTTP 200 and `{"status":"ok"}`. This verifies the tunnel and proxy.
Check an authenticated request from each Worker separately, including the
data.go.kr result code.

`docker logs` shows only the current container. A deployment or rollback
replaces the proxy container, so read earlier output, including that of a
failed release, from the journal:

```bash
journalctl CONTAINER_NAME=opendata-proxy --since "2 days ago" -o cat --no-pager
```

- **Startup failure** — Check required variable names, nonempty values,
  file ownership and permissions. The proxy image has no shell.
- **Tunnel unavailable or 502 without proxy logs** — Check the connector
  logs, token, shared network and remote origin URL. Use the loopback
  endpoint above because the host cannot reach rootless container IPs.
- **401 or 404** — Check the Worker key and the [allowed routes](../README.md#프록시-경로).
- **413, 414 or 429** — Send a bodyless request, keep the URI within 8 KiB
  and reduce concurrency. The two Workers share 32 slots. There is no per-IP
  rate policy. A partial response can end abruptly on an upstream timeout.
- **Upstream errors** — Inspect JSON WARN/ERROR events and attempt counts.
  Dial and TLS each have a 3-second limit within a 10-second attempt including
  body reads. One retry after 1 second gives a 21-second upstream budget.
  Upstream 4xx responses are never retried. Check DNS and outbound HTTPS
  from k-server for connection failures.
- **Did the retry recover?** — A request that reached a second attempt logs one
  `upstream retry outcome` INFO event with `api`, `attempts`, `duration_ms` and
  `outcome`: `delivered` (final response written in full), `exhausted` (last
  attempt failed), `canceled` (client left or stopped reading),
  `body_interrupted` (body transfer broke off) or `rejected` (the response
  filter stopped a 2xx body, with a 502 before output or an aborted connection
  after it). `delivered` includes a final
  4xx and does not verify the data.go.kr result code. Requests without a second
  attempt log no such event.
- **502 with `Upstream response rejected`** — The response filter stopped the
  body. Look for `upstream failure` WARN events with `phase` `filter`. Do not
  copy the upstream body into tickets or logs.

### Rotate credentials

Edit only the relevant file, preserve mode `600`, and recreate the affected
service so it reads the new environment. Coordinate `AUTH_API_KEY` with both
Workers in a maintenance window because the proxy accepts one key at a time.
For `DATAGOKR_SERVICEKEY`, confirm the replacement covers the required APIs.
For a tunnel rotation, obtain the new token for the existing tunnel and update
`tunnel.env`. Run the matching command, then repeat the checks above and retire
the old credential where applicable.

```bash
docker compose up -d --no-deps --force-recreate opendata-proxy  # proxy.env
docker compose up -d --no-deps --force-recreate cloudflared     # tunnel.env
```

### Roll back

Disable the timer and wait for any deployment to finish. Confirm the checkout
is clean. Restore the saved manifest if it changed.
Keep the current credentials. Substitute the recorded known-good SHA below.

```bash
git -C src switch --detach KNOWN_GOOD_SHA && docker compose up -d --build
```

Repeat the health and Worker checks. Leave the checkout detached until a fix
has merged, then run `git -C src switch main` before the next redeploy.
