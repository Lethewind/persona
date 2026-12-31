# Task cards: a comparison and merged design for iOS and Web

Status: P1–P7 are decided (2026-11-12, all as recommended; see §5) and implementation follows this draft (#5569). The Web side is implemented; the per-item status is in §7. For iOS, see the iOS line at the end of §7.

**Historical record:** §0–§7 preserve the #5569 comparison, decisions and implementation status; a few paragraphs are later updates marked by a newer issue or date. They are not maintained as a current description of the clients: older statements about UI copy, i18n keys, action placement, persistence and token values describe the state at #5569. Check current code and `docs/design/DECISIONS.md` for current behavior and later decisions; the P1–P7 entries remain the record of what was decided then.

**P3 replaced on 2026-11-15** (#8237): a task has one card in the chat, its hand-off card from when it was handed out; how it ended (done, stopped, failed, interrupted) is no longer a card but its row in In Progress, Needs You or, once finished, Finished (#10922; In Progress's Just Finished group until then). See `docs/design/DESIGN_SYSTEM.md` 4.8.0 and `docs/design/DECISIONS.md`. §3.3's conclusion cards and P3 below are kept as history.
Comparison baseline: `origin/main` @ `d6b446fcea` (2026-11-12). Historical review screenshots were later removed from the repository under the screenshots-in-PR rule (#44845); the data comes from `scripts/mock/mock_hub.py`
(`MOCK_TASKS=1 MOCK_TASKS_CUT=1 MOCK_USAGE_LIMIT=1 MOCK_TODO_ASKS=1 MOCK_TASK_DECISION=1`); iOS is the iPhone 17 Pro simulator (iOS 26.0, English),
Web is a local vite page at a 430 px viewport width (phone width, comparable with the iPhone), one screenshot each in light and dark.

## 0. A correction first: where the two ends draw "task cards" now

The previous comparison took `TaskCard` and `ReceiptCard` to be the main cards in the chat. Reading the call sites this round shows that is not so (the table below is the state before #5569; Web's conclusion cards have been restored and the dead code removed, see §7):

| What to look at | Where Web draws it now | Where iOS draws it now |
| --- | --- | --- |
| Plan card (waiting to start) | `PlanCard` in the **Needs you tray** (`NeedsYouRow`); in chat, an open plan is not drawn when `simplified` | The Needs You tray (`AssistantActionBar`) and chat (`FeedLine` → `PlanCard`) |
| Started tasks / plans | A "hand-off card" in chat (`TaskHandoffs` / `PlanHandoffs`: arrow icon, title, NEW, time and status; tapping it opens the Agent page) | `DispatchedTaskLinks` in chat (`TaskOpenButton`, "Dispatched: <title>") |
| Progress while running | Rows in the **In progress tray** | Rows in the In Progress tray |
| Conclusion (done / stopped / failed) | **Not drawn** in chat, except the "interrupted by the model service" kind (`interruptLook`); the rest rely on the hand-off card's status word (since #5569 all four states are drawn, see §3.3) | `ReceiptCard` in chat, four kinds: done / stopped / failed / interrupted |
| Needs your decision | `TaskDecision` in the Needs you tray; `AcceptRow` on the morning briefing card | `BriefAcceptRow` in the tray (the same component the morning briefing card uses) |

`TaskCard` and `TaskLine` in `web/src/views/assistant/Tasks.tsx`, and `TaskCard` and `TaskLine` in iOS `TaskViews.swift`,
have no call sites on the production path (Web reaches them only when `FeedLineView` runs without `simplified`, while `ChatView` always passes `simplified`; iOS has no `TaskCard(` instantiation anywhere in the repo);
only tests use them. Items in the previous checklist such as "failure card is missing Retry" and "Web plan progress row / orphan row" compared these **dead-code** paths; this draft no longer counts them as differences;
P7 is decided and the Web side has deleted them (§7). **Correction**: `OutcomeReceipt`, `ReceiptCard` and `InterruptedReceipt` are not dead code: `ReceiptCard` has always been live;
it only returned nothing for non-interrupted receipts under `simplified`; since #5569 it draws all four states.

What follows compares item by item the surfaces that are **actually visible in production**.

## 1. The previous round's "needs verification" items, checked

| Item | Finding |
| --- | --- |
| Directory chip | Both ends agree: each shows only the last segment of the directory path (Web `cwd.split("/").at(-1)`, iOS `task.project`); the screenshots all show `weather` (`web-plan-open-*`, `ios-plan-open-*`) |
| Whether the permission chip is always shown | **Always shown on both ends** (the screenshots all show "Can edit files"). The previous round's "iOS shows it only in read-only mode" claim was wrong; in read-only mode both ends replace it with "Read-only". It is no longer a difference |
| Web failure copy | "Didn't start: <reason>", in red, below the hand-off card (`web-handoff-failed-*`) |
| Web green / red / orange values | See the §4 token table. Note that Web light mode's `--red-tint` is `#f7f8f9`, almost neutral gray, so the failure conclusion card shows no visible red in light mode |
| Whether iOS has Later / Don't handle (the Web action referred to as "Dismiss"; its actual wording is Don't handle) | The task decision row does not: there is no corresponding write-API call in `apple/Persona/Views/Assistant/Tasks` or `TasksStore`; Web's `TaskDecision` has Later (defers only for this browser session) and Dismiss (persisted, undoable). I did not expand and inspect every item in the "Actions" menu one by one |

## 2. Differences, trade-offs and reasons

Criteria (listed in no order of priority): **one-handed use** (reachable by the thumb, large enough targets, no need to expand first and then tap), **information density**, **consistency across the two ends**, **discoverability** (it is obvious that something is tappable and what the next step is).
Neither end is taken as the default reference.

### D1 Progress rows: where the status word sits

- iOS: title on the left, status word **right-aligned into a column**, in gray; the second line says what is being done.
- Web (before #5569): the status word follows the title directly (same line, small gray text), and the second line says what is being done; the icon at the row end is not uniformly `›`: completed is a green check,
  needs_you / interrupted / usage limit / failed (`blocked`) get the orange ⓘ, and only the rest get `›`.
- **Choose iOS's right-aligned status column together with Web's trailing `›`.** The trailing slot has a fixed width: every openable row gets `›`, completed gets a check, and only usage limit gets the orange ⓘ
  (needs_you / interrupted / failed change to `›`, no longer ⓘ). For status-word colors see §3.2.
- Reason: the status is what you compare at a glance, and a right-aligned column is easier to scan than one following titles of unequal length (density, one-handed scanning); iOS rows give no "tappable" affordance at all, while Web's `›` makes it obvious at a glance that the whole row is tappable (discoverability). When a long title is truncated, Web's title-following status word gets squeezed out; the right column does not.

### D2 Status words

- iOS: Starting / Working / Usage Limit / Unread / Needs You / Interrupted · N agents (Title Case).
- Web: Not started / Working / Usage limit / Unread (sentence case).
- **Choose iOS's `Starting`; each platform keeps its own capitalization convention (iOS Title Case, Web sentence case); consistency is not forced.**
- Reason: this state means "about to start right away"; calling it `Not started` makes people think it is stuck. A task that genuinely failed to start is a different state (`Didn't start: <reason>`). Capitalization is a platform convention (the HIG calls for Title Case on buttons / labels); forcing the two to match would look awkward.

### D3 Usage-limit color and information

- iOS: a gray dot plus "Usage Limit"; no second line with the reason and no reset time.
- Web (before #5569): an orange clock plus "Usage limit"; the tray row's second line is the agent's last sentence (coincidentally "You've hit your usage limit."),
  with **no** reset time (reset times appear only on the To-dos page, the task board and the `TaskDock` tooltip), and the row end has the orange ⓘ.
- **Choose Web.** Draw the clock in the `caution` role color (iOS `Theme.caution`, Web `--orange`), and put the reason and reset time on the second line.
- Reason: a usage limit is a state the user can act on (wait, switch account, continue), and a gray dot reads like "ended"; the reason and reset time are the only basis for deciding whether to wait.

### D4 Needs you tray: compact rows vs inline expansion

- iOS: progress rows are **compact rows** (title + status + one or two summary lines); plan cards, message cards and briefing rows are **expanded** in the tray, and when a decision row cannot fit its buttons they fold into the "Actions" menu;
  the tray window is short (about 280 pt), showing 2–3 rows per screen.
- Web: some rows are drawn already expanded as answerable cards (plan approval, option questions and Bash approval all happen in place, with buttons at the card bottom), and a single card is taller than a screen; others (Agents with no questions,
  tasks that are merely waiting, failed rows) are a single compact line. Neither end is uniformly compact or expanded.
- **Choose neither alone; make it "folded rows plus one-tap expansion to answer in place"**: compact rows by default (iOS density); tapping the row or its primary button expands it in place into a Web-style answerable card, which folds back after the answer.
- Reason: in one-handed use, once there are many things to answer, Web's full expansion pushes the later cards off screen and forces constant scrolling; iOS's compact rows cost one extra tap and one page transition per question. Folding plus in-place expansion keeps both advantages. This has product implications; see P2.

### D5 Plan card (waiting to start)

Both ends have almost the same structure: a small heading (icon + "Start like this") → task title (multiple tasks are numbered) → chip row (machine / directory / model / permission) → why → "Start these directly" → button row. The differences:

| Aspect | iOS | Web | Choice |
| --- | --- | --- | --- |
| Button-row position | Follows the content; when the card is long, the row scrolls off screen (iOS to add) | `sticky bottom-0`; when the card is taller than the tray the buttons stay pinned to the tray bottom (#3822) | **Web**: in one-handed use the buttons scrolling away is the worst outcome |
| Button width | Start already fills the width (`maxWidth: .infinity`); the other two fit their content | Start fills the width; the other two fit their content | The same; no change needed. The real gaps are the bottom pinning and the brief below |
| Start-directly option | Round checkmark + "Start These Directly" | Square checkbox + "Start these right away from now on" | **Use each platform's native control; use Web's copy**: "from now on" makes clear this is a persistent preference, not just for this time |
| Title font size | `bodyStrong` (17 semibold) | 14.5 px semibold | Each keeps its own; see §4 (Web's overall type size is one step smaller than iOS's; this is a platform difference, not an error) |
| Brief / workspace | None | The card has a folded `task.brief` and workspace editing | **Web**: before starting, the criteria the task is accepted against are visible; iOS to add |

### D6 Started tasks in chat (the hand-off card)

- iOS: a button-styled row, "Dispatched: <title>"; with multiple tasks it first says "Dispatched N" and then lists the titles.
- Web: a card: arrow icon, title, NEW badge, time, **status** (Working / Unread…), and ↗ at the top right; when it fails, a red line below gives the reason.
- **Choose Web's card form** (with status and time).
- Reason: after a task is dispatched, what users most want to know is "how is it going now"; iOS's row has only the title, so they have to tap in to learn it, while the Web card shows status changes right in the chat. (iOS screenshots: `ios-handoff-receipt-*`; every one contains the "Dispatched: <title>" row, a full-width gray-background button with only the title and "Open ›", no status and no time.)

### D7 Conclusion cards: whether to draw them and what they look like

- iOS (screenshots `ios-handoff-receipt-{done,stopped,failed,interrupted}-*`): `ReceiptCard`: a left icon (✓ green / clock gray / ✕ red) plus a title ("X is done / stopped, not done yet / didn't start / was interrupted") plus a summary of at most 4 lines (Markdown links) plus two buttons, "PR" and "View"; the background is the status color at 12% opacity, and stopped uses gray.
- Web (`OutcomeReceipt`, live, but short-circuited in chat when `simplified`): the same structure, plus a "Show all" expansion, Copy / Quote and an acceptance-hint line;
  before #5569 production drew only interrupted batch cards.
- **Choose: both ends draw conclusion cards, with iOS's structure plus Web's "Show all" and Copy / Quote.** For Web this is a restoration; for iOS it adds two small features.
- Reason: the conclusion contains the agent's last message and the PR, the task's deliverables; with only the hand-off card's status word, users cannot see "what was done" in the chat and have to go looking on the Agent page. A summary truncated to 4 lines with no way to expand it is iOS's current gap. Whether Web deliberately removed conclusion cards is covered by P3.

The unified specification for the four conclusion states is in §3.3.

### D8 Needs your decision: row layout

- iOS: `BriefAcceptRow` uses `ViewThatFits`: when the buttons fit they stay on one row; when they do not, they fold into the "Actions" menu; the text takes the full row width.
- Web: `AcceptRow` puts text on the left and buttons on the right on the same row; at 430 px width the text is squeezed to about four characters per line (`web-brief-to-verify-*`, the 「选缓存方案」 item). <!-- i18n-ignore -->
- **Choose iOS's `ViewThatFits`; on narrow screens Web moves the buttons below the text (stacked) instead of folding them into a menu.**
- Reason: squeezing the text into a narrow column is an obvious defect; readability comes first. Folding the buttons into a menu costs one extra tap for the primary action (Accept / Take recommendation); in one-handed use it is better to stack the buttons below with the primary button full width. iOS is advised to make the same change: stack when they do not fit, rather than using a menu.

### D9 Needs your decision: Later / Don't handle

- iOS: none (the decision row has neither Later nor Don't handle; the reply draft has a "Do not handle").
- Web: **Later** (defers only for this browser session) + **Don't handle** (persisted, undoable, `assistant-tasks.dismiss_draft`; Chinese 「稍后 / 不处理」, Japanese 「あとで / 対応しない」), pinned to the bottom. <!-- i18n-ignore -->
- **The unified wording is Later / Don't handle** (Web already uses it; it is not "Dismiss"): **Don't handle** is persisted and undoable (hub `POST /todos/{id}/decision-dismiss`
  and `decision-undo-dismiss`), while **Later** only defers within this App session, scoped per decision round; iOS should add both, and the reply draft's "Do not handle" should become "Don't handle".
- Reason: when a decision item is not something the user wants to deal with right now, answering cannot be the only way, otherwise it keeps occupying the Needs you count forever (see #3804). An undoable "Don't handle" is lighter than a confirmation dialog.

**Can wait (briefing-held) decisions (#21149, U8 listed-not-counted).** A decision held for the briefing stays visible without opening but is not counted in Needs you; the hub reports it separately in `counts.can_wait` and `deferred_tasks` (older hubs omit both). The sidebar row shows a quiet clock badge and the conversation tray a low-emphasis Can wait capsule, both only when the count is above zero; zero-count Needs you and In progress capsules are not drawn. Background-running badges use a neutral arc/ring mark and To verify uses green rather than warm orange. Hovering or focusing a running or deferred badge opens a structured tooltip (`role="tooltip"`, `aria-describedby`, 250 ms hover delay, Escape closes, focus stays on the badge) listing up to six running/starting or deferred tasks; activating the badge opens the In progress panel or the to-dos list.

### D10 Color: the failure and interruption background fill

- iOS: the failure / interruption card background = `danger` at 12% opacity; in both light and dark mode it is a red fill.
- Web: `--red-tint`, `#f7f8f9` in light mode (almost gray) and `#1f2022` in dark mode (almost black); red appears only on icons and text. `--red-tint` is **deliberately** neutral
  (a comment in `styles.css`; `theme-contrast.test.ts` and `extension-theme.test.ts` pin it equal to `--inset`; about 45 files use it).
- **Choose iOS: the background uses `danger` at 12%.** When implementing, **do not change `--red-tint`**; add a new token `--danger-wash` (a 12% mix of `--red`), used only for failure / interruption conclusion cards and
  failed rows in Needs you (see §4.4 and §7).
- Reason: failure is a state that needs the user's attention; being indistinguishable from ordinary gray cards in light mode is a defect. Mixing the same semantic color at the same ratio on both ends also makes the token table straightforward.
  Contrast (measured, WCAG): 12% red over a light canvas gives `--red` 4.31, `--ink-2` 4.37 and `--ink-3` 4.12, all below 4.5; over a light surface the ratios are 4.78 / 4.85 / 4.57.
  So the **text on failure / interruption cards and on failed tray rows always uses `--ink`** (above 11:1 on both canvas and surface, pinned by `theme-contrast.test.ts`); `--red` and `--accent` are both below 4.5 on a light canvas (`--accent` is only 2.7–3.0 on the 12% red background), so they are used only for icons, and Retry / Remove are also set in `--ink`.

### D11 Corner radii, spacing and font sizes

- iOS card radius 14, controls 10, bubbles 20; Web card radius 10, controls 8.
- **Each platform keeps its own radii**, but the token table records them as "the same role"; equal values are not required. iOS's large radii are the system style; using 14 on Web would look loose at desktop density.
- Padding: cards on both ends are 16 (iOS `Space.l`, Web `p-4`); gaps 8 / 12 correspond to `Space.s` / `Space.m`, already matching.
- Font sizes: Web's hard-coded `text-[14.5px] / [13px] / [12px] / [12.5px]` must be consolidated into named tokens (§4), otherwise consistency cannot be checked; the `12.5px` step has no iOS counterpart and is merged into 12 or 13.

## 3. The merged card structure

### 3.1 Plan card (waiting to start)

```
┌──────────────────────────────────────────┐
│ ☰ Start like this            (label,caption strong, secondary)
│ ① Task title                 (heading / 14.5 semibold)
│   [Machine] [Directory] [Model] [Permission]  (one chip row, wraps; in read-only mode the permission chip becomes an accent "Read-only" chip)
│   Why this arrangement       (caption, secondary)
│   ▸ Acceptance-criteria brief (folded; already on Web, iOS to add)
│ ② … (multiple tasks: numbering + divider)
│ ☐ Start these directly from now on
├──────────────────────────────────────────┤  ← pinned to bottom
│ [   Start / Start N tasks   ] [Edit] [Don't start]
└──────────────────────────────────────────┘
```

Field order follows Web (Web also has the brief and workspace); the button row is pinned to the bottom and the primary button fills the width. Once started, or dismissed with Don't start, the card collapses to one small line ("Started N tasks" / "Not started · N tasks"); a failed task gets a separate red line.

### 3.2 Progress rows of running tasks (tray) and the hand-off card

```
Progress row:  [status mark]  Title          Status word (right column)  ›
                              Second line: what is being done / reason / reset time
Hand-off card:  [↳]  Title  [NEW]                                  ↗
                🕐 11 min · status word
                (failure: Didn't start: <reason>, in red)
```

| State | Mark | Status word / color | Second line |
| --- | --- | --- | --- |
| Working | Spinner (`ai`) | Working, secondary | What is being done, one line; number of background tasks |
| Starting | Hollow circle + `caution` dot | Starting, secondary | PR number / "Starting the agent" |
| Needs you | Filled `caution` dot | Needs you, `attention` / `cautionText` | What the task is waiting for ("Waiting for your answer" or the question itself); a 1.5 pt `danger` outer ring around the row only in card form |
| Usage limit | Clock, `caution` | Usage limit, `caution` | Reason + reset time; trailing ⓘ |
| Interrupted | ⓘ, `danger` | Interrupted, `danger` | Interruption reason |
| Failed to start | ⓘ, `danger` | Didn't start, `danger` | Reason |
| Unread / Done | ✓, `positive` / secondary | Unread / Done | Last sentence (one line) |

### 3.3 Conclusion cards (four states)

```
┌──────────────────────────────────────────┐
│ [Icon]  Title (done / stopped / didn't start / interrupted)
│         Summary (Markdown, 4 lines; "Show all" appears when the summary does not fit)
│         [PR #N]  [View]      (on failure: [Retry]; the PR opens in an in-app link card)
│         (while under review: one gray line, "Waiting for review · N criteria")
└──────────────────────────────────────────┘
```

| State | Icon | Background | Buttons |
| --- | --- | --- | --- |
| Done | Filled ✓, `positive` | `positive` 12% | PR, View |
| Stopped (not done yet) | Clock, secondary | `Fill.well` / `--field` | PR, View |
| Failed to start | Filled ✕, `danger` | `danger` 12% (Web `--danger-wash`) | Use <launcher> instead (when offered), Retry |
| Interrupted | Filled ✕, `danger` | `danger` 12% (Web `--danger-wash`) | Continue, View |

Failed-start remedies (#10452): the alternative launcher comes first only with `task_retry_launcher` and plan-task `retry_with`, on its own measured full-width row so its complete label never squeezes Retry / Remove; the ordinary Retry / Remove row keeps its old layout and Retry needs no `plan_id`. A `shell_waiting` question appears above those actions only with `todo_start_answer` and a live `kept_until`, using the shared choice-card pattern in `DESIGN_SYSTEM.md` 3.3. The task answer restarts the task on the hub and never resends chat messages.

### 3.4 Needs your decision

```
Title                                  (secondaryMedium / 14 medium)
One-line conclusion (verdict)          (caption)
Recommended: …                         (caption secondary)
Waited 2 h · from Agent …
Narrow screen:  [ Open ]  [ Later ]  [ Don't handle ]
                [      Take recommendation (full width, primary button)      ]
Wide screen:  text on the left, buttons on the right (as now)
```

## 4. Shared token table for both ends

For the same role, each end uses its own platform's values; the purpose of the table is **one name for each role**. When implementing, add `--role-*` / `text-*` aliases in Web's `styles.css`; on iOS, use directly what already exists in `Theme`.

### 4.1 Font sizes

| Role | iOS `Theme.Font` | iOS default pt | Web class (`@theme`, `web/src/styles.css`) | Web px / line height |
| --- | --- | --- | --- | --- |
| Card title, top-bar page title | `bodyStrong` (body semibold) | 17 | `text-card-title font-semibold` | 15 / 22 |
| Body / summary | `body` / `secondary` | 17 / 15 | `text-body` (interface copy); `--chat-body` 15 / `--chat-secondary` 14 in the transcript | 14 / 20 |
| Row title, button, menu and palette row | `secondaryMedium` | 15 medium | `text-meta` (`font-medium` for a row title) | 13 / 20 |
| Tree row (sidebar, file trees) | `secondary` | 15 | `text-tree-row` | 13 / 18 |
| Meta (time, location), chip, label, secondary line | `caption` / `label` | 13 / 12 | `text-label` | 12 / 16 |
| Count, key cap, uppercase section heading (the floor) | `label` | 12 | `text-submeta` | 11 / 16 |
| Emphasized small text (button-style links) | `captionStrong` | 13 semibold | `text-meta font-semibold` | 13 / 20 |
| Code / path | `code` | 13 | `font-mono` at the surrounding size | inherits |

Every step is an integer on the 11 / 12 / 13 / 14 / 15 px ladder, with unitless line heights so the text size setting
(`--text-scale`) scales leading too; nothing is under 11 px (`docs/design/DESIGN_SYSTEM.md` 2.2). `text-sm` (14 px) and
`text-xs` (12 px) remain Tailwind's own sizes for older code; new code names the role.

Hard-coded font sizes may only fall, never rise: `scripts/ci/web_font_ratchet.py` counts arbitrary px sizes per file
(`scripts/ci/web_font_baseline.json`, 1,286 after #51485, down from 1,881), and, in
`scripts/ci/web_font_strict_baseline.json`, the sizes under 11 px and the `rem` font sizes; it refuses any `text-*`
class nothing defines. It runs from `scripts/ci/guards.sh`; `docs/operations/testing.md` explains it. Each failure
lists the `@theme` sizes above.

### 4.2 Spacing

| Role | iOS `Theme.Space` | pt | Web |
| --- | --- | --- | --- |
| Compact | `xs` / `sm` | 4 / 6 | `gap-1` / `gap-1.5` |
| Inline | `s` | 8 | `gap-2` |
| Grouping inside a card | `m` | 12 | `gap-3` |
| Card padding, page margins | `l` / `Space.page` | 16 | `p-4` / `px-4` |
| Between sections | `xl` | 24 | `gap-6` |

### 4.3 Corner radii

| Role | iOS `Theme.Radius` | Web |
| --- | --- | --- |
| badge / chip (capsule) | `badge` 6 / capsule | `rounded-full` |
| Controls, small inline blocks | `control` 10 | `--radius-control` 8 |
| Card | `card` 14 | `--radius-card` 14 (`rounded-card`) |
| Bubble | `bubble` 20 | `rounded-[12px]` (user bubbles), `[18px]` (Web's routing bubbles) |

### 4.4 Role colors (light / dark)

| Role | iOS | iOS value | Web variable | Web value |
| --- | --- | --- | --- | --- |
| Accent (tappable) | `Theme.accent` | system blue | `--accent` | `#0285ff` / `#3d9aff` |
| Success | `Theme.positive` | `#248A3D` / `#30D158` | `--green` | `#107638` / `#6dd697` |
| Danger | `Theme.danger` | `#D93A3A` / `#FF5F57` | `--red` | `#bd3038` / `#ff9499` |
| Caution (dots, icons) | `Theme.caution` | `#F08A00` / `#FF9F0A` | `--orange` | `#a64c00` / `#eea66d` |
| Caution (text) | `Theme.cautionText` | `#B35400` / `#FF9F0A` | `--attention` | `#8f5c00` / `#f1b969` |
| AI / working | `Theme.ai` | `#5B4FD6` / `#9C94FF` | `--ai` | `#5b4fd6` / `#9c94ff` (**same on both ends**) |
| Secondary text | `.secondary` | system | `--ink-2` | `#62656b` / `#a5a8ad` |
| Tertiary text | `.tertiary` | system | `--ink-3` | `#66696f` / `#979aa0` |
| Recessed fill (rows, inputs) | `Theme.Fill.well` | quaternary system fill | `--field` | `#f2f2f3` / `#2b2c2f` |
| Success fill | `positive` 12% | — | `--green-tint` | `#e8f5ed` / `#3dbb7224` |
| Danger fill | `danger` 12% | — | `--danger-wash` = `color-mix(in srgb, var(--red) 12%, transparent)` (#5569); `--red-tint` stays unchanged, still `#f7f8f9` / `#1f2022` | See D10 |

The green, red and orange values differ between the two ends (only the AI purple is the same); each end tuned its own values for contrast, so matching every value is not required. What is consistent is the **role** and **where that role is used**.
Web's light-mode `--orange` `#a64c00` is much darker than iOS's `caution`, closer to `cautionText`; Web has no variable corresponding to `Theme.caution` (the bright orange used for icons), so adding a `--caution` is recommended.

### 4.5 Motion

Keep as-is: iOS `Theme.Motion.state` (0.25 s), `layout` (0.3 s); Web keeps `duration-150/200`, and `prefers-reduced-motion` is already handled by `motion-reduce`; no change.

## 5. Decisions made

On 2026-11-12 the owner decided: P1–P7 all follow the recommendations below. Each entry gives the concrete implementation approach.

- **P1 Decision row: stack on narrow screens or fold into a menu (D8).** Recommendation: stack, with the primary button full width. Reason: a menu costs the primary action one extra tap.
  **Decided: stack, with the primary button full width; do this on both ends, and iOS drops the "Actions" menu.** On narrow screens the text takes the full width; the secondary buttons share one row (Open, Finish now, Later, Don't handle; they wrap when they do not fit), and the primary button occupies its own full-width row below them (§3.4); wide screens are unchanged. Web's Later / Don't handle are inserted into this row through `AcceptRow`'s `secondary`.
- **P2 Needs you tray form (D4): compact rows, inline expansion, or folded rows plus in-place expansion.** Recommendation: folded rows plus in-place expansion. Reason: it gives up nothing on either side, neither the scrolling cost in one-handed use nor the number of taps it takes to answer a question. Cost: building expandable rows in the iOS tray is the largest single work item.
  **Decided: folded rows plus in-place expansion, unified on both ends.** Everything is folded by default (even with a single row it is not auto-expanded); tapping the row or the trailing chevron expands it in place into the full answerable card; after answering it folds back or disappears. The expanded-state key carries this round's identity (the task's review / ask time, the Agent's question id); when the same task is asked again it returns to folded. The expanded card does not repeat the title (the row header is the title).
  Rows for the conversation's own question / permission cards (already at the bottom of the chat) keep the existing behavior: close the tray and scroll to that card.
- **P3 Whether Web restores conclusion cards in chat (D7).** Recommendation: restore them, using iOS's structure plus "Show all". Reason: the conclusion is the deliverable; the status word does not replace it. If the earlier removal was deliberate (to avoid duplicating the hand-off card), the alternative is for the hand-off card to expand into the conclusion after the task finishes, which likewise has to bring out the summary.
  **Decided: Web restores conclusion cards in chat (the four states done / stopped / failed / interrupted), with iOS's structure plus "Show all" and Copy / Quote; iOS also adds "Show all" and Copy / Quote.**
- **P4 Semantics of Later / Don't handle (D9).** Recommendation: "Don't handle" is persisted and undoable, while Later only defers the current session; iOS adds both. It still had to be confirmed whether iOS's "Do not handle" (used on the reply draft) is the same concept as this one and whether to unify the wording.
  **Decided: "Don't handle" is persisted and undoable, Later only defers this App session; iOS adds both. The unified wording is Later / Don't handle (Chinese 「稍后 / 不处理」, Japanese 「あとで / 対応しない」), <!-- i18n-ignore -->
  The iOS reply draft's "Do not handle" becomes "Don't handle".** (Reversible: if the literal word "Dismiss" is wanted, both ends' UI, `docs/assistant/todos.md`, `protocol.md`,
  this document and `DESIGN_SYSTEM.md`, and the e2e scripts would all have to change.)
- **P5 Failure background (D10).** Recommendation: give Web's `--red-tint` a new value. This changes the look of an existing interface, and under the repository convention it is a change made only at the user's explicit request, so it needed the owner's confirmation.
  **Decided: the background uses a 12% mix of `danger`, matching iOS; implemented as the new token `--danger-wash`; `--red-tint` stays unchanged** (it is deliberately neutral and pinned by two tests,
  used by about 45 files; over a light canvas the 12% red gives text contrast below 4.5, so failure / interruption cards in chat use `--ink` for their text, see D10). Reversible.
- **P6 Whether the token table enters the repository as a constraint on both ends.** Recommendation: keep it in the document for now and add a `scripts` check on the Web side that hard-coded px font sizes can only decrease (modeled on iOS's `TokenRatchetTests`); do not change the pages right away.
  **Decided: the token table stays in the document for now; Web adds a baseline / ratchet check that hard-coded px font sizes may only fall, never rise.**
- **P7 Dead-code cleanup.** Whether to delete Web's `TaskCard` / `OutcomeReceipt` / `TaskLine` and iOS's `TaskCard` / `TaskLine`, or reuse them for P3's restoration. Recommendation: decide once P3 is settled; do not delete before then.
  **Decided: after P3 lands, delete the old card components on both ends that are genuinely no longer used (for example iOS's uninstantiated `TaskCard`).**

### 5.1 iOS implementation status (#5569, PR-B)

| Item | iOS status |
| --- | --- |
| P1 decision row stacks on narrow screens | Done: `BriefAcceptRow` no longer has the "Actions" menu; the secondary buttons share one row (wrapping when they do not fit) and the primary button takes the next line alone at full width (primary below, as in the §3.4 diagram; DESIGN_SYSTEM 3(c) puts the primary button on top, but the design draft prevails here) |
| P2 Needs you folded rows + in-place expansion | Done: three kinds of rows are folded by default — plans, reply drafts and tasks with unanswered asks; tapping the row or arrow expands it in place into the full card; a lone row is not auto-expanded; the conversation's own question rows still close the tray and take you to the card at the bottom. Expanded cards stay in the view tree (folded to zero height), so plan-card checkboxes and draft edits are not lost |
| P3 / D7 conclusion cards | Done: Show All / Show Less, Copy / Quote (the ⋯ menu), Retry on failure, Continue on interruption (none when a usage limit will resume the work on its own) |
| P4 the word pair | Done: Later / Don't handle (Chinese 「稍后 / 不处理」, Japanese 「あとで / 対応しない」); on the decision row Later lasts only for this App run, while Don't handle is persisted and undoable (6-second Undo) <!-- i18n-ignore --> |
| §3.1 plan card | Done: Start fills the width; when they do not fit, Edit / Don't Start wrap to the next line; the brief is shown folded; in the tray the buttons are pinned below the list; "Start these directly from now on" |
| §3.2 progress rows / D3 | Done: the status word is colored in the right column, the trailing ›, the second line (usage limit = reason + reset time, orange clock), the Starting hollow circle plus a caution dot |
| D6 hand-off card | Done: `DispatchHandoffCard`, **one card per task** (Web has one per Agent, merged within 120 seconds); this is an acceptable difference |
| P7 cleanup | Done: `TaskCard`, `TaskLine`, `TaskNowLine`, `TaskSentList`, `TaskProgressLine` and `TaskOpenButton` deleted; `SentToAgents.takenIn` / `shown` were left untouched, but the App never called them in the first place (hand-off messages were always drawn as ordinary exchange rows), so no messages disappeared in this change; making the hand-off card list them is later work |
| Known difference from Web | iOS's usage-limit state adds no 10-minute grace period (the shared `entries` fixture does not model it); the grace is used only for the reset time on the second line and on conclusion cards |

## 6. Limitations

- The iOS screenshots of the hand-off card and the four conclusion cards in chat were captured on the mock hub after answering the pending approval / option questions one by one and scrolling the chat stream. done / stopped come from the same receipt: the corresponding todo was marked complete on the mock hub (`PATCH /api/v1/todos/{id}` with `{"done":true}`) before capturing; interrupted / failed use the `MOCK_TASKS_CUT=1` data.
- The iOS "Dispatched" rows all show tasks from the existing mock data; no hand-off rows were created separately for the Working / Needs You states; progress for those two states appears in the tray screenshots.
- Before #5569, production did not draw Web's conclusion card (`OutcomeReceipt`), so the comparison screenshots did not include it; the §3.3 appearance is a design synthesized from the source and iOS's actual appearance.
  Post-implementation captures were reviewed during #5569 (see §7 and the screenshot index).
- Only English was reviewed; the lengths of the Chinese and Japanese copy were not compared.
- D10's suggested colors were initially estimated; during implementation they were computed against WCAG (see the numbers in D10), and `theme-contrast.test.ts` pins the contrast of `--danger-wash`.

## Screenshot index

The historical light and dark review PNGs captured for #5569 were removed from the repository under the screenshots-in-PR rule (#44845). The reviewed capture set covered:

- Plan card (waiting to start) on iOS and Web
- In progress tray (working / starting / usage limit / unread) on iOS and Web
- Needs you tray on iOS and Web
- Web hand-off cards in chat (working / didn't start)
- iOS "Dispatched" row in chat and the four conclusion-card states (done, stopped, failed, interrupted)
- Decision row in the morning briefing on Web (narrow-screen squeeze for D8)
- Before/after comparisons for the Web side of #5569 (430 px, against the mock hub): Needs you tray, expanded decision row, failed row, hand-off card ("Didn't start"), expanded ask, expanded plan, In progress tray, and interrupted receipt

## 7. Implementation status (#5569)

Web side (this PR):

| Item | Status | Approach |
| --- | --- | --- |
| P3 conclusion cards | Implemented | `FeedLineView`'s `simplified` branch draws `ReceiptCard` for every `receipt` (done / stopped / failed / interrupted); `review` and `report` are still not drawn. Failure cards keep Retry, and Copy / Quote stay; when the same task has a failed conclusion card, the hand-off card writes only "Didn't start", with the reason in the conclusion card (one hand-off card per Agent; the reason is not repeated). `ReceiptHookOrder.test.tsx` guards the hook order (the previous tracker's #5422) |
| P1 decision row | Implemented | `AcceptRow` is wrapped in a `@container`; below `md` (28 rem) the text takes full width, the secondary buttons share one row and the primary button occupies its own full-width row; `stacked` was always like this |
| §3.2 / D1 progress rows | Implemented | The status word is right-aligned as its own column (`max-w-[40%]` truncation), with a fixed-width trailing slot: `›` / green check (completed) / orange ⓘ (usage limit only); colors: Needs you `attention`, usage limit `orange`, interrupted and failed `red`. `data-task-slot`, `data-task-mark`, `data-running-agent` and the title's `font-semibold` are unchanged; `data-task-status` is added |
| D2 Starting | Implemented | In tray rows `not_started` renders `assistant-tasks.status_starting` (English Starting / Chinese 「启动中」 / Japanese 「起動中」); `lib-state-labels.not_started` is unchanged (the To-dos page and the task board still use it) <!-- i18n-ignore --> |
| D3 usage-limit second line | Implemented | The usage-limit row's second line is `usageLimitLabel` ("Usage limit · resets 14:20" when the reset time is known); without a reset time it is `lib-usage-limit.short` / `resumes_later`. It refreshes every 30 seconds, following the grace period. The usage-limit card in chat already existed |
| P2 folded rows | Implemented | `AssistantActionBar`'s `openRows` (not called `expanded`; that is the whole tray filling the screen, #4656); `NeedsYouRow` folds plans, messages, Agents / tasks with questions, decisions and acceptances into a `button[aria-expanded]` (mark, title, what is being waited for, kind, chevron); once expanded, the outer `div[data-needs-row][data-needs-open]` contains the title button (tap to fold again) and the original full card. `data-needs-row` stays on the outermost element in both states. Agents with no questions, tasks that are merely waiting and failed rows were already one line and are unchanged; the conversation's own cards (`OwnAskRow`) are unchanged. Switching trays folds everything; answered cards disappear from Needs you, and the expanded-state key is the row key plus "@" and this round, kept in the set until the tray is switched: after undoing Don't handle the row comes back still expanded, while the same task asked again (a new round) returns to folded. In the expanded card the task title is no longer a separate button that opens the task (the title row became the fold toggle) |
| P4 wording | No Web change needed | Web already uses Later / Don't handle; D9 / P4 in this document have been corrected |
| P5 `--danger-wash` | Implemented | New token used by failure / interruption conclusion cards, pending interrupted-batch cards and failed rows in Needs you; `--red-tint` is unchanged. Contrast is in D10 and pinned by `theme-contrast.test.ts` |
| P6 px font-size ratchet | Implemented | `scripts/ci/web_font_ratchet.py` + `web_font_baseline.json` (3423 occurrences, 314 files) + `test_web_font_ratchet.py`, hooked into `guards.sh`; counts may only fall, never rise, and `--update` only lowers them; when files are split or moved, a new unrecorded file may take the count that another file dropped in the same change (the total does not rise) |
| P7 dead code | Deleted on Web | `TaskCard`, `useTaskCard`, `TaskLine`, `TaskSentList`, `useTaskUltracode`, `TaskTitle`, `useTaskMenu`, `taskCardDrawn`, `useTaskCardShown`, the non-simplified `task` / `plan` branches of `FeedLineView`, the six i18n keys used only by them, including `receipt_failed_above`, and the tests that cover only these. Kept: `takenIn` (`lib/feed.ts`, the rule that hides hand-off messages; `TaskCard` used to list them and now nothing does, left for a later decision), `ReceiptSummary`, `Clamped` |
| Docs | Updated | §0, D1–D5, D7, D9, D10, P1–P7, §4.1, §4.4 and §6 of this document; the `--danger-wash` line and 4.8.0 in `DESIGN_SYSTEM.md`; `docs/operations/testing.md` |

iOS side: see the iOS PR. Note: iOS's chat hand-off cards are one per item (Web has one per Agent, merged within 120 seconds); the forms match and this difference is acceptable.

Not done: `WaitingRow` (`Brief.tsx`) has the same "Open" link squeeze and is outside P1's scope; the font-size aliases such as `text-card-title`; a way to open the task once a row is expanded.
