# Activation matrix and worked patterns

Use this page to decide whether a `persona-view` is worth emitting at all, and which component family
carries the answer. The full field contracts live in `references/charts-and-diagrams.md` and
`references/ui-v14-interactive.md`; this page only fixes the trigger and shows compact patterns.

## Trigger matrix

| The reader needs to… | Choose | Notes for Feishu / Lark |
| --- | --- | --- |
| See one headline number with context | `metric` | Compiles to a native KPI cell (`column_set`). |
| Compare a few numbers at a glance (same unit) | `stat_grid`, 1–6 stats | Native `column_set`; cap at six cells. |
| Read change over time or across categories | `chart` `line` / `bar` | Native chart. Keep labels shared across series. |
| See shares of a whole (2–8 slices) | `chart` `pie` / `donut` | Donut maps to pie; omit `center` and stacking for Feishu fidelity. |
| Scan exact values, sort or style rows | native `table` (≤8 cols) | Native table; a plain static comparison belongs in a Markdown table in prose instead. |
| Understand a mechanism, structure, or spatial arrangement | `diagram` (rect/circle/line/path/text/group) | Web interactive; in a Feishu owner DM it is rasterized to a PNG image. Group, topic, push, and digest messages keep only `fallback`. Pair it with a static `markdown` conclusion. |
| Follow a causal chain, flow, or topology | `diagram` or `graph` | `diagram` renders as a PNG in the Feishu owner DM; `graph` is Web only. Keep the conclusion and key numbers in prose and `fallback`. |
| Explore a what-if with sliders / choices | `model` + `control_bar` + `$expr` | Web interactive. Bound parts are skipped on Feishu; include a static `markdown` or `chart` of the default scenario. |
| Read a short explanation, steps, or a list | plain Markdown / `markdown` | Every channel; `text_only` always wins. |

Activation rules:

1. **Answer first.** The prose gives the conclusion and key figures; the card makes them easier to see.
2. **One idea per fence.** One compact `persona-view` per visual idea, at most three cards per reply.
3. **Feishu-safe by default.** On Feishu/Lark prefer `chart`, `stat_grid`/`metric`, and `table`; a static
   `diagram` becomes a PNG image in the owner DM, and `reply` actions become callback buttons there. `html`,
   `control_bar`, `$expr`, non-reply actions, and pages have no Feishu renderer and keep only the `fallback`
   text, and so do diagrams in group, topic, push, and digest messages — always add a truthful static summary
   beside them.
4. **Smallest family.** A Markdown table in the reply beats a card whose only content is an unstyled
   table; a `metric` beats a chart for one number; a `diagram` beats a chart for mechanism.
5. **Every card needs `fallback`.** Write the same takeaway as plain text, ≤2,000 characters.

## Worked patterns

### 1. Compound-interest compare — two-series line

Use when two trajectories must be compared over the same periods. Name every series and share labels.

```persona-view
{
  "title": "Compound vs. Simple Interest ($10,000 principal, 5% annual rate)",
  "fallback": "After 10 years compound interest reaches about $16,289 versus $15,000 for simple interest, a $1,289 gain.",
  "sections": [{"items": [{
    "type": "chart", "kind": "line", "unit": "USD",
    "series": [
      {"name": "Compound", "points": [
        {"label": "Year 1", "value": 10500}, {"label": "Year 3", "value": 11576},
        {"label": "Year 5", "value": 12763}, {"label": "Year 10", "value": 16289}]},
      {"name": "Simple", "points": [
        {"label": "Year 1", "value": 10500}, {"label": "Year 3", "value": 11500},
        {"label": "Year 5", "value": 12500}, {"label": "Year 10", "value": 15000}]}
    ]
  }]}]
}
```

### 2. Trend — multi-series line

Use for a time trend where channels or groups move differently; state the peak in prose.

```persona-view
{
  "title": "New Users (Last 7 Days)",
  "fallback": "Social referrals peaked at 2,980 users on Sunday, while organic search stayed steady between 1,200 and 1,900 all week.",
  "sections": [{"items": [{
    "type": "chart", "kind": "line", "unit": "users",
    "series": [
      {"name": "Organic search", "points": [
        {"label": "Mon", "value": 1200}, {"label": "Wed", "value": 1290},
        {"label": "Fri", "value": 1620}, {"label": "Sun", "value": 1760}]},
      {"name": "Social referral", "points": [
        {"label": "Mon", "value": 640}, {"label": "Wed", "value": 690},
        {"label": "Fri", "value": 1120}, {"label": "Sun", "value": 2980}]}
    ]
  }]}]
}
```

### 3. KPI row — stat grid

Use for a handful of related headline numbers; semantic tone marks direction, not decoration.

```persona-view
{
  "title": "Core Metrics This Week",
  "fallback": "12,480 new users (+8.2%), 4.7% paid conversion rate, 0 incidents.",
  "sections": [{"items": [{"type": "stat_grid", "stats": [
    {"label": "New users", "value": "12,480", "detail": "WoW +8.2%", "tone": "positive"},
    {"label": "Paid conversion", "value": "4.7%", "detail": "WoW +0.3pt", "tone": "positive"},
    {"label": "Incidents", "value": "0", "detail": "This week", "tone": "positive"}
  ]}]}]
}
```

### 4. Mechanism / SVG — crane diagram

Use `diagram` when geometry and parts carry the meaning. Only `rect`, `circle`, `line`, `path`,
`text`, `group` plus `view_box`; no scripts, external references, or HTML. Field names are exact
(`x`/`y`/`w`/`h` for `rect`, `x2`/`y2` for `line`; not `width`/`height`/`x1`/`y1`). On Feishu the
diagram is rasterized to a PNG in the owner DM; a static markdown line beside it also survives
where diagrams do not render.

```persona-view
{
  "title": "Tower Crane Mechanism",
  "fallback": "The slewing unit rotates the jib, the trolley travels along the jib to adjust radius, the hoist cable raises or lowers the hook, and the counterweight balances the load moment.",
  "sections": [{"items": [
    {"type": "markdown", "text": "The trolley moves along the jib while the hoist winds the cable; the counterweight balances the load moment."},
    {"type": "diagram", "alt": "Side view of a tower crane showing mast, slewing unit, jib, counterweight, trolley, hook, and load.",
     "view_box": [0, 0, 320, 170],
     "nodes": [
       {"kind": "line", "x": 10, "y": 150, "x2": 310, "y2": 150, "stroke_color": "gray", "stroke_width": 2},
       {"kind": "rect", "x": 78, "y": 142, "w": 44, "h": 8, "fill_color": "gray"},
       {"kind": "rect", "x": 88, "y": 58, "w": 14, "h": 84, "fill_color": "blue", "opacity": 0.2, "stroke_color": "blue"},
       {"kind": "rect", "x": 78, "y": 48, "w": 34, "h": 10, "fill_color": "blue"},
       {"kind": "rect", "x": 108, "y": 40, "w": 170, "h": 6, "fill_color": "gray"},
       {"kind": "rect", "x": 38, "y": 40, "w": 56, "h": 6, "fill_color": "gray"},
       {"kind": "rect", "x": 32, "y": 46, "w": 14, "h": 18, "fill_color": "red"},
       {"kind": "rect", "x": 220, "y": 46, "w": 10, "h": 7, "fill_color": "amber"},
       {"kind": "line", "x": 225, "y": 53, "x2": 225, "y2": 100, "stroke_color": "gray"},
       {"kind": "path", "d": "M221 100 H229 V106 C229 112 222 113 221 109", "stroke_color": "gray", "stroke_width": 1.5},
       {"kind": "rect", "x": 212, "y": 112, "w": 26, "h": 16, "rx": 2, "fill_color": "orange"},
       {"kind": "text", "x": 190, "y": 34, "text": "Jib", "text_anchor": "middle", "fill_color": "gray"},
       {"kind": "text", "x": 95, "y": 100, "text": "Mast", "text_anchor": "middle", "fill_color": "blue"},
       {"kind": "text", "x": 39, "y": 76, "text": "Counterweight", "text_anchor": "middle", "fill_color": "red"},
       {"kind": "text", "x": 246, "y": 108, "text": "Hook", "fill_color": "gray"}
     ]}
  ]}]}
```

### 5. Cause-effect flow

Use a diagram with converging paths when several causes feed one effect; label the quantified links.

```persona-view
{
  "title": "Delivery Delay Cause-Effect Chain",
  "fallback": "Supplier delays, capacity gaps, and QA rework converge into schedule compression and cause delivery delays.",
  "sections": [{"items": [
    {"type": "markdown", "text": "Three causes converge onto one path; locking supplier lead times first is the highest-leverage intervention."},
    {"type": "diagram", "alt": "Supplier delay, capacity gap, and QA rework converging into delivery delay.",
     "view_box": [0, 0, 360, 150],
     "nodes": [
       {"kind": "rect", "x": 10, "y": 12, "w": 100, "h": 28, "rx": 6, "stroke_tone": "caution"},
       {"kind": "text", "x": 60, "y": 30, "text": "Supplier delay", "text_anchor": "middle"},
       {"kind": "rect", "x": 10, "y": 61, "w": 100, "h": 28, "rx": 6, "stroke_tone": "caution"},
       {"kind": "text", "x": 60, "y": 79, "text": "Capacity gap", "text_anchor": "middle"},
       {"kind": "rect", "x": 10, "y": 110, "w": 100, "h": 28, "rx": 6, "stroke_tone": "caution"},
       {"kind": "text", "x": 60, "y": 128, "text": "QA rework", "text_anchor": "middle"},
       {"kind": "line", "x": 110, "y": 26, "x2": 200, "y2": 26, "stroke_color": "gray"},
       {"kind": "line", "x": 110, "y": 75, "x2": 200, "y2": 75, "stroke_color": "gray"},
       {"kind": "line", "x": 110, "y": 124, "x2": 200, "y2": 124, "stroke_color": "gray"},
       {"kind": "line", "x": 200, "y": 26, "x2": 200, "y2": 124, "stroke_color": "gray", "stroke_width": 2},
       {"kind": "line", "x": 200, "y": 75, "x2": 272, "y2": 75, "stroke_color": "red", "stroke_width": 2},
       {"kind": "path", "d": "M272 69 L282 75 L272 81 Z", "fill_color": "red"},
       {"kind": "rect", "x": 282, "y": 57, "w": 70, "h": 36, "rx": 6, "stroke_tone": "danger"},
       {"kind": "text", "x": 317, "y": 79, "text": "Delay", "text_anchor": "middle"}
     ]}
  ]}]}
```

### 6. What-if with `model` and `$expr`

Use for a local calculator. The slider and bound numbers are Web-only; keep a static explanation (and, when
useful, a static default-scenario chart) so Feishu still emits native content.

```persona-view
{
  "title": "Compound Interest What-if",
  "fallback": "With $10,000 principal at 5% annual rate, first-year interest is $500; drag the slider on Web to recalculate live.",
  "model": {"principal": 10000, "annual_rate": 0.05},
  "sections": [
    {"items": [
      {"type": "control_bar", "kind": "slider", "label": "Annual rate", "bind": "annual_rate",
       "min": 0, "max": 0.15, "step": 0.005},
      {"type": "metric", "label": "First-year interest",
       "value": {"$expr": ["fixed", ["mul", ["get", "principal"], ["get", "annual_rate"]], 2]}},
      {"type": "markdown", "text": "Feishu does not support sliders or expressions, so this keeps the default 5% summary."}
    ]}
  ]
}
```
