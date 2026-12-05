# Wolong (`wolong`)

**A delegated, evidence-driven autopilot control plane for multi-harness coding agents.**

Wolong sits above coding-agent harnesses (Claude Code, Codex, Devin, and others) to turn an external signal — a ticket, failing CI run, or review event — into governed execution across one or many hosts while minimizing **total human attention**.

> Wolong optimizes for **ready decisions**: absorb everything inside delegated authority with minimal ceremony, halt cleanly at authority or value boundaries, and surface only human decisions with enough evidence to rule in one pass.

<p align="center">
  <img src="docs/assets/architecture-overview.svg" alt="Wolong Control Plane Architecture" width="100%">
</p>

## Implemented Control Plane

- **Headless Core & SQLite ledger:** Durable tasks, fenced authority leases, host quotas, effective config, decisions, lifecycle state, execution facts, reviews, and usage telemetry (`modernc.org/sqlite`, zero CGO).
- **Three credential-separated HTTP surfaces:** Operator API (`/v1/view`, `/v1/stats`, `/v1/seats`, decisions, commands, config), Connector API (`/v1/ingress/*`, `/v1/outbound/*`), and Host Runner API (`/v1/hosts/{hostId}/...`). Token classes are never interchangeable.
- **Execution & multi-host runners:** Read-only scouts, isolated per-task git worktrees, detached exact-commit verification (`artifactExcludes`) and independent reviewers, host heartbeats, lease fencing, stop confirmation, checkpoints, and 4-tier lifecycle (`ACTIVE → PARKED → ARCHIVED → PURGED`).
- **Adaptive evidence & funnel:** Blast-radius rules pick `single`, `builder_verifier`, or `team_of_reviewers`; acceptance requires runner facts + review floor. Seats record assumptions or open atomic multi-question decisions (cap `5`, `decision_overflow`).
- **Hardening & delivery:** Start-gate policies, retry/backoff with crash WIP preservation, detached delivery (`rebase-merge`/`hook`), idle watchdog (`15m`) + soft warn (`30m`), and credential redaction.
- **Telemetry & ingress:** `GET /v1/stats` (`wolong stats`), keyset-paged `GET /v1/seats` (`wolong seats`), and durable webhook ingress in `internal/connector`.
- **Connector plane:** Separate `wolong worker` serving connection-bound outbound work over the Canonical Connector Contract (`fake` and `beads` adapters included; zero vendor logic in Core).

## Repository Layout

```text
wolong/
├── cmd/wolong/                # single-binary CLI/daemon entrypoint
├── internal/
│   ├── api/                   # Operator, connector, and host HTTP APIs
│   ├── cli/                   # serve/operator/host-runner/worker commands
│   ├── connector/             # connector worker, adapters, durable webhook ingress
│   ├── contract/              # shared wire/config/execution contracts
│   ├── core/                  # ledger engine, decisions, lifecycle, scheduling, config
│   ├── harness/               # harness interface + claude/codex/devin drivers
│   ├── lifecycle/             # checkpoint-backed workspace & process teardown
│   ├── redact/                # shared secret/token redaction for ledger & TailView
│   ├── runner/                # execution loop, roles, remote-seat client, delivery
│   ├── store/                 # SQLite store and migrations
│   └── view/                  # ViewDoc, TailView, SSE invalidation projection
├── docs/
│   ├── CONCEPT.md             # core philosophy, seven axioms & lifecycle
│   ├── PRD.md                 # product requirements & falsification metrics
│   ├── CONNECTOR-CONTRACT.md  # Canonical Connector Contract & webhook ingress
│   ├── VIEW-PROJECTION.md     # ViewDoc, Operator/Config/Host APIs, stats, seats, CLI
│   ├── MULTI-HOST.md          # multi-host architecture, WS/RPCs, WIP mirror, isolation
│   ├── assets/                # architecture & lifecycle SVGs
│   └── examples/
│       └── trustsoft-adoption.md  # reference adopter integration blueprint
├── web/                       # standalone reference ops/monitoring UI
├── AGENTS.md                  # engineering & review rules for coding agents
├── CLAUDE.md -> AGENTS.md     # symlink for Claude Code
└── WORKSPACE_PROTOCOL.md
```

## Build, Test & Cross-Build

Requires Go `1.25.1` (`go.mod`).

```sh
go test -race ./...
go vet ./...
go build -o wolong ./cmd/wolong

# Zero-CGO cross-builds (pure-Go modernc.org/sqlite)
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -o dist/wolong-linux-amd64 ./cmd/wolong
CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -o dist/wolong-linux-arm64 ./cmd/wolong
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -o dist/wolong-darwin-arm64 ./cmd/wolong
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o dist/wolong-windows-amd64.exe ./cmd/wolong
```

## Quickstart: Local Isolated Daemon

Start Core with `--bootstrap-local` (seeds `proj_local`, `conn_local`, principals, and `0600` `wolong-local-tokens.json` with separate `human`, `service`, `connector`, and `host` tokens):

```sh
go build -o wolong ./cmd/wolong
./wolong serve --db ./wolong.db --bootstrap-local
```

In a second terminal, ingest a sample signal as `connector` and inspect/decide as `human`:

```sh
HUMAN_TOKEN=$(python3 -c 'import json; print(json.load(open("wolong-local-tokens.json"))["human"]["token"])')
CONNECTOR_TOKEN=$(python3 -c 'import json; print(json.load(open("wolong-local-tokens.json"))["connector"]["token"])')

./wolong ingest-signal --sample --token "$CONNECTOR_TOKEN"
./wolong ps --token "$HUMAN_TOKEN"
./wolong stats --token "$HUMAN_TOKEN"
./wolong decide <decisionId> --choice grant_write --token "$HUMAN_TOKEN"
```

To execute code against a target repo (never modified directly; verified in detached checkouts), add a live harness (`--claude-bin`, `--codex-bin`, or `--devin-bin`; see `--projects-file` in [`docs/VIEW-PROJECTION.md`](docs/VIEW-PROJECTION.md) for multi-project setups):

```sh
./wolong serve --db ./wolong.db --bootstrap-local \
  --repo /path/to/target/repo --base-branch main \
  --verify-cmd 'go test ./...' --claude-bin /path/to/claude
```

## Reference Web UI (`web/`)

Standalone React/Vite ops UI outside the Go binary. Proxies `/v1/*` (including SSE) to `WOLONG_API` (default `http://127.0.0.1:7420`), keeping Core free of CORS weakening.

```sh
cd web && npm install
WOLONG_API=http://127.0.0.1:7420 npm run dev          # http://127.0.0.1:5173
npm run build && WOLONG_API=http://127.0.0.1:7420 npm run serve  # http://127.0.0.1:4173
```

- **Remote Core:** SSH tunnel (`ssh -N -L 7420:127.0.0.1:7420 <user>@<host>`) or Tailscale (`WOLONG_API=http://<tailscale-ip>:7420`).
- **Auto-auth proxy:** Pass `WOLONG_TOKEN_FILE=./wolong-local-tokens.json` or `WOLONG_TOKEN=<token>` to `npm run serve` (loopback-only unless `WOLONG_ALLOW_OPEN=1`, rejects cross-origin). Otherwise the browser prompts at runtime.
- **Verify:** `npm run typecheck && npm run build && npm test`.

## CLI Command Overview

Defaults: `--api http://127.0.0.1:7420` (`WOLONG_API`), `--token` (`WOLONG_TOKEN`). Run `./wolong <cmd> --help` for exact flags.

| Command | Purpose | Auth |
|---|---|---|
| `wolong serve --db PATH [flags]` | Core daemon, HTTP APIs, sweeps, optional local runner | Local |
| `wolong host-runner --host-id ID --workspace-root DIR ...` | Remote/isolated host runner | Host token (`WOLONG_HOST_TOKEN`) |
| `wolong worker --connection ID [flags]` | Connector worker for outbound deliveries & polling | Connector token |
| `wolong ps [--json\|--view]` / `wolong top [--once]` | One-shot `ViewDoc` / live SSE dashboard | Operator |
| `wolong stats [--project ID] [--since MS] [--until MS] [--json]` | Usage, decision, review, and health telemetry | Operator |
| `wolong seats [--project ID] [--host ID] [--task ID] [--state ...] [--limit N] [--cursor C] [--json]` | Keyset-paged seat roster + host capacity | Operator |
| `wolong tail <task\|task/seat> [--seat ID] [-f] [--json]` | Curated `TailView` activity | Operator |
| `wolong why <task\|decision>` / `wolong doctor` | Blocking explanation / stalls, partitions, `delivery_uncertain` | Operator |
| `wolong config get\|put <routing\|policy\|connections\|identity-bindings>` | Versioned runtime config read/write | Operator (`lateral`/`loosen` `human`) |
| `wolong decide <decisionId> --choice <id> [--rev N]` | Resolve an open structured decision | Principal AuthZ |
| `wolong stop\|pause\|resume\|archive\|unarchive\|reopen <taskId>` | Task lifecycle commands | `human` Operator |
| `wolong host register\|declare-dead` / `wolong drain\|undrain <hostId>` | Host registration, revocation, and drain | `human` Operator |
| `wolong ingest-signal [--sample\|--file PATH\|flags]` | Submit one canonical signal | Connector token |
| `wolong version` | Print binary version and build metadata | Local |

## Documentation Map

- [`docs/CONCEPT.md`](docs/CONCEPT.md) — core philosophy, seven principles, authority & lifecycle invariants.
- [`docs/PRD.md`](docs/PRD.md) — product requirements, v1 scope, falsification metrics, migration doctrine.
- [`docs/CONNECTOR-CONTRACT.md`](docs/CONNECTOR-CONTRACT.md) — Canonical Connector Contract and durable HTTP webhook ingress.
- [`docs/VIEW-PROJECTION.md`](docs/VIEW-PROJECTION.md) — `ViewDoc`/`TailView`, Operator/Config/Host APIs, stats, seat roster, and CLI.
- [`docs/MULTI-HOST.md`](docs/MULTI-HOST.md) — multi-host 4-tier architecture, WS/fenced REST, WIP mirror, SLP squads, two-UID isolation.
- [`docs/examples/trustsoft-adoption.md`](docs/examples/trustsoft-adoption.md) — reference adopter blueprint.
- [`AGENTS.md`](AGENTS.md) ([`CLAUDE.md`](CLAUDE.md)) — build/verify commands, invariants, and code/test/doc rules for agents.
