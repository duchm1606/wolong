# Attribution

This directory holds two kinds of third-party code from Confluence UI
(<https://confluence-ui.vercel.app>, <https://github.com/cavaldos/confluenceUI>). They have
**different terms**, so they are listed separately.

## 1. Free, MIT-licensed primitives (vendored unmodified)

`badge`, `button`, `card`, `dialog`, `empty-state`, `scroll-area`, `segmented-control`,
`separator`, `skeleton`, `spinner`, `text-area`, `text-field`, `thinking-loader`, `tooltip`
(each a `.tsx` with its `.css` beside it).

These are unmodified copies of the **free** components, fetched from
`https://confluence-ui.vercel.app/r/{name}.json`. They are adapted from Affect UI and licensed
under the **MIT License**, Copyright (c) 2026 Florian Höller (adfects). The full license text is
preserved in [`AFFECTUI-LICENSE.txt`](./AFFECTUI-LICENSE.txt) and must stay with these files.

## 2. AI-agent components (copied and adapted, no MIT grant)

`agent-fleet`, `agent-monitor`, `agent-queue`, `thinking-state`, `approval-card`, `decision-card`
(each `name.tsx` + `name.css`), copied from `github.com/cavaldos/confluenceUI` at commit
`f039dd2`, `src/catalog/code/components/<name>/`.

**These are not covered by the MIT notice above.** Upstream lists them as "Local demos": Pro-labeled
Affect UI entries that Confluence UI "ported or reconstructed from Affect UI's public demo bundles;
they are not the upstream Pro source". Upstream ships no licence file for them. They are included in
Wolong because the project owner explicitly authorized copying and adapting exactly these six
components for the Reference Operator UI (assignment M11-WEB). That authorization is not a licence
from the original authors: before this UI is distributed outside the Wolong project, re-confirm the
terms with Affect UI / Confluence UI, or replace these six files (the rest of the UI depends only on
their props, not on their markup).

What was adapted (every file carries a header saying so):

| component | upstream form | Wolong adaptation |
| --- | --- | --- |
| `agent-fleet` | readable TSX | Kept (tree, connectors, timers). Cost/model are optional and hidden when absent (the ViewDoc has neither); per-node status wording, task id and timer tooltip added; the sub-agent Approve/Reject/Retry popup removed; `ResizeObserver`/`matchMedia` guarded. |
| `agent-monitor` | minified bundle, `@ts-nocheck` | Rewritten as readable strict TS over the same stylesheet: state pill, live clock, step list, caller-supplied `actions`. Morphing transitions, step popovers and built-in Pause/Allow/Decline buttons dropped. |
| `agent-queue` | minified bundle, `@ts-nocheck`, simulated pool + chart | Rewritten as a flow-layout card over the same header/stat styles: host capacity lanes and queued/parked groups. Simulation, chart and promote/cancel/concurrency controls dropped; a `[data-wolong]` block at the end of the CSS adds the flow styles. |
| `thinking-state` | minified bundle, `@ts-nocheck`, timed demo | Steps are data, not a script; `thinking`/`done` supplied by the caller; **every source `href` is validated with `safeHttpUrl` (http/https only)** where upstream rendered `<a href={...}>` unvalidated. |
| `approval-card` | minified bundle, `@ts-nocheck`, binary approve/deny | Actions are the caller's choices (the daemon's default is primary); no Escape auto-deny, no timeout auto-resolve, no "always allow"; read-only mode with no controls. |
| `decision-card` | minified bundle, `@ts-nocheck`, composer + decision queue | Free-text answer removed (the Operator API accepts only `{expectedDecisionRevision, choiceId}`); digit keys move the selection and never submit; read-only mode with no controls. |

All of them render every string as plain React text (no `dangerouslySetInnerHTML`/`innerHTML`),
and none uses `@ts-nocheck`. The brand-logo icon set (`agent-fleet/icons.tsx`) from the upstream demo
is intentionally not copied (third-party trademarks, unused). The demos (`demo.tsx`) are not copied.

## Tokens

The `--aui-*` light/dark design tokens these components read are defined in
`src/styles/theme.css`; the adapted stylesheets also fall back to their own defaults.
