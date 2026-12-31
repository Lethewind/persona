// The ⌘K palette's four font sizes (docs/design/DESIGN_SYSTEM.md 2.2), shared by the palette and the
// sections it draws so every result row reads at one size: 14 px the query (text-body), 13 px every result row
// (text-meta, the AI search's rows too), 12 px what sits under or beside a row and the footer (text-label), 11 px the
// group headings and key caps (text-submeta, Kbd).
export const PALETTE_TYPE = { input: "text-body", row: "text-meta", detail: "text-label", heading: "text-submeta" } as const;
