# Smaller compilation units for the Apple apps

For Apple contributors changing one feature at a time. The goal is to keep a private edit in that feature's build,
not to change what anyone sees, move every file into a single new target or promise a faster launch. Aim for at most
100–200 Swift inputs in a frequently edited target. Count what actually recompiles, not just files moved.

## Where to cut

At `a6ce343799`, the default `Persona` source roots contained 1,687 Swift files: 1,356 in `Persona`, 246 in `Shared`,
77 in `Modules` and 8 in `LiveActivity` (before target filtering). `Views` alone had 841, including Settings 204,
Chat 181 and Assistant 90. `AppModel.swift` was 10,659 lines. `PersonaTests` had 1,120 `@testable import Persona`
lines. The arm64 simulator build added a generated asset-symbol source (1,688 entries in `Persona.SwiftFileList`).
Use that list for build counts and the tracked files for ownership.

Files mentioning each type after stripping comments and string text with `scripts/test/test_apple_module_refs.py`'s
`blank` helper (a dependency screen, not a proof that unmentioned dependencies are absent):

| Source directory | Swift files | `AppModel` | `APIClient` | `Theme` |
| --- | ---: | ---: | ---: | ---: |
| Shared | 246 | 1 | 54 | 30 |
| Modules/Health | 13 | 2 | 2 | 6 |
| Modules/ScreenShare | 35 | 12 | 1 | 14 |
| Modules/Voice | 17 | 10 | 3 | 10 |
| Modules/WeeklyReview | 12 | 6 | 2 | 6 |
| Persona/App | 132 | 64 | 44 | 10 |
| Persona/Views/Settings | 204 | 113 | 65 | 137 |
| Persona/Views/Chat | 181 | 67 | 30 | 120 |
| Persona/Views/Assistant | 90 | 56 | 33 | 68 |

- A registration boundary is **not** a build boundary. All four directories in `apple/modules.yml` name
  `PersonaHostApp` and `AppModel`. For example, `VoiceModule` reads the singleton and `HealthView` reads the
  environment. The host in `apple/Persona/App/Modules.swift` names `SettingsEntry`, `SessionKey` and `UIImage`.
  A package importing the app for these would form a cycle. Vision omits WeeklyReview; Watch and widgets get none.
- Only `HomeWidgetIntents.swift` calls `AppModel` in Shared, but `LiveConnection` consumes `ServerEvent` payloads,
  `APIClient` has extensions throughout the tree, and `ExtensionUIContext` depends on `WIDGET_EXTENSION`.
  App target defines do not propagate into SwiftPM. Keep conditional entry points, catalogs, App Intents, platform
  adapters and the composition root in their existing targets. Do not make all of `Shared` public.
- First cut (#48778): `PersonaClientInfo` owns `RequestClientMetadata` and the bundle/version part of `AppVersion`.
  It imports only Foundation and os. The device idiom and hello dictionary stay in the host. The iOS, visionOS and
  watchOS apps, both share extensions and three widget targets consume the same product. Notification extensions do
  not need it. `PersonaWire` keeps its existing contracts. `PersonaCore` remains the Rust binding, **not** the app layer.
- Second cut (#49263): `PersonaAppCore` owns only refresh scheduling. The iOS and visionOS apps and `PersonaTests`
  link it directly. It imports only Foundation. The host decides which hub, query and mutation revision may publish.
- Settings (#49264, #50042): the iOS and visionOS hosts share `PersonaSettings`. Field conversion imports only
  Foundation. Chart geometry imports only `PersonaExtensionWire`, a product of the `PersonaWire` package. The hosts
  still import that product directly for the chart inputs. Watch, widgets and shares do not link `PersonaSettings`.

## One row per pull request

These are independent landing points, not a stack to merge together. Arrows mean *imports*. Start each row from
current main, verify its consumers and merge before building on its API. Rows 5, 6 and 8 can start without waiting
for `AppModel` to move. Package and target names are proposals until their slice lands.

| Slice | Boundary and dependency direction | Evidence specific to this cut |
| --- | --- | --- |
| 1. Client info | Host and mixed tests → `PersonaClientInfo` → system libraries. No package dependencies. | Header sanitization, protocol floors, version/channel and widget detection in SwiftPM; real request, hello and trace propagation in the host. |
| 2. App scheduling | Host → `PersonaAppCore` → system libraries. `CoalescedRefresh` and `HintWindow` retain explicit `@MainActor`, injected time and cancellation. Owners still fence publication by hub and mutation revision. | `CoalescedRefreshTests` in SwiftPM; `SessionRefreshTests` and `SessionHintsInSightTests` exercise the host. |
| 3. Settings values | Settings host → `PersonaSettings` for `ExtensionFieldValues`. Pass the zone and day; keep picker bindings and translation in the host. | `ExtensionFieldValuesTests` in SwiftPM: date and time round trips, bounds and ordered choices. |
| 4. Settings geometry | Host → `PersonaSettings` → `PersonaExtensionWire` for `ExtensionChartGeometry`. `ExtensionChartV17`, `ExtensionComponents` and `DataChart` keep rendering and selection in the app. | `ExtensionChartGeometryTests` in SwiftPM cover gaps, stacks, axes and coordinates. `DataChartSelectionTests` stays in `PersonaTests`. |
| 5. Chat composer | iOS and visionOS hosts → `PersonaChat` → Swift standard library (#49348). `ComposerBannerCoordinator` takes value inputs; `ChatView`, stores and rendering stay in the host. | `ComposerBannerCoordinatorTests` in SwiftPM cover each protected prompt, single-slot priority and which advisories yield. |
| 6. Assistant start | Assistant host → `PersonaAssistant` (logic target): move `AssistantStartDecision`. Feed generation, operation and outcome in; perform navigation and haptics in the caller. | Split stale completion cases from `DictationControlRequestTests`; leave routing and real pending-state tests there. |
| 7. Conversation order | `Persona`, `PersonaVision` and `PersonaTests` → `PersonaAssistant` → Foundation (#51112). `ConversationOrder` sorts generic rows and moves IDs. `ConversationArrange.swift` keeps the `Session` overload and optimistic writes to the hub. | SwiftPM `ConversationOrderTests` cover sorting, moves, filtered steps and drop offsets. The hosted suite checks `sessionID`, Recent and wire encoding. `ConversationArrangeTests` cover concurrent writes and rollback. |
| 8. Identity | Extract `MachineRef` and `SessionKey` from `Models.swift` together into `PersonaWire` after separating host lookups. No new wire format or duplicate ID. | Pin grouped and default paths, decoding and older cache keys. Keep app navigation and restoration tests. |
| 9. Stream pacing | `PersonaAppCore` → `PersonaWire` for keys. Move `DeltaPacer` with its clock inputs; keep transport, observation and publication inside the app. | Move pure `StreamPacingTests` cases, retain live reply and wake-order coverage. |
| 10. Shared presentation | Extract the numeric metrics in `SidebarMetrics.swift` into a design target. Keep the `Theme.Sidebar` adapter in the host until `Theme` can move. Pass style and preference values down, never a singleton. | Keep token and isolation scans covering the new paths. Check watch availability, dynamic type and light/dark parity. |
| 11. Settings UI | Host → Settings UI → Settings logic + design. Start with one extension-field editor; pass values, bindings and actions. Keep catalog, routing and resources in the host. | Existing field tests plus host save/cancel, localization and screenshots. |
| 12. Chat UI | Host → Chat UI → Chat logic + design. Start with an advisory row, not the whole composer. Host owns sends, focus, sheets and critical prompts. | Check priority, accessibility, unchanged composer behavior and optimized typing/scroll measurements. |
| 13. Assistant UI | Host → Assistant UI → Assistant logic + design. Start with an orderable conversation row. Pass immutable display data and move/open actions, not `AppModel`. | Verify reorder, stale completions, offline fallback, row identity and optimized list scrolling. |

Repeat one view family at a time. `PersonaAppCore` must not become a new name for `AppModel`: pull out one store or
scheduler per PR, injecting narrow operations and publishing back through host adapters. Never import UI, the app or a
feature in it. Use separate targets for UI and logic. No feature-to-feature imports; route through the host. Keep the
existing server authoritative for state and counts.

For optional modules (#13432), first make **one** registration adapter take typed inputs and actions instead of the
concrete host. Then move that feature's implementation in its own PR. Keep registrations in the composition root;
feature → `PersonaModuleAPI`, never the reverse. Start with an iOS-only WeeklyReview adapter, then Health, ScreenShare
and Voice separately, after their view, transport and audio dependencies have seams. Put optional dependencies in the
overlay, not unconditional project dependencies. Preserve the watch/share include when removing modules: XcodeGen
`:REPLACE` replaces the whole accumulated array. Assert both switches separately and together before changing overlays.

## Gate for every slice

1. Survey actual type references and target membership (including explicit widget files), importers, conditional flags,
   resources, default actor isolation and public initializers. No renamed wire keys, changed bundle, raised deployment
   floor or new default. Classify the package and headless paths; keep the module-reference baselines at zero. Update
   `apple/project.yml`, the offline graph, the lean build note, the package test lane and any path-based scans together.
2. Import the owner explicitly. Move pure tests with their code; split mixed tests and keep `FakeHub`, real app-bundle
   and UI assertions in `PersonaTests`. No blanket re-export or wholesale test conversion. Use `swift test`, the source
   guards, generated graph checks, full iOS test compilation and affected hosted suites. Build Vision, Watch, widgets,
   shares, core-only and lean. Keep the last two distinct. For changed screens follow the design and performance checks.
3. Compare separate worktrees with the same Xcode, SDK, dependencies, flags and cache, but **empty DerivedData each time**.
   Warm a build, replay unchanged, then edit only a private function body in the moved file. Compare the same edit before
   extraction. Record elapsed build time excluding queueing, Swift compile hits/misses by target and whether the changed
   unit missed. A warm replay alone is not evidence. A public signature, serialized body or dependency change can still
   invalidate clients; report misses rather than assuming isolation. This measures build reuse, not runtime performance.
4. Stop if a reverse edge, new entitlement, hidden resource dependency, lost test or unintended screen change appears.
   Split out the adapter first. Each extraction must be revertible by reverting that PR, without a data migration.
