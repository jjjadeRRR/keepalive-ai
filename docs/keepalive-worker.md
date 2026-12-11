# Codex Worker (P0)

Each participant runs this worker on their own computer and signs into the
official Codex CLI with their own ChatGPT account. The control plane receives a
task result, never the participant's OAuth credentials. P0 supports Codex only.

## Start

Requirements: Go 1.25, Docker running, and an authenticated official Codex CLI.
Run these commands from the repository root:

```sh
codex login
codex login status
docker build -f deploy/worker.Dockerfile -t keepalive-codex-worker:local .
go build -o /tmp/keepalive ./cmd/keepalive
```

Create a worker in the KEEPALIVE dashboard (or authenticated
`POST /api/keepalive/workers` with
`{"name":"Alice","provider":"codex","model":"","reasoning":"medium"}`).
Save the one-time **worker** token in `KEEPALIVE_WORKER_TOKEN` in the participant's
local shell. This is a platform token, separate from ChatGPT authorization.

```sh
/tmp/keepalive worker connect --server http://localhost:8080 --provider codex
```

The equivalent explicit-token command is supported:

```sh
keepalive worker connect --server SERVER_URL --provider codex --token WORKER_TOKEN
```

Use the environment variable when possible: command-line tokens are visible to
local process inspection. The CLI never prints either token or the task prompt.
Use HTTPS when the server is reached over an untrusted network.

## Options

| Flag | Default / behavior |
|---|---|
| `--server URL` | Required; Akmatori base URL, optionally ending in `/api/keepalive` |
| `--container-server URL` | Optional URL reachable from Docker; localhost and loopback addresses automatically map to `host.docker.internal`, preserving the port |
| `--provider codex` | P0 supports the official Codex client only |
| `--token TOKEN` | Falls back to `KEEPALIVE_WORKER_TOKEN` |
| `--name NAME` | Optional claim metadata; dashboard worker identity remains authoritative |
| `--model MODEL` | Empty means the official CLI default; use a model available to the participant's account |
| `--reasoning LEVEL` | `medium`; accepts `minimal`, `low`, `medium`, `high`, `xhigh`, subject to model support |
| `--image IMAGE` | `keepalive-codex-worker:local` |
| `--auth-file PATH` | `~/.codex/auth.json`; only this participant's local file is mounted |
| `--task-timeout DURATION` | `10m`, maximum `1h`; a shorter server lease timeout takes precedence |
| `--help` | Show help without starting Docker or reading credentials |

For example, if the host reaches the API at localhost but the worker's Docker
network must use another address:

```sh
keepalive worker connect --server http://localhost:8080 \
  --container-server http://host.docker.internal:8080 \
  --model YOUR_AVAILABLE_MODEL --reasoning medium
```

Both the participant host and the container must reach the configured API. The
container also needs access to the official Codex service. A host VPN must route
Docker traffic as well when the control plane requires it. This CLI does not
install or configure a VPN, and it does not join Akmatori's private Compose
network. Do not mount infrastructure credentials into the worker.

## Execution and cancellation

The host polls the authenticated claim endpoint every five seconds when idle,
sends a heartbeat every ten seconds, and runs one task at a time. Transient API
failures use exponential backoff; HTTP 429 honors `Retry-After` up to five minutes.
A rejected/revoked worker token stops the worker. A missing heartbeat or canceled
lease stops a running task; two consecutive heartbeat failures trigger local
container cancellation. Results are retried up to five times without invoking
Codex again. The server owns durable leases, retry limits and incident recovery.

Every task starts a fresh container with official `@openai/codex@0.177.1`:

- Nonroot UID 1000, read-only root filesystem, dropped capabilities,
  `no-new-privileges`, CPU/memory/PID limits, and an empty tmpfs workspace.
- One read-only bind mount: the participant's `auth.json`. It is copied into
  an ephemeral Codex home so the official client can refresh its credentials
  without modifying or uploading the original local file.
- No SSH keys, Kubernetes credentials, Docker socket, source repository, user
  configuration, foreign MCP server, or infrastructure filesystem mounts.
- `codex exec --ephemeral --ignore-user-config --ignore-rules`, read-only Codex
  sandbox, noninteractive approval policy, disabled native shell, unified exec,
  image tools, JavaScript REPL, code mode, multi-agent tools and web search.
- One required Streamable HTTP MCP server exposing `observe` and `repair`.
  `KEEPALIVE_TASK_TOKEN` is a short-lived capability passed by environment, not
  in the prompt or process arguments. All infrastructure writes remain subject
  to the server's execution policy, namespace checks, locks and audit.

Official 0.177.1 can still advertise native `apply_patch` for some models; its
`apply_patch_freeform` feature flag does not reliably remove that tool. The
image therefore includes immutable `/etc/codex/requirements.toml` with
admin-enforced native read denials for both authentication files, `/proc`
and `/sys`. Read-only permissions plus approval policy `never` reject native
writes. Codex's own authentication loader remains able to use the participant's
account. Native tool restrictions complement the container boundary; they do
not replace the server's enforcement of every infrastructure action.

The two scoped MCP tools explicitly use `approval_mode="approve"`; shell approval remains `never`. The image includes system CA certificates and disables the unrelated built-in apps MCP.

Only the bounded final Codex message is reported (32 KiB maximum); raw JSONL,
stderr and the prompt are not forwarded or logged. Known platform/task tokens
are redacted. Backend tool responses must independently redact infrastructure
secrets. A result starts independent server verification and never proves that
an incident is resolved.

Cancel the task in the dashboard or stop the local worker with Ctrl+C/SIGTERM.
The worker force-removes its current container and waits for process cleanup.
Cancellation stops further AI actions; an already accepted remote operation may
finish and must be checked on the server. An abrupt SIGKILL or Docker daemon
failure can prevent local cleanup; the server must expire and revoke that lease.

## Checks and present limits

```sh
go test -race ./internal/keepaliveworker ./cmd/keepalive
go vet ./internal/keepaliveworker ./cmd/keepalive
go run ./cmd/keepalive worker connect --help
KEEPALIVE_TEST_WORKER_IMAGE=keepalive-codex-worker:local \
  go test ./internal/keepaliveworker -run TestOfficialImagePolicy -v
```

The worker tests exercise real local HTTP and child processes, including auth,
claim/completion payloads, server cancellation, heartbeat loss, completion retry,
429 backoff, redirect rejection, input validation, bounded output and container
cleanup. The process test substitutes only the external Docker boundary; it is
not an AI recovery test. The built image's official version and ChatGPT login
status were checked with the actual read-only mounts and nonroot runtime flags.
The optional image test also uses synthetic credentials to confirm a normal
native file read succeeds while reads of both auth files and process environment
are denied; it checks the actual CLI accepts the generated MCP configuration.

Actual AI recovery must be verified against the deployed backend and local
Kubernetes lab. This document does not claim that a unit test proves autonomous
recovery. There is no Antigravity support, provider quota reporting, automatic
model enumeration, source-code editing, persistent Codex session resume or
automatic host credential renewal in P0. If the copied authorization refreshes,
its changes are discarded with the container; refresh/login again locally when
the original authentication expires. Model/reasoning availability is enforced
by the official client, not fabricated by this CLI.

Configuration follows the official
[CLI reference](https://developers.openai.com/codex/cli/reference/) and
[configuration reference](https://developers.openai.com/codex/config-reference/).
