# KEEPALIVE P0 Implementation Plan

> Execute scoped tasks in this session; independent CLI, UI and local lab work may be delegated under dispatching-parallel-agents. Use TDD and final independent review.

**Goal:** Deploy and prove an autonomous recovery loop using Akmatori and official Codex.
**Architecture:** In-process Go automation, existing database/dashboard/gateway, isolated official CLI worker.
**Tech Stack:** Go 1.25, GORM/PostgreSQL, React/TypeScript, Docker Compose, Kind.
**Spec:** docs/superpowers/specs/2026-12-11-keepalive-p0-design.md

## Global constraints

Only P0. Preserve AGENTS.md. No production fault injection. No account-token
transfer. Namespace scope required. All infrastructure writes pass the gateway.
No success claim based solely on a successful command or unit tests.

## Review focus

Emergency Stop races; expired task credentials; namespace/path escapes;
conflicting repairs and rollback preconditions; 429 and worker failure.

## Delivery checkpoint — 2026-12-12

The operator asked to finish the current task, save ai-memory and push the project without completing all P0. The running recovery task is finished; further fault scenarios and full P0 certification are deliberately deferred. See docs/keepalive-status.md.

## Tasks

- [x] 1. Add `internal/keepalive` models and engine with durable mode, config,
  leases, canonical locks, audit, request guard, discovery and monitor.
  First add behavioral failing tests for stop/locks/scope/429, implement, run
  `go test -race ./internal/keepalive`.
- [x] 2. Add controlled Kubernetes client, scoped observe/repair MCP, independent
  verifier and safe rollback. Test stale leases and read/write boundaries.
  Integrate routes and lifecycle in `cmd/akmatori/main.go`.
- [x] 3. Implement `cmd/keepalive` worker CLI and `deploy/worker.Dockerfile`, using
  the shared API contract and official Codex only. Run CLI/HTTP tests and help.
- [x] 4. Add `web/src/pages/Keepalive.tsx` to existing nav/router. Configure
  existing connectors, access checks, workers, start/pause/stop, tasks/activity.
  Compile and run existing frontend tests; browser-check primary flow.
- [x] 5. Add Compose overlay, isolated `lab/` with Kind, interdependent apps,
  PostgreSQL, metrics/logs/traffic and explicit fault injection guard. Separate
  checker from AI; lab provisioner only touches its named cluster/namespace.
- [ ] 6. **Partially verified, further scenarios deferred.** Deploy real services, create scoped credentials, connect real Codex,
  break test service without giving AI the fault cause, verify/measure recovery.
  Test stop, contention, worker loss, rollback and 429. Debug and repeat failures.
- [ ] 7. **Checkpoint delivery; full P0 certification deferred.** Run project tests/builds, fresh review, fix confirmed issues and repeat
  affected tests. Write README and factual test report, listing unchecked cases.
