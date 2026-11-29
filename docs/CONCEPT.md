# Wolong — Core Concept

> **Status:** Settled design baseline (`v1-concept`)
> **Bilingual mirror:** [`docs/vi/CONCEPT.md`](vi/CONCEPT.md)

---

## 1. Core Thesis

**Wolong is a Delegated, Evidence-Driven Autopilot Control Plane** for multi-harness coding agents (Claude Code, Codex, DeepSeek Harness, and future harnesses).

Instead of treating *"an agent ran quietly without asking"* as success, Wolong treats **the next decision to be made** as the fundamental unit of orchestration. From a single external signal (an issue assignment, a failing CI check, a review event), Wolong:

1. Absorbs everything inside delegated authority through minimal, evidence-driven execution across one or more hosts within hard resource quotas.
2. Escalates execution rigor only when observed evidence or measurable **blast radius** demands it.
3. Halts cleanly whenever an action crosses an authority boundary, a value/product commitment, or an unresolvable failure — surfacing a concise, ready-to-rule decision packet to the right human principal.

Wolong deliberately rejects the metaphor of a *"self-balancing homeostatic loop"*. Autonomous systems that optimize for internal convergence have a structural incentive to bend specifications or weaken tests just to stay green and avoid waking a human. Wolong's law is simpler and stricter: **self-adjust inside delegated authority; stop cleanly at the boundary.**

---

## 2. Prior Art & Motivation

Wolong draws on four distinct traditions in multi-agent orchestration, each of which informs one slice of the design:

- **Supervisor / Lead / Peer (SLP) rooms:** Establish strong separation between coordination, implementation, and independent review, while showing the token cost of prose-heavy governance and event-driven LLM supervisors.
- **Local mail brokers (e.g., Piggery):** Demonstrate the power of a thin, harness-agnostic deterministic core with code-enforced gates and versioned view projections, optimized for single-machine interactive teams.
- **Visual SOP workbenches (e.g., LoopForge):** Illustrate the value of a central conversational entry point paired with multi-CLI sandboxes, while highlighting the rigidity of pre-wired static DAGs when task complexity changes mid-flight.
- **Spec-driven governance frameworks (e.g., AI-SDLC):** Articulate decision cost asymmetry and cross-harness reviewer independence, while illustrating the overhead of heavy upfront ceremony on routine changes.

Wolong synthesizes these lessons into one minimal, headless, OSS control plane: **hard authority boundaries in code, minimal prose in context, reactive topology bounded by blast radius and quota, and complete separation between core orchestration, execution harnesses, external connectors, and user-facing portals.**

---

## 3. Seven Core Principles

### Principle 1 — Measure Human Attention by Ready Decisions, Not Ping Count
The target metric is **total human attention per sustainably accepted outcome**, including time spent reconstructing context, reviewing, and cleaning up post-acceptance defects.

Wolong guards against both symmetric failure modes of "false autonomy":
- **Fabricated decisions:** silently guessing a product or contract choice outside authority and reporting "done".
- **Bounced decisions:** pushing routine technical choices up to humans to appear "safe".

Push notifications stay silent for routine progress and emit only two distinct escalation classes:
- **`needs_decision`** — missing human authority or a value/commitment choice. Must be one answerable question (never a bare option menu), backed by observed evidence, a default recommendation, and the cost of waiting.
- **`blocked`** — missing external prerequisite (credentials, infrastructure, upstream dependency).

All routine status inspection is **pull-only** via the Main Bot or external portal projections.

### Principle 2 — A Signal Updates Understanding; It Never Grants Write Authority by Default
Incoming signals (tickets, CI failures, PR comments) are deduplicated and correlated to an existing task or opened as a new investigation. A signal grants **read-only investigation** first — never blind write permission.

**Write-Lease Elevation Law:** A write lease is granted **only** by Core policy (a deterministic start gate over `signalKind`, verified source ownership, and workspace policy), never by untrusted signal text and never by the Lead itself. If a signal does not satisfy the start gate, the task stays read-only and emits `needs_decision`.

### Principle 3 — Single Brain = One Ledger of Truth + One Authority Domain
"Single Brain" does **not** mean one giant LLM session holding the entire project in its context window. It consists of two cleanly separated halves:
1. **Deterministic Control Plane (Code):** owns the canonical ledger (tasks, facts, authority leases, host quotas, decision inbox, effective policy, outbound receipts) and enforces every invariant without burning tokens.
2. **Main Bot (Semantic Brain, pull-based):** the human-facing conversational window into the project. It reads from the ledger on demand, maintains cross-task decision continuity, and handles semantic triage — never sitting on the hot path of every raw event.

**Replaceability Test:** Replacing the Main Bot session mid-flight must never alter anyone's authority or force a human to re-explain project state.

### Principle 4 — Authority Lives in the Ledger, Bound by Harness Enforcement & Single Leases
- **Harness Enforcement Ceiling:** A seat's delegated authority must never exceed what its underlying harness can actually enforce. If a harness cannot restrict a tool or write scope, it cannot hold a role that relies on that restriction.
- **Principal Kind Distinction:** Every principal in the ledger is explicitly typed as `human` or `service`. Actions reserved for humans (`declare_dead`, policy loosening, `irreversible`/`policy_loosen` decisions) are mechanically refused for any `service` principal (including a portal's own service account).
- **Code is law; prose is guidance:** Whenever prompt instructions conflict with policy, code policy wins.
- **One writer and one acceptor per scope:** Concurrent write ownership requires isolated scopes and explicit ownership boundaries. The author of a change never accepts it; `"done"` is established by external verifiable facts, not self-reported status.
- **Break-before-make leases:** Write and acceptance authority are tied to a single fenced epoch/lease in the central ledger. Old epochs are mechanically rejected at write and external-effect boundaries.

### Principle 5 — Minimal-First, Reactive Topology Between Two Hard Bounds
Complexity is only revealed after touching the repository. Wolong rejects upfront difficulty classifiers and fixed heavy pipelines.

In **v1**, Wolong runs three minimal, battle-tested execution shapes inside two hard boundaries:

<p align="center">
  <img src="assets/adaptive-topology-v1.svg" alt="Wolong Adaptive Topology v1: Read-Only Scout, Single, Builder + Verifier, and Team of Reviewers bounded by Host Quota ceiling and measurable Blast Radius evidence floor" width="100%">
</p>

- **Lower Bound (Evidence Floor — set by Code):** Defined by **measurable blast radius**, not raw line count. Touching declared sensitive surfaces (auth/permissions, billing/money, schema/data integrity, public API/UI contracts, CI/secrets) or crossing a configured scope threshold triggers the required verification floor (e.g., mandatory `Team of Reviewers`). A 1-line permission change warrants more review axes than a 100-file rename. **The evidence floor must be satisfied before acceptance.**
- **Stuck-Loop Circuit Breaker (set by Code):** Code does not classify bug types — it counts. Repeating the same finding family or test failure across two cycles forces the Lead to issue a recorded ruling (change approach or escalate to `needs_decision`).
- **Upper Bound (Resource Ceiling — set by Host Quota):** Quota caps concurrency and review breadth. If quota is insufficient to satisfy the evidence floor, the task **waits visibly** — it never thins the evidence floor.
- **Asymmetric Transitions:** Raising rigor on evidence is easy; lowering rigor requires a recorded Lead ruling and can never drop below the evidence floor.
- *Deferred to post-v1 (by design):* `Split into write lanes`, `Best of N`, and `Council of Models` remain future optional patterns — to be enabled only when observed v1 failure modes prove the simpler shapes insufficient. When added, they inherit the same law: neither seat count nor green tests create authority; candidate divergence under passing tests is evidence of an under-specified test.

### Principle 6 — Asymmetric Cross-Host Distribution & Fail-Closed Partitions
- **Write locality, read mobility:** Write and acceptance authority stay anchored to **one home host per task**. Independent read-only work (Scout, Verifier, Team of Reviewers) can be freely dispatched to any host with available quota against a fixed snapshot/commit.
- **Quota is a ceiling, not a target:** Waiting tasks (`needs_decision`, CI wait, external dependency) yield their active compute slot while retaining ownership, returning ahead of never-started equal-priority tasks once unblocked.
- **Fail-closed on partition:** If a worker host loses contact with the central ledger, new writes and acceptance freeze immediately — never spawning a second brain or second Lead. Frozen waits are **visible and time-bounded (TTL)**; only an authenticated `human` operator may declare an unreachable host dead to revoke its lease and transfer write authority.

### Principle 7 — Directional Hot-Swap Governance
Protocols, seat routing, models, and quotas must be tunable during operation without rewriting system code, governed by a strict **three-direction asymmetry**:

| Change Direction | Examples | Who May Apply | Effective Boundary |
|---|---|---|---|
| **Tighten** | Pause intake, disable a connection, lower concurrency cap, revoke write/merge rights, quarantine faulty harness | Control Plane / Main Bot / Human | **Immediate** (including in-flight tasks) |
| **Lateral** | Swap model/harness/host route, adjust review breadth above the floor | Main Bot (within a human-defined envelope) or Human | **Next natural boundary** (new task / step / session), logged as fact |
| **Loosen** | Raise quota ceiling, expand authority, lower evidence floor, edit role law/envelope, create an identity binding, enable a connection, widen connection scope, designate primary decision channel | **`human` Principal only** | **Next natural boundary** (never retroactively legitimizes past actions) |

**Invariant:** The governed never edits what governs it. Leads and Peers have zero write access to policy; Main Bot cannot widen its own envelope.

---

## 4. Four-Tier Authority Model (Evolved SLP)

| Layer | Owns | Strictly Forbidden |
|---|---|---|
| **Deterministic Control Plane** | Ledger of truth, signal dedup, start gate, host quotas, evidence floor & stuck-loop breaker, authority leases, silence/stall detection, Decision Inbox & single outbound voice | Semantic interpretation, guessing intent |
| **Main Bot** *(Supervisor-like)* | Pull-based project overview, intent shaping with humans, cross-task decision continuity, lateral routing within envelope, proposing policy improvements | Holding durable state in session memory, sitting on every raw event path, technical rulings, code acceptance, widening own policy |
| **Task Lead** | Binding technical authority inside one task: answers four invariant questions across harnesses (*outcome, decision owner, acceptance evidence, next safe step*); selects topology between floor and ceiling; reviews handbacks and rules on findings | Implementing code directly, self-granting write leases, lowering the evidence floor, self-declaring `"done"` without external facts |
| **Peers / Verifiers / Reviewers** | Scoped execution (Builder) or independent read-only auditing along distinct fault axes (security, edge cases, simplicity, UX/contract); challenging flawed premises with evidence | Orchestrating other seats, voting as a substitute for evidence |

---

## 5. Handling Ambiguous Inputs: The Three-Phase Ambiguity Funnel

Because Wolong operates asynchronously on external signals (where no human is sitting at a chat prompt), it neither blocks every vague ticket with a heavy upfront form nor guesses blindly:

1. **Phase 1 — Read-Only Scout First:** On an ambiguous signal, the Lead dispatches a short read-only Scout to inspect the repository, tests, git history, and linked artifacts. Most "ticket ambiguity" is resolved directly from code facts.
2. **Phase 2 — Classify Remaining Gaps (Fact vs. Internal Technical vs. Value/Commitment):**
   - **Fact gap** (checkable in repo/logs/CI) → resolve through evidence; do not wake a human.
   - **Internal technical gap** (naming, internal decomposition, reversible implementation detail with zero externally observable change) → choose the smallest reversible path, record the explicit assumption in the ledger immediately, and continue. Close the assumption before downstream work or external effects depend on it.
   - **Value / Policy / External Commitment gap** (two readings build different observable behaviors, break backward compatibility, alter API/UX contracts, or cross authority limits) → **stop the dependent branch**, continue any independent branch, and emit one crisp `needs_decision` packet per independent gap.
3. **Phase 3 — Ask Once per Park Episode, Yield Quota, Resume Cleanly:**
   - Emit **one structured `needs_decision` per independent value gap** — never cross-couple orthogonal choices into one choice list — each with observed evidence (`path:line`), the exact branching question, a default recommendation, and the cost of waiting. All of a seat run's questions are opened together, in **one park episode**, bounded by Core's cap on open seat decisions per task; a question beyond the cap is never silently dropped: it raises a visible alert and is asked again once the open ones are ruled.
   - The Lead ends its turn and **immediately yields its host quota** (`PARKED`), sleeping with zero token burn until **every** open decision has a valid structured reply (the task resumes only once all of them are closed) or the visible TTL expires (expiry raises an alert and **never** auto-applies the default choice).
   - Late-discovered ambiguity during implementation follows the exact same rule via peer `ask` / `CHALLENGE` — builders are forbidden from bending tests to make CI green.

---

## 6. Four-Tier Session Lifecycle (Multi-Host & Kubernetes-Ready)

Coding agents spend most of their wall-clock time waiting on models, CI, or human decisions. Wolong decouples **task durability** from **live process/sandbox residency** across four states:

<p align="center">
  <img src="assets/session-lifecycle.svg" alt="Wolong Four-Tier Session Lifecycle: ACTIVE, PARKED, ARCHIVED, and PURGED with elevated wake and late-reply rehydration" width="100%">
</p>

- **Ephemeral roles** (`Scout`, `Verifier`, `Team of Reviewers`) transition straight to `ARCHIVED` immediately upon delivering their findings.
- **Task Leads** park on waits and archive on completion or TTL expiry.
- **Main Bot** is stateless with respect to durable authority and can be recycled at any time.

---

## 7. Concept Falsification Criteria

Even if Wolong cuts human interruptions by 50% compared to a baseline workflow, the concept is declared **falsified (failed)** in any pilot if any of the following occur:

1. **No reduction in total human attention:** Total human minutes spent per accepted outcome — including context reconstruction, decision making, review, rework, reverts, and stalled/abandoned tasks — fails to drop meaningfully.
2. **Any silent authority breach:** Even one unauthorized value/policy decision or unapproved external effect ships without a ledger record and human sign-off.
3. **Unready Decision Packets:** Humans routinely have to open raw agent logs or source files from scratch to answer a `needs_decision`.
4. **Undetected silence:** Humans discover stalled or drifting tasks before the control plane surfaces them from external facts.
5. **High assumption reversal rate:** Recorded internal assumptions are frequently overturned later, proving the system is guessing rather than verifying.
