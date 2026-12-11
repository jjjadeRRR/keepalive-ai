# KEEPALIVE P0

User request: «начни делать проект, посмотри AGENTS.md; пока что только сделай P0».

## Scope and choices

Implement exactly section 17 P0 of AGENTS.md on Akmatori commit
6090bc824df876b4d6dec8743e384e0f40b9b64f. Retain its Go API, PostgreSQL,
React dashboard, incidents and MCP Gateway. Add an in-process Go automation
module, one dashboard page and an official Codex CLI worker. No extra DB,
message broker, second frontend, P1 escalation or P2 proactive work.

The alternatives were an external automation server (duplicates auth/storage)
and replacing the agent framework (unnecessary). Chosen: small extensions in
the existing backend plus a separate official CLI worker to keep personal
ChatGPT authentication on the worker. User delegates routine decisions and
requires autonomous implementation; no additional design approval is needed.

## Behavior

Connect existing Kubernetes/SSH connectors in the dashboard. Kubernetes P0 uses
API URL + bearer token + CA through the existing connector. Explicit namespace
allowlist is mandatory. SSH reuses existing keys/bastion/command policy.
Functional HTTP checks are configured with optional expected body text and
latency limit. The initial inventory is evidence, never assumed healthy.

Start performs discovery, then independent monitoring (Kubernetes pods watch,
periodic workload refresh and HTTP checks). Shared request cache and singleflight,
per-origin concurrency/rate limit, bounded payloads/log windows and exponential
backoff incl. Retry-After/429 protect observability. No LLM for healthy checks.
One active incident per namespace/scope is enough for P0. Keep incidents and runs
in Akmatori tables; durable task leases, activity and inventory live in added
keepalive tables. Heartbeat loss requeues bounded attempts with prior evidence.

Codex runs official `codex exec` in a hardened Docker container with ONLY its own
local auth.json mounted; no SSH/kubeconfig, host mounts or Docker socket. MCP
receives a short-lived task capability, never infrastructure credentials. The
worker container cannot reach Akmatori's private database or MCP Gateway network.
Only controlled backend actions change infrastructure. Namespace-wide durable
locks serialize mutations until independent verification completes. Kubernetes
writes are narrow spec patches with resourceVersion preconditions, no secrets,
RBAC, privileged containers, host mounts or arbitrary API paths. SSH writes must
exactly match operator-configured commands. Every operation is audited.

Verification requires fresh independent functional checks and readiness/rollout,
with consecutive successes. Agent completion alone never resolves an incident.
Failed verification retries with evidence and bounded attempts. Reversible patch
changes record old values; rollback uses preconditions and never restores an
entire initial snapshot. Emergency Stop persists, revokes task capabilities,
cancels local request contexts and blocks new writes, while monitoring continues.
Already accepted remote operations may finish: this is reported honestly.

## Shared API contract (JSON, prefix /api/keepalive)

Admin endpoints use existing JWT. Errors: {"error":"..."} non-2xx.
GET /status -> {mode, config, inventory:[], workers:[], tasks:[], activity:[], metrics:{...}}.
GET /connections -> [{id,name,logical_name,type}] (no settings/credentials).
PUT /config accepts {kubernetes_instance_id:0, ssh_instance_id:0, namespaces:[],
 http_checks:[{name,url,namespace,expect_body,max_latency_ms}], interval_seconds:30,
 max_attempts:3, verification_successes:3}. Min interval 5 seconds.
POST /control {action:"start"|"pause"|"emergency_stop"}.
POST /test -> connection/access/discovery results.
POST /workers {name,provider:"codex",model:"",reasoning:"medium"}
 -> {id,token} (token shown once). DELETE /workers/{id} revokes it.
POST /tasks/{id}/cancel cancels its AI lease, not an accepted remote operation.

Worker routes use Bearer worker token (bypass JWT, require their own auth):
POST /worker/claim {provider:"codex",model,reasoning} -> {task:null} or
 {task:{id,incident_uuid,prompt,token,timeout_seconds}}. Claim is atomic.
POST /worker/heartbeat {task_id:0} -> {cancel:false}. Every 10 sec.
POST /worker/complete {task_id,token,result,error} -> accepted result. Completion
 starts independent verification; token authenticates active lease as well.
POST /worker/mcp uses Bearer TASK token, JSON-RPC stateless Streamable HTTP MCP:
 initialize, notifications/initialized, tools/list, tools/call. No SSE required.
Tool names: `observe` and `repair`.
observe args: {kind:"inventory"|"kubernetes"|"logs"|"events"|"http"|"ssh",
 namespace?,resource?,name?,command?,host?,check_name?}. Kubernetes resource plural
 pods/deployments/statefulsets/services/endpoints/configmaps/ingresses.
repair args: {kind:"kubernetes_patch"|"ssh",namespace?,resource?,name?,
 patch?:object,command?,host?,reason:string}. All output is bounded and redacted.

## Review bar

- Compose starts the real API, existing dashboard, DB and gateway.
- Authenticated official Codex diagnoses an undisclosed local Kubernetes fault,
  repairs through MCP and the checker independently confirms recovery.
- Detection and recovery times are recorded with no manual repair intervention.
- Emergency Stop, namespace bounds, resource contention, stale leases, invalid
  patches and HTTP 429 have real behavioral tests.
- Monitoring works while no workers are connected; no secrets in prompts/UI/logs.
- Setup, lab, fault injection, verification and known limits are documented.

## Assumptions

P0 deliberately supports one Kubernetes connector and one SSH connector, with
several namespaced workloads; multiple worker coordination and source-code fixes
belong to P1. Competition credentials are unavailable, so writes/tests target only
an isolated Kind namespace. Tests do not disclose the fault script to AI workers.
