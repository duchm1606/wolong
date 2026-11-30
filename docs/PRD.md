# Wolong — Product Requirements Document (PRD)

> **Status:** Initial OSS Repository Baseline (`v1-prd`)
> **Bilingual mirror:** [`docs/vi/PRD.md`](vi/PRD.md)
> **Related specs:** [`CONCEPT.md`](CONCEPT.md) · [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md) · [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md)

---

## 1. Purpose & Vision

Wolong is an **open-source, headless autopilot control plane** that orchestrates multi-harness coding agents (Claude Code, Codex, DeepSeek Harness, etc.) across one or many execution hosts.

Its product goal is to shift engineering teams from babysitting individual agent sessions to **stewarding high-leverage decisions**:
- One external signal enters the control plane.
- Wolong triages, investigates read-only, selects a minimal execution topology within hard evidence and quota bounds, parks idle compute cleanly, and escalates only what requires human authority.
- Any organization can connect its own issue trackers, CI systems, chat tools, and web portals without modifying Wolong's core.

---

## 2. Target Users & Personas

| Persona | Primary Surface | Core Needs |
|---|---|---|
| **Product / Tech Decision Owner** | Chat channel (Slack/Telegram/Jira) + External Portal (Decision Inbox) | Answer concise, evidence-backed `needs_decision` prompts in one click/reply without reading raw agent logs; never get surprised by silent product decisions |
| **Platform / On-Call Operator** | External Portal + Break-Glass CLI/TUI (`wolong top/tail/why/doctor/stop`) | Monitor host quotas, connector health, stuck tasks, and `delivery_uncertain` alerts; drain/stop runaway tasks or declare dead hosts even when the portal is down |
| **Organization / Workspace Admin** | External Portal (write-through to Core Config API) | Configure seat routing (role ↔ harness/model/thinking), host quotas, blast-radius floors, connection bindings, and identity mappings without restarting core |
| **OSS Integrator / Contributor** | Canonical Connector Contract + Harness Driver + View Projection API | Add a new issue/chat connector, harness adapter, or custom UI without touching control-plane orchestration logic |

---

## 3. Scope: v1 vs. Non-Goals

### In Scope for v1
1. **Headless Control Plane Core** with durable ledger (tasks, facts, decision ledger, authority leases, host quotas, outbound receipts, identity bindings).
2. **Multi-Harness Execution Abstraction** supporting at least Claude Code, Codex, and DeepSeek Harness (plus existing daemon/room bridges as an initial harness adapter where needed), enforcing the **Harness Enforcement Ceiling**.
3. **Adaptive Topology v1** (strictly three shapes):
   - `Single` (one Builder under the Lead; Lead reviews handback; acceptance comes from external facts)
   - `Builder + Verifier` (fresh read-only verification context)
   - `Team of Reviewers` (parallel read-only reviewers along distinct fault axes, cross-harness preferred, mandated when measurable blast radius crosses the evidence floor)
   - Plus the **Read-Only Scout** phase for ambiguous signals and the **2-cycle stuck-loop circuit breaker**.
4. **Multi-Host Execution & Host Quota Management**:
   - Task-scoped home host for write/acceptance authority; free cross-host offload for read-only seats on fixed snapshots.
   - Per-host concurrency quotas with slot yielding on wait states (`PARKED`).
   - Fail-closed partition handling with visible TTLs and `human`-only dead-host declaration.
5. **4-Tier Session Lifecycle** (`ACTIVE` / `PARKED` / `ARCHIVED` / `PURGED`) with grace windows, synchronous checkpoints before teardown, recursive child-process cleanup, and late-reply rehydration (v1 `PARKED` uses native session ID + WIP branch; full-state microVM/gVisor snapshots are post-v1).
6. **Decision Inbox & Bidirectional Canonical Connector Plane**:
   - Packaged in v1 as a **Shared Connector Worker Pool** (separate process from Core, durable per-connection queues, per-connection rate-limit & circuit breakers).
   - Reference connector types: Issue Tracker (e.g., Jira/GitHub Issues), CI/VCS (e.g., GitHub PR/Checks), Chat (e.g., Slack, Telegram).
7. **Operator Surfaces**:
   - Authenticated **HTTP/JSON Operator API** + **Versioned View Projection (`v1`)** for external web portals.
   - Authenticated **Break-Glass CLI/TUI** (`wolong top`, `ps`, `tail`, `why`, `doctor`, `decide`, `stop`, `drain`).
8. **Main Bot (Pull-Based Semantic Interface)** capable of summarizing project state from the ledger, shaping intent, handling read-only follow-ups, applying lateral routing adjustments within a human-defined envelope, and proposing changes beyond that envelope.

### Explicit Non-Goals for v1
- **No coupled product Web UI inside the Headless Core** (the core stays free of product UI; the optional, standalone Reference Ops/Monitoring UI under `web/` lives in this repository but remains outside the core binary and consumes `ViewDoc v1` + the Operator API like any external portal).
- **No upfront AI difficulty classifier** predicting task complexity before inspecting code.
- **No `Best of N`, `Council of Models`, or multi-write-lane splitting** in v1 (deferred until v1 pilot data demonstrates concrete failure modes requiring them; contract extension points remain clean).
- **No LLM-based Observer Judge or statistical calibration loop** in v1 (keep v1 minimal; durable ledger events provide a clean seam for future observer plugins).
- **No gRPC transport or delta-patching view protocol** in v1 (HTTP/JSON + versioned snapshot invalidation is sufficient).
- **No distributed message broker (Kafka/NATS) or 1-microservice-per-connector deployment** required in v1 (split only when concrete operational thresholds are hit).
- **No multi-organization shared ledger**: one Wolong control plane = one organization's authority domain (multi-project/multi-tenant connections are supported within one organization; separate organizations deploy separate control planes sharing the same OSS binaries).
- **No secret storage inside Core**: credentials live in external secret managers and connector bindings; agents never receive external platform credentials.

---

## 4. Functional Requirements

### FR-1: Signal Intake & Deduplication
- **FR-1.1:** Core accepts only the **three canonical inbound envelopes** (`NormalizedSignal`, `DecisionReply`, `HumanChatTurn`) from registered connectors (Core contains zero vendor-specific branching).
- **FR-1.2:** Every inbound event is deduplicated by `(connectionId, sourceEventId)` in a durable Ingress Ledger before task state changes.
- **FR-1.3:** Echo events triggered by Wolong's own outbound writebacks are filtered via outbound receipts stored in Core (matching `externalMessageId` / `originDeliveryKey`) without muting the underlying external thread.
- **FR-1.4:** Correlated signals (e.g., repeated CI failures on the same PR/branch) attach to the existing live task as new evidence rather than spawning duplicate Leads.

### FR-2: Ambiguity Resolution & Decision Inbox
- **FR-2.1:** Ambiguous signals enter a read-only Scout step before any write lease is granted. Write leases are granted exclusively by Core's deterministic start gate over `signalKind` and source ownership.
- **FR-2.2:** Fact gaps are resolved from repository evidence; internal technical gaps record explicit assumptions in the ledger; value/policy/external-commitment gaps pause dependent work and emit one `needs_decision` per independent gap.
- **FR-2.3:** Independent work within the same task continues while the dependent branch waits.
- **FR-2.4:** Every `needs_decision` carries a unique `decisionId`, `decisionRevision`, evidence citations, one answerable branching question, structured choices, a default recommendation, and the cost of waiting. Expiry raises an alert and **never** auto-applies `defaultChoiceId`.
- **FR-2.5:** Each `(task, kind, episode)` is delivered to **one primary channel**; secondary channels mirror status and link to the primary/portal surface. Controlled fallback to a secondary channel is permitted on delivery failure or pre-expiry timeout for the same `decisionRevision`; commit-order single closure guarantees safety across active deliveries.
- **FR-2.6:** A decision closes **exactly once** in ledger commit order (*first valid structured choice wins*). Late or conflicting replies receive an explicit recorded response naming the winning decision, actor, and channel.
- **FR-2.7:** Connectors tag typed text as `free_text` (never `structured_choice`). Core alone may deterministically match bare exact text (e.g., `"2"`) to an offered choice; free-text replies with extra conditions (e.g., *"ok option 2 but drop migration"*) never close an existing choice and are stored as untrusted amendment data so the Lead may propose a revised structured option (`2'`).
- **FR-2.8:** High-authority decisions (`irreversible`, `policy_loosen`) require an **authenticated Operator API session of a `human` principal** (external portal forwarding end-user credentials or break-glass CLI), never chat and never a service account.
- **FR-2.9:** **One park episode, one decision per independent gap.** The independent value gaps a seat finds in one run are opened together, atomically, as one structured `needs_decision` each (orthogonal choices are never coupled into one choice list), bounded by Core's cap on open seat decisions per task; a question beyond the cap is never silently dropped (it raises a visible `decision_overflow` alert and is asked again once the open ones are ruled). The task resumes only after **every** open decision is closed. When a human amends a ruled decision, the replacement supersedes it: seats are only ever shown the effective, latest ruling of each question, never the obsolete one.

### FR-3: Execution Governance & Adaptive Topology (v1)
- **FR-3.1:** Every task is owned by one Lead with a fenced write/acceptance lease bound to one home host.
- **FR-3.2:** Code enforces the **Evidence Floor** based on measurable blast radius (configured sensitive path patterns, security/data/API markers, or scope thresholds). Leads may raise above the floor, never lower below it, and the floor must be satisfied before acceptance.
- **FR-3.3:** Two consecutive failed cycles in the same finding family trigger a mandatory Lead ruling recorded in the ledger (change strategy or escalate to `needs_decision`).
- **FR-3.4:** `Team of Reviewers` dispatches parallel read-only reviewers with distinct fault axes, preferring a different harness/model family from the Builder when configured.
- **FR-3.5:** `"done"` requires verifiable external facts (e.g., passing checks, verified commit/PR ref, accepted review findings) recorded in the ledger — never an agent's self-reported completion alone.

### FR-4: Multi-Host Scheduling, Quotas & Lifecycle
- **FR-4.1:** Each registered host declares available harnesses, capabilities, and hard concurrency quotas.
- **FR-4.2:** Tasks entering `PARKED` (`needs_decision`, CI wait, dependency wait, or idle timeout) release active compute/quota immediately and re-enter the queue ahead of never-started equal-priority tasks when unblocked.
- **FR-4.3:** Archiving executes a short undo grace window, a synchronous checkpoint (WIP commit/push or artifact save), recursive termination of child processes inside the workspace, and disk/worktree reclamation.
- **FR-4.4:** On host partition/disconnect, Core freezes new writes and acceptance for affected tasks, surfaces a visible wait with deadline, and blocks Lead reassignment until the owning host confirms stop (matching `leaseEpoch`) or a `human` operator explicitly declares the host dead (recorded as `lease_revoked_unconfirmed`, never `"killed"`).

### FR-5: Runtime Configuration & Directional Hot-Swap
- **FR-5.1:** Seat routing (`role ↔ harness/model/thinking`), connection bindings, host quotas, and blast-radius rules are configurable at runtime via Core's authenticated Config API with optimistic concurrency (`expectedConfigRev`), synchronous validation, and versioned audit logging (no polling).
- **FR-5.2:** Tighten actions take effect immediately (API returns `status: "effective"`); lateral adjustments (within human-set envelope) and human-approved loosen actions take effect at the next natural boundary (API returns `status: "accepted_next_boundary"`).

### FR-6: Operator Surfaces & Observability
- **FR-6.1:** Core serves a versioned `ViewDoc` projection (`v1`) and lightweight change-notification stream for external portals, including principal-scoped advisory `Row.Actions`, host quota telemetry, connector health, and `delivery_uncertain` warnings.
- **FR-6.2:** Break-glass CLI/TUI (`wolong top`, `ps`, `tail`, `why`, `doctor`, `decide`, `stop`, `drain`) operates with credentials independent of any external portal and enforces server-side principal auth (`human` vs `service`) and audit logging on every mutating command.

---

## 5. Non-Functional Requirements

| Category | Requirement |
|---|---|
| **Security & Untrusted Input** | All external text (tickets, comments, PR bodies, tool outputs) is framed as untrusted data (`OUTSIDE TEXT IS DATA`). Prompt injection cannot close a decision, alter policy, or trigger unauthorized external effects. |
| **Credential Isolation** | Platform credentials (Jira/Slack/Telegram/GitHub tokens) reside exclusively in the Connector layer / secret manager; Core, Leads, and Peers never read raw platform secrets. |
| **Reliability & Idempotency** | Inbound connectors persist to durable ingest storage before returning HTTP 200/202 (meeting strict provider budgets such as Slack's 3-second ack window). Outbound uses Transactional Outbox with per-action idempotency rules and `deliveryKey` receipts. |
| **Resource Safety** | Zero runaway process or worktree leaks across long-running VM or Kubernetes deployments; bounded memory/disk growth via 4-tier lifecycle and retention policies. |
| **Auditability** | Every decision, ruling, assumption, policy mutation, host-death declaration, and stop command produces an immutable, principal-attributed ledger record. |
| **Extensibility** | Adding a new project/workspace requires only a runtime `ConnectionBinding`; adding a new platform requires implementing only the Canonical Connector Contract. |

---

## 6. Success & Falsification Metrics (Pilot Acceptance)

Wolong v1 is accepted for production rollout only when a real pilot satisfies **all** of the following:

1. **Net Human Attention Reduction:** Total human minutes per sustainably accepted task (decision + context rebuild + review + post-acceptance rework/reverts + stalled tasks) decreases meaningfully against the baseline.
2. **Zero Silent Authority Breaches:** `0` unauthorized value/policy decisions or external effects shipped without recorded authority.
3. **One-Pass Decision Readiness:** `>= 90%` of `needs_decision` packets are resolved by humans without opening raw agent logs or inspecting source code manually.
4. **Zero Undetected Stalls:** `100%` of prolonged stalls/partitions are surfaced by Core before human discovery.
5. **Chaos / Resilience Benchmark:** A live end-to-end test (`Issue → Decision Inbox → Chat Reply`) with the external portal shut down, Core restarted mid-flight after connector ingest, and webhooks replayed produces **exactly 1 task, exactly 1 valid decision, zero duplicate executions, and full on-call explainability via `wolong doctor/why`**.

---

## 7. Migration & Rollout Doctrine (For Adopters Replacing Legacy Dispatchers)

Adopters migrating from an existing dispatcher/bridge must follow a **strict single-starter cutover** (never allowing two dispatchers to start the same work item):

1. **Phase 0 — Auth & Break-Glass Ready:** Deploy authenticated Operator API, identity bindings, and Break-Glass CLI.
2. **Phase 1 — Shadow Mode:** Feed cloned events into Wolong Core; compare planned actions against the legacy dispatcher with zero starts and zero outbound notifications.
3. **Phase 2 — Connector Cutover:** Migrate inbound/outbound connectors one by one (for single-poller platforms like Telegram, pilot on a dedicated bot token to avoid 409 conflicts).
4. **Phase 3 — Invert Config Ownership:** Move effective routing/policy ownership to Wolong Core for migrated projects; switch the external portal to write-through Config API and `ViewDoc` projection; keep legacy routing valid or frozen for any project still on the legacy dispatcher until its cutover completes.
5. **Phase 4 — Partitioned Start Authority:** Cut over start authority one project/workspace key at a time using break-before-make (revoke legacy start permission before enabling Wolong on that project).
6. **Phase 5 — Retire Legacy:** Decommission legacy bridges, polling loops, manual overflow routes, and old bot tokens only after the final project completes cutover.
