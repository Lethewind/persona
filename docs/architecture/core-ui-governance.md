# Core UI governance

This guide serves developers and reviewers changing Persona clients
([#28869](https://github.com/nwverse/persona/issues/28869)). Name the people the change serves. Keep
Assistant approachable for everyday users and specialist workflows in Agents or advanced settings.
The [super rules](../SUPER_RULES.md) apply on every path, including older-hub fallbacks.

**A normal upgrade must preserve what people see and can reach with their existing choices.** Compare
the same person's data and preferences before and after the change. Moving Share from More to the toolbar
increases exposure even when the action ID stays the same.

## What to register

Every new optional Core entry is governed by default. This includes page and card actions, dialog tools,
conditional controls, system integrations and features available on a single client. Follow a feature through
its container, the builders that supply it and the final display or binding. Include caller props, menus,
attachments and fallback renderers. One filtered occurrence cannot authorize a second copy.

All production UI starts governed, including unclassified files in the Web, Apple, Android, HarmonyOS,
desktop and browser extension roots. Review optional entries in Settings, Labs and modules too. Keep
top-level Settings categories registered and check the route groups and recovery destination together.
[Module classification](../../schema/module-classification.txt) identifies owners for migrations and
launchers. It grants no exception.

In the Web layout workbench, selecting a sample in the chat preview edits an existing placement.
Check the selection handler, visibility gate, region and item ID together. A duplicate sample or
a button that runs another action still counts as a new control.

The following operations fall outside optional-entry review.

- Atomic confirmation, cancellation, dismissal, form input, expand or collapse, plain copy, Back and Retry.
  Check what the control actually does. A switch that chooses a different delivery mode is a feature.
- Copy, color, icon or accessibility edits and equivalent refactors that preserve reachability and targets.
- Required host paths for sending, necessary stopping and approvals, pairing, recovery and opening Settings.
  Keep these paths reachable. A shortcut to an individual setting has its own exposure decision.

### Atomic operation names

One shared matcher, [`discovery.atomic()`](../../scripts/ci/ui_governance/discovery.py), decides whether a handler
name is a single atomic operation for every client. The Web AST and the native lexer call the same rule, so the
exception is interpreted identically on all platforms. It matches the operation itself, never a substring of an action
ID, a test selector or translated copy.

The target must be a dotted or colon-qualified identifier (`[\w.:]+`). Only its last `.`/`:` segment is tested, the
whole segment must match (full-match semantics), and the match is case-insensitive. An optional `on` or `handle`
prefix and an optional literal `Button` suffix are allowed. The complete verb family is:

```text
confirm  cancel  close  dismiss  expand  collapse  toggleExpanded
copy | copyText | copyToClipboard | copyMessage | copyLink
writeText
back | goBack | navigateBack
retry
send | sendMessage
stop | stopGeneration
approve | approveRequest
pair | pairDevice
recover  restore  openSettings  showSettings
```

Thus `onClose`, `handleClose`, `CloseButton`, `onConfirmButton`, `navigator.clipboard.writeText`, `this.close`,
`viewModel.goBack`, `Actions.handleRetry`, `com.example.Foo.openSettings` and `a::b::sendMessage` are atomic. Because
the entire last segment must match, a compound handler is rejected and stays governed: `handleCloseAndOpen`,
`onClosePanel`, `closeAll`, `handleCloseClick` (only the `Button` suffix is recognized, not `Click`),
`onCopyReport`/`copyReport`, `sendToMain`, `setDeliveryMode`, `approveAll` and `showSettingsPanel` are not atomic. A
bare `toggle` is absent from the family; only `toggleExpanded` is accepted. Names containing spaces, parentheses,
slashes or `+` fail the identifier test. The lexical allowance is narrow on purpose: check what the control actually
does, because a name alone cannot prove the action is harmless.

### Auditing a standalone page

Only the isolated body of a standalone business page can appear in
[page-exemptions.json](../../spec/ui-governance/page-exemptions.json). The first audited
batch is the directory roots and transition records listed under
[Directory-level roots](#directory-level-roots-page_roots). Ask the Core owners to check
the entire file and explain what keeps it separate from shared UI. An audit is a separate
change to the manifest, after the production file exists. For example, an entry in the
`pages` array would look like this.

```json
{"client": "web", "path": "web/src/modules/audio/Editor.tsx", "rationale": "Standalone audio editor body. The launch button lives in the library."}
```

Use exactly these three nonempty fields. The client is the production root name (`web`, `apple`,
`android`, `harmony`, `desktop` or `browser-extension`). Use one canonical repository-relative path
per regular, nonempty page source. Duplicate keys or paths, patterns, traversal, tests, missing files
and symbolic links fail validation. A `modules/` or `settings/` directory and a `Page` suffix grant no exemption.
The exemption applies only to local controls in that file. It never passes to imported components,
siblings, subdirectories, launchers or callers supplying controls to a shell. Split shared components
into their own files before requesting an audit.

### Directory-level roots (`page_roots`)

A directory of genuinely independent business pages can be declared once with an optional
`page_roots` array alongside `pages`. Each row carries `client`, a `root` that is a POSIX relative
directory prefix ending in `/`, and a nonempty `rationale`; an optional `exclude` list names
repository-relative files or directory prefixes carved out of the root.

```json
{"client": "web", "root": "web/src/pages/", "rationale": "Directory of isolated business pages.",
 "exclude": ["web/src/pages/NavigationBar.tsx", "web/src/pages/shell/"]}
```

Roots obey the same wildcard, traversal, duplicate and overlap rules as single records, and every
registered slot host under a root must be excluded explicitly. The two exemption shapes have
different audit contracts:

- **Single-file `pages`.** The production file is merged first; the manifest audit is a separate
  change reviewed against that already merged file. A record cannot exempt a file added in the same
  change.
- **Directory `page_roots`.** The root declaration itself is the audited change: it merges first and
  becomes trusted parent policy only after that merge. Afterwards, a developer may add a *new*,
  pure independent business page file under the already trusted root and it is covered immediately,
  without a second per-file manifest pull request. The file still passes the shared-symbol check and
  the strict shell/conversation/navigation import boundary (ESLint for Web, the platform guards for
  the other clients); it never receives a shell-import baseline exemption.

The directory shortcut has three hard limits, all fail-closed:

1. **Protected names are never covered.** A concrete descendant whose path matches the shared
   shell/conversation/navigation pattern or whose stem is `app`, `main` or `index` (for example
   `NavigationBar.tsx` or `index.tsx`) must be named in `exclude`; otherwise validation fails.
2. **No self-exemption.** A root added in a change, or an `exclude` narrowed in one, cannot cover
   files that same change touches: the trusted-parent intersection requires the prior manifest to
   cover the concrete file as well.
3. **No move smuggling.** Moving or renaming an existing managed source from outside a trusted root
   into it in the same change is refused via rename detection. A genuinely new file has no old path
   and is allowed; a rename inside an already trusted root stays within the same directory trust.

Enumeration is merge-aware: a file another branch deleted on `main` while this change was in flight
is absent from the merge and does not become a missing-page failure for an unrelated change.

**ConversationContent stays governed permanently.** This includes ChatView, conversation timelines,
message streams and their shells. Navigation, root shells and every host in either slot catalog are
also ineligible. A new page record or root takes effect only after merge. Removing one restores
checking in the same change. Reviewers must verify that an edited page still serves only its
audited purpose.

### Where to put a new page

When a developer or Agent builds an independent business page or a secondary settings page, it
belongs in an audited `page_roots` directory rather than in a shell or conversation folder:

- **Web:** new standalone pages go in [`web/src/pages/`](../../web/src/pages/README.md), the
  canonical directory whose root is already trusted. Existing independent directories are also
  registered as roots (for example `views/knowledge/`, `views/overview/`, the clean parts of
  `views/machines/`, `views/settings/` and `views/settings-v2/`, and the business modules under
  `modules/mail/`, `modules/office/`, `modules/personal-todos/`, `modules/task-workspace/`,
  `modules/weekly-review/`, `modules/recording/` and `modules/health/`).
- **Android:** the isolated Gradle feature and module roots such as `feature/files/`,
  `feature/machines/`, `feature/settings/`, `feature/terminal/`, `module/knowledge-ui/`,
  `module/task-workspace/` and `module/weekly-review/`. The standalone PICO Space Pro headset module
  `android/spacepro/` is additionally a temporary, broader `android` root during its catch-up phase; its
  registered window hosts and protected-name sources are explicitly excluded (see
  [Staged headset root](#staged-headset-root-androidspacepro)).
- **Apple:** the standalone `Modules/Health/`, `Modules/ScreenShare/` and `Modules/WeeklyReview/`
  feature modules.
- **HarmonyOS:** the main `pages/` directory contains the `Index` entry and registered hosts, so it
  is not a root; the first independent pages are exact `pages` transition records under
  `components/`, and a dedicated clean subdirectory can become a root later.

The manifest is the source of truth for the exact roots, `exclude` lists and `rationale` text; do
not duplicate the list here. A root releases its bodies from per-file control guessing, but the
physical import boundary still locks them to the public contract: Web pages cannot import shell
implementations or record a shell-import baseline debt edge, and the platform module guards enforce
the same separation. Files that own a global mount, a `document.body` portal, an imperative root, a
slot host, a protected shell/conversation name or a shared symbol are carved out with `exclude` and
stay fully managed; a directory is narrowed rather than broadened when many members are coupled.

An entry point that belongs to the core shell or the conversation main interface (a sidebar/nav
action, a chat/composer control, a root overlay) is **not** a page exemption. It must join the
unified slot contract in [`slots.json`](../../spec/ui-governance/slots.json), render through the
registered host, and start hidden in every scope; enabling it is a separate, reviewed decision.

### Staged headset root (`android/spacepro/`)

The PICO Space Pro headset client (`android/spacepro/`, a standalone Kotlin + Jetpack Spatial Compose APK,
not a phone `feature/*` or `module/*` module) is admitted as one broad `android` `page_root` during a staged
fast catch-up. The root relaxes independent workbenches, secondary panes, status/tool catalogs and the
`state/`, `pairing/`, `photo/`, `remote/`, `tunnel/`, `hooks/`, `voice/` and `i18n/` layers so new non-core
headset controls iterate without per-file page audits. It is temporary and narrowing-ready, with the
fail-closed boundary kept explicit:

- The **eleven `android-spacepro` hosts registered in `slots.json`** — the main cockpit, Agents pane, quick
  switcher, detached/overview/remote/voice-orb windows, agent subwindow, workbenches and session review and
  dictation surfaces — are named in the root's `exclude` and stay fully governed as core window shells.
- The **conversation/composer and top-level Settings surfaces** — `AssistantPane.kt` (`ConversationPane` plus
  `SessionComposer`), `SpatialSavedPromptsPalette.kt` (composer entry) and `SettingsPane.kt` (the first-level
  category switcher mounted in the cockpit Settings slot) — are excluded because the permanent message-stream
  and top-level-category boundaries never become page exemptions.
- The **optional-control builders supplied to those registered windows** follow the builder-and-caller rule:
  `SpatialAgentLifecycleUi.kt`, `SpatialAgentModesUi.kt` (header actions and trays mounted by the subwindow and
  detached hosts) and `SpatialPermissionAndItemsUi.kt` (approval/permission controls mounted by the subwindow)
  are excluded with their callers.
- The **five production sources whose names hit the protected shell/conversation/message/main rule**
  (`Main.kt`, `photo/PhotoMessage.kt`, the message-send and starred-messages coordinators and
  `SpatialStarredMessagesUi.kt`) are also excluded. Any future path carrying a protected name or a shared
  symbol is rejected automatically rather than covered.

Pure catalogs and design primitives (`SpatialEntries`, `SpatialThemeTokens`), the markdown renderer,
read-only status and the 3D scene, atomic-only inspector/workbench bodies, the web-parity content pane and the
SSH secondary settings body remain root-covered: they add no optional entry or first-level navigation of their
own. The root holds **22 explicit excludes** in total.

The exact `exclude` list and rationale are the source of truth in
[`page-exemptions.json`](../../spec/ui-governance/page-exemptions.json). The contributor-facing directory map
and control-registration steps live in [`android/spacepro/CLAUDE.md`](../../android/spacepro/CLAUDE.md) (its
`AGENTS.md` is a relative symlink to `CLAUDE.md`) and the
[PICO Space Pro guide](../android/pico-space-pro.md#code-layout-and-core-ui-governance). Once the headset
surfaces stabilize, new shared shell controls should be folded into `slots.json` and the root narrowed or
removed.

Each client carries a short `CLAUDE.md` with its local structure and registration rules, plus an `AGENTS.md`
symlink to it; [`scripts/test/test_agents_md.py`](../../scripts/test/test_agents_md.py) enforces the relative
symlink convention and keeps nested guides concise. The client indexes are
[`web/CLAUDE.md`](../../web/CLAUDE.md), [`apple/CLAUDE.md`](../../apple/CLAUDE.md),
[`android/CLAUDE.md`](../../android/CLAUDE.md) and
[`android/spacepro/CLAUDE.md`](../../android/spacepro/CLAUDE.md). The registration contract is identical on
every end: a stable ID in `slots.json`, the exact host path with its `containers`/`bindings`, reuse an existing
placement before adding a slot, and start the new scope hidden with progressive disclosure.

## Upgrade decisions

New optional actions start hidden in **every** supported scope. More is visible. Check fresh installs,
upgrades, unadopted layouts, unsupported clients and older hubs. Preserve existing IDs, overrides and
native workflows. Keep Assistant and Agents reachable and preserve a way back from major changes.

Reuse the [Go placement catalog](../../server/internal/assistant/uiplacements/uiplacementshttp/), its
projections and existing client readers. Web navigation preferences own sidebar pages and Overview.
Apple, Android and HarmonyOS keep their native placement bindings. System menus, widgets, shortcuts and
extension commands use their host's existing registration and enablement mechanisms. When the host cannot
project a placement, require explicit enablement before exposing a new optional entry. Do not add a
parallel preferences store, protocol or client state machine.

### Parent gates

A managed region, or one entry in a region, may declare the feature or optional module that currently keeps it
hidden in [`parent-gates.json`](../../spec/ui-governance/parent-gates.json). The manifest maps a
`region` (and an optional `entry`) to a `parent_gate`, written as `"feature:<id>"` / `"module:<id>"` or as
`{"kind": "feature", "id": "<id>"}`. [`gates.py`](../../scripts/ci/ui_governance/gates.py) resolves it.

When the parent gate is **provably off by default**, the gate's new sub-placements may declare their target
visibility (`more` or `pinned`) for the target form factor in both `policy.failures()` and the Web projection credit
(`projection_credit()`). A region binding covers every entry in the region; an
entry binding covers only the named entry. This is the supported path for a default-off Labs surface such as
`side_workspace` (`stage: beta`).

- **The gate state is read from the trusted Git base, never from the change under review.** Feature stages come from
  the base's [`spec/features.yaml`](../../spec/features.yaml): `dev` and `beta` are off on the default stable
  channel, while `stable` and `deprecated` ship on. A `removed` feature ships on only when its
  `removed.graduated` flag is `true`; `removed.graduated: false` is a withdrawal that never graduated and stays off,
  and a missing or malformed flag cannot prove the gate off and fails closed. Optional-module
  state comes from the base's `OptInModules()` list in `server/internal/modapi/modapi.go`; every other module is on
  by default. A PR cannot add a fake feature to its own copy of `features.yaml`, reclassify a stable feature as beta
  in the same change, or point at a gate the base does not know: each resolves to `on` or `unknown` and fails closed.
- **Graduation gate.** When a referenced gate moves off→on in the merge (a stage upgrade to stable/deprecated, the id
  disappearing, or an opt-in module leaving the list), or a binding is removed while the gate stays off, the checker
  enumerates **every** supported, non-hidden default under the bound region or entry and fires one unified exposure-gate
  block per entry. The owner must explicitly lower the default to `hidden`, or keep a `pinned` entry inside its
  trusted-base [region pinned budget](#region-pinned-budgets) before the exposure ships; a `more` default is never
  covered by a pinned budget. A simultaneous "add the pinned entry and flip the feature to stable" is caught, because
  graduation is evaluated for gates referenced on either side.
- A graduating gate also withholds the Web projection credit for its non-hidden controls, so the host guard cannot
  keep crediting them while the exposure gate is open.
- Parent gates do not weaken any other rule: existing entries still cannot increase exposure, protected entries stay
  immutable, and a gate that is on or unreadable in the trusted base is a verification failure.

### Region pinned budgets

[`region-budgets.json`](../../spec/ui-governance/region-budgets.json) is the objective default-visible capacity model
for every managed `core/*` region. [`budgets.py`](../../scripts/ci/ui_governance/budgets.py) parses and enforces it,
isomorphic in shape and trust model to the parent-gates manifest. Each row names a `region`, its `tier`, and a
`pinned_budget` map of `host:form_factor` scopes (`web:compact`, `ios:regular`, …) to a non-negative integer. The
budget counts entries whose projected default is `pinned`; `hidden` and `more` are not counted.

- **`core-high-density` regions** (conversation header, composer actions, sidebar conversations, conversation chrome,
  …) carry the trusted-baseline pinned count as their budget with **zero free slots**. A new or promoted `pinned`
  entry is allowed only as a one-in-one-out swap: the merged region/scope total must stay at or below the trusted-base
  limit. Raising a high-density budget, removing one of its scopes or rows, or downgrading the tier is rejected in the
  manifest diff. A **brand-new high-density row**, or a **scope newly added to an existing high-density row**, must
  declare exactly the pinned count the merged tree already carries: the diff check rejects a limit above the merged
  count, and the completeness check rejects a count above the limit, so the two bounds force equality and no PR can
  reserve unearned headroom for a later change.
- **`standalone-low-density` regions** (the standalone side-workspace surface today) may hold a small bounded budget,
  capped at **two** pinned entries per scope. Growth inside the cap is allowed; a third pinned entry is blocked. This
  gives `core/shell.side-workspace-new-tab` a budget home at its `side_workspace` graduation under the objective
  contract rather than a separate exception row.
- **Completeness.** The candidate manifest must cover every `core/*` region and scope that projects a pinned default in
  the merged tree, and each declared limit must be at least the merged count. A missing region/scope or an under-count
  fails closed. The table is generated from the real server projection, so the checked-in manifest is the truthful
  baseline rather than an aspirational quota.
- **Trusted Git base.** The allow and graduation decisions read the budget table from the **trusted base**
  (`change.base`), never from the change under review; the head table is validated only for completeness and for the
  base→head diff. A PR that pins a new control and simultaneously raises its own region budget therefore still reads
  the old limit and is blocked. Malformed JSON, negative or non-integer limits, duplicate region/scope keys, unknown
  tiers or scopes, and an over-cap low-density limit all fail closed.
- **Integration.** `policy.failures()` uses the base budget for `default_visibility == "pinned"` totals and increments,
  including hidden/`more`→`pinned` promotions, and emits one precise over-budget line naming the region, scope, current
  total, trusted limit and the new/promoted entries. `graduation_failures()` exempts a graduating pinned entry only when
  its trusted-base scope has room; `more` is never budget-exempt. The Web host guard credits a budget-covered pinned
  default on the same basis. Parent gates, protected-entry rules and the conservative `more` logic are unchanged;
  parent gates and region pinned budgets are the complete objective default-visibility model.
- **No exception whitelist.** The former owner-approval table is fully retired: its last grandfathered row is
  expressed by the parent gate `core/shell.side-workspace` → `feature:side_workspace` and the
  `web:compact`/`web:regular = 1` budget, and the table, its parser and its guard literal are all removed. Parent
  gates and Region pinned budgets are the complete objective default-visibility model.

### Apple system hosts

People who have already chosen a watch face, widget, shortcut or notification action should be able
to keep using it after an upgrade. Check both what the system offers and what a saved tap does.
A system registration can make an action discoverable even before anyone pins it.

| Host and source under `apple/` | What controls exposure |
| --- | --- |
| Watch home and face (`PersonaWatch/`, `PersonaWatchWidgets/`) | Keep Recordings and Stop reachable. The phone's recording allowance controls Start. A face offering only Recordings opens the page, even if the allowance changes after rendering. All-day recording still requires consent. |
| Spatial windows (`Vision/App/`) | The paired visionOS shell shows Needs You only for a positive waiting count. A separate chat window requires a chosen or restored session. Keep debug window opening out of release builds. |
| Widgets and controls (`PersonaWidgets/`, `PersonaVisionWidgets/`, `Shared/ExtensionSystemWidget.swift`) | Keep saved kinds and explicit WidgetKit registrations. Limit new choices to contributions supporting a family on that platform. Resolve saved IDs independently. Vision offers read-only widgets and no phone controls. |
| Live Activities (`LiveActivity/`, `PersonaWidgets/FleetLiveActivity.swift`) | Keep the existing activity preference. The lock screen offers decisions only with details enabled and a fresh request. A stored request ID alone is insufficient. |
| Persona Link (`PersonaLink/App/`, Core) | Keep connection status, pairing and recovery available. A link can prefill the window. Pairing still needs confirmation. Background update checks require a configured updater and do not request a pairing window. |
| Share and calls (`PersonaShare/`, `PersonaCallIntents/`) | The share sheet accepts supported content and requires Send. The Siri call extension requires `app.siri_calls`. It is separate from the existing Call App Shortcut. |
| App icon, Siri and notifications (`Persona/App/`, `Persona/Intents/`) | Publish Quick Actions explicitly, honoring recording and Inbox choices. Check the extracted App Shortcuts list. Preserve permission and plan decisions, authentication and tap-through for questions. |
| CarPlay and glasses (`project.yml`, `meta-wearables.yml`) | CarPlay voice requires its signed capability. Meta Wearables requires the build option, registration and camera permission for capture. Neither option is on in a fresh build. |

## Incremental enforcement

The [PR workflow](../../.github/workflows/ui-governance.yml) runs the first merge parent's trusted
[checker](../../scripts/ci/changed_ratchets.py) on the proposed merge tree. The merge hook and lightweight
review checks use the same comparison. There are **zero historical control exemptions**. Unchanged
existing entries incur no new finding. The separate [legacy exposure baseline](../../scripts/ci/ui_placement_baseline.json)
for older sidebar, Overview and manifest defaults can only decrease.

1. **Declared slots.** [slots.json](../../spec/ui-governance/slots.json) lists the shared hosts.
   The checker compares both trees under both catalogs. Removing a declaration fails, and a new supplier
   is checked on the PR that registers it. Compare stable IDs, operations, selector targets, display
   positions, visibility sources and multiplicity. Check for missing filters, unbound actions, direct
   pass branches and additions after ordering.
2. **Unregistered entries.** Use trusted ownership and inspect changed production sources across Web,
   Apple (including watchOS, visionOS, widgets and Persona Link), Android (including SpacePro), HarmonyOS,
   Electron and the browser extension. A registered file can contain uncovered siblings. Compare controls,
   mounts, links, functional badges, menu and filter collections, conditional appends and wider visibility.
   TypeScript syntax trees and native tokens describe local structure. Reviewers follow indirect dispatch
   and runtime conditions that static analysis cannot prove.
3. **Native system registrations.** All three modes of the change checker run the
   [system surface guard](../../scripts/ci/ui_governance/system_surfaces.py). It compares public identities
   in the base and proposed merge. Removing an entry retires its allowance. Changing a label, version,
   signing setting or permission description keeps the same identity.

   - Apple contributors should check the default XcodeGen includes, embedded products, entitlements and
     plist properties together. Keep opt-in products behind their build option. Review the extracted
     App Shortcuts and WidgetKit registrations separately.
   - Android contributors can declare a component with `android:enabled="false"` and enable or revoke
     it at runtime. Adding a launcher, widget, tile or shortcut to an existing component also counts.
   - HarmonyOS contributors should check the exported abilities, skills and linked profiles. A shortcut
     with `visible: false` stays out of the initial set. A profile edit alone can publish it.

The `conversation-row` surface also covers marks without a click handler. Register each row renderer
as a binding. A Web container with a listbox contributes only its options. A Web mark can use the
registered row placement on the mark or its wrapper. Each renderer can mount it once. The native
check compares view calls and their visibility conditions inside the declared row, including SwiftUI
button labels. On Mac, also check the condition that selects the row symbol. Changing the artwork
alone preserves the entry.

A Web row's own title in another state is not a new entry (#36345, the owner's choice of 2026-12-21:
rename in place on by default). `cond ? <Editor title={x} … /> : <span …>{x}</span>` passes when the
span carries only `className`, `ref` and `style` and shows one identifier, the editor's `title` is that
same identifier, and the editor is a component of the same file that draws exactly one text
`<input />` and nothing else. The editor may not carry a spread, a placement, a role, a link, an `id`
or a `key` (`web_ast.mjs` `inPlaceTitleEditor`). An editor that draws anything more, edits other
text, sits beside the title instead of in its place, or comes from another file is an ordinary row
mark, and so is every other new control on the row.

The catalog requires a nonempty `slots` array. Each record must specify the client,
surface, adapter and binding. This example registers a watchOS supplier.

```json
{
  "slots": [{
    "client": "watchos",
    "surface": "quick-actions",
    "adapter": "swift",
    "binding": {
      "apple/PersonaWatch/Example.swift": {
        "containers": ["QuickBar"],
        "builders": ["menuItems"],
        "bindings": ["ActionRow"]
      }
    }
  }]
}
```

Keep the client, surface, adapter, path and role together. Use the existing Web graph as the binding
for the conversation header, including its named arrays, callers and renderers. The
[Web registry test](../../web/src/lib/ui-placements-registry.test.ts) compares declared host paths and
entry IDs directly with their bindings. Never ship governance metadata in the Web bundle or change the
[wire schema](../../schema/wire/ui-placements.schema.json) to carry it.

### Credited Web controls and banners

The Web guard records every unregistered control, but four narrow, fail-closed credit rules keep repeated or derived
nodes from being counted as new entries. Each rule is proven from the source chain; if any link is missing the control
remains a finding. Credit never erases a duplicate mount of the same identity.

1. **One-to-one projection credit** (`projection_credit()` in
   [`web_host_guard.py`](../../scripts/ci/ui_governance/web_host_guard.py)). A JSX control is credited only when all of
   these hold: its placement attribute is an imported wire-ID constant from a typed `*-placements.ts` binding (a bare
   string literal cannot prove its source and fails closed); that binding declares the entry as `core/` or `module/`
   and `defaultVisibility: hidden`; the control's positive gate reads the exact projection field the binding maps to
   that same constant (a negated gate or an unknown field fails); the project function is imported from the same
   binding and is one of its declared projection builders; and the trusted facts (the Go catalog defaults plus the Web
   registry `migratedHosts`) confirm the entry is hidden and this file is a recognized consumer host. An entry covered by a
   trusted-base [region pinned budget](#region-pinned-budgets) may likewise
   declare its matching `pinned` value when every Web scope of the entry is within the budget. An entry under a
   [parent gate](#parent-gates) proven default-off in the trusted base may
   likewise declare its matching `more`/`pinned` value; a gate that graduates in the change withholds the credit. The
   control is then bound to the stable entry id.
2. **Stable `.map` data instances** (`dataInstance` extracted by
   [`web_ast.mjs`](../../scripts/ci/ui_governance/web_ast.mjs)). A `.map()` mount of a component whose own definition
   carries a fully credited projection control is data repetition of that one authored definition when the key is
   stable: a member access on the mapped item such as `key={task.id}`, or a string literal key. An index key such as
   `key={i}` or an unknown key is unstable and still counts; a static JSX duplicate has no `dataInstance` and counts
   too. This credit is same-file only: the component owning the credited control must be defined in the same source
   file as the `.map()` mount, because the guard matches the mount tag against that file's credited owners. An
   imported cross-file row does not receive this specific credit even with a stable key, though another rule may still
   credit it.
3. **Option enumeration** (`enumerationOf`). A valueless `<option>` is enumeration data of the one registered selector
   that owns it, only when that selector's container placement and projection chain verify through rule 1. An option
   with its own handler keeps a non-empty target and stays an independent control.
4. **Single-mount extraction** (`extracted`). Within the source snapshot the guard is checking, an extracted child is
   attributed to its one recorded mount occurrence when that child has exactly one mount item among the summarized
   files (one caller file and one JSX use); it is then not charged as a second mount. The count is scoped to the
   checked snapshot rather than an enumeration of every caller in the repository, so an unchanged caller outside that
   snapshot is not counted. Two mount occurrences even from the same caller, zero mounts, multiple recorded callers, or
   a cross-owner / audited-page child receive no attribution.

Banners have a parallel credential in `banner_placements()`: a Web registration in `core/conversation.chrome`, a
hidden Go default, and a projected switch that is live in the chrome runtime for both the regular and compact sizes.
The banner is matched by its `data-ui-placement` wire id or by an imported symbol from
[`conversation-chrome-placements.ts`](../../web/src/views/chat/conversation-chrome-placements.ts). A passive banner
with no local import or actionable children is still counted, and a banner reached through a mount frame keeps the
mount's visibility condition.

### Go host: the Windows Link tray

The client guards also cover a Go-hosted companion surface: the Windows Link tray under
[`server/internal/linktray/`](../../server/internal/linktray/). `discovery.go_ui_host()` treats that package's
production `.go`, `.js`, `.html` and `.css` sources (tests excluded) as managed UI hosts, while ordinary server Go
stays outside the client roots. It is registered in [slots.json](../../spec/ui-governance/slots.json) as client
`persona-link`, surface `windows-tray-menu`, adapter `go`, binding the catalog and projection builders in
[`action_catalog.go`](../../server/internal/linktray/action_catalog.go), `model.go`, the Win32 dispatch in
`tray_panel_windows.go` and `tray_pair_windows.go`, and the embedded
[`panel.js`](../../server/internal/linktray/web/panel.js) `render` and `run` anchors.

One action catalog projects both the native Win32 menu (`menuModel`) and the embedded WebView2 panel
(`Build` / `View.Actions`). [`action_catalog_test.go`](../../server/internal/linktray/action_catalog_test.go) pins the
two projections to identical labels, disabled state, checked state and catalog order across every language and sample
state, plus menu grouping and separators, negative drift mutations, the WebView2-free essential controls, native versus
WebView routing, translated fallback copy, and catalog-to-`panel.js` id completeness.

Do not confuse this Go host with the Apple PersonaLink app. The same `persona-link` client name also carries the
SwiftUI `status-menu` surface bound to `apple/PersonaLink/App/...` (`MenuView`, `PairView`, `RenameView`); that is
the Apple Link application, governed by the native Swift lexer and the Apple shell boundary suite below, not by the Go
tray catalog.

### Apple shell layering and native lexical matching

Apple shell placement is split into a pure value layer and an app wiring layer.
[`AppleShellPlacements`](../../apple/Packages/PersonaModuleAPI/Sources/PersonaModuleAPI/ShellHosts.swift) is an
`Equatable` / `Sendable` value projection over existing `UIPlacementProjection` snapshots, narrowed by region
(header, messages, composer, sidebar, phone tabs). It holds no persistence, introduces no parallel state machine and
preserves legacy or default visibility when a projection is absent. The per-hub readers live in the app layer:
the iOS reader in [`HubLinks.swift`](../../apple/Persona/App/HubLinks.swift) and the macOS reader in
[`AppController.swift`](../../apple/Mac/Sources/PersonaMac/AppController.swift) build the scoped
`UIPlacementReader` and construct the region-narrow `AppleShellPlacements` views, so each SwiftUI host observes only
the region it draws. [`parity.py`](../../scripts/ci/ui_governance/parity.py) pins both readers as the Apple host
sources.

The native lexer in [`native_host_guard.py`](../../scripts/ci/ui_governance/native_host_guard.py) matches display
calls structurally rather than by label text:

- `extra_control()` recognizes a fixed extra-control set plus any CamelCase type ending in `Button`, `Toggle`,
  `Shortcut`, `MenuItem`, `Badge`, `Widget`, `LiveActivity`, `Control` or `Complication`. `CapsuleControl` matches;
  lowercase `fooButton` and a plain `NormalView` do not.
- `POSITIONAL_ACTIONS` reads the ID and dispatch from exact positional argument slots and ignores title, icon and other
  presentation arguments. The table maps `hoverDeckPill` to `(2, 3)`, `shortcut` to `(1, 4)`,
  `setOnClickPendingIntent` to `(0, 1)` and `CapsuleControl` to `(1, 2)`, where each pair is the
  `(key position, target position)` index.
- `row_marks()` enumerates the leaf views inside a row builder while skipping arguments, layout wrappers and styling
  modifiers, and carries `if`/`else` visibility guards (Swift `isVisible` locals, Compose named slots and ArkTS build
  blocks). It is what lets the `conversation-row` surface count marks without a click handler and compare the native
  view calls together with their visibility conditions.

### Parallel platform boundary suites

The trusted Python guard is the cross-client, diff-scoped ratchet. Each platform also keeps its own parallel boundary
and parity suite in its native lane. These are defense in depth for runtime, module and import boundaries the static
diff guard cannot prove, and they are deliberately not merged into one suite:

- **Desktop (Electron / Node):** [`desktop/test/shell-actions.test.ts`](../../desktop/test/shell-actions.test.ts)
  pins the shell action catalog against registered preferences and shortcuts, tray/menu/live reachability, and the
  essential open, recovery, live, update and quit controls that remain operable with every optional shortcut and the
  island switched off.
- **Browser extension:**
  [`browser-extension/test/action-boundaries.test.mjs`](../../browser-extension/test/action-boundaries.test.mjs) pins
  manifest commands to the action registry, the exact ordered classic content-script subset, the absence of
  programmatic scripting permission and the shipped-file boundary.
- **Apple:** [`apple/verify/shell_boundaries.py`](../../apple/verify/shell_boundaries.py) and its positive/negative
  `test_shell_boundaries.py` check SwiftUI and Mac Loom shell module and import boundaries with the shared native
  lexer and slot catalog. [`scripts/test/test_apple_shell_boundaries.py`](../../scripts/test/test_apple_shell_boundaries.py)
  bridges that suite into the Python scripts lane.
- **HarmonyOS:** the node:test parity and placement suites under [`harmony/tests/`](../../harmony/tests/)
  (`assistant-governance-parity.test.mjs`, `conversation-placement-live-rows.test.mjs`,
  `message-placement-routing.test.mjs`, `secondary-placements.test.mjs`) run through
  [`scripts/ci/harmony-native.sh`](../../scripts/ci/harmony-native.sh) and pin governance parity, live rows and
  placement routing.

A change may need to update both the unified catalog or guards and the platform suite that pins the same boundary.
Neither layer replaces reviewer follow-through on indirect dispatch and runtime conditions.

### Protecting the checker

The workflow checks a two-parent merge and verifies the second parent against the PR head. It extracts
the complete CI package, classification helpers and governance manifests from the first parent outside
the sparse checkout. The parent reads candidate sources and policy as Git data. It never imports or runs
candidate guards. A parent predating the page manifest grants zero exemptions.

The [change checker](../../scripts/ci/changed_ratchets.py) protects itself, the whole
[governance package](../../scripts/ci/ui_governance/), placement scripts and baseline, the slot and page
manifests, the parent-gates manifest and the region pinned-budget manifest, classification
readers, ratchet helper, CI and merge entry points, review guidance, verifier and workflow. Guard edits trigger trusted
placement parity. The
manifests also have dedicated checks for slot losses, host moves and page eligibility. Deleting, blanking or
redirecting a guard fails: the integrity protected set is exactly `UI_GUARDS`, with no retired-path exceptions.
The [integrity checks](../../scripts/ci/ui_governance/integrity.py) reject a smaller protection list,
missing enforcement calls and lost runner steps. These structural checks cannot prove arbitrary code
equivalent. Core owners review the behavior of the proposed checker and each new page audit.

### Moving a registered host

Move the production file and all its slot references together. For the example above, update the binding
to the new path and add a temporary `migrations` array alongside `slots`. This is one entry in that array.

```json
{"from": "apple/PersonaWatch/Example.swift", "to": "apple/PersonaWatch/Shell/Example.swift"}
```

The `migrations` mechanism remains implemented and enforced in [`slots.py`](../../scripts/ci/ui_governance/slots.py):
the array is optional, every record must name distinct existing source and destination paths, the pair must be one-to
one, and the old host must retire while the new host registers. Records are temporary: remove each one in a later
change once the move has settled, and keep the mechanism and its validation available for the next host move rather
than treating the list as removable code.

Each path can occur in only one pair. The checker reads the original host from the parent and the new
file from the merge. It compares all roles, symbols and bindings under the same client, surface and
adapter. Keep the platform, ownership, actions, supported scopes, defaults and protections unchanged.
A copy, an existing destination or a missing source fails. A guard tied to a specific source path
must learn the new location before the host moves.

When a Web host changes filename, update caller imports in the same move. Both snapshots resolve
the supplied component through its import, including an alias. Preserve each caller's actions.

Remove the record in a later change. An inherited record grants no exemption. Keep product changes
separate from the move so reviewers can verify the same controls remain reachable.

### Retiring a registered host

A `migrations` record accounts for a control that moved to a live destination. When the whole owning
source is removed for good and no successor exists, register the removal in an optional top-level
`retirements` ledger instead of deleting the slot line silently. Each record locks one canonical
production `path` and the exact managed slot keys it retires, and carries a non-empty `reason` and a
tracking `issue` reference:

```json
{
  "path": "android/feature/agents/src/main/kotlin/persona/feature/agents/LegacyCalendar.kt",
  "slots": [
    {"client": "android", "surface": "task-toolbar", "adapter": "compose",
     "role": "bindings", "symbol": "LegacyOptionsButton"}
  ],
  "reason": "The unreachable legacy calendar subtree was removed after the tasks kernel migration.",
  "issue": "#34278"
}
```

The ledger is fail-closed and enforced in [`slots.py`](../../scripts/ci/ui_governance/slots.py). A
record is accepted only when every locked key is a real slot in the parent catalog, the parent has a
non-empty source blob, and the merge tree has **deleted that exact path** (the snapshot is `None`).
A file that still exists — even an empty one — cannot be de-governed by a ledger entry, and an
under-claim still leaves every unlisted slot as a removed-slot failure. Records already present in the
parent grant no new exemption; only records added by the change are verified. Duplicate paths or slot
keys, unknown roles, empty `reason`/`issue` and non-canonical paths are parse errors.

Because the workflow runs the **merge-base** checker, the parser that understands `retirements` must
land on `main` first. Ship the mechanism and its tests alone in the first change (with no
`retirements` key in [`slots.json`](../../spec/ui-governance/slots.json), which the older parser would
reject); add the records together with the source deletions in a later change once the new checker is
the trusted base. Core owners review the checker behavior and each retirement record.

## Merge gate and branch protection

Core UI Governance is enforced at two independent layers. The [merge hook](../../scripts/hooks/merge-pr.sh) runs the
full [change checker](../../scripts/ci/changed_ratchets.py) in its default mode on the exact fetched base and head
before any squash merge; the full mode includes the same `ui_governance_failures` checks as `--ui-only`, plus the
other ratchets. A finding or an input the checker cannot verify exits non-zero and refuses the merge.
`PERSONA_MERGE_SKIP_VERIFY=1` bypasses only the separate build/test stage in
[merge_verify.py](../../scripts/ci/merge_verify.py); it never skips privacy, issue/text, changed-ratchet, docs,
gofmt, wire-type or Core UI Governance checks. The watcher's `semantic_only` profile additionally runs
`changed_ratchets.py --ui-only`: exit 1 is a hard `VerificationError`, while any other non-zero exit is a retryable
"could not run" error, never a warning. The local gate is authoritative for the automated watcher and for
`merge-pr.sh`, so a remote check that is pending, red or absent cannot open a scripted merge when the local gate
fails.

The hosted layer is the [Core UI Governance workflow](../../.github/workflows/ui-governance.yml). Both its workflow
name and its job name are **Core UI Governance**, so the required status check context is exactly
`Core UI Governance`. It triggers on every `pull_request` (there is no `paths` filter) and on manual
`workflow_dispatch`; a PR that touches no UI file still receives a completed success, so a required-check rule cannot
hang pending because of a path filter. The job checks the synthetic two-parent merge with the first parent's trusted
guards: exit 0 means no new violation, exit 1 means a violation, and exit 2 means the merge could not be verified
(the check is red and must be retried, not waived).

### Administrator checklist: require Core UI Governance on `main`

The repository's active `main` ruleset currently requires only `All available release-PR checks passed`;
`Core UI Governance` is not yet a required check there. Until an administrator adds it, a merge performed directly
on GitHub (the merge button or API) is not blocked by the hosted UI check, although `merge-pr.sh` still refuses a red
or unverifiable gate.

With a repository ruleset (preferred; **Settings → Rules → Rulesets** → the active `main` ruleset):

1. Edit the branch ruleset that targets `refs/heads/main`.
2. Enable **Require a status check to pass** under **Branch rules**.
3. Add `Core UI Governance` to **Required checks**. The name must match the check run exactly; it becomes
   selectable after the workflow has run once on any PR.
4. Optionally enable **Require branches to be up to date before merging**, then save and enforce the ruleset.

With classic branch protection (**Settings → Branches** → the `main` rule):

1. Enable **Require status checks to pass before merging**.
2. Search **Status checks that are required** for `Core UI Governance` and select it.
3. Save changes.

Verify the configuration and the check itself:

- A clean PR — including a docs-only or other non-UI PR — completes a green `Core UI Governance` check; it must not
  remain pending.
- A PR that adds an unregistered control makes `Core UI Governance` red and the ruleset blocks the merge.
- Read the check runs for a head SHA from a terminal:
  `gh api repos/nwverse/persona/commits/<head-sha>/check-runs --jq '.check_runs[] | .name + " " + (.conclusion // .status)'`
  and confirm `Core UI Governance success` on a clean head.
- The equivalent ruleset API change is a `required_status_checks` rule whose
  `parameters.required_status_checks[].context` is `Core UI Governance` (update the existing `main` ruleset by its
  id; repository administrators only).

The required check is the backstop for merges made outside `merge-pr.sh`; the local exact-head gate remains the
authoritative enforcement for the automated merge path.

## Maintaining a change

1. Identify the audience, owner, affected clients and surfaces. If claiming an exclusion, name the exact
   operation or audited page path. For a new optional entry, bind a stable ID to the existing authority,
   register the supplier and final renderer, and show how a user can enable it. Keep labels, icons and
   test selectors out of identity.
2. When a runtime adds a device scope, explicitly map it to its own declaration reader in
   [parity.py](../../scripts/ci/ui_governance/parity.py), include its source files and verify the public
   Go projections and [behavior fixtures](../../spec/fixtures/ui-placements/README.md). An unmapped scope
   must fail. A static-only host needs no invented Go scope.
3. Test a new action, a same-size replacement, a visibility bypass and a harmless edit in the same source.
   For an extraction, verify both the new file and the mount site. Exercise protected paths and existing
   choices directly. Include the evidence and any untested runtime paths in the PR.
4. Install the pinned TypeScript parser with `npm ci --ignore-scripts` in the trusted Web checkout. Run
   the affected host and parity tests and `python3 scripts/ci/changed_ratchets.py --ui-only --base origin/main --head HEAD`
   from the repository root. Run the [normal verification](../operations/development-workflow.md#build-and-verify)
   for every affected area. A missing parser or merge conflict requires a retry.

## Rolling-upgrade compatibility boundary

The Phase 5 read-only audit confirmed that the legacy readers still carry live rolling-upgrade and old-Hub traffic:
hello capability negotiation, the owner hot path, old-Hub default exposure and the runtime feed. The following four
surfaces are therefore a **retention boundary**. They must remain in place until a fleet retirement window is
established and the retirement ledger permits removal; a UI-governance change must not delete them or un-pin them as
dead code:

- [`web/src/lib/ui-placements-legacy-compat.ts`](../../web/src/lib/ui-placements-legacy-compat.ts) supplies the shipped
  header defaults and the hello/owner reading used before the typed projection is available. It is the `WEB_LEGACY`
  source in [`parity.py`](../../scripts/ci/ui_governance/parity.py).
- [`server/internal/assistant/uiplacements/uiplacementsadapt/`](../../server/internal/assistant/uiplacements/uiplacementsadapt/)
  is the Go adapter that converts between the core placement model and wire contracts while preserving storage
  records, including older activation data.
- [`ratchet.py`](../../scripts/ci/ui_governance/ratchet.py) together with
  [`ui_placement_baseline.json`](../../scripts/ci/ui_placement_baseline.json) guards the legacy sidebar, Overview and
  manifest default exposure, which can only decrease, and enforces that the legacy lists stay literal and static while
  that feed is active.
- The legacy hooks in [`parity.py`](../../scripts/ci/ui_governance/parity.py): the `WEB_LEGACY` entry in `SOURCES`,
  `header_defaults(..., legacy, size)`, the `include_legacy` snapshot and the mixed `legacy_move` comparison.

Retirement follows the [bidirectional rolling-upgrade checklist](../protocol/rolling-upgrade-compatibility.md) and the
[retirement ledger](../../server/internal/upgrade/testdata/retirements.json). Sequence it in two steps. First land the
parser and guard change that removes the hard dependency, such as a `parity.py` source set, a `required_sources()`
entry or an [integrity](../../scripts/ci/ui_governance/integrity.py) pin. Only after that is on main, delete the
reader with fleet evidence and the ledger entry. The UI-governance workflow runs the trusted checker and its
manifests from the first merge parent, so a PR that removes a pinned source or integrity entry before the base parser
understands the change is rejected by the older checker; do not bundle reader deletion with guard un-pinning in one
change.
