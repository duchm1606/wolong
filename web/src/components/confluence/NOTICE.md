# Attribution

This directory holds two kinds of third-party code from Confluence UI
(<https://confluence-ui.vercel.app>, <https://github.com/cavaldos/confluenceUI>). They have
**different terms**, so they are listed separately.

## 1. Free, MIT-licensed primitives (vendored unmodified)

`badge`, `button`, `card`, `checkbox`, `dialog`, `empty-state`, `kbd`, `resizable`, `scroll-area`, `segmented-control`, `select`,
`separator`, `skeleton`, `spinner`, `text-area`, `text-field`, `thinking-loader`, `tooltip`
(each a `.tsx` with its `.css` beside it).

These are unmodified copies of the **free** components, fetched from
`https://confluence-ui.vercel.app/r/{name}.json`. They are adapted from Affect UI and licensed
under the **MIT License**, Copyright (c) 2026 Florian Höller (adfects). The full license text is
preserved in [`AFFECTUI-LICENSE.txt`](./AFFECTUI-LICENSE.txt) and must stay with these files.

## 2. AI-agent components (copied and adapted, no MIT grant)

`agent-fleet`, `agent-monitor`, `agent-queue`, `thinking-state`, `decision-card`
(each `name.tsx` + `name.css`), copied from `github.com/cavaldos/confluenceUI` at commit
`f039dd2`, `src/catalog/code/components/<name>/`.

**These are not covered by the MIT notice above.** Upstream lists them as "Local demos": Pro-labeled
Affect UI entries that Confluence UI "ported or reconstructed from Affect UI's public demo bundles;
they are not the upstream Pro source". Upstream ships no licence file for them. They are included in
Wolong because the project owner explicitly authorized copying and adapting exactly six
components for the Reference Operator UI (assignment M11-WEB): these five and `approval-card`, which was
later removed when every decision moved to `decision-card`. That authorization is not a licence
from the original authors: before this UI is distributed outside the Wolong project, re-confirm the
terms with Affect UI / Confluence UI, or replace these files (the rest of the UI depends only on
their props, not on their markup).

What was adapted (every file carries a header saying so):

| component | upstream form | Wolong adaptation |
| --- | --- | --- |
| `agent-fleet` | readable TSX | Kept (tree, connectors, timers). Cost/model are optional and hidden when absent (the ViewDoc has neither); per-node status wording, task id and timer tooltip added; the sub-agent Approve/Reject/Retry popup removed; `ResizeObserver`/`matchMedia` guarded. |
| `agent-monitor` | minified bundle, `@ts-nocheck` | Rewritten as readable strict TS over the same stylesheet: state pill, live clock, step list, caller-supplied `actions`. Morphing transitions, step popovers and built-in Pause/Allow/Decline buttons dropped. |
| `agent-queue` | minified bundle, `@ts-nocheck`, simulated pool + chart | Rewritten as a flow-layout card over the same header/stat styles: host capacity lanes and queued/parked groups. Simulation, chart and promote/cancel/concurrency controls dropped; a `[data-wolong]` block at the end of the CSS adds the flow styles. |
| `thinking-state` | minified bundle, `@ts-nocheck`, timed demo | Steps are data, not a script; `thinking`/`done` supplied by the caller; **every source `href` is validated with `safeHttpUrl` (http/https only)** where upstream rendered `<a href={...}>` unvalidated. |
| `decision-card` | minified bundle, `@ts-nocheck`, composer + decision queue | Free-text answer removed (the Operator API accepts only `{expectedDecisionRevision, choiceId}`); digit keys move the selection and never submit; read-only mode with no controls. |

All of them render every string as plain React text (no `dangerouslySetInnerHTML`/`innerHTML`),
and none uses `@ts-nocheck`. The brand-logo icon set (`agent-fleet/icons.tsx`) from the upstream demo
is intentionally not copied (third-party trademarks, unused). The demos (`demo.tsx`) are not copied.

## 3. `agent-inbox` (copied from the repository, one small patch)

`agent-inbox/index.tsx` is `src/catalog/code/components/agent-inbox/index.tsx` from
`github.com/cavaldos/confluenceUI` at commit `f039dd2`. The catalog lists it as Pro; the file itself is
headed "Adapted from Affect UI (components/agent-inbox-clean), MIT". It is the upstream file with one
patch of seven hunks, each marked `Wolong:` in the source: the action button labels are a prop
(`actionLabels`, `null` hides a button), a task can override them and its status word, and Open is offered
for every status. Wolong needs that because
the upstream Approve / Reject / Retry would otherwise claim to rule on a task; here the buttons only open
the task's decision or its detail. Everything else, including the inlined stylesheet, is untouched:
`diff` against the upstream file shows only those hunks and the header comment.

It is the task list on the landing view. `agent-queue` is no longer rendered there (the list's lanes
say the same thing); the component and its tests are kept.

## 3b. Chart components (copied from the repository, unmodified)

`stat-card/`, `trend-chart/` and `metering-chart/` (each `index.tsx` + `index.css`) are byte-for-byte copies of
`src/catalog/code/components/<name>/` at commit `f039dd2`. The catalog lists them as Pro; each file is headed
"Adapted from Affect UI (components/<name>-clean.tsx), MIT". They are used only through
`src/components/stats/kit.tsx`, which passes every data prop explicitly: upstream ships demo defaults
("Spend $2.7k", September API calls) that must never reach an operations page. `stat-card` can link a
whole card through an `href` prop; nothing in Wolong passes one, and a source-guard test keeps it that way.

## 3c. `agent-tree` (copied from the repository, kept as JavaScript, one small patch)

`agent-tree/index.js` is `src/catalog/code/components/agent-tree/index.tsx` from
`github.com/cavaldos/confluenceUI` at commit `f039dd2`; `index.css` beside it is byte-for-byte. The catalog
lists the component as Pro. Unlike the files above, upstream does not ship readable source for it: the file
is headed "Reconstructed from the public affectUI demo bundle for agent-tree", is plain JavaScript under a
`.tsx` name, and opens with a directive that switches type checking off. Wolong's source guard allows no
such directive anywhere in `src`, so the file is kept as the JavaScript it is (`index.js`, that one line
dropped) and `index.d.ts` declares the props Wolong uses. Its licence header is weaker than the others'
(it names no licence itself; the repository's `AFFECTUI-LICENSE.txt` is MIT): worth a second look before
this is distributed beyond the reference UI.

The patch is seven hunks, each marked `Wolong:`: a node can name its own status (`statusWord`) and its own
meter text (`meter`), and `bar={false}` leaves out the header bar. Wolong needs them because upstream sums
`cost ?? 0` into a dollar figure, which would print `$0.00` for a seat whose cost nobody reported, counts
every card as an "agent", and offers Approve / Reject popups that would claim to rule on a task.
`diff` against the upstream file shows only those hunks, the header comment and the dropped first line.

It draws the Seats section (`SeatsPanel.tsx`): hosts are the groups, and each task that held seats on a
host is one tree, the task above its seats. Data comes from `GET /v1/seats` (milestone 12).

The tile on a seat card shows the provider's mark. The three marks (Claude, OpenAI, Gemini) in
`src/components/seats/ProviderLogo.tsx` are the avatars of the same component's `demo.tsx` at that commit:
same viewBox, path data and colours, rewritten from bundled `jsx()` calls into JSX. They are trademarks of
Anthropic, OpenAI and Google, used only to say whose harness or model a seat ran on. A driver Wolong has
no mark for (devin, cursor, anything new) shows its initials instead; no mark is drawn from memory.

## 4. Inter

`src/assets/fonts/inter.woff2` is the Inter variable font shipped by the same repository
(`public/catalog/inter.woff2`), under the SIL Open Font License 1.1; the license text is beside it in
`INTER-LICENSE.txt`.

## Tokens

The `--aui-*` light/dark design tokens these components read are defined in
`src/styles/theme.css`; the adapted stylesheets also fall back to their own defaults.
