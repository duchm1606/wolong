# Workspace Protocol — Wolong (`wolong`)

> Repository root protocol for `wolong`. The Human/project owner owns this file;
> the Lead must read it in full before orchestrating; Peers never read it (the
> Lead excerpts relevant constraints into task briefs); the Supervisor reads it
> only when assigned to create, audit, or update it.

## Status

- owner: Human / project owner (`duchoang`)
- version: 2
- last_reviewed: 2026-11-25
- applies_to: repository root (`wolong`)
- readers: Lead; Supervisor only when assigned to audit or update

## Project characteristics

- criticality: High — Wolong is a headless autopilot control plane that holds
  fenced write/acceptance authority leases, host quotas, decision ledgers, and
  bidirectional external platform connectors across coding-agent harnesses.
- dominant risks:
  - Silent authority or policy breaches (untrusted signal text elevating write
    leases, `service` principals performing `human`-only actions, or auto-closing
    decisions on expiry/free-text).
  - Split-brain write ownership or stale-epoch writes across hosts/partitions.
  - Vendor-specific branching leaking into Headless Core (violating the
    Canonical Connector Contract).
  - Secret/credential leakage from the Connector layer into Core, Leads, or
    Peers.
  - Contract drift between normative specs (`docs/CONCEPT.md`, `docs/PRD.md`,
    `docs/CONNECTOR-CONTRACT.md`, `docs/VIEW-PROJECTION.md`) and implementation,
    or tests weakened to stay green ("proof debt").
- expensive-to-reverse decisions:
  - Initial core language, runtime, storage engine, and monorepo/package layout.
  - Canonical ledger schema, fenced `leaseEpoch` semantics, and partition
    fail-closed state machine.
  - Wire contracts: Canonical Connector Contract envelopes/receipts, `ViewDoc v1`
    projection schema, and Operator/Config API auth (`human` vs `service`).
  - Evidence Floor / blast-radius rules and 4-tier session lifecycle
    (`ACTIVE -> PARKED -> ARCHIVED -> PURGED`) teardown semantics.
- external side effects:
  - `git push`, GitHub issue/PR mutations, public OSS releases, and any live
    external platform credentials/webhooks (Jira, Slack, Telegram, GitHub).

## Authority

- Lead may decide:
  - Internal module decomposition, reversible implementation details, and
    intra-task sequencing that preserve all normative contracts in `docs/`.
  - Task class selection and escalation above the Evidence Floor (raising review
    rigor, dispatching a read-only Scout/Architect, or convening a Dual Council).
  - Technical acceptance of implementation handbacks backed by external
    verifiable facts and required independent review.
- Discuss and decide jointly with Human owner:
  - Tech stack, storage, and foundational architecture choices during bootstrap.
  - Any proposed change to normative contracts in `docs/` (`CONCEPT.md`,
    `PRD.md`, `CONNECTOR-CONTRACT.md`, `VIEW-PROJECTION.md`) or bilingual parity
    scope (`docs/vi/`).
  - Trade-offs surfacing from a Dual Council (product behavior, operational cost,
    security vs. ergonomics) and any non-trivial scope adjustment.
  - Enabling `Best of N` for a specific task.
- Human must decide (and prohibited without explicit authority):
  - Loosening any security, authority, or Evidence Floor rule.
  - External side effects: `git push`, creating/closing public releases,
    connecting live credentials/webhooks, or mutating external trackers beyond
    explicit task scope.
  - Any modification to `WORKSPACE_PROTOCOL.md` itself.

## Issue tracker

- tracker: `GitHub Issues`
- who may create or close issues: Human owner by default; Lead only when
  explicitly authorized in the active mandate.

Never let a seat invent tracker state: an issue that was never read is
`UNKNOWN`, not open or closed. Until a GitHub remote is configured and active
for this repository, the Lead's brief is the record of scope and the closing
report is the record of outcome.

## Task classes

Select the smallest research-backed pattern the work earns. Escalate on
observed evidence or blast radius; never run multi-agent ceremony by vibe.

### Tiny / bounded

- one Engineer (`devin-peer/swe-2-1-medium`, thinking `high`) with a thin brief
  (the Lead never implements)
- targeted verification (tests/typecheck/lint); Lead counter-review on handback
- independent Reviewer optional unless touching a sensitive surface

### Cross-module / lifecycle-sensitive (builder + verifier)

- one read-only Architect/Scout before implementation when framing or contract
  boundaries are uncertain
- one Engineer (`peer/claude-sonnet-5-5` for hard/core work;
  `devin-peer/swe-2-1-medium` for bounded work) with isolated write scope
- one fresh, read-only independent Reviewer (`peer/claude-opus-5-5`) on a
  stable candidate — never let a model be the sole judge of its own work

### Parallel lanes (split into lanes)

- use only when subtasks have strictly disjoint file/directory ownership; keep
  coupled, sequential, or overlapping-file work in a single assignment
- declare lane path boundaries and shared seam files in the plan before
  spawning writers:
  - seam files (built and frozen first by a single owner): shared contract
    schemas, ledger/event types, config types, and build/workspace manifests
  - independent lanes (bootstrapped Go package boundaries):
    - `core` (`internal/core`, `internal/store` — control plane ledger, leases, quotas, policy engine)
    - `connectors` (`internal/connector` — shared connector worker pool & vendor adapters)
    - `api-view` (`internal/api`, `internal/view` — HTTP Operator/Config API & `ViewDoc v1` projection)
    - `cli` (`internal/cli`, `cmd/wolong` — break-glass CLI/TUI `wolong`)
    - `harness` (`internal/harness` — harness driver interface & adapters)
    - `docs` (`docs/`, `docs/vi/` — normative specs & bilingual mirrors)
- concurrent writers run in separate worktrees; Lead owns integration,
  conflict resolution via a single owner, and post-merge verification

### Large change review gate (team of reviewers / dual-lane review)

- trigger: any change touching `> 2` core subsystems, post-merge multi-lane
  integration, or any declared sensitive surface:
  - authority leases, `leaseEpoch` fencing, start gate, or `human` vs `service`
    principal enforcement
  - ingress dedup, outbound idempotency/receipts, or untrusted-input framing
  - multi-host quota/partition fail-closed state machine or 4-tier lifecycle
    teardown
  - Canonical Connector Contract, `ViewDoc v1`, or Config API schema changes
  - credential isolation, secrets handling, or CI/release workflows
- 2–3 fresh, read-only Reviewers in parallel on one frozen candidate:
  - Primary strong reviewer: `peer/claude-opus-5-5`
  - Secondary economical reviewer (direct API via LLMHub, no delegate):
    `codex-peer/deepseek-v4-1-flash-1017`
  - Optional third lens when blast radius warrants: a second fresh
    `peer/claude-opus-5-5` or `devin-peer/gpt-6-2-astra-medium` seat
- assign each reviewer a distinct primary lens (e.g., (1) authority/security &
  untrusted-input boundaries, (2) state/concurrency/lease & partition safety,
  (3) contract compliance & test proof-debt) without restricting any seat from
  reporting material defects outside its lens
- distinct from outside-the-room `ultra-review` (which runs at plan closure,
  not per slice)

### Architecture lock-in / optional escalations

- **Council (dual-lane design council):** `enabled: yes`
  - trigger: open-ended or expensive-to-reverse design/architecture decisions
    where no automatic test can decide (bootstrap stack/layout, ledger & lease
    model, wire contracts, major subsystem designs)
  - composition: two sealed read-only seats in parallel —
    `devin-peer/claude-fable-5-2-medium` (thinking `high`) and
    `devin-peer/gpt-6-2-astra-medium` (thinking `high`)
  - mechanics: follow `protocol/council.md` (`COUNCIL QUESTION -> sealed SEAT
    REPORTs -> RECONCILE OUTPUT`); no voting or group chat; Lead issues one
    binding technical verdict or brings unresolved product/architecture
    trade-offs to discuss and decide jointly with the Human owner
- **Best of N (deterministic evals only):** `enabled: owner-gated`
  - trigger: off by default; may be activated **only** when explicitly decided
    by the Human owner for a hard task or optimization that has a fixed
    automatic test/eval harness (`command` pinned in the brief)
  - cap: `N <= 3` disposable isolated worktrees; Lead selects one winner
    strictly by measured eval output and archives/removes the rest; never use
    without an automatic verifier

## Ownership and workspaces

- one writer per moving scope
- concurrent writers require separate worktrees (`isolation: "worktree"`)
- no overlapping file ownership between active writers
- review only a stable, frozen candidate (commit SHA or clean diff snapshot)
- Lead owns handback acceptance, worktree integration, and post-merge
  verification; Lead never edits repository files directly

## Routing

Pinned per-role routing for `wolong` (verified against live Paseo `list_models`
and `list_providers`; the Lead must not re-derive routing per task):

| Role / Task Tier | Provider / Model ID | `settings.modeId` | `settings.thinkingOptionId` | Notes |
|---|---|---|---|---|
| **Lead** | `devin-lead/gemini-4-neon-high` | `bypass` | `medium` | Exact Devin base model ID (`gemini-4-neon-high`), effort controlled via `thinkingOptionId: "medium"` |
| **Hard / Core Builder & Architect** | `peer/claude-sonnet-5-5` | `bypassPermissions` | `high` | Core ledger, leases, multi-host quotas, lifecycle, cross-module refactors, complex architecture *(read-only by brief law when acting as Architect)* |
| **Easy / Bounded / Lane Builder** | `devin-peer/swe-2-1-medium` | `bypass` | `high` | Bounded features, isolated parallel lanes, routine tests, docs, small fixes |
| **Reviewer (Primary / Single)** | `peer/claude-opus-5-5` | `bypassPermissions` *(read-only by brief law)* | `high` | Independent read-only verifier / reviewer on frozen candidates |
| **Reviewer (Dual-Lane Secondary)** | `codex-peer/deepseek-v4-1-flash-1017` | `full-access` *(read-only by brief law)* | `high` | Direct LLMHub API (no delegate); fast_mode stays OFF (`do not pass features.fast_mode`). Fallback if `codex-peer` is unavailable: `devin-peer/deepseek-v4-1-flash-1017-high` (`bypass`, `high`) |
| **Dual Council — Seat A** | `devin-peer/claude-fable-5-2-medium` | `bypass` *(read-only by brief law)* | `high` | Sealed design/architecture proposal |
| **Dual Council — Seat B** | `devin-peer/gpt-6-2-astra-medium` | `bypass` *(read-only by brief law)* | `high` | Sealed design/architecture proposal |

Devin ACP model contract: always pass exact base model IDs returned by
`list_models` (e.g., `gemini-4-neon-high`, `swe-2-1-medium`,
`claude-fable-5-2-medium`, `gpt-6-2-astra-medium`) and control reasoning effort
exclusively via `settings.thinkingOptionId`. Never invent synthetic suffixes.

## Brief discipline

- every writable-owner brief must explicitly forbid stopping to offer the Lead
  a menu of implementation options; the owner exercises its own judgment inside
  its scope. A genuinely cross-boundary decision is a single short, concrete
  yes/no approval question — never an option-selection ritual
- council and review briefs are short and sufficient, never reveal or hint at
  the Lead's preferred answer, and never pre-solve; for reviews, do not
  restrict what a seat may report or anchor it to a verdict — give the stable
  artifact (commit/diff), governing spec/constraints, and the open question (in
  multi-reviewer passes, a seat may receive a primary lens while remaining free
  to report any material defect outside it)
- all seats run in unattended bypass/full-access mode (`bypassPermissions` for
  Claude `peer`, `bypass` for `devin-*`, `full-access` for `codex-peer`); for
  every read-only seat (Architect, Scout, Reviewer, Council), the brief must
  state `READ-ONLY: do not modify, create, or delete any repository files`
  explicitly

## Context budget

- after a long-context owner hands back, if its context consumption exceeds
  ~45% of the model window, compact that owner before further work or start a
  fresh owner when clean context is the safer continuation; preserve ownership
  truth and durable handback artifacts across either transition — never
  silently continue a context-heavy owner

## Ultra-review gate

- ultra-review runs outside the room (human session), never as a seat
- do not run it after every slice or remediation; default is one run at plan
  closure
- mid-plan runs only at a stable checkpoint that completes an end-to-end
  capability, freezes a dependency foundation, or crosses a hard-to-reverse
  wire/storage/migration/ownership/security boundary
- never on unfinished composition, pending validation, or known later work
- after findings: focused Peer follow-up through the Lead; re-run only for a
  materially new convergence claim
- brief active peers only at handback, never by interrupting them

## Escalation

- `CHALLENGE`: a recorded choice, spec clause, or premise fails on evidence
- `DECISION_REQUEST`: another owner/API/scope, a normative `docs/` change, or a
  decision outside the assignee's authority is required (escalate upward to
  discuss and decide jointly with the Human owner when it crosses Lead
  authority)
- `BLOCKED`: authority, prerequisite, external state, or owner decision missing

## Verification

- exact checks by task class (pinned for the Go bootstrap stack):
  - Baseline commands: `go build ./cmd/wolong`, `go vet ./...`, `go test -race -count=1 ./...`.
  - `Tiny / bounded`: `go vet` + targeted `go test -race -count=1` for touched packages, followed by full `go test -race -count=1 ./...` before handback.
  - `Cross-module / lifecycle-sensitive`: `go build ./cmd/wolong`, `go vet ./...`, full `go test -race -count=1 ./...` + fresh independent Reviewer sign-off.
  - `Parallel lanes`: per-lane `go vet` & `go test -race -count=1` before merge + full `go build ./cmd/wolong && go vet ./... && go test -race -count=1 ./...` on the combined candidate.
  - `Large change / sensitive surface`: full `go build ./cmd/wolong && go vet ./... && go test -race -count=1 ./...` + adversarial/edge-case tests (partition, stale epoch, duplicate webhook, prompt-injection framing, `service`-principal rejection) + Dual/Team of Reviewers sign-off.
- candidate identity requirements: every review and acceptance record names the
  exact git commit SHA (or worktree branch + diff hash) and the exact commands
  run with observed pass/fail outputs.
- independent-review triggers: any non-trivial code change, any contract/schema
  change, or any touch to a sensitive surface listed under Large change review
  gate.
- subjective evidence requirements: for API/CLI/UX ergonomics (`wolong` CLI/TUI
  and `ViewDoc v1` payloads), include concrete example payloads or captured CLI
  output, not prose claims.

## Project-specific anti-patterns

1. **Vendor logic leaking into Headless Core**
   - signal: Jira, Slack, GitHub, or Telegram strings, payload parsers, or
     conditional branches appearing inside core orchestration modules.
   - evidence required: file path + line reference in core package.
   - open question: Can this behavior be expressed through the Canonical
     Connector Contract without core knowing the vendor?
   - allowed response: Reject handback; move vendor translation into the
     Connector Worker adapter or escalate a contract amendment to the Owner.

2. **Test weakening / proof debt on authority or chaos invariants**
   - signal: assertions relaxed, mocks bypassing real fencing/dedup/principal
     checks, or self-reported status accepted without external verifiable facts.
   - evidence required: diff of test/assertion change and the behavioral claim
     it purports to prove.
   - open question: Does this test actually fail if the invariant (single
     closure, stale-epoch rejection, human-only gate) is broken?
   - allowed response: Reject handback; require a falsifying test before
     acceptance.

3. **Premature parallelism on coupled state**
   - signal: multiple writer lanes assigned to overlapping files or tightly
     coupled core state transitions before seam contracts are frozen.
   - evidence required: overlapping file paths in active briefs or repeated
     merge/interface conflicts.
   - open question: Should this work collapse to a single `peer/claude-sonnet-5-5`
     owner until seam interfaces stabilize?
   - allowed response: Pause secondary lane, consolidate ownership under one
     writer, and resume parallelism only on disjoint paths.

4. **Silent spec drift**
   - signal: implementation diverges from `docs/CONCEPT.md`, `docs/PRD.md`,
     `docs/CONNECTOR-CONTRACT.md`, or `docs/VIEW-PROJECTION.md` without a
     recorded decision.
   - evidence required: exact spec clause vs. implemented behavior.
   - open question: Is this an implementation bug or a deliberate spec change
     that requires Owner discussion?
   - allowed response: Fix code to match spec, or emit `DECISION_REQUEST` to
     discuss updating the spec with the Owner.

## Documentation discipline

- record only non-obvious decisions — never what the code already shows
  (example: "decision closure uses ledger commit order rather than connector
  timestamp because X", so a later reviewer does not suggest changing it back)
- keep `docs/` and `docs/vi/` aligned whenever a normative spec changes
- keep only active plans; delete completed plans after commit+push (leftover
  plans pollute later agents' searches)
- tiny tasks skip the plan step entirely
- Lead `create_agent` reference parameters (pinned so Lead does not re-derive
  per task):
  - Hard/Core Builder: `provider: "peer/claude-sonnet-5-5"`,
    `settings: { modeId: "bypassPermissions", thinkingOptionId: "high" }`
  - Easy/Bounded/Lane Builder: `provider: "devin-peer/swe-2-1-medium"`,
    `settings: { modeId: "bypass", thinkingOptionId: "high" }`
  - Primary Reviewer: `provider: "peer/claude-opus-5-5"`,
    `settings: { modeId: "bypassPermissions", thinkingOptionId: "high" }`
  - Dual Reviewer (economical, direct LLMHub):
    `provider: "codex-peer/deepseek-v4-1-flash-1017"`,
    `settings: { modeId: "full-access", thinkingOptionId: "high" }`
  - Dual Council Seat A: `provider: "devin-peer/claude-fable-5-2-medium"`,
    `settings: { modeId: "bypass", thinkingOptionId: "high" }`
  - Dual Council Seat B: `provider: "devin-peer/gpt-6-2-astra-medium"`,
    `settings: { modeId: "bypass", thinkingOptionId: "high" }`

## Protocol evolution

- Supervisor records causal evidence in `~/.paseo/orchestration/SUPERVISOR_NOTEBOOK.md`
- Human approves material authority, routing, or gate changes
- preserve version history (`version` + `last_reviewed`)
- review after bootstrap stack lock-in (to pin exact build/test commands and
  lane paths), after any repeated anti-pattern, or after a major architecture
  change
