# AGENTS.md — Wolong Engineering & Review Rules

Operating rules for coding agents working in this repository (`CLAUDE.md` symlinks to this file). Read the relevant spec in `docs/` before changing control-plane, runner, connector, or API behavior.

## Build & Verify

Run the full Go checks before finishing any Go change, and the `web/` checks whenever `web/` is modified:

```sh
# Go tests & static analysis (Go 1.25.1)
go test -race ./...
go vet ./...

# Zero-CGO cross-build checks (Linux / macOS / Windows)
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/wolong
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -o /dev/null ./cmd/wolong
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/wolong

# Reference Web UI
cd web && npm run typecheck && npm run build && npm test
```

## Core Architectural Invariants

- **Pure-Go, zero CGO:** Keep `CGO_ENABLED=0` green on Linux, macOS, and Windows.
  - Use `modernc.org/sqlite` and pure-Go libraries (including pure-Go WebSockets); never introduce CGO.
- **Headless Core:**
  - Zero product Web UI inside the `wolong` Go binary (`web/` stays standalone over `ViewDoc v1`).
  - Zero vendor-specific connector branching in Core (`if jira`, `if slack`, `if github`); `connectorType` is opaque metadata.
  - Zero raw external platform or LLM secrets stored in Core.
- **Host-local execution authority:**
  - Core never sends raw shell strings (`verify_cmd`, `delivery_hook`), local repo paths, or arbitrary remote URLs to hosts.
  - Execution profiles remain host-local; Core stores SHA-256 digests only, and digest changes require `human` Loosen approval.
- **Immutable `human` vs. `service` principals:**
  - Every Operator principal is strictly typed `human` or `service`, immutable in storage.
  - Mechanically refuse `service` principals on `human`-only ops (`declare_dead`, policy loosening, `irreversible`/`policy_loosen`/`start_gate` decisions, host enrollment/removal).
- **Credential & untrusted-data boundaries:**
  - Operator, connector, and host tokens are never interchangeable.
  - Treat all external payloads, seat outputs, and host-supplied strings as untrusted (`OUTSIDE TEXT IS DATA`); redact secrets before persisting to the ledger or `TailView`.
- **100% OSS-clean repository:**
  - Never commit internal hostnames, private IPs, org-private repository slugs, secret paths, private channel names, or credentials anywhere in code, tests, fixtures, or docs.

## Code & Test Style Rules (Enforced in Review)

1. **Organize tests strictly by domain/feature:**
   - Name test files after the domain or subsystem (`cleanup_test.go`, `lease_test.go`, `seats_test.go`).
   - **Never** create round-, lane-, or audit-named test files (`*_remediation_test.go`, `*_rev2_test.go`, `*_audit_test.go`, `*_proof_debt_test.go`, `*_w3_rules_test.go`).
   - **Never** tag test names with internal review codes (`B3`, `W3`, `X2`).
   - Add regression and invariant cases as subtests or table rows in the relevant domain test file.
2. **Keep tests fast with shared fixtures:**
   - Prefer shared test fixtures and compact table-driven tests.
   - Avoid re-running full migration chains or fresh git repo initialization for every small assertion.
   - Keep `go test -race` fast (`< 60s` per package target).
3. **Keep Go files focused and DRY:**
   - Target ~300–700 lines per Go file; split along clear responsibility boundaries before files balloon past ~1,000 lines.
   - Factor repeated validation, wire mapping, and error wrapping into small helpers.
4. **Keep documentation concise and English-only:**
   - No duplicate bilingual mirrors (`docs/vi/`).
   - Prefer short bullets and compact tables over wall-of-text paragraphs.
   - Never leave stale commit hashes or internal audit IDs in normative specs.

## Normative Specs

- [`docs/CONCEPT.md`](docs/CONCEPT.md) — philosophy, seven principles, authority & lifecycle invariants.
- [`docs/PRD.md`](docs/PRD.md) — v1 scope, functional/non-functional requirements, falsification metrics.
- [`docs/CONNECTOR-CONTRACT.md`](docs/CONNECTOR-CONTRACT.md) — Canonical Connector Contract, `delivery_uncertain`, durable webhook ingress.
- [`docs/VIEW-PROJECTION.md`](docs/VIEW-PROJECTION.md) — `ViewDoc v1`, `TailView`, Operator/Config/Host APIs, `/v1/stats`, `/v1/seats`, CLI.
- [`docs/MULTI-HOST.md`](docs/MULTI-HOST.md) — 4-tier topology, outbound WS + fenced REST, WIP mirror, SLP squads, two-UID isolation.
