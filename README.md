# Wolong (`wolong`)

**A delegated, evidence-driven autopilot control plane for multi-harness coding agents.**

Wolong sits above coding-agent harnesses (Claude Code, Codex, DeepSeek Harness, and others) to turn a single external signal — a ticket, a failing CI run, or a review event — into governed, self-adjusting execution across one or many hosts, while minimizing **total human attention**.

> Wolong does not optimize for silence. It optimizes for **ready decisions**: absorb everything inside delegated authority with minimal ceremony, halt cleanly at authority or value boundaries, and surface only the decisions that only a human can make — with enough evidence to rule in one pass.

## Architecture at a Glance

<p align="center">
  <img src="docs/assets/architecture-overview.svg" alt="Wolong Control Plane Architecture: External Platforms, Shared Connector Worker, Headless Control Plane, External Portal via ViewDoc v1, Break-Glass CLI, and Asymmetric Multi-Host Execution" width="100%">
</p>

## Design Pillars

- **Headless Core, Single Ledger of Truth**: All durable state, authority leases, host quotas, effective policy, and pending decisions live in one control plane. Any session — including the Main Bot — can be replaced mid-flight without losing authority or asking humans to re-explain context.
- **Minimal-First Adaptive Topology (v1)**: Start with `Single` (one Builder under a Lead), escalate to `Builder + Verifier` when independent verification is required, and enforce a parallel read-only `Team of Reviewers` whenever measurable **blast radius** crosses the evidence floor.
- **Asymmetric Multi-Host Execution & 4-Tier Lifecycle**: Pin write ownership to one home host per task, offload read-only work freely within host quotas, and release compute/RAM immediately when a task parks (`ACTIVE → PARKED → ARCHIVED → PURGED`).
- **Decoupled Connector Plane**: The core never branches on external vendor names (Jira, Slack, GitHub, Telegram). Everything crosses a strict bidirectional **Canonical Connector Contract**.
- **External UI via Versioned View Projection**: No second product web UI inside the core. External portals render a server-computed `ViewDoc` (with principal-scoped advisory `Row.Actions`) and write back through an authenticated HTTP Operator API. On-call operators use a standalone break-glass CLI/TUI (`wolong top`, `ps`, `tail`, `why`, `doctor`, `decide`, `stop`, `drain`).

## Repository Layout

```text
wolong/
├── README.md
└── docs/
    ├── CONCEPT.md                        # Core philosophy, seven axioms & lifecycle
    ├── PRD.md                            # Product requirements, v1 scope & falsification metrics
    ├── CONNECTOR-CONTRACT.md             # Bidirectional Canonical Connector Contract (v1)
    ├── VIEW-PROJECTION.md                # Versioned ViewDoc v1, TailView, Config API & CLI
    ├── assets/                           # Architecture & lifecycle SVG illustrations
    ├── examples/
    │   └── trustsoft-adoption.md         # Reference Adopter #1 integration & cutover blueprint
    └── vi/                               # Vietnamese 1-to-1 bilingual mirrors
        ├── CONCEPT.md
        ├── PRD.md
        ├── CONNECTOR-CONTRACT.md
        ├── VIEW-PROJECTION.md
        └── trustsoft-adoption.md
```

## Status

Pre-implementation design baseline (`v0-design`, dual-reviewed). The specifications in `docs/` are the normative foundation for bootstrapping the repository.
