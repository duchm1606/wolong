# Attribution

The files in this directory (everything except this NOTICE) are vendored,
unmodified copies of **free** components from Confluence UI
(<https://confluence-ui.vercel.app>, <https://github.com/cavaldos/confluenceUI>),
fetched from `https://confluence-ui.vercel.app/r/{name}.json`. They are adapted
from Affect UI and licensed under the **MIT License**,
Copyright (c) 2026 Florian Höller (adfects). The full license text is preserved in
[`AFFECTUI-LICENSE.txt`](./AFFECTUI-LICENSE.txt) and must stay with these files.

Vendored items: `badge`, `button`, `card`, `dialog`, `empty-state`,
`scroll-area`, `segmented-control`, `separator`, `skeleton`, `spinner`,
`text-area`, `text-field`, `thinking-loader`, `tooltip`.

Not vendored: the Pro-only demos (`decision-card`, `approval-card`,
`agent-monitor`, `agent-queue`, `agent-fleet`), which carry no MIT grant. Wolong's
own `DecisionCard` lives in `src/components/` and is built from these primitives.

The `--aui-*` light/dark design tokens these components read are defined in
`src/styles/theme.css`.
