# Wolong (`wolong`)

**A delegated, evidence-driven autopilot control plane for multi-harness coding agents.**

Wolong sits above coding-agent harnesses (Claude Code, Codex, Devin, and others) to turn a single external signal — a ticket, a failing CI run, or a review event — into governed, self-adjusting execution across one or many hosts, while minimizing **total human attention**.

> Wolong does not optimize for silence. It optimizes for **ready decisions**: absorb everything inside delegated authority with minimal ceremony, halt cleanly at authority or value boundaries, and surface only the decisions that only a human can make — with enough evidence to rule in one pass.

## Architecture at a Glance

<p align="center">
  <img src="docs/assets/architecture-overview.svg" alt="Wolong Control Plane Architecture: External Platforms, Shared Connector Worker, Headless Control Plane, External Portal via ViewDoc v1, Break-Glass CLI, and Asymmetric Multi-Host Execution" width="100%">
</p>

## Implemented Control Plane (through Milestone 12)

The repository now contains a working Go control plane, not only a design baseline:

- **Headless Core and durable ledger:** SQLite-backed state, authority leases, host quotas, effective configuration, decisions, lifecycle state, execution facts, reviews, and usage telemetry.
- **Three credential-separated HTTP surfaces:** the Operator API (`/v1/view`, `/v1/stats`, `/v1/seats`, decisions, task/host commands, configuration), the connector ingress/outbound API (`/v1/ingress/*`, `/v1/outbound/*`), and the host runner API (`/v1/hosts/{hostId}/...`). Operator, connector, and host tokens are not interchangeable.
- **Execution runner and remote host runner:** read-only scouts, write-capable builders in per-task git worktrees, independent verifiers/reviewers pinned to exact commits, runner-run detached verification (with opt-in `artifactExcludes`), host heartbeats, lease fencing, stop confirmation, checkpoints, and the four-tier lifecycle (`ACTIVE → PARKED → ARCHIVED → PURGED`).
- **Adaptive execution evidence:** blast-radius rules select `single`, `builder_verifier`, or `team_of_reviewers`; acceptance requires both runner-observed verification facts and the configured independent-review floor.
- **M7/M10 ambiguity funnel:** seats record bounded technical assumptions or open structured human decisions atomically in batches (up to 5 orthogonal axes per turn, with `decision_overflow` alert when capped); resolved and amended rulings plus assumptions are carried back to both builders and reviewers.
- **M8 multi-host seats:** a host runner heartbeats its real harness capabilities, runs write work homed to it, and executes read-only seats Core places on it; remote-seat verdicts are fenced by host, seat, lease epoch, and commit.
- **M9/M10 operations & hardening:** policy-driven start gates, transient seat retry/backoff with unreachable WIP preservation, opt-in post-acceptance delivery (`rebase-merge` or `hook`) pinned to immutable accepted SHAs with detached delivery checkouts, endless wall-clock seat execution with activity-based idle watchdog (`--harness-idle-timeout`, default `15m`) and non-killing long-running alerts (`--seat-warn-after`, default `30m`), shared secret redaction before ledger/TailView persistence, per-seat usage reporting, operator telemetry via `GET /v1/stats` and `wolong stats`, and a durable decoupled HTTP webhook ingress building block in `internal/connector`.
- **M12 operator seat roster:** `GET /v1/seats` and `wolong seats` expose a bounded, keyset-paged seat roster, newest first, with per-seat usage and live per-host capacity. `seatId` and host-supplied strings are untrusted text: CLI clients must sanitize control characters and UI clients must render them as escaped plain text.
- **Connector plane:** a separate `wolong worker` process serves connection-bound outbound work through the Canonical Connector Contract. The tree currently includes the local `fake` adapter and the `beads` adapter; vendor-specific webhook normalizers can use the durable ingress building block without putting vendor logic in Core.

The normative philosophy and product requirements remain in `docs/CONCEPT.md` and `docs/PRD.md`. Implemented wire, CLI, and configuration contracts are documented in `docs/VIEW-PROJECTION.md` and `docs/CONNECTOR-CONTRACT.md`, each with a 1-to-1 Vietnamese mirror under `docs/vi/`.

## Repository Layout

```text
wolong/
├── cmd/
│   └── wolong/                    # single-binary entrypoint
├── internal/
│   ├── api/                       # Operator, connector, and host HTTP APIs
│   ├── cli/                       # serve/operator/host-runner/worker CLI commands
│   ├── connector/                 # connector worker, adapters, durable webhook ingress
│   ├── contract/                  # shared wire/config/execution contracts
│   ├── core/                      # ledger engine, decisions, lifecycle, scheduling, config
│   ├── harness/                   # harness abstraction plus claude/codex/devin drivers
│   ├── lifecycle/                 # workspace/process teardown behind checkpoints
│   ├── redact/                    # shared credential & token redaction for ledger/TailView
│   ├── runner/                    # execution loop, roles, remote-seat client, delivery
│   ├── store/                     # SQLite store and migrations
│   └── view/                      # ViewDoc, TailView, SSE invalidation projection
├── docs/
│   ├── CONCEPT.md                 # core philosophy, axioms & lifecycle
│   ├── PRD.md                     # product requirements & falsification metrics
│   ├── CONNECTOR-CONTRACT.md      # Canonical Connector Contract
│   ├── VIEW-PROJECTION.md         # ViewDoc, Operator/Config/Host APIs & CLI
│   ├── assets/                    # architecture & lifecycle SVG illustrations
│   ├── examples/
│   │   └── trustsoft-adoption.md  # reference adopter integration blueprint
│   └── vi/                        # Vietnamese 1-to-1 bilingual mirrors
├── web/                           # standalone reference ops/monitoring UI
├── go.mod
├── go.sum
└── WORKSPACE_PROTOCOL.md
```

## Build, Test, and Cross-Build

The module declares Go `1.25.1` in `go.mod`.

```sh
# Run the full test suite
go test -race ./...

# Build the single CLI/daemon binary
go build -o wolong ./cmd/wolong

# Examples of cross-builds (SQLite is the pure-Go modernc.org/sqlite driver)
CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -trimpath -o dist/wolong-linux-amd64 ./cmd/wolong
CGO_ENABLED=0 GOOS=linux  GOARCH=arm64 go build -trimpath -o dist/wolong-linux-arm64 ./cmd/wolong
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o dist/wolong-darwin-arm64 ./cmd/wolong
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o dist/wolong-windows-amd64.exe ./cmd/wolong
```

## Quickstart: Local Isolated Daemon

Build first, then start a local daemon in one terminal:

```sh
go build -o wolong ./cmd/wolong
./wolong serve --db ./wolong.db --bootstrap-local
```

`--bootstrap-local` seeds `proj_local`, `conn_local`, local principals, and `wolong-local-tokens.json` next to the database. The token file is mode `0600` and contains distinct local-only `human`, `service`, `connector`, and `host` credentials.

In a second terminal, submit a sample signal with the **connector** credential and inspect it with the **human** Operator credential:

```sh
HUMAN_TOKEN=$(python3 -c 'import json; print(json.load(open("wolong-local-tokens.json"))["human"]["token"])')
CONNECTOR_TOKEN=$(python3 -c 'import json; print(json.load(open("wolong-local-tokens.json"))["connector"]["token"])')

./wolong ingest-signal --sample --token "$CONNECTOR_TOKEN"
./wolong ps --token "$HUMAN_TOKEN"
./wolong stats --token "$HUMAN_TOKEN"
```

By default no start policy grants write authority automatically, so the sample opens a start-gate decision. Copy its decision id from `ingest-signal` or `ps`, then either grant write authority or keep the task read-only:

```sh
./wolong decide <decisionId> --choice grant_write --token "$HUMAN_TOKEN"
# or
./wolong decide <decisionId> --choice keep_read_only --token "$HUMAN_TOKEN"
```

To execute code rather than only exercise the ledger, run `serve` with the opt-in execution loop and at least one live harness driver. `--repo` is the target repository (never modified directly), `--verify-cmd` is run by the runner itself in each task worktree, and `--base-branch` optionally selects the fork/delivery base:

```sh
./wolong serve --db ./wolong.db --bootstrap-local \
  --repo /path/to/target/repo \
  --base-branch main \
  --verify-cmd 'go test ./...' \
  --claude-bin /path/to/claude
```

Equivalent live-driver flags exist for Codex (`--codex-bin`) and Devin (`--devin-bin`); see `./wolong serve --help` for their driver-specific options. For multi-project execution, use `--projects-file` with per-project `repoPath`, `baseBranch`, `verifyCmd`, and optional delivery settings as documented in `docs/VIEW-PROJECTION.md`.

## Reference Web UI (`web/`)

`web/` is an optional, standalone Reference Ops/Monitoring UI. It is not embedded in the `wolong` Go binary; it consumes `ViewDoc v1` and the Operator API through a local `/v1/*` proxy, so `wolong serve` needs no CORS weakening. Enter the Operator bearer token in the browser UI at runtime; do not bake it into the build or commit it.

Install dependencies once:

```sh
cd web && npm install
```

For a local daemon, start the Vite dev server:

```sh
npm run dev
```

The UI is served at `http://127.0.0.1:5173`; `/v1/*` requests, including unbuffered SSE, are proxied to `WOLONG_API` (default `http://127.0.0.1:7420`). To set the target explicitly:

```sh
WOLONG_API=http://127.0.0.1:7420 npm run dev
```

For a production build plus the standalone proxy server:

```sh
npm run build && WOLONG_API=http://127.0.0.1:7420 npm run serve
```

This serves the UI at `http://127.0.0.1:4173`. `npm run preview` also proxies `/v1/*`:

```sh
WOLONG_API=http://127.0.0.1:7420 npm run preview
```

To connect from a Mac Air to a remote Linux host running `wolong serve`, prefer an SSH tunnel over plain HTTP so bearer tokens stay off unencrypted networks:

```sh
ssh -N -L 7420:127.0.0.1:7420 <user>@<remote-host>
WOLONG_API=http://127.0.0.1:7420 npm run dev
# or, after npm run build:
WOLONG_API=http://127.0.0.1:7420 npm run serve
```

On Tailscale or another trusted private network, connect directly to the remote daemon:

```sh
WOLONG_API=http://<tailscale-ip>:7420 npm run dev
# or
WOLONG_API=http://<tailscale-ip>:7420 npm run serve
```

To open the UI without pasting a token, give the web server the operator token instead. It then signs every `/v1/*` request in itself and the page goes straight to the dashboard:

```sh
WOLONG_TOKEN_FILE=./data/wolong-local-tokens.json WOLONG_API=http://127.0.0.1:7420 npm run serve
# or WOLONG_TOKEN=<operator token>; a file holding only the token works too
```

In this mode anyone who can open the page acts as that operator, so the server only answers as `localhost` / `127.0.0.1`, refuses requests another origin started, and will not start on a non-loopback `HOST` unless `WOLONG_ALLOW_OPEN=1` is set. Without `WOLONG_TOKEN` / `WOLONG_TOKEN_FILE` nothing changes: the browser asks for a token and the server never holds one.

Verification commands for `web/` are:

```sh
npm run typecheck
npm run build
npm test
```

## CLI Command Overview

`wolong [--api URL] [--token TOKEN] <command>` defaults to `http://127.0.0.1:7420`, `WOLONG_API`, and `WOLONG_TOKEN`. Credential classes are enforced server-side.

| Command | Purpose | Credential / authority |
|---|---|---|
| `wolong serve --db PATH [flags]` | Run the Core daemon, HTTP APIs, local host, sweeps, and optional local execution loop | Local daemon startup; no bearer token |
| `wolong host-runner --host-id ID --workspace-root DIR (...)` | Run one host in a separate process: heartbeat, execute homed write work, run placed read-only seats | Host credential bound to that host only (`--host-token` or `WOLONG_HOST_TOKEN`) |
| `wolong worker --connection ID [flags]` | Run the connector worker pool for outbound deliveries and adapter polling | Connector token bound to the connection |
| `wolong ps [--json|--view]` | Render a one-shot principal-scoped `ViewDoc` snapshot | Operator token |
| `wolong stats [--project ID] [--since UNIX_MS] [--until UNIX_MS] [--json]` | Render usage, decision, review, stuck-loop, blocked, and task telemetry | Operator token |
| `wolong seats [--project ID] [--host ID] [--task ID] [--state active\|released\|all] [--since UNIX_MS] [--limit N] [--cursor C] [--json]` | Render the seat roster, newest first, with per-seat usage and per-host capacity | Operator token |
| `wolong top [--once]` | Live dashboard driven by `ViewDoc` plus `view_changed` SSE | Operator token |
| `wolong tail <taskId|taskId/seatId> [--seat ID] [-f] [--json]` | Read curated seat activity (`TailView`) | Operator token |
| `wolong config get|put <resource> ...` | Read or versioned-write `routing`, `policy`, `connections`, or `identity-bindings` | Operator token; lateral/loosen writes are human-only and authority-checked |
| `wolong why <taskId|decisionId>` | Explain the gate, quota, floor, stop, or decision state blocking progress | Operator token |
| `wolong decide <decisionId> --choice <choiceId> [--rev N]` | Resolve an open structured decision | Operator token with the authority required by the decision tier |
| `wolong host register <hostId> ...` | Register a remote host before its first heartbeat | Human operator |
| `wolong host declare-dead <hostId> --reason "..."` | Revoke leases of an unreachable host as `lease_revoked_unconfirmed` | Human operator |
| `wolong doctor` | Surface stalls, partition/lease inconsistencies, delivery uncertainty, and operational warnings | Operator token |
| `wolong ingest-signal [--sample|--file PATH|direct flags]` | Submit one canonical signal for local/connector testing | Connector token |
| `wolong stop|pause|resume|archive|unarchive|reopen <taskId>` | Apply a task lifecycle command | Human operator |
| `wolong drain|undrain <hostId>` | Stop or resume new placement on a host | Human operator |
| `wolong version` | Print binary version and build metadata | Local CLI |

Use `./wolong --help` or `./wolong <command> --help` for the exact current flags. The CLI is intentionally break-glass/operator tooling; it is not a replacement for the external portal model described in `docs/VIEW-PROJECTION.md`.

## Documentation Map

- [`docs/CONCEPT.md`](docs/CONCEPT.md) — core philosophy, seven axioms, authority/lifecycle invariants.
- [`docs/PRD.md`](docs/PRD.md) — product requirements, v1 scope, falsification metrics.
- [`docs/CONNECTOR-CONTRACT.md`](docs/CONNECTOR-CONTRACT.md) — canonical ingress/outbound connector contract and the implemented durable webhook ingress building block.
- [`docs/VIEW-PROJECTION.md`](docs/VIEW-PROJECTION.md) — `ViewDoc`/`TailView`, Operator/Config APIs, host-runner wire surface, stats, seat roster, and CLI contracts.
- [`docs/vi/`](docs/vi/) — Vietnamese mirrors maintained with exact section-structure parity.
