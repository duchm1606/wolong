# Wolong — Core Concept

> **Status:** Settled design baseline (`v1-concept`)
> **Related specs:** [`PRD.md`](PRD.md) · [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md) · [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md) · [`MULTI-HOST.md`](MULTI-HOST.md)

---

## 1. Core Thesis

**Wolong is a Delegated, Evidence-Driven Autopilot Control Plane** for multi-harness coding agents (Claude Code, Codex, Devin, DeepSeek Harness, and future harnesses).

Instead of treating silence as success, Wolong treats **the next decision to be made** as the unit of orchestration. From one external signal (ticket, failing CI, review event), Wolong:
1. Absorbs everything inside delegated authority via minimal, evidence-driven execution across one or more hosts within hard quotas.
2. Escalates rigor only when observed evidence or measurable **blast radius** demands it.
3. Halts cleanly at authority, value, or unresolvable failure boundaries — surfacing a concise, ready-to-rule decision packet to the right human principal.

Wolong rejects *"homeostatic self-balancing"* loops that incentivize bending specs or weakening tests to stay green. Its law is strict: **self-adjust inside delegated authority; stop cleanly at the boundary.**

---

## 2. Prior Art Synthesis

- **SLP rooms:** Strong coordination/implementation/review split without prose-heavy governance or event-driven LLM supervisors.
- **Local mail brokers (Piggery):** Thin, harness-agnostic deterministic core with code-enforced gates and versioned projections, scaled to multi-host teams.
- **SOP workbenches (LoopForge):** Central conversational entry point + multi-CLI sandboxes, replacing static DAGs with reactive topology.
- **Spec governance (AI-SDLC):** Decision cost asymmetry and cross-harness reviewer independence without upfront ceremony on routine work.

---

## 3. Seven Core Principles

### 1. Measure Human Attention by Ready Decisions, Not Ping Count
Optimize **total human attention per sustainably accepted outcome** (context rebuild, review, rework), avoiding both **fabricated decisions** (silent guessing outside authority) and **bounced decisions** (pushing routine technical choices to humans).

Push notifications stay silent for routine progress and emit only:
- **`needs_decision`:** Missing human authority or value/commitment choice — one answerable question with observed evidence, default recommendation, and cost of waiting.
- **`blocked`:** Missing external prerequisite (credentials, infra, upstream dependency).

Routine inspection is **pull-only** via Main Bot or external portal projections.

### 2. A Signal Updates Understanding; Never Grants Write Authority by Default
Signals deduplicate and correlate to an existing task or open a read-only investigation.
- **Write-Lease Elevation Law:** Only Core's deterministic start gate (`signalKind`, verified ownership, policy) grants a write lease — never untrusted signal text or the Lead. Refusal keeps the task read-only and emits `needs_decision`.

### 3. Single Brain = One Ledger of Truth + One Authority Domain
- **Deterministic Control Plane (Code):** Owns the canonical ledger (tasks, facts, leases, quotas, decisions, effective policy, outbound receipts) and enforces invariants at zero token cost.
- **Main Bot (Pull-Based Semantic Brain):** Human-facing conversational window reading from the ledger on demand — never on the hot path of every raw event.
- **Replaceability Test:** Replacing Main Bot mid-flight never alters authority or forces humans to re-explain project state.

### 4. Authority Lives in the Ledger, Bound by Harness Enforcement & Single Leases
- **Harness Enforcement Ceiling:** Delegated authority never exceeds what the executing harness mechanically enforces.
- **Principal Kind Distinction:** Every principal is typed `human` or `service`. `declare_dead`, policy loosening, and `irreversible`/`policy_loosen` decisions are mechanically refused to any `service` principal.
- **Code is law; prose is guidance:** Policy overrides prompt instructions.
- **One writer, one acceptor:** The author never accepts their own change; `"done"` comes from verifiable external facts.
- **Break-before-make leases:** Write/acceptance authority binds to a single fenced `leaseEpoch`; stale epochs fail closed.

### 5. Minimal-First, Reactive Topology Between Two Hard Bounds

<p align="center">
  <img src="assets/adaptive-topology-v1.svg" alt="Wolong Adaptive Topology v1: Read-Only Scout, Single, Builder + Verifier, and Team of Reviewers bounded by Host Quota ceiling and Blast Radius evidence floor" width="100%">
</p>

- **Evidence Floor (Code):** Driven by measurable **blast radius** (sensitive surfaces like auth, billing, schema, public contracts, CI/secrets, or scope thresholds), not raw line count. Must be satisfied before acceptance.
- **Stuck-Loop Circuit Breaker (Code):** Two consecutive failures in the same finding/failure family force a recorded Lead ruling (change approach or escalate `needs_decision`).
- **Resource Ceiling (Host Quota):** Caps concurrency and breadth; insufficient quota waits visibly and **never** thins the evidence floor.
- **Asymmetric Transitions:** Raising rigor on evidence is easy; lowering requires a recorded ruling and never drops below the floor. (`Split write lanes`, `Best of N`, `Council of Models` remain post-v1.)

### 6. Asymmetric Cross-Host Distribution & Fail-Closed Partitions
- **Write locality, read mobility:** Write/acceptance authority stays on one `home_host_id`; read-only seats dispatch to any eligible host against a pinned commit.
- **Quota is a ceiling, not a target:** Waiting tasks yield compute while keeping ownership and wake ahead of never-started equal-priority tasks.
- **Fail-closed on partition:** Disconnect freezes writes/acceptance under a visible TTL (never spawning a second Lead). Only a `human` operator may call `declare_dead` to revoke the lease.

### 7. Directional Hot-Swap Governance

| Direction | Examples | Who May Apply | Effective Boundary |
|---|---|---|---|
| **Tighten** | Pause intake, disable connection, lower quota, revoke rights, quarantine harness | Control Plane / Main Bot / Human | **Immediate** (incl. in-flight) |
| **Lateral** | Swap model/harness/host route, adjust review breadth above floor | Main Bot (within human envelope) / Human | **Next natural boundary**, logged |
| **Loosen** | Raise quota, expand authority, lower floor, edit role law/envelope, identity binding, enable/widen connection, primary decision channel | **`human` Principal only** | **Next natural boundary** (non-retroactive) |

**Invariant:** The governed never edits what governs it. Leads/Peers cannot edit policy; Main Bot cannot widen its own envelope.

---

## 4. Four-Tier Authority Model (Evolved SLP)

| Layer | Owns | Strictly Forbidden |
|---|---|---|
| **Control Plane** | Ledger, dedup, start gate, quotas, floor & breaker, leases, stall detection, Decision Inbox, single outbound voice | Semantic interpretation, guessing intent |
| **Main Bot** | Pull-based overview, intent shaping, cross-task continuity, lateral routing within envelope, proposing policy edits | Durable session state, raw event hot path, technical rulings, acceptance, widening policy |
| **Task Lead** | Binding technical authority per task (*outcome, owner, evidence, next safe step*); topology selection; handback review & rulings | Direct coding, self-granting leases, lowering floor, self-declaring `"done"` |
| **Peers / Verifiers / Reviewers** | Scoped execution (Builder) or independent read-only auditing on distinct fault axes; evidence-backed challenges | Orchestrating other seats, voting instead of evidence |

---

## 5. Three-Phase Ambiguity Funnel

1. **Read-Only Scout First:** Inspect repo, tests, git history, and artifacts first; most ambiguity resolves from code facts.
2. **Classify Remaining Gaps:**
   - **Fact gap** → resolve from repo/logs/CI evidence.
   - **Internal technical gap** (reversible, zero external change) → pick smallest reversible path, record assumption in ledger, close before downstream effects depend on it.
   - **Value / Policy / External gap** → stop dependent branch, continue independent branches, emit one `needs_decision` per gap.
3. **One Park Episode, Yield Quota, Resume Cleanly:**
   - Open all independent value gaps atomically together (never cross-coupling orthogonal choices), up to Core's open-decision cap; overflow alerts and re-asks after open rulings close.
   - Yield compute (`PARKED`, zero token burn) until **every** open decision closes or TTL expires (expiry alerts, **never** auto-applies `defaultChoiceId`). Late ambiguity follows the same rule via `ask`/`CHALLENGE`.

---

## 6. Four-Tier Session Lifecycle

<p align="center">
  <img src="assets/session-lifecycle.svg" alt="Wolong Four-Tier Session Lifecycle: ACTIVE, PARKED, ARCHIVED, and PURGED" width="100%">
</p>

- **Ephemeral roles** (`Scout`, `Verifier`, `Team of Reviewers`) transition to `ARCHIVED` immediately upon reporting findings.
- **Task Leads** park on waits and archive on completion or TTL expiry.
- **Main Bot** holds no durable authority and can be recycled anytime.

---

## 7. Concept Falsification Criteria

Even if interruptions drop 50%, the concept is **falsified** in any pilot if any of the following occur:
1. **No drop in total human attention** per sustainably accepted outcome (incl. context rebuild, review, rework, reverts, stalled tasks).
2. **Any silent authority breach** (unauthorized value/policy decision or external effect without ledger record and human sign-off).
3. **Unready Decision Packets** (humans routinely open raw agent logs or source files from scratch to answer `needs_decision`).
4. **Undetected silence** (humans discover stalled/drifting tasks before Core surfaces them).
5. **High assumption reversal rate** (recorded internal assumptions are frequently overturned).
