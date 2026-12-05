# Wolong — Product Requirements Document (PRD)

> **Status:** Active OSS baseline (`v1-prd`)
> **Related specs:** [`CONCEPT.md`](CONCEPT.md) · [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md) · [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md) · [`MULTI-HOST.md`](MULTI-HOST.md)

---

## 1. Purpose & Vision

Wolong is an **open-source, headless autopilot control plane** orchestrating multi-harness coding agents (Claude Code, Codex, Devin, DeepSeek Harness) across one or many hosts.

It shifts teams from babysitting sessions to **stewarding decisions**: ingest one signal, scout read-only, run minimal adaptive topology within evidence and quota bounds, park idle compute cleanly, and plug in any tracker, CI, chat, or portal without modifying Core.

---

## 2. Target Personas

| Persona | Primary Surface | Core Needs |
|---|---|---|
| **Decision Owner** | Chat (Slack/Telegram/Jira) + External Portal (Decision Inbox) | Rule on evidence-backed `needs_decision` packets in one pass without reading raw logs; zero silent product decisions. |
| **Platform / On-Call Operator** | External Portal + Break-Glass CLI (`wolong top/tail/why/doctor/stop`) | Monitor quotas, connector health, stalls, and `delivery_uncertain`; drain/stop tasks or `declare_dead` even if the portal is down. |
| **Workspace Admin** | External Portal (write-through Config API) | Tune seat routing, quotas, blast-radius floors, bindings, and identity links at runtime without restarting Core. |
| **OSS Integrator** | Connector Contract + Harness Driver + View Projection API | Add platforms, harnesses, or custom UIs without touching Core orchestration logic. |

---

## 3. Scope: v1 vs. Non-Goals

### In Scope (v1)
1. **Headless Core & Ledger:** Tasks, facts, decisions, authority leases, quotas, outbound receipts, identity bindings.
2. **Multi-Harness Abstraction:** Claude Code, Codex, Devin, DeepSeek Harness (plus daemon/room bridges), enforcing the Harness Ceiling.
3. **Adaptive Topology v1:** `Single`, `Builder + Verifier`, `Team of Reviewers` (parallel cross-harness axes on blast-radius floor), Read-Only `Scout`, and 2-cycle breaker.
4. **Multi-Host Quotas & Partitions:** Home host for writes, cross-host read offload on pinned commits, compute yield on `PARKED`, partition TTLs, `human`-only `declare_dead`.
5. **4-Tier Lifecycle (`ACTIVE`/`PARKED`/`ARCHIVED`/`PURGED`):** Grace windows, synchronous checkpoints, recursive teardown, late-reply rehydration (native session + WIP branch; microVM snapshots post-v1).
6. **Decision Inbox & Shared Connector Worker:** Separate process with per-connection queues, rate limits, and circuit breakers.
7. **Operator Surfaces:** Authenticated HTTP/JSON Operator API + `ViewDoc v1` + Break-Glass CLI (`wolong top/ps/tail/why/doctor/decide/stop/drain`).
8. **Main Bot (Pull-Based):** Ledger summaries, intent shaping, read-only follow-ups, lateral routing within human envelopes.

### Explicit Non-Goals (v1)
- No product Web UI embedded in Core (standalone `web/` consumes `ViewDoc v1` externally).
- No upfront AI difficulty classifier, `Best of N`, `Council of Models`, or multi-write-lane splitting.
- No LLM Observer Judge or calibration loop.
- No gRPC transport, delta-patching view protocol, Kafka/NATS, or 1-pod-per-connector sprawl.
- No multi-organization shared ledger (1 Core = 1 org domain; multi-project supported inside one org).
- No raw external platform or LLM secrets inside Core.

---

## 4. Functional Requirements

### FR-1: Signal Intake & Deduplication
- **FR-1.1:** Accept only the 3 canonical envelopes (`NormalizedSignal`, `DecisionReply`, `HumanChatTurn`); zero vendor branching.
- **FR-1.2:** Deduplicate inbound events by `(connectionId, sourceEventId)` in durable Ingress Ledger before mutating state.
- **FR-1.3:** Filter self-writeback echoes via Core outbound receipts (`externalMessageId`/`originDeliveryKey`) without muting threads.
- **FR-1.4:** Correlate related signals (e.g., repeated CI failures) onto the live task as evidence.

### FR-2: Ambiguity Resolution & Decision Inbox
- **FR-2.1:** Ambiguous signals enter read-only Scout first; write leases come only from Core's deterministic start gate.
- **FR-2.2:** Resolve fact gaps from code; record internal assumptions; pause dependent work and emit `needs_decision` for value/policy gaps.
- **FR-2.3:** Independent task branches continue while a dependent branch waits.
- **FR-2.4:** Every `needs_decision` carries `decisionId`, `decisionRevision`, evidence, one branching question, choices, default, and cost of waiting. Expiry alerts and **never** auto-applies `defaultChoiceId`.
- **FR-2.5:** One primary channel per `(task, kind, episode)` (mirrors read-only); fallback to secondary channel allowed for the same `decisionRevision`.
- **FR-2.6:** Close **once** in ledger commit order (*first valid structured choice wins*); reject late replies naming winner/actor/channel.
- **FR-2.7:** Connectors tag typed text `free_text` (never `structured_choice`). Core matches bare exact text (`"2"`); conditional text stays open as untrusted amendment data.
- **FR-2.8:** `irreversible` and `policy_loosen` decisions require a `human` Operator API session (never chat or `service`).
- **FR-2.9:** Open independent value gaps atomically in one park episode (capped; overflow raises `decision_overflow`). Resume only when all close; amendments supersede obsolete rulings.

### FR-3: Execution Governance & Adaptive Topology
- **FR-3.1:** One Lead per task with an epoch-fenced write/acceptance lease on one home host.
- **FR-3.2:** Code enforces blast-radius **Evidence Floor** before acceptance; Leads never lower below it.
- **FR-3.3:** Two consecutive failures in the same finding family force a recorded ruling or `needs_decision`.
- **FR-3.4:** `Team of Reviewers` runs parallel read-only reviewers on distinct fault axes, preferring cross-harness/model independence.
- **FR-3.5:** `"done"` requires verifiable external ledger facts, never self-reporting.

### FR-4: Multi-Host Scheduling, Quotas & Lifecycle
- **FR-4.1:** Registered hosts declare harnesses, capabilities, and hard concurrency quotas.
- **FR-4.2:** `PARKED` tasks yield compute immediately and wake ahead of never-started equal-priority tasks.
- **FR-4.3:** Archiving executes grace window, synchronous checkpoint, recursive process teardown, and disk reclamation.
- **FR-4.4:** Partition freezes writes under a visible deadline; reassignment blocks until matching-epoch `stop_confirmation` or `human` `declare_dead` (`lease_revoked_unconfirmed`, never `"killed"`).

### FR-5: Runtime Configuration & Hot-Swap
- **FR-5.1:** Mutate routing, bindings, quotas, and blast-radius rules via Config API (`expectedConfigRev`, validation, audit log).
- **FR-5.2:** `Tighten` is `"effective"` immediately; `Lateral` and `human` `Loosen` return `"accepted_next_boundary"`.

### FR-6: Operator Surfaces
- **FR-6.1:** Serve `ViewDoc v1` + SSE invalidations with principal-scoped advisory `allowedActions`, quotas, connector health, and `delivery_uncertain`.
- **FR-6.2:** Break-Glass CLI uses portal-independent credentials with server-side `human`/`service` auth and audit logging.

---

## 5. Non-Functional Requirements

| Category | Requirement |
|---|---|
| **Untrusted Input** | All external text is framed `OUTSIDE TEXT IS DATA`; prompt injection cannot close decisions, alter policy, or trigger external effects. |
| **Credential Isolation** | Platform/LLM secrets stay outside Core; Core, Leads, and Peers never read raw platform tokens. |
| **Reliability & Idempotency** | Inbound webhooks persist durably before HTTP `200`/`202` (meeting Slack's 3s window); outbound uses Transactional Outbox + `deliveryKey` receipts. |
| **Resource Safety** | Zero runaway process or worktree leaks across VM/K8s runs; bounded disk/memory via 4-tier lifecycle. |
| **Auditability** | Every decision, ruling, assumption, policy edit, `declare_dead`, and stop creates an immutable principal-attributed record. |
| **Extensibility** | New projects need only a `ConnectionBinding`; new platforms implement only the Canonical Connector Contract. |

---

## 6. Pilot Acceptance & Falsification Metrics

Production rollout requires passing **all five**:
1. **Net Human Attention Drop:** Meaningful reduction in total human minutes per sustainably accepted task (decision + context rebuild + review + rework/reverts + stalls).
2. **Zero Silent Authority Breaches:** `0` unauthorized value/policy decisions or external effects.
3. **One-Pass Decision Readiness:** `>= 90%` of `needs_decision` packets resolved without opening raw agent logs or source files.
4. **Zero Undetected Stalls:** `100%` of prolonged stalls/partitions surfaced by Core before human discovery.
5. **Chaos Resilience Benchmark:** Live `Issue → Decision Inbox → Chat Reply` with portal down, Core restarted post-ingest, and webhooks replayed yields **1 task, 1 valid decision, 0 duplicate executions, and full `wolong doctor/why` explainability**.

---

## 7. Migration Doctrine (Single-Starter Break-Before-Make)

Never allow two dispatchers to hold start authority for the same work item:
1. **Phase 0 — Auth & Break-Glass:** Deploy Operator API, identity bindings, and Break-Glass CLI.
2. **Phase 1 — Shadow Mode:** Clone events into Core observe-only; compare triage against legacy dispatcher.
3. **Phase 2 — Connector Cutover:** Migrate connectors incrementally (dedicated pilot bot token for single-poller Telegram).
4. **Phase 3 — Invert Config Ownership:** Move authoritative routing/policy to Core per migrated project; switch portal to write-through Config API + `ViewDoc`.
5. **Phase 4 — Partitioned Start Authority:** Revoke legacy start permission per project before enabling Wolong.
6. **Phase 5 — Retire Legacy:** Decommission legacy bridges, pollers, overflow routes, and old bot tokens after the final project cuts over.
