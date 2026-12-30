<!-- GENERATED FILE — DO NOT EDIT BY HAND.
     Source: spec/cross-client-tracking.yaml
     Regenerate: python3 scripts/ci/cross_client_tracking.py --write
     Verify:     python3 scripts/ci/cross_client_tracking.py --check -->

# Cross-client tracking matrix

> Generated from `spec/cross-client-tracking.yaml`. Edit the YAML source and run `python3 scripts/ci/cross_client_tracking.py --write` to update this file; verify with `python3 scripts/ci/cross_client_tracking.py --check`.

## Scope and status legend

- **Scope**: Active cross-client features, API migrations, sync fixes, and architecture migrations that require multi-client alignment. One verifiable goal per row. Single-client experiments do not need to be registered here (see [Labs](web/web.md#labs) and [PRINCIPLES.md](design/PRINCIPLES.md#reversible-rollout-for-existing-ui-interaction-changes)).
- **Baseline**: Web defines the normal-use functional baseline, Server contracts govern read/write, permission, and compatibility semantics, and Desktop inherits Web unless an item includes an explicit Desktop note for Electron shell differences.
- **Statuses**: `shipped` (default available, including default-on with opt-out) · `experiment` (available when an opt-in flag is explicitly enabled) · `gap` (missing, partial, or wire-only) · `n/a` (not applicable, with a required reason in the profile below).
- **Kinds**: `feature` · `api-migration` · `sync-fix` · `arch-migration`.
- **Priorities**: `P0` (evidenced severe service degradation or hard legacy-retirement blocker; empty unless proven) · `P1` (active high-priority alignment gap or migration) · `P2` (secondary alignment or convergence).

## Matrix

| Item | Priority | Kind | Server | Web | iOS | Android | Harmony |
| --- | --- | --- | --- | --- | --- | --- | --- |
| [mobile-chats-first](#mobile-chats-first) | `P2` | `feature` | `n/a` | `n/a` | `experiment` | `experiment` | `experiment` |
| [inbox-twin-computer-and-retry](#inbox-twin-computer-and-retry) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [workspace-project-groups](#workspace-project-groups) | `P2` | `feature` | `shipped` | `shipped` | `gap` | `shipped` | `gap` |
| [orca-bot-rows](#orca-bot-rows) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `gap` |
| [orca-bot-chats](#orca-bot-chats) | `P2` | `feature` | `shipped` | `gap` | `gap` | `gap` | `gap` |
| [reply-visualizations](#reply-visualizations) | `P2` | `feature` | `shipped` | `shipped` | `gap` | `shipped` | `gap` |
| [rewind-any-point](#rewind-any-point) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `gap` |
| [selective-background-unread](#selective-background-unread) | `P2` | `feature` | `experiment` | `experiment` | `gap` | `gap` | `experiment` |
| [extension-page-uploads](#extension-page-uploads) | `P2` | `feature` | `experiment` | `experiment` | `gap` | `gap` | `experiment` |
| [extension-side-panel](#extension-side-panel) | `P2` | `feature` | `experiment` | `experiment` | `gap` | `gap` | `experiment` |
| [scheduled-run-outcomes](#scheduled-run-outcomes) | `P1` | `sync-fix` | `experiment` | `experiment` | `experiment` | `experiment` | `experiment` |
| [scheduled-task-tags](#scheduled-task-tags) | `P2` | `feature` | `experiment` | `experiment` | `gap` | `gap` | `experiment` |
| [progressive-context-inspector](#progressive-context-inspector) | `P2` | `feature` | `gap` | `experiment` | `gap` | `gap` | `experiment` |
| [persona-chat-total](#persona-chat-total) | `P2` | `feature` | `experiment` | `experiment` | `experiment` | `experiment` | `experiment` |
| [subscription-quota-account-label](#subscription-quota-account-label) | `P2` | `feature` | `experiment` | `experiment` | `gap` | `gap` | `experiment` |
| [verified-queue-handoff](#verified-queue-handoff) | `P1` | `sync-fix` | `experiment` | `experiment` | `gap` | `gap` | `gap` |
| [quiet-relay-deliver-now](#quiet-relay-deliver-now) | `P2` | `feature` | `experiment` | `experiment` | `experiment` | `gap` | `experiment` |
| [park-watch-auto-approve](#park-watch-auto-approve) | `P2` | `feature` | `experiment` | `experiment` | `experiment` | `experiment` | `experiment` |
| [task-dependencies-and-one-todo-home](#task-dependencies-and-one-todo-home) | `P1` | `sync-fix` | `gap` | `gap` | `gap` | `gap` | `experiment` |
| [automatic-memory-organization](#automatic-memory-organization) | `P2` | `feature` | `gap` | `gap` | `gap` | `gap` | `experiment` |
| [agent-communication-grants](#agent-communication-grants) | `P1` | `api-migration` | `experiment` | `experiment` | `experiment` | `gap` | `experiment` |
| [assistant-view-v15](#assistant-view-v15) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [assistant-view-v17-charts](#assistant-view-v17-charts) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [labeled-task-deliverables](#labeled-task-deliverables) | `P1` | `sync-fix` | `gap` | `gap` | `gap` | `gap` | `experiment` |
| [settings-v2](#settings-v2) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [tasks-kernel](#tasks-kernel) | `P1` | `api-migration` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [todos-v2](#todos-v2) | `P1` | `api-migration` | `shipped` | `shipped` | `n/a` | `shipped` | `shipped` |
| [integrations-v2](#integrations-v2) | `P1` | `api-migration` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [counts-view](#counts-view) | `P1` | `api-migration` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [question-reads-sync](#question-reads-sync) | `P1` | `sync-fix` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [archived-agent-deeplink-search](#archived-agent-deeplink-search) | `P1` | `sync-fix` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [remote-file-conflict-edit-zip](#remote-file-conflict-edit-zip) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [agent-engine-switch](#agent-engine-switch) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [scheduled-cron-editor](#scheduled-cron-editor) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [sidebar-navigation-sync](#sidebar-navigation-sync) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [inbox-folders](#inbox-folders) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [rust-core-continuity](#rust-core-continuity) | `P2` | `arch-migration` | `n/a` | `n/a` | `gap` | `gap` | `shipped` |
| [extension-client-platforms](#extension-client-platforms) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `n/a` |
| [extension-compose-handoff](#extension-compose-handoff) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [new-agent-pin-default-model](#new-agent-pin-default-model) | `P2` | `sync-fix` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [reply-language-translate-button](#reply-language-translate-button) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [translation-switched-off](#translation-switched-off) | `P2` | `feature` | `shipped` | `shipped` | `gap` | `gap` | `gap` |
| [voice-playout-reports](#voice-playout-reports) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [main-accept-all-verifications](#main-accept-all-verifications) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [assistant-watches](#assistant-watches) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [file-archive-preview](#file-archive-preview) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [home-terminal-space](#home-terminal-space) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [withdrawn-messages](#withdrawn-messages) | `P1` | `sync-fix` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [card-reply-plan-b](#card-reply-plan-b) | `P2` | `feature` | `n/a` | `shipped` | `shipped` | `shipped` | `shipped` |
| [sent-quote-bar](#sent-quote-bar) | `P2` | `feature` | `n/a` | `shipped` | `shipped` | `shipped` | `shipped` |
| [machine-remove](#machine-remove) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [assistant-conversation-delete](#assistant-conversation-delete) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [extension-hosted-connectors](#extension-hosted-connectors) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [machine-op-guard-switch](#machine-op-guard-switch) | `P2` | `feature` | `shipped` | `gap` | `gap` | `gap` | `gap` |
| [model-names-and-reply-model](#model-names-and-reply-model) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [model-inheritance-catalog](#model-inheritance-catalog) | `P2` | `api-migration` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [model-override-reset-restore](#model-override-reset-restore) | `P2` | `api-migration` | `shipped` | `gap` | `shipped` | `shipped` | `shipped` |
| [model-switch-all](#model-switch-all) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [model-pick-pin](#model-pick-pin) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [share-first-use-and-one-dialog](#share-first-use-and-one-dialog) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [share-default-hub-address](#share-default-hub-address) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [question-option-previews](#question-option-previews) | `P2` | `feature` | `shipped` | `shipped` | `gap` | `gap` | `experiment` |
| [published-pages-in-place-versions](#published-pages-in-place-versions) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `n/a` | `shipped` |
| [published-pages-owner-device-enrollment](#published-pages-owner-device-enrollment) | `P2` | `sync-fix` | `shipped` | `shipped` | `gap` | `n/a` | `shipped` |
| [meeting-bot-attendance-switch](#meeting-bot-attendance-switch) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [cursor-agent-acp-runtime](#cursor-agent-acp-runtime) | `P1` | `feature` | `experiment` | `experiment` | `experiment` | `experiment` | `experiment` |
| [accept-landing-guards](#accept-landing-guards) | `P2` | `feature` | `experiment` | `experiment` | `gap` | `gap` | `experiment` |
| [collaboration-role-contract](#collaboration-role-contract) | `P2` | `feature` | `experiment` | `experiment` | `experiment` | `experiment` | `experiment` |
| [assistant-direction-mentions](#assistant-direction-mentions) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [assistant-conversation-pins](#assistant-conversation-pins) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [new-conversation-call](#new-conversation-call) | `P2` | `feature` | `shipped` | `experiment` | `shipped` | `gap` | `shipped` |
| [lark-bot-token-source](#lark-bot-token-source) | `P2` | `feature` | `experiment` | `experiment` | `gap` | `gap` | `experiment` |
| [meetings-booking](#meetings-booking) | `P2` | `feature` | `experiment` | `experiment` | `gap` | `gap` | `experiment` |
| [meetings-auto-join-rules](#meetings-auto-join-rules) | `P2` | `feature` | `experiment` | `experiment` | `gap` | `gap` | `experiment` |
| [lark-meeting-join](#lark-meeting-join) | `P2` | `feature` | `experiment` | `experiment` | `experiment` | `gap` | `experiment` |
| [live-swarm-board](#live-swarm-board) | `P2` | `feature` | `shipped` | `shipped` | `gap` | `shipped` | `shipped` |
| [long-picture-slices](#long-picture-slices) | `P2` | `feature` | `n/a` | `shipped` | `gap` | `shipped` | `shipped` |
| [main-background-to-notifications](#main-background-to-notifications) | `P1` | `feature` | `shipped` | `shipped` | `gap` | `gap` | `experiment` |
| [plan-owner-confirm-unverified](#plan-owner-confirm-unverified) | `P1` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [queued-model-change](#queued-model-change) | `P2` | `feature` | `shipped` | `shipped` | `shipped` | `gap` | `shipped` |
| [decision-reply-images](#decision-reply-images) | `P2` | `feature` | `shipped` | `shipped` | `gap` | `gap` | `gap` |
| [partial-plan-dismissal](#partial-plan-dismissal) | `P2` | `sync-fix` | `shipped` | `shipped` | `shipped` | `shipped` | `shipped` |
| [assistant-computer-migration](#assistant-computer-migration) | `P1` | `feature` | `experiment` | `experiment` | `experiment` | `gap` | `gap` |
| [passed-up-conversation-cards](#passed-up-conversation-cards) | `P1` | `sync-fix` | `shipped` | `shipped` | `gap` | `shipped` | `gap` |

## Item profiles

### mobile-chats-first

**Title:** Mobile Chats first layout trial (follow iOS) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer an opt-in, device-local Chats first toggle in Labs that resumes Main Chat or the last selected conversation, draft and reading position without mutating shared navigation layout, console templates, shared pins or Messages placement.
   - Open full-width conversation history from the two-stroke history button or leading-edge swipe over a stationary chat, keeping Main Chat separate from Pinned and Recent chats with search and New Chat.
   - Provide the Chats-to-More bottom strip with up to four editable shortcuts (drag and tap-based editing, Done to commit, Cancel/interruption/owner change to discard), keeping Agents reachable in More and restoring the previous layout when turned off.
2. **Impact**: Mobile users on Android and HarmonyOS cannot yet try the iOS conversation-first phone layout and editable More shortcut bar, leaving mobile UX trials fragmented across platforms.
3. **Rollout**: Device-local opt-in Labs trial (default off). Turning it off restores the previous navigation layout without changing server state or shared sidebar preferences.
4. **Client status**:
   - **Server** (`n/a`): Device-local mobile shell presentation trial; adds no server routes, wire fields or shared profile writes.
   - **Web** (`n/a`): Web shipped its own default chat-first home screen and progressive Agents sidebar disclosure separately (#48955); this entry tracks the mobile device-local Chats first trial aligned to iOS.
   - **iOS** (`experiment`): Opt-in iPhone trial behind Settings › About & Labs › Labs › This Device › Chats first (#42803, #43491): resumes conversations over a stationary chat with full-width history, editable up-to-four-shortcut More strip and reversible rollback.
   - **Android** (`experiment`): Opt-in Android compact-phone trial behind Settings › Labs › This device › Chats first (#49077, #49136, #49172, following iOS #42803/#43491): live light/dark/reduced-motion preview, pairing/assistant-scoped chat/draft/reading resume, full-screen stationary-chat history with custom groups and pinned Unpin-only swipe guard, editable up-to-four-shortcut More strip (drag and tap), direct Labs/About access in Settings, and lossless rollback.
   - **Harmony** (`experiment`): Opt-in HarmonyOS compact-phone trial behind Settings › Labs › This Device › Chats first (#49078, following iOS #42803/#43491): scoped chat/draft/reading resume, full-screen stationary-chat history with pinned Unpin-only swipe guard, editable up-to-four-shortcut More strip and lossless rollback. Host/domain tests pass; DevEco API 26 HAP build and device light/dark verification remain pending SDK/device access.
5. **Exit bar**: Android and HarmonyOS ship the opt-in device-local Chats first trial matching the iOS reference contract (history layer, stationary chat, four-shortcut More bar, reversible rollback) with light/dark verification.
6. **Evidence**:
   - Issues: [#42803](https://github.com/nwverse/persona/issues/42803), [#43491](https://github.com/nwverse/persona/issues/43491), [#48955](https://github.com/nwverse/persona/issues/48955), [#49077](https://github.com/nwverse/persona/issues/49077), [#49078](https://github.com/nwverse/persona/issues/49078), [#49136](https://github.com/nwverse/persona/issues/49136), [#49172](https://github.com/nwverse/persona/issues/49172)
   - Paths: `docs/design/DESIGN_SYSTEM.md`, `apple/Persona/App/PhoneChatResume.swift`, `apple/Persona/DesignSystem/PhoneChats.swift`, `apple/Persona/DesignSystem/ShellTabBar.swift`, `apple/Persona/Views/Settings/LabsSettingsView.swift`, `apple/Persona/Views/Shell/MoreTab.swift`, `apple/Persona/Views/Shell/PhoneBarEditor.swift`, `apple/Persona/Views/Shell/PhoneChatTabs.swift`, `android/core/domain/src/main/kotlin/persona/core/domain/navigation/PhoneChatNavigation.kt`, `android/core/designsystem/src/main/kotlin/persona/core/designsystem/PhoneChatsComponents.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/PhoneChatResume.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/PhoneChatsHistory.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/LabsScreen.kt`, `android/app/src/main/java/persona/android/ui/PhoneChatsShell.kt`, `android/app/src/main/java/persona/android/ui/Root.kt`, `harmony/entry/src/main/ets/core/PhoneChats.ts`, `harmony/entry/src/main/ets/models/PhoneChatsController.ets`, `harmony/entry/src/main/ets/components/settings/PhoneFirstTrialViews.ets`, `harmony/entry/src/main/ets/components/LabsSettingsPage.ets`

### inbox-twin-computer-and-retry

**Title:** Choose a computer for the AI twin and retry failed Inbox items · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer a computer and its connection status in AI twin settings, with a choice to follow the assistant default.
   - Show Retry failed only for failed items in view or in the selection. Keep requests scoped to their manager.
2. **Impact**: People using multiple computers can keep Inbox processing available and recover failed items together.
3. **Rollout**: An unset computer follows the assistant default. Older clients can still retry individual items.
4. **Client status**:
   - **Server** (`shipped`): PR 1a adds live settings, owner confirmation, physical failover and visibility-checked bulk retry.
   - **Web** (`shipped`): PR 1a adds the computer selector and contextual retry actions.
   - **iOS** (`shipped`): Native AI twin settings include a computer picker. Selection mode retries failed items by manager and asks first from ten items.
   - **Android** (`gap`): A follow-up slice will add native settings and bulk retry.
   - **Harmony** (`shipped`): Native AI twin settings include a computer picker with assistant-default fallback (#47998). Inbox selection mode retries failed items scoped by manager with confirmation from ten items (#48002).
5. **Exit bar**: Each client can select or reset the computer and retry only eligible failed items.
6. **Evidence**:
   - Issues: [#45607](https://github.com/nwverse/persona/issues/45607)
   - Paths: `server/internal/extmgr/inbox_twin_settings.go`, `server/internal/assistant/inbox_bulk.go`, `web/src/views/settings/InboxTwinSettings.tsx`, `web/src/views/inbox/InboxList.tsx`, `apple/Persona/Views/Settings/InboxTwinSettingsModel.swift`, `apple/Persona/Views/Settings/InboxTwinSettingsView.swift`, `apple/Persona/App/InboxBulk.swift`, `apple/Persona/App/InboxStore.swift`, `apple/Persona/Views/Inbox/InboxProjection.swift`, `apple/Persona/Views/Inbox/InboxView.swift`, `apple/Shared/InboxModels.swift`, `harmony/entry/src/main/ets/core/InboxTwinSettings.ts`, `harmony/entry/src/main/ets/components/settings/InboxTwinSettingsPage.ets`, `harmony/entry/src/main/ets/core/InboxBulkRetry.ts`, `harmony/entry/src/main/ets/models/InboxWorkspace.ets`, `harmony/entry/src/main/ets/components/InboxWorkspacePage.ets`

### workspace-project-groups

**Title:** Preserve native project groups when choosing an Agent workspace · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read the optional project group ID, display path and both host ranks from the workspace catalog.
   - Use the group to find a project and to distinguish similar worktree targets. Keep pins and workspace identities intact.
   - Offer project group management as a hidden worktree action. Read a fresh catalog and confirm the impact before deletion.
2. **Impact**: People who group projects on their computer can find the same projects in Agents.
3. **Rollout**: Older clients ignore the placement. Group management requires a successful list from a supporting host and explicit opt-in.
4. **Client status**:
   - **Server** (`shipped`): The node joins membership to the catalog and verifies group mutations against fresh host state.
   - **Web** (`shipped`): By repo, workspace search and New Agent show groups. Worktree actions can open the group manager.
   - **iOS** (`gap`): The workspace list shows individual projects without native group headings.
   - **Android** (`shipped`): The Agents list and picker support group search. The worktree menu can open the group manager.
   - **Harmony** (`gap`): The project directory still groups by project alone.
5. **Exit bar**: All clients preserve native groups and target the selected workspace by identity.
6. **Evidence**:
   - Issues: [#43704](https://github.com/nwverse/persona/issues/43704), [#43899](https://github.com/nwverse/persona/issues/43899), [#44000](https://github.com/nwverse/persona/issues/44000)
   - Paths: `server/internal/proto/workspaces.go`, `schema/wire/project-groups.schema.json`, `server/internal/proto/project_groups_gen.go`, `server/internal/node/agentexec/termhost/orcahost/project_groups.go`, `web/src/lib/workspace-projects.ts`, `android/core/domain/src/main/kotlin/persona/core/domain/sort/WorkspaceProject.kt`

### orca-bot-rows

**Title:** Say on a bot's row what it is doing and needs, and open its own chat · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read `bot` of a personal Agent's row as the server sends it (docs/protocol/protocol.md, "An Orca bot's row"). Never work out a status or a count.
   - Say on the row what matters now, the newest question first.
   - Open `machineId` and `sessionId` as that computer's ordinary Agent chat. Without a `sessionId`, open the row's own messages as before.
2. **Impact**: People see which of their bots works, waits for them or cannot be reached, and answer it in its own chat, with its approvals, questions, stop, model and images.
3. **Rollout**: Rows of an older server have no `bot` and read as before. Clients without the change ignore it.
4. **Client status**:
   - **Server** (`shipped`): Rows are made from the roster the manager read last, so a list asks no computer.
   - **Web** (`shipped`): The sidebar and the page `/a` (#41197). An old link to a bot turns into its chat.
   - **iOS** (`shipped`): The Bots page (#41199). A tap opens the bot's chat, also from the Messages page, Spotlight and the Open Personal Agent intent.
   - **Android** (`shipped`): A Bots section on top of the Agents list (#41195), shown by default while a computer lists a bot's chat (#42489) and switched in Settings › Appearance › Interface layout; when shown, covered `bot.home` chats leave the Agents list, and when hidden they carry a Bot mark (#42034).
   - **Harmony** (`gap`): No Bots list yet; lists personal Agent rows in the Personal Agents sheet and opens their own messages without reading `bot`.
5. **Exit bar**: Every client says the status, shows the newest question and opens the bot's own chat.
6. **Evidence**:
   - Issues: [#41188](https://github.com/nwverse/persona/issues/41188)
   - Paths: `server/internal/agents/bot_row.go`, `server/internal/extmgr/orcabots_rows.go`, `server/internal/node/agentexec/termhost/orcahost/roster.go`, `spec/fixtures/agent-bots/rows.json`

### orca-bot-chats

**Title:** Open the bot chat that asks, switch between a bot's chats and start a new one · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Open the session each entry of `bot.waiting` names, and say so when one names none (docs/protocol/protocol.md, "An Orca bot's row"). A normal tap still opens the Home Chat.
   - Keep the server's order of the bots, and take the filter for those that wait and its count from `state=needs_you`, never from unread.
   - Name the bot and the chat on Inbox cards (`interaction.bot`, `session_title`) and in the chat's header.
   - List, open and start a bot's chats only when `chatsAvailable` and `canCreate` say so ("A bot's chats"), one kept `clientId` for each new chat.
2. **Impact**: People with several bots reach the question that waits in one step, find a bot's other chats, and start one from any of their apps without making two.
3. **Rollout**: The header's chat switcher (`core/conversation.bot-chats`) starts hidden on every client. Rows of an older server name no waiting chats and offer none of the new actions; clients then open the Home Chat as before.
4. **Client status**:
   - **Server** (`shipped`): Rows, order, counts, chat list and one chat per request, measured on an isolated Orca 1.4.327 (#50238).
   - **Web** (`gap`): In review as #50325 (#50239).
   - **iOS** (`gap`): In review as #50297 (#50237).
   - **Android** (`gap`): In review as #50313 (#50240).
   - **Harmony** (`gap`): No Bots list yet.
5. **Exit bar**: Every client that lists bots reaches a question in the Home Chat, a side chat and a closed chat, and a new chat asked for twice or without an answer is one chat.
6. **Evidence**:
   - Issues: [#50237](https://github.com/nwverse/persona/issues/50237), [#50238](https://github.com/nwverse/persona/issues/50238), [#50239](https://github.com/nwverse/persona/issues/50239), [#50240](https://github.com/nwverse/persona/issues/50240)
   - Paths: `server/internal/agents/bot_chats.go`, `server/internal/node/agentexec/termhost/orcahost/botchats.go`, `spec/fixtures/agent-bots/chats.json`, `spec/fixtures/agent-bots/order.json`

### reply-visualizations

**Title:** Draw HTML visualization pages in a reply · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Declare `visualizations` in the hello and item reads (docs/protocol/protocol.md, "Pages in a reply (`visualizations`)").
   - Render `visualization` items inline (and full screen) by loading HTML from `session.visualization` in a sandbox with the app's theme tokens.
   - Keep the page's title with a retry state when unavailable, and name pages in copied, forwarded or exported text.
2. **Impact**: People see interactive charts, diagrams and tables from Codex, `::persona-visual` and Orca chats directly in the reply instead of a worded fallback.
3. **Rollout**: Clients that do not declare `visualizations` receive a worded sentence naming each page at the end of the reply.
4. **Client status**:
   - **Server** (`shipped`): Parses Codex visualize, `::persona-visual` and Orca `::orca-visual` (#41194, #41414, #41558), serves sandboxed pages with theme tokens and names pages in words for clients without `visualizations`.
   - **Web** (`shipped`): Draws `VisualizationCard` inline with theme tokens and chart colors (#10321, #41414).
   - **iOS** (`gap`): Tracked in #41217; receives the worded fallback until the client declares `visualizations`.
   - **Android** (`shipped`): Renders `ReplyPageCard` and `ReplyHtmlPage` inline and full screen on phones and tablets (#41216, #41501, #41556, #41602); Space Pro declares nothing and receives the worded fallback.
   - **Harmony** (`gap`): Draws no pages of replies yet; `AgentEvents.ts` shows a labelled receipt only, without fetching or rendering HTML.
5. **Exit bar**: Every client declares `visualizations` and renders reply HTML pages inline and full screen in a sandbox with app theme tokens.
6. **Evidence**:
   - Issues: [#41194](https://github.com/nwverse/persona/issues/41194), [#41216](https://github.com/nwverse/persona/issues/41216), [#41217](https://github.com/nwverse/persona/issues/41217)
   - Paths: `server/internal/transcript/orca_visual.go`, `server/internal/node/agentexec/termhost/orcahost/visual.go`, `server/internal/hub/transcripttext/draws.go`, `web/src/views/chat/VisualizationCard.tsx`, `android/feature/chat/src/main/kotlin/persona/feature/chat/ReplyPageCard.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/ReplyHtmlPage.kt`, `harmony/entry/src/main/ets/core/AgentEvents.ts`

### rewind-any-point

**Title:** Rewind a Persona conversation to any turn or reply · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read capabilities.rewind_any_point and replay spec/fixtures/rewind-edit/rewind_points.json beside eligibility.json.
   - Offer rewind on every turn and reply, with a preview before confirming, a new check when the conversation moves on meanwhile, and Stop and rewind on a running turn. (The server also takes a single tool step; no client offers one.)
   - Add the list of turns, and Rewind to before this turn under a refused turn, whose confirmation leads to the list.
2. **Impact**: A conversation whose turns are refused can be brought back from any point, not only from a message the owner typed.
3. **Rollout**: Clients without the change keep rewinding the owner's own messages of an idle conversation.
4. **Client status**:
   - **Server** (`shipped`): Claude Code conversations. Codex and Antigravity do not advertise the capability yet.
   - **Web** (`shipped`): List, confirmation, message menus and the refusal's action. The list's menu entry and the button on messages nobody typed start hidden (Interface Layout).
   - **iOS** (`shipped`): Message menus on any turn and reply, the confirmation with the list behind it, and the way back under a refused, failed or interrupted turn.
   - **Android** (`gap`): Keeps the eligibility.json rule.
   - **Harmony** (`gap`): Keeps the eligibility.json rule.
5. **Exit bar**: Every client replays rewind_points.json.
6. **Evidence**:
   - Issues: [#40310](https://github.com/nwverse/persona/issues/40310), [#41719](https://github.com/nwverse/persona/issues/41719)
   - Paths: `server/internal/transcript/rewind_point.go`, `server/internal/node/assistant_rewind.go`, `apple/Shared/RewindPoints.swift`, `apple/Persona/Views/Rewind/RewindPointSheet.swift`, `web/src/lib/rewind-points.ts`, `web/src/pages/rewind/RewindPicker.tsx`, `spec/fixtures/rewind-edit/rewind_points.json`

### selective-background-unread

**Title:** Selective background results in Agents Unread · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Use the manager's Unread group and count, with a per-visit reveal.
   - Keep actual session origin for handoffs and ownership.
2. **Impact**: People can inspect background results without losing human work in the same list.
3. **Rollout**: Off by default. The previous filter and all read marks survive opting out.
4. **Client status**:
   - **Server** (`experiment`): Local projection, bounded lists, counts and legacy display copies.
   - **Web** (`experiment`): Shared preference under Agents display settings and the existing reveal control.
   - **iOS** (`gap`): Existing quiet mode can consume the projected display group. No separate native switch.
   - **Android** (`gap`): The preference is set on Web. Independent native selection remains open.
   - **Harmony** (`experiment`): PhoneAgentSettingsPage.ets offers an opt-in switch. UnreadQuietRules.ts defaults it to off and checks the manager’s acknowledgment (#34961, #35539, #38660).
5. **Exit bar**: Confirm opt-in use, owner takeovers and rollback on each client before wider rollout.
6. **Evidence**:
   - Issues: [#34961](https://github.com/nwverse/persona/issues/34961)
   - Paths: `server/internal/assistant/fleetinventory/background_unread.go`, `server/internal/hub/assistant_subagent_test.go`, `web/src/views/settings/AgentsDisplayRow.tsx`, `harmony/entry/src/main/ets/core/UnreadQuietRules.ts`, `harmony/entry/src/main/ets/components/PhoneAgentSettingsPage.ets`, `harmony/tests/wave63-unread-quiet-idle-close-inbox-automation.test.mjs`, `harmony/tests/wave108-compact-focus-parity-closeout.test.mjs`

### extension-page-uploads

**Title:** Files from the user on extension pages · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Open the file picker for an action with upload and check the files against the page declaration.
   - Upload them in the manager's chunks with progress, then send the action with the uploads.
2. **Impact**: People hand files such as books or exports to an extension page instead of copying them onto the server.
3. **Rollout**: Additive manifest field, action flag and routes; older clients send the action without files. Not deployed.
4. **Client status**:
   - **Server** (`experiment`): Declaration, consent, chunked upload routes with limits and expiry, hand-off to ui.action.
   - **Web** (`experiment`): Picker, client checks, chunked upload and progress on pages drawn over HTTP; en, zh-Hans and ja strings.
   - **iOS** (`gap`): Sends the action without files; no document picker yet.
   - **Android** (`gap`): Sends the action without files; no document picker yet.
   - **Harmony** (`experiment`): Native multipart upload coordinator, file-picker integration, and action streaming contract landed with Host/HAP verification (#29546, #34080); awaiting server deployment.
5. **Exit bar**: Verify and ship server and Web; add the native document pickers and the native stream path.
6. **Evidence**:
   - Issues: [#29546](https://github.com/nwverse/persona/issues/29546)
   - Paths: `server/internal/extmgr/extension_uploads.go`, `web/src/lib/extension-upload.ts`, `docs/extensions/extensions.md`, `harmony/entry/src/main/ets/core/ExtensionPageUploads.ts`, `harmony/entry/src/main/ets/components/ExtensionPage.ets`

### extension-side-panel

**Title:** Extension side panel pages · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Draw a side_panel contribution in the right-hand side panel beside any page and keep it open across pages.
   - Open it from the extension page header and from the command palette.
2. **Impact**: People keep an extension page such as a book or a checklist beside their work without losing its state.
3. **Rollout**: Additive placement; clients that do not know it filter it out of the UI list. Not deployed.
4. **Client status**:
   - **Server** (`experiment`): Slot, consent, push and stream rules for side_panel.
   - **Web** (`experiment`): Panel kind extension, header toggle, command palette entry, en, zh-Hans and ja strings.
   - **iOS** (`gap`): Ignores the placement; no side panel host for extension pages yet.
   - **Android** (`gap`): Ignores the placement; no side panel host for extension pages yet.
   - **Harmony** (`experiment`): Side-panel placement coordinator, state model, and ArkUI host landed for wide and compact layouts with Host/HAP verification (#29519, #34080); awaiting server deployment.
5. **Exit bar**: Verify and ship server and Web; decide the iPad and Android tablet presentation.
6. **Evidence**:
   - Issues: [#29519](https://github.com/nwverse/persona/issues/29519)
   - Paths: `server/internal/extension/ui.go`, `web/src/views/extensions/ExtensionSidePanel.tsx`, `docs/extensions/extensions.md`, `harmony/entry/src/main/ets/core/ExtensionSidePanel.ts`, `harmony/entry/src/main/ets/components/ExtensionSidePanelHost.ets`

### scheduled-run-outcomes

**Title:** Distinguish scheduled run receipts from execution outcomes · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Read run_states when present, otherwise runs. Only a confirmed phase earns a success mark.
   - Keep the execution chat or explicitly identified source chat accessible while the outcome is unknown.
2. **Impact**: People can check progress without assuming a receipt is success or repeating work after a timeout.
3. **Rollout**: Optional execution phases and a complete history alongside the legacy list. No automatic resend for uncertain outcomes.
4. **Client status**:
   - **Server** (`experiment`): Emits phases, retains the watch across restarts and correlates a late end by the scheduled input.
   - **Web** (`experiment`): History, task editor and overview presentation are tracked separately in issue 30117.
   - **iOS** (`experiment`): Decodes `run_states` with legacy `runs` fallback, closed-set `ScheduledRunPhase` with explicit unknown-phase handling, and `last_phase` / `last_phase_at`. Overview, settings/proactive views, run history, task editor, and Inbox history separate confirmed completion from receipt, running, unconfirmed/unknown, failed, skipped, and legacy states, and keep execution or explicitly labeled source chats openable in en, zh-Hans and ja; verified with iOS Simulator unit/UI tests and light, dark, and `.xxxLarge` captures (pending live hub rollout).
   - **Android** (`experiment`): Decodes `run_states` with legacy `runs` fallback, closed-set `ScheduledRunPhase` with explicit unknown-phase handling, and `last_phase` / `last_phase_at`. Proactive overview, run history and task editor separate confirmed completion from receipt, running, unconfirmed and legacy states, and keep execution or labeled source chats openable in en, zh and ja; verified with MockWebServer, Compose/Robolectric tests and 360dp light/dark captures (pending live hub rollout).
   - **Harmony** (`experiment`): Decodes additive execution phases, outcome history, and receipt-vs-outcome summaries without auto-resending uncertain runs (#34027); verified with Host/HAP tests.
5. **Exit bar**: Verify receipt, delayed completion, failure, uncertainty and chat navigation with mixed client versions.
6. **Evidence**:
   - Issues: [#30116](https://github.com/nwverse/persona/issues/30116), [#30117](https://github.com/nwverse/persona/issues/30117), [#31559](https://github.com/nwverse/persona/issues/31559), [#31885](https://github.com/nwverse/persona/issues/31885)
   - Paths: `server/internal/assistant/schedule/schedule_lifecycle.go`, `server/internal/assistant/schedule/schedule_lifecycle_test.go`, `server/internal/assistantwire/schedule_phase.go`, `docs/protocol/protocol.md`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/AssistantManagement.kt`, `android/core/hub/src/main/kotlin/persona/core/hub/HttpAssistantManagement.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/proactive/ProactiveModel.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/proactive/ProactiveText.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/proactive/ProactiveComponents.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/proactive/TaskEditor.kt`, `apple/Shared/APIClient.swift`, `apple/Shared/AssistantNotifications.swift`, `apple/Persona/Views/Assistant/AssistantProfileView.swift`, `apple/Persona/Views/Settings/AssistantRoutinesModel.swift`, `apple/Persona/Views/Settings/AssistantProactiveViews.swift`, `apple/Persona/Features/Overview/OverviewModel.swift`, `apple/Persona/Features/Overview/OverviewSectionsView.swift`, `apple/Persona/Views/Inbox/InboxHistoryRows.swift`, `apple/Persona/Views/Inbox/InboxHistoryList.swift`, `harmony/entry/src/main/ets/core/ScheduledRunOutcomes.ts`

### scheduled-task-tags

**Title:** Scheduled task tags and tag filtering · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Show task tags as badges and filter the list by a selected label.
   - Edit tags while treating missing older-hub fields as empty lists.
2. **Impact**: People can organize recurring tasks and one-off reminders without title prefixes.
3. **Rollout**: Additive optional tags and tag query; old edits preserve tags. Not deployed.
4. **Client status**:
   - **Server** (`experiment`): Normalizes and persists tags; HTTP filtering and MCP/CLI writes supported.
   - **Web** (`experiment`): Existing pills and tokens, tag filter and editor with en, zh-Hans and ja strings.
   - **iOS** (`gap`): Native decoding, editing, badges and filters not implemented; no native build validation.
   - **Android** (`gap`): Native editing, badges and filters not implemented; no native build validation.
   - **Harmony** (`experiment`): Native tag editing, badges and local exact-match filtering. Missing labels are supported.
5. **Exit bar**: Verify and ship server, Web and HarmonyOS. Implement and verify tag controls on iOS and Android.
6. **Evidence**:
   - Issues: [#28758](https://github.com/nwverse/persona/issues/28758)
   - Paths: `server/internal/assistant/schedule/schedule_tags.go`, `server/internal/toolcli/schedule_tags.go`, `web/src/views/assistant/Routines.tsx`, `web/src/views/assistant/TaskEditor.tsx`, `harmony/entry/src/main/ets/components/ScheduleTags.ets`, `harmony/entry/src/main/ets/models/ManagementModel.ets`, `harmony/tests/scheduled-task-tags.test.mjs`, `docs/protocol/protocol.md`

### progressive-context-inspector

**Title:** Progressive context inspector · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Keep the context overview compact and open category and payload details only on demand.
   - Attribute only loaded transcript data; private runtime prompts, schemas and cache boundaries remain unavailable.
   - Bound previews and support message navigation when the client provides a locator.
2. **Impact**: People can inspect large visible calls and injected context before compacting a conversation.
3. **Rollout**: Web and HarmonyOS presentation over loaded items. No wire changes or deployment.
4. **Client status**:
   - **Server** (`gap`): Does not expose private runtime payloads, schema catalogs or cache and delta boundaries.
   - **Web** (`experiment`): Three-layer inspector over loaded messages with explicit estimates and bounded previews.
   - **iOS** (`gap`): Progressive context inspection is not implemented.
   - **Android** (`gap`): Progressive context inspection is not implemented.
   - **Harmony** (`experiment`): Inspect loaded context from the usage meter, preview bounded text and jump to a visible chat row.
5. **Exit bar**: Verify Web and HarmonyOS. Add runtime attribution and inspection on iOS and Android.
6. **Evidence**:
   - Issues: [#28760](https://github.com/nwverse/persona/issues/28760), [#31280](https://github.com/nwverse/persona/issues/31280)
   - Paths: `web/src/lib/context-inspector.ts`, `web/src/views/chat/ContextInspector.tsx`, `web/src/views/chat/SessionInsightsPopover.tsx`, `harmony/entry/src/main/ets/core/ContextInspector.ts`, `harmony/entry/src/main/ets/components/ContextInspectorSheet.ets`, `harmony/entry/src/main/ets/components/Conversation.ets`, `harmony/tests/context-inspector.test.mjs`

### persona-chat-total

**Title:** Server-owned View All Chats total · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read sidebar.unarchived_chat_count from the assistant response and assistant_settings events.
   - Preserve explicit zero; only older hubs use the Web local-list fallback or omit native counts.
2. **Impact**: People see one authoritative total for available unarchived Persona chats across devices.
3. **Rollout**: Additive optional sidebar object; old clients ignore it. Not deployed.
4. **Client status**:
   - **Server** (`experiment`): Computes the manager-scoped total and broadcasts inventory changes, including explicit zero.
   - **Web** (`experiment`): Both sidebars and All Chats prefer the server total, with older-hub fallback.
   - **iOS** (`experiment`): The iPhone and iPad Tab Bar drawer shows the selected manager's total in secondary color after View All Chats. Snapshots and live updates preserve zero. Older hubs leave the space blank.
   - **Android** (`experiment`): The narrow, wide and merged sidebars use the Hub total on All chats (#31817). The two-section layout keeps that total when conversation pins are independent of directions (#32767). Verify switching managers and filtering directions on devices.
   - **Harmony** (`experiment`): The drawer, menu and both All Chats headings use the manager total, including zero. Older hubs omit the count.
5. **Exit bar**: Compare totals across clients after creating, archiving, unarchiving and deleting a chat. Check manager switches, reconnects and older hubs before rollout.
6. **Evidence**:
   - Issues: [#26180](https://github.com/nwverse/persona/issues/26180)
   - Paths: `server/internal/assistant/sidebar/sidebar.go`, `server/internal/assistantwire/sidebar.go`, `apple/Shared/APIClient.swift`, `apple/Shared/LiveConnection.swift`, `apple/Persona/App/AppModel.swift`, `apple/Persona/App/HubLinks.swift`, `apple/Persona/Views/Assistant/AssistantSidebar.swift`, `apple/PersonaTests/AssistantSidebarTotalTests.swift`, `android/core/data/src/main/kotlin/persona/core/data/RealAssistantRepository.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/AssistantScreen.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/OrthogonalPinsProjection.kt`, `android/feature/assistant/src/test/kotlin/persona/feature/assistant/SidebarAllChatsTotalUiTest.kt`, `harmony/entry/src/main/ets/models/ClientModel.ets`, `harmony/entry/src/main/ets/pages/Index.ets`, `harmony/entry/src/main/ets/components/AutoConversationsSheet.ets`, `harmony/entry/src/main/ets/components/PhoneAllChats.ets`, `harmony/tests/client-operations.test.mjs`, `harmony/tests/assistant-recent-chats.test.mjs`, `web/src/views/shell/navigation/Sidebar.tsx`, `web/src/views/assistant/History.tsx`, `docs/protocol/protocol.md`

### subscription-quota-account-label

**Title:** Subscription quota product titles and readable account labels · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Keep product and plan in the primary title and an optional account_label below it.
   - Accept missing account_label and ignore unknown optional fields during rolling upgrades.
2. **Impact**: People can distinguish subscription accounts without confusing their email with their plan.
3. **Rollout**: Additive optional display metadata; account keys and existing quota fields remain unchanged. HarmonyOS follows the optional label contract. iOS and Android still need secondary labels.
4. **Client status**:
   - **Server** (`experiment`): Collects bounded Codex display claims, preserves Antigravity account keys, and carries labels through persistence and merging. Not deployed.
   - **Web** (`experiment`): Cards, table, and timeline display the same secondary account label; old responses remain supported.
   - **iOS** (`gap`): Existing decoder ignores the new field; secondary-label rendering is not implemented in this change. Tracked by issue 28999.
   - **Android** (`gap`): Existing decoder ignores the new field; secondary-label rendering is not implemented in this change. Tracked by issue 28999.
   - **Harmony** (`experiment`): Cards, reset timelines, the foldable inspector and the tightest quota summary show the optional label. Older responses keep the previous layout.
5. **Exit bar**: Verify and ship the server and Web change; add native secondary-label rendering or record a product decision.
6. **Evidence**:
   - Issues: [#28999](https://github.com/nwverse/persona/issues/28999), [#30829](https://github.com/nwverse/persona/issues/30829)
   - Paths: `server/internal/proto/usagewindows.go`, `server/internal/node/agentexec/usagequota/codex.go`, `integrations/antigravity/src/usage.ts`, `web/src/views/UsagePopover.tsx`, `harmony/entry/src/main/ets/core/SubscriptionQuota.ts`, `harmony/entry/src/main/ets/components/FoldInspectorPanel.ets`, `harmony/entry/src/main/ets/models/ResourcesModel.ets`, `harmony/entry/src/main/ets/models/MachineSubscriptionUsage.ets`, `harmony/entry/src/main/ets/components/MachineSubscriptionCards.ets`, `harmony/entry/src/main/ets/core/ResourcesCore.ts`, `harmony/entry/src/main/ets/components/ResourcesPage.ets`, `harmony/tests/subscription-usage.test.mjs`, `harmony/tests/overview-resources.test.mjs`, `docs/server/usage-windows.md`

### verified-queue-handoff

**Title:** Keep queued follow-ups through a temporary read failure · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Retain claimed queue receipts when capabilities.queue_unverified is true and hide stale actions until the next verified snapshot.
   - Pass the displayed queue_revision as expected_queue_revision on Send now, including confirmation retries.
2. **Impact**: A long turn can outlive the queue projection. A later submission can carry the same text as the one the owner saw.
3. **Rollout**: Update Web and the node together. A guarded Codex node refreshes and refuses an unversioned Send now request.
4. **Client status**:
   - **Server** (`experiment`): Renew live projections, report uncertainty and compare a click with the ordered submission IDs under the write lock.
   - **Web** (`experiment`): Preserve the displayed revision and keep claimed rows through an unverified full snapshot.
   - **iOS** (`gap`): Verify native queue handoff and forward the displayed revision for Codex Send now.
   - **Android** (`gap`): Verify native queue handoff and forward the displayed revision for Codex Send now.
   - **Harmony** (`gap`): Verify native queue handoff and forward the displayed revision for Codex Send now.
5. **Exit bar**: Verify that each client retains queued evidence through a failed read and refuses a changed head.
6. **Evidence**:
   - Issues: [#21867](https://github.com/nwverse/persona/issues/21867), [#40262](https://github.com/nwverse/persona/issues/40262)
   - Paths: `server/internal/proto/codex.go`, `server/internal/node/codexqueue/renewal_test.go`, `web/src/views/chat/ChatView.queue-restore.test.tsx`, `web/src/views/chat/QueuePanel.send-now-background.test.tsx`

### quiet-relay-deliver-now

**Title:** Deliver kept quiet conversation messages now · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer an owner-controlled Deliver now action for quiet and deferred relays without a throwaway message.
   - Parse both quiet and deferred sender labels and distinguish queue admission from execution.
2. **Impact**: Owners can release quiet relays while preserving sender provenance and non-interrupting delivery.
3. **Rollout**: Web, HarmonyOS and iOS offer delivery beside the queue. Wake defaults stay unchanged. Android remains follow-up work.
4. **Client status**:
   - **Server** (`experiment`): Owner-only endpoint atomically promotes kept rows and cancels deadlines; race-tested admission, rollback, reservations, and restart recovery pass. Not deployed.
   - **Web** (`experiment`): Guarded queue action and three-language feedback; 217 focused tests, production build, first-screen budget, and isolated light/dark narrow-screen checks pass. Two unrelated full-suite failures reproduce on the base.
   - **iOS** (`experiment`): PersonaKit parses quiet and deferred relay labels; the iOS queue strip offers guarded single-flight Deliver now over relays/deliver with conversation-scoped admission/error feedback and en/zh-Hans/ja copy. Verified with PersonaKit tests, Xcode unit/UI tests, Apple guards, and light/dark/xxxLarge screenshots.
   - **Android** (`gap`): Add the queue-strip action using the shared relays/deliver endpoint; tracked by issue 28393.
   - **Harmony** (`experiment`): Owners can deliver quiet and deferred messages from the queue. The client reports admission and waits for the Hub to update the rows.
5. **Exit bar**: Verify and ship the server and Web action, then add native queue-strip parity or record a product decision.
6. **Evidence**:
   - Issues: [#28393](https://github.com/nwverse/persona/issues/28393), [#30926](https://github.com/nwverse/persona/issues/30926), [#31884](https://github.com/nwverse/persona/issues/31884)
   - Paths: `server/internal/assistantwire/relays_deliver.go`, `server/internal/assistant/keptwatch/deliver.go`, `web/src/views/shell/chat/QueuePanel.tsx`, `docs/assistant/quiet-relay-delivery.md`, `harmony/entry/src/main/ets/components/ComposerTopStrip.ets`, `harmony/entry/src/main/ets/models/RelayDelivery.ets`, `harmony/tests/composer-queue-craft.test.mjs`, `apple/Packages/PersonaKit/Sources/PersonaKit/QueuedRelay.swift`, `apple/Packages/PersonaKit/Tests/PersonaKitTests/QueuedRelayTests.swift`, `apple/Shared/APIClient.swift`, `apple/Persona/App/AppModel.swift`, `apple/Persona/Views/Chat/ComposerTopSlot.swift`, `apple/Persona/Views/Chat/QueueRows.swift`, `apple/PersonaTests/QueueSteerTests.swift`, `apple/PersonaUITests/PersonaQueueUITests.swift`

### park-watch-auto-approve

**Title:** Default-off automatic command-watch approval · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Expose `assistant.park_watch_auto_approve` through `persona_settings` and the sparse Assistant settings API.
   - Show a reversible advanced Agent-automation switch on Web, Apple and Android with localized forbidden-command boundaries.
2. **Impact**: Owners can reduce repeated watch approval cards without relaxing Persona's forbidden-command rules.
3. **Rollout**: Default off. When on, non-forbidden watch commands are admitted without reviewer or owner cards; forbidden commands, timeouts and round scoping are unchanged. Draft PR pending deployment and native visual verification.
4. **Client status**:
   - **Server** (`experiment`): Admission and restored-execution checks enforce the switch and log automatic admissions; focused regression and mutation checks pass. Pending integration deployment.
   - **Web** (`experiment`): Standard and Settings v2 automation rows save and read back the switch; focused settings tests and typecheck pass. Light/dark visual review remains.
   - **iOS** (`experiment`): Agent Follow-Up exposes the switch and sparse write; localized catalog check passes. Xcode build, simulator screenshots and Watch visual verification remain on a macOS host.
   - **Android** (`experiment`): Assistant governance exposes the switch with en/zh-Hans/ja resources; translation check passes. JDK 21/Gradle compilation and visual verification remain.
   - **Harmony** (`experiment`): Native default-off switch wired in PhoneAgentSettingsPage and Settings V2 registry alongside shared server settings (#26458, #34037); awaiting hub deployment.
5. **Exit bar**: Deploy the server setting, verify App/Web/Android controls in light and dark, and either add the Harmony control or record its product decision.
6. **Evidence**:
   - Issues: [#26458](https://github.com/nwverse/persona/issues/26458)
   - Paths: `server/internal/assistant/park_watch.go`, `server/internal/assistant/profile.go`, `web/src/views/settings-v2/AutomationPage.tsx`, `apple/Persona/Views/Assistant/AgentFollowUp.swift`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/settings/AssistantGovernanceSections.kt`, `harmony/entry/src/main/ets/core/AutomationGovernanceGuards.ts`, `harmony/entry/src/main/ets/components/PhoneAgentSettingsPage.ets`

### task-dependencies-and-one-todo-home

**Title:** Task dependencies by title, and one home for every to-do · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - With Personal To-dos not on, open every to-do in Tasks, which then lists them all.
   - Show a task waiting on others as Blocked by the other task's title, linked, never a raw id or a gate.
   - On a task page, list what blocks it and what it blocks, and add a blocker by picking a task by its title.
2. **Impact**: A to-do the assistant makes is always where the owner looks, and dependencies read like a task tracker's.
3. **Rollout**: The hub adds optional wire fields (wait blocked_by, gate target_title and target_status, detail blocks); older clients ignore them and keep their current display.
4. **Client status**:
   - **Server** (`gap`): Tasks lists every owner to-do while Personal To-dos is not loaded; after names any to-do; Core reads carry the prerequisite titles. Pending release.
   - **Web** (`gap`): Blocked by and Blocks sections with links, a task picker for Add blocker, plain wording, and to-do addresses opening in Tasks while Personal To-dos is off. Pending release.
   - **iOS** (`gap`): Blocked by <title> on list rows, Blocked by and Blocks sections with links on the task page, an Add Blocker sheet with a task picker, and to-do links opening in Tasks while Personal To-dos is off (#26928). Pending release.
   - **Android** (`gap`): Android shows to-dos through the legacy list; prerequisites by title and the routing rule come with the Tasks split.
   - **Harmony** (`experiment`): CoreTasksView is the single default to-do home (#32403) and renders Blocked by and Blocks sections by prerequisite title and status with a task blocker picker via TasksKernel (#34120); verified in Host/HAP and HarmonyOS 7 emulator suites (#34223).
5. **Exit bar**: Every client shows a task's prerequisites by title with a link, lets the owner add one by picking a task, and opens every to-do where its list shows it.
6. **Evidence**:
   - Issues: [#26743](https://github.com/nwverse/persona/issues/26743), [#26774](https://github.com/nwverse/persona/issues/26774), [#26775](https://github.com/nwverse/persona/issues/26775), [#26928](https://github.com/nwverse/persona/issues/26928)
   - Paths: `docs/assistant/todos.md`, `schema/wire/task-wait.schema.json`, `web/src/views/tasks/TaskBlockers.tsx`, `apple/Persona/Features/TasksKernel/CoreTaskBlockers.swift`, `server/internal/assistant/todo_pieces.go`, `harmony/entry/src/main/ets/core/TasksKernel.ts`, `harmony/entry/src/main/ets/components/CoreTasksView.ets`

### automatic-memory-organization

**Title:** Automatic memory organization status, history, and undo · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Show the hub's current status, last outcome, and recent changes in Memory settings.
   - Open available source messages and show when the original conversation was deleted.
   - Confirm undo and show whether it succeeded, is pending, or would overwrite a newer edit.
2. **Impact**: People can see what Persona changed in their memory and undo changes safely.
3. **Rollout**: Automatic organization defaults to off and honors saved choices. History and undo stay available when it is off. Older hubs keep their existing Memory settings.
4. **Client status**:
   - **Server** (`gap`): The manager records attempts and coordinates idempotent writes and undo with the node and knowledge base. History checks source visibility when read. Pending release.
   - **Web** (`gap`): The standard and Settings v2 Memory entries show current and last status, history, source links, and undo. Pending release.
   - **iOS** (`gap`): Apple Memory settings use the shared contract. Native visual acceptance and release are pending.
   - **Android** (`gap`): The Assistant profile's Memory settings show the shared status and history. Pending release.
   - **Harmony** (`experiment`): Memory settings show automatic organization toggle, shared status, earlier runs, before/after diffs, source links, and undo; verified on HarmonyOS 7 Phone and Foldable emulators in light and dark modes (#26247, #34223, #34240), pending hub rollout.
5. **Exit bar**: Ship the shared status and undo contract with compatible clients, and verify the Memory entry, source visibility, and safe undo on each supported client.
6. **Evidence**:
   - Issues: [#26247](https://github.com/nwverse/persona/issues/26247)
   - Paths: `docs/assistant/assistant.md`, `schema/wire/memory-dream.schema.json`, `web/src/views/settings/MemoryDreams.tsx`, `apple/Persona/Views/Settings/MemoryDreamHistory.swift`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/settings/MemoryDreamFeedback.kt`, `harmony/entry/src/main/ets/components/MemoryDreamHistoryPanel.ets`, `harmony/entry/src/ohosTest/ets/test/Wave56VisualAcceptance.test.ets`

### agent-communication-grants

**Title:** Owner-confirmed scoped Agent communication · **Priority:** `P1` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Show the default-off communication switch and complete grant scope with revocation on Settings, task and Agent surfaces.
   - Reuse the existing owner-only permission card for one complete grant approval.
2. **Impact**: Owners can inspect and revoke a grant for the task or session they are viewing.
3. **Rollout**: Default off; exact-session grants enforce recipient, identity, deadline, task completion and revocation on the server. Delivery remains Draft pending owner acceptance and supervised deployment.
4. **Client status**:
   - **Server** (`experiment`): Built-in default-off enforcement and auditable send/read through identity-aware connectors; topic is descriptive rather than semantic content classification.
   - **Web** (`experiment`): Default-off switch in outward-message settings; task details and Agent session information show exact scope and owner-confirmed revocation. Local full-app light/dark desktop/phone verification uses synthetic APIs; deployed transport acceptance remains pending.
   - **iOS** (`experiment`): Standing Authorizations exposes the default-off Agent communication switch with owner approval polling on the selected manager. Settings, task details, and Agent session overview show exact active scope and owner-confirmed revocation; deployed transport acceptance remains pending.
   - **Android** (`gap`): Existing permission card can confirm a scope; dedicated switch and scoped grant panel are pending.
   - **Harmony** (`experiment`): Settings exposes the default-off switch and owner approval. Task details and Agent session information show grants for that task or exact machine and session, with confirmed revocation on the selected manager. Device and deployed acceptance remain pending.
5. **Exit bar**: Owner accepts the scoped workflow after deployment and mobile settings and revocation surfaces match the server contract.
6. **Evidence**:
   - Issues: [#22464](https://github.com/nwverse/persona/issues/22464), [#29288](https://github.com/nwverse/persona/issues/29288), [#31885](https://github.com/nwverse/persona/issues/31885)
   - Paths: `server/internal/assistant/agent_communication.go`, `server/internal/assistant/agent_communication_test.go`, `web/src/views/settings/OutboundMessages.tsx`, `web/src/views/settings/StandingAuthorizations.tsx`, `apple/Persona/Views/Assistant/AgentCommunication.swift`, `apple/Persona/Views/Assistant/AgentCommunicationViews.swift`, `apple/Persona/Views/Assistant/StandingAuthorizations.swift`, `apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift`, `apple/Persona/Views/Todos/TodoDetailView.swift`, `apple/Persona/Views/Chat/SessionOverviewSheet.swift`, `apple/PersonaTests/AgentCommunicationTests.swift`, `apple/PersonaUITests/AgentCommunicationUITests.swift`, `harmony/entry/src/main/ets/core/AgentCommunication.ts`, `harmony/entry/src/main/ets/components/AgentCommunicationScopesCard.ets`, `harmony/entry/src/main/ets/components/PhoneAgentSettingsPage.ets`, `harmony/entry/src/main/ets/components/SettingsV2Subpages.ets`, `harmony/entry/src/main/ets/components/CoreTasksView.ets`, `harmony/entry/src/main/ets/components/PhoneTodoDetailForm.ets`, `harmony/entry/src/main/ets/components/AgentListPage.ets`, `harmony/entry/src/main/ets/components/SessionTools.ets`, `harmony/entry/src/main/ets/components/PhoneSessionHeading.ets`, `harmony/tests/wave43b-autonomy-comms-held.test.mjs`, `harmony/tests/wave44b-comms-discovery-1pw.test.mjs`

### assistant-view-v15

**Title:** UI v15 visual answers contract · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read the shared contract for conditional visibility, graph annotations and steps, and sortable tables with semantic cell styles.
   - Advertise UI v15 when the renderer supports those fields.
2. **Impact**: People can explore visual answers with local tabs, filters, and graph steps while keeping the main answer readable in chat.
3. **Rollout**: Optional View fields with server fitting for older extension clients. Ordinary question text remains available when a client cannot display decision evidence.
4. **Client status**:
   - **Server** (`shipped`): Validates the v15 contract, fits extension views to the negotiated version, and accepts static graphs as decision evidence.
   - **Web** (`shipped`): Advertises UI v15 and renders model-driven visibility, annotated graphs with local steps, sortable tables with source-row cell styles, and read-only decision evidence at the selected density. See `web/src/lib/extension-ui.ts`, `web/src/views/extensions/ViewBody.tsx`, `web/src/views/extensions/ViewBody10.tsx`, `web/src/views/extensions/ViewTable.tsx`, and `web/src/views/chat/Interactions.tsx`.
   - **iOS** (`shipped`): Renders reactive visibility, annotated graph steps, and sortable styled tables. Advertises UI v15 and displays read-only question evidence, with plain-text fallback on Watch.
   - **Android** (`shipped`): Compose renders conditional visibility, graph annotations and steps, sortable styled tables, and read-only question evidence. Android advertises UI v15.
   - **Harmony** (`shipped`): Advertises UI v15 and renders bound visibility, styled sortable tables, native graphs, and read-only question context.
5. **Exit bar**: Each renderer supports the optional fields and verifies the fallback with older hubs before advertising UI v15.
6. **Evidence**:
   - Issues: [#24593](https://github.com/nwverse/persona/issues/24593)
   - Paths: `schema/extension/view.schema.json`, `sdk/go/wire/contextview.go`, `server/internal/extension/ui_v15.go`, `docs/assistant/assistant-views.md`

### assistant-view-v17-charts

**Title:** UI v17 chart reference lines, mixed kinds, dual axes and missing points · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Draw reference lines and bands, per-series bar, line or area kinds, a right value axis with its own unit, and gaps at missing points.
   - Advertise UI v17 when the renderer supports those fields.
2. **Impact**: Health answers show a goal or a normal range, compare two measures on one chart, and leave days without a reading as gaps instead of zeros.
3. **Rollout**: Optional View fields. The hub fits charts for clients below v17 by dropping missing labels and splitting mixed or dual-axis charts.
4. **Client status**:
   - **Server** (`shipped`): Validates the v17 chart fields, fills the value of a missing point, and fits extension views for older clients.
   - **Web** (`shipped`): Advertises UI v17 and renders reference lines and bands, mixed series kinds, independent left and right axes and units, and missing-point gaps with dash readouts. Legacy single-axis charts keep their existing renderer and right-side tick layout.
   - **iOS** (`shipped`): iPhone and iPad pages and cards advertise v17 and draw mixed series, independent axes and units, reference lines and bands, and gaps with accessible touch readouts. Legacy charts keep their renderer.
   - **Android** (`shipped`): Advertises UI v17 and renders reference lines and bands, mixed bar/line/area series, independent left and right axes and units, and missing-point gaps with dash readouts and touch inspection. Legacy single-axis charts keep JChart unchanged.
   - **Harmony** (`shipped`): Native Canvas renderer draws mixed bar/line/area series, dual axes, reference lines/bands, missing-point gaps, and touch readouts while advertising UI v17 with older-hub fallback (#34072); verified on HarmonyOS 7 Phone and Foldable emulators in light and dark modes (#34223, #34240).
5. **Exit bar**: Each renderer draws the optional chart fields and verifies the fallback with older hubs before advertising UI v17.
6. **Evidence**:
   - Issues: [#30085](https://github.com/nwverse/persona/issues/30085)
   - Paths: `schema/extension/view.schema.json`, `sdk/go/wire/viewcheck17.go`, `server/internal/extension/ui_v17.go`, `docs/protocol/rolling-upgrade-compatibility.md`, `harmony/entry/src/main/ets/core/AssistantChartV17.ts`, `harmony/entry/src/main/ets/components/AssistantChartV17View.ets`

### labeled-task-deliverables

**Title:** Multiple labeled links on task conclusion and decision cards · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Preserve optional links on task asks and delegated interactions while retaining the legacy single URL.
   - Show each safe labeled deliverable as an independently actionable destination.
2. **Impact**: Owners cannot inspect every deliverable when one task spans multiple repositories if a client retains only the primary URL.
3. **Rollout**: Additive optional links field; absent or empty lists retain the legacy link. Draft implementation requires native and deployed acceptance before release.
4. **Client status**:
   - **Server** (`gap`): Draft implementation shares the visual-evidence link value, stores task links and projects delegated links; local verification in progress, not deployed.
   - **Web** (`gap`): Draft renderer and local full-app mobile/desktop light/dark screenshots with synthetic data; no live acceptance yet.
   - **iOS** (`gap`): Draft handwritten models and shared link rows; code and unit tests only, not run on macOS; runtime evidence is an accepted delivery gap.
   - **Android** (`gap`): Draft models and shared link actions cover task asks, stored briefings, decision queues and escalated cards; focused contract, projection, Compose action and chat compilation tests pass on the merged tree, with no device or deployed acceptance.
   - **Harmony** (`experiment`): CardLinks and CardLinksView render multiple labeled deliverable links across CoreTasksView, AssistantCards, InteractionDecisionForm, DelegateNotes, TodoDecisionsSection, and VerifyDrawerSheet (#24259); verified on HarmonyOS 7 Phone and Foldable emulators in light and dark modes (#34223, #34240), pending deployed hub acceptance.
5. **Exit bar**: Task-review and escalated cards retain every labeled destination, pass compatibility and remove-implementation regression checks, and receive native plus deployed visual acceptance.
6. **Evidence**:
   - Issues: [#22595](https://github.com/nwverse/persona/issues/22595), [#24259](https://github.com/nwverse/persona/issues/24259)
   - Paths: `schema/wire/card-links.schema.json`, `server/internal/assistant/cardreport/view.go`, `web/src/views/assistant/EvidenceLink.tsx`, `apple/Persona/Views/Interactions/DelegateViews.swift`, `harmony/entry/src/main/ets/core/CardLinks.ts`, `harmony/entry/src/main/ets/components/CardLinksView.ets`

### settings-v2

**Title:** Settings v2 general availability · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Open the single Settings home directly on Web, iOS, Android, and Harmony, with categories and search across visible destinations.
   - Retire the Settings layout switch in Labs while keeping the server compatibility field for older clients.
2. **Impact**: People open Settings immediately and can find preferences by browsing categories or searching.
3. **Rollout**: Settings v2 is generally available across all five surfaces. Each current client opens Settings without waiting for the assistant profile. The Manager keeps its compatibility response and preserves stored preferences for rollback.
4. **Client status**:
   - **Server** (`shipped`): Returns `settings_v2: true` on profile reads and successful writes, including `labs_seen` receipts. Rejects an authorized explicit false with `409 settings_v2_graduated` before persistence. Omitted, null, and true remain compatible no-ops for this field. Stored false, unset, and true values survive a Manager rollback.
   - **Web** (`shipped`): Opens SettingsV2Entry directly, preserves legacy deep links, and handles missing capabilities on older hubs. The Labs layout switch has been removed.
   - **iOS** (`shipped`): Opens SettingsV2Home and its native destinations directly, including Repositories and Skills. The Labs layout switch has been removed. visionOS retains its platform-specific Settings home.
   - **Android** (`shipped`): The native home opens directly with Preferences, Intelligence, Capabilities, and System, with cross-category search and Repositories and Skills entries.
   - **Harmony** (`shipped`): Opens SettingsV2View directly, including when unpaired or in demo mode. The Labs layout switch has been removed, and Repositories and Skills have native pages.
5. **Exit bar**: All five surfaces ship Settings v2, with direct client entry, the retired Labs switch, and the mixed-version Manager contract intact.
6. **Evidence**:
   - Issues: [#27231](https://github.com/nwverse/persona/issues/27231), [#24134](https://github.com/nwverse/persona/issues/24134), [#24260](https://github.com/nwverse/persona/issues/24260), [#24941](https://github.com/nwverse/persona/issues/24941), [#25438](https://github.com/nwverse/persona/issues/25438)
   - Paths: `server/internal/assistant/profile.go`, `server/internal/assistant/profile_write.go`, `server/internal/assistant/settings/integration/mcp_tools_integration_test.go`, `web/src/views/Settings.tsx`, `web/src/views/settings-v2/SettingsV2Entry.tsx`, `web/src/views/settings-v2/registry.ts`, `web/src/lib/settings/compat-routes.ts`, `web/src/lib/labs-catalog.ts`, `apple/Persona/Views/Settings/LabsSettingsView.swift`, `apple/Persona/Views/Settings/RepositoriesCatalogPage.swift`, `apple/Persona/Views/Settings/RepositoriesModel.swift`, `apple/Persona/Views/Settings/SettingsNavigation.swift`, `apple/Persona/Views/Settings/SettingsV2Registry.swift`, `apple/Persona/Views/Settings/SettingsV2View.swift`, `apple/Persona/Views/Settings/SettingsView.swift`, `apple/Persona/Views/Settings/SkillsModel.swift`, `apple/Persona/Views/Settings/SkillsSettingsView.swift`, `android/feature/settings/src/main/kotlin/persona/feature/settings/SettingsHomePage.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/SettingsHomeGroups.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/SettingsNavigation.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/SettingsSearch.kt`, `android/feature/settings/src/test/kotlin/persona/feature/settings/SettingsHomeGroupsTest.kt`, `harmony/entry/src/main/ets/pages/Index.ets`, `harmony/entry/src/main/ets/components/SettingsPage.ets`, `harmony/entry/src/main/ets/core/SettingsV2Registry.ts`, `harmony/entry/src/main/ets/components/SettingsV2View.ets`, `harmony/entry/src/main/ets/components/SettingsV2Subpages.ets`, `harmony/entry/src/main/ets/components/LabsSettingsPage.ets`, `harmony/entry/src/main/ets/components/PhoneAgentSettingsPage.ets`

### tasks-kernel

**Title:** Core Tasks, personal to-dos, and task workspace split · **Priority:** `P1` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Discover Core Tasks (`/tasks`) reads and writes from the target Manager's `tasks_contracts_v1` and `tasks_write_routes_v1` capabilities.
   - Show Personal To-dos (`/personal-todos`) when the target Manager serves the module. On Web, ordinary list and item links open in Tasks when Personal To-dos is off.
   - Use the Task Workspace module's own configuration and read/write contracts.
2. **Impact**: People on supporting hubs get a dedicated Tasks page. Personal To-dos and Task Workspace can be enabled when needed.
3. **Rollout**: Server and Web graduated `tasks_kernel` and `todos_v2` together (#27236). `personal-todos` and `task-workspace` are off on fresh databases. On the first GA startup of an unseeded database, eligible legacy usage enables the matching optional modules once. Explicit module choices take priority.
4. **Client status**:
   - **Server** (`shipped`): `GET /api/v1/assistant` always reports `tasks_kernel: true`, and attempts to disable it return `409 tasks_kernel_graduated`. Stored `false` is preserved for binary rollback. Core Tasks and `/api/v1/todos*` share one ledger through Phase 5.
   - **Web** (`shipped`): Both Labs switches and the writable `features/todos/` shell have been retired. Saved `/todos*` links normalize against the target Manager and preserve link scope. Confirmed legacy Managers use a thin read-only adapter. The sidebar shows Personal To-dos when the module is loaded and visible, and explicit calendar links offer setup while it is off. The module's detail in Settings › Integrations controls the selected Manager's switch. Settings › Automation has six task attention controls.
   - **iOS** (`shipped`): Graduated to GA (#31885): removed the `tasks_kernel` Labs toggle and legacy writable To-dos opt-out shell so any selected manager advertising `tasks_contracts_v1` / `tasks_write_routes_v1` uses Core Tasks directly via manager-scoped `TasksDiscovery` and server-ordered cursor/ETag/revision reads. Personal To-dos appears in the sidebar, More, and Sidebar Pages when `module.personal-todos` is enabled on the selected manager (with CRUD, Day/Week/Month calendar #24892, and delegation to Core `TaskAddress`); when off, Personal To-dos is hidden and item links route single-home to Core Tasks while explicit calendar links can still offer setup (#24893). Older hubs lacking `tasks_contracts_v1` show read-only upgrade guidance, and unknown capabilities strictly forbid blind writes. The native Task Workspace direction board and reorganization use the module contracts (#27130).
   - **Android** (`shipped`): Defaults directly to Core Tasks via per-manager `tasks_contracts_v1` / `tasks_write_routes_v1` / `tasks_search_v1` discovery with no `tasks_kernel` Labs switch or legacy `TodosScreen` fallback (#27128). When `module.personal-todos` is active on the target manager, the sidebar and task surface expose both Core Tasks and Personal To-dos (list with server due buckets, Day/Week/Month calendar, Someday/Restore, checklist, delegation to Core Tasks, and AI handoff); when `module.personal-todos` is off, Personal To-dos is hidden and all to-dos route single-home to Core Tasks. Unsupported older hubs show a read-only upgrade notice and unknown capabilities forbid blind writes. Core Tasks details render timeline, actions, and blocker/dependent relationships by task title.
   - **Harmony** (`shipped`): Core Tasks uses the selected Manager's `tasks_contracts_v1` for reads and `tasks_write_routes_v1` for writes. The Labs switch is retired (#32390). Tasks has every to-do until the Manager announces `module.personal-todos`. The Personal To-dos tab uses manager-scoped `/api/v1/modules/personal-todos` for items, due groups, Someday, restore, calendar and delegation to a Core Task. The client also supports the handoff offers and receipts contract (#27129). Older Managers without the read contract retain standard `/todos` (#25612). Core Tasks includes `CoreTaskIdle` and localized idle reasons, "Waiting on you for" and "Decisions made", Agent handoff, read-only criterion expiry and observations, progress `entry_count`, and `directDetailOnly` routing. Task dependencies show linked task titles and follow the single-home routing rule (#26775). Wave 87 covered the board, detail, diff and workspace reclaim, with four ArkUI fixes for link navigation, stale details, sheet reopening and missing reclaim rows. `ohosTest` against live `mock_hub.py` on the API 26 Mate 90 Pro emulator (#37450) passed 1/1 (`VISUAL_PASS`).
5. **Exit bar**: Server and Web pass the GA fixtures for fresh installs, unseeded upgrades and mixed Manager versions. Legacy API clients remain supported through Phase 5.
6. **Evidence**:
   - Issues: [#19908](https://github.com/nwverse/persona/issues/19908), [#23118](https://github.com/nwverse/persona/issues/23118), [#23382](https://github.com/nwverse/persona/issues/23382), [#24893](https://github.com/nwverse/persona/issues/24893), [#25201](https://github.com/nwverse/persona/issues/25201), [#26775](https://github.com/nwverse/persona/issues/26775), [#27128](https://github.com/nwverse/persona/issues/27128), [#27129](https://github.com/nwverse/persona/issues/27129), [#27130](https://github.com/nwverse/persona/issues/27130), [#27236](https://github.com/nwverse/persona/issues/27236), [#31885](https://github.com/nwverse/persona/issues/31885), [#32390](https://github.com/nwverse/persona/issues/32390), [#37450](https://github.com/nwverse/persona/issues/37450)
   - Paths: `server/internal/assistant/profile.go`, `server/internal/assistant/modules_task_workspace.go`, `server/internal/hub/task_contracts.go`, `server/internal/hub/task_reads.go`, `web/src/lib/settings/manager-modules.ts`, `web/src/features/tasks/api.ts`, `web/src/views/tasks/TasksBasicPage.tsx`, `web/src/views/TodosSplitGate.tsx`, `web/src/views/TodosLinkPages.tsx`, `apple/Packages/TasksKernel/README.md`, `apple/Packages/TasksKernel/Sources/TaskWorkspace/TaskWorkspaceStore.swift`, `apple/Persona/Features/TasksKernel/TasksKernelTransport.swift`, `apple/Persona/Features/TasksKernel/TasksKernelSession.swift`, `apple/Persona/Features/TasksKernel/TasksKernelPlaceView.swift`, `apple/Persona/Features/TasksKernel/CoreTasksListView.swift`, `apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift`, `apple/Persona/Features/TasksKernel/PersonalTodosView.swift`, `apple/Persona/Features/TasksKernel/TodosSplit.swift`, `apple/Persona/Features/NavigationSchedules/SidebarNavigationController.swift`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/CoreTasksApi.kt`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/PersonalTodosApi.kt`, `android/core/domain/src/main/kotlin/persona/core/domain/tasks/CoreTasksStore.kt`, `android/core/domain/src/main/kotlin/persona/core/domain/tasks/PersonalTodosStore.kt`, `android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/TasksKernelRouting.kt`, `android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/TasksKernelHost.kt`, `android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/CoreTasksScreen.kt`, `android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/CoreTaskDetailScreen.kt`, `android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/PersonalTodosScreen.kt`, `android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/PersonalTodoDetailScreen.kt`, `harmony/entry/src/main/ets/core/TasksKernel.ts`, `harmony/entry/src/main/ets/core/PersonalTodos.ts`, `harmony/entry/src/main/ets/core/TodoScopeFilter.ts`, `harmony/entry/src/main/ets/models/TodoWorkspace.ets`, `harmony/entry/src/main/ets/components/CoreTasksView.ets`, `harmony/entry/src/main/ets/components/TodoWorkspacePage.ets`, `harmony/entry/src/main/ets/components/AgentRepositoryRows.ets`, `harmony/entry/src/ohosTest/ets/test/CoreTasksBoardReviewE2E.test.ets`, `harmony/tests/wave87-core-tasks-board-review-reclaim-e2e.test.mjs`, `docs/assistant/todos.md`

### todos-v2

**Title:** Unified To-dos list projection (`todo_view` / `todos_v2`) · **Priority:** `P1` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Consume authoritative server `todo_view` projections on `GET /api/v1/todos` when the hub advertises `todo_view`, falling back to legacy client triage only for older hubs or missing view payloads.
   - Preserve `expected_todos_v2` optimistic locking for older clients. GA Managers report `todos_v2` as on and reject attempts to disable it.
   - Skip graduating transitional `todos_v2` on iOS Release builds (`TodosV1.released` stays `false`) in favor of migrating directly to the split `tasks-kernel` architecture (`#19908`).
2. **Impact**: Authoritative projections keep open counts, triage order, and section grouping consistent across supporting clients.
3. **Rollout**: Server and Web graduated `todos_v2` with `tasks_kernel` (#27236). Managers retain `/api/v1/todos*` and the single ledger through Phase 5. Android and Harmony use server projections with older-hub fallback. iOS Release moves directly to `tasks-kernel`.
4. **Client status**:
   - **Server** (`shipped`): Computes authoritative `todo_view` and always reports `todos_v2: true` on `GET /api/v1/assistant`. `false` writes return `409 todos_v2_graduated`, and stale expectations return `409 configuration_conflict` on otherwise valid writes. Saved `false` values are preserved for binary rollback.
   - **Web** (`shipped`): Uses server `todo_view` where advertised. The Labs switch and writable legacy shell have been retired, and the six task attention settings are in Settings › Automation. Confirmed legacy Managers retain the read-only fallback described under `tasks-kernel`.
   - **iOS** (`n/a`): Intentionally skipped on iOS Release builds (`TodosV1.released = false`): iOS skips graduating the transitional single-bucket `todos_v2` projection and moves directly to the split `tasks-kernel` architecture (Core Tasks `/tasks` + Personal To-dos `/todos`, tracked under `tasks-kernel` / #19908).
   - **Android** (`shipped`): Consumes server-authoritative `todo_view` via `TodoViewProjection` when advertised, with legacy fallback for older hubs. Labs and Notifications expose all six task attention preferences without a workflow switch.
   - **Harmony** (`shipped`): `TodoViewWire.ets`, `TodoHubView.ets` and `TodoWorkspacePage.ets` consume authoritative `todo_view` projections with old-hub fallback. Labs exposes all six task attention preferences independently of the legacy grouping preference.
5. **Exit bar**: Server, Web, Android, and Harmony consume authoritative `todo_view` projections matching shared `spec/fixtures/todo-view/` fixtures; iOS intentionally bypasses `todos_v2` Release graduation and converges directly via `tasks-kernel` (#19908).
6. **Evidence**:
   - Issues: [#14538](https://github.com/nwverse/persona/issues/14538), [#18023](https://github.com/nwverse/persona/issues/18023), [#19908](https://github.com/nwverse/persona/issues/19908), [#27236](https://github.com/nwverse/persona/issues/27236)
   - Paths: `server/internal/assistant/todos.go`, `server/internal/assistant/todo_view_routes.go`, `web/src/lib/settings/task-attention.ts`, `web/src/lib/todo-view-wire.ts`, `apple/Persona/Features/Todos/Data/TodoFeatures.swift`, `docs/apple/ios.md`, `android/core/domain/src/main/kotlin/persona/core/domain/tasks/TodoViewProjection.kt`, `harmony/entry/src/main/ets/core/LabsSettings.ts`, `harmony/entry/src/main/ets/components/LabsSettingsPage.ets`, `harmony/entry/src/main/ets/models/TodoHubView.ets`, `harmony/entry/src/main/ets/models/TodoViewWire.ets`, `harmony/entry/src/main/ets/components/TodoWorkspacePage.ets`

### integrations-v2

**Title:** Per-assistant isolated integration config and revision-checked writes · **Priority:** `P1` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Scope integration reads and writes to the named assistant/manager rather than assuming the default hub assistant, consuming `integrations_projection_v1` where advertised.
   - Send `expected_revision` optimistic-locking tokens on channel and extension configuration writes and preserve drafts on `settings_moved` conflicts.
   - Bring Channels, Connectors, Inbox Sources, and Extensions into one native Integrations & Extensions view.
2. **Impact**: When an older app omits the assistant selector, the request uses the default assistant. If it omits `expected_revision`, the manager checks for changes after a request-time snapshot. A stale draft can still overwrite earlier edits to the same fields.
3. **Rollout**: Server and Web GA and retirement of the four legacy Web pages are tracked in [#22476](https://github.com/nwverse/persona/issues/22476). Web uses the selected assistant's projection where available and falls back to that assistant's domain APIs. The native migration proceeds independently in [#18024](https://github.com/nwverse/persona/issues/18024). Current Android and Harmony clients have no Integrations Labs switch. Older builds that try to turn it off on a GA manager receive `409 integrations_v2_graduated`.
4. **Client status**:
   - **Server** (`shipped`): Per-assistant `integrations_projection_v1` reads and `expected_revision` writes. The negotiated `capabilities_catalog_v1` API adds open categories, canonical hosts and built-in module lifecycle. [Issue #28451](https://github.com/nwverse/persona/issues/28451) tracks client adoption. GA managers apply saved channel routing and report `integrations_v2` as true. The stored Labs preference is retained for rollback.
   - **Web** (`shipped`): Unified Integrations & Extensions is on by default with per-assistant isolation, projection reads, and revision-checked writes. Web GA and page retirement follow the server change.
   - **iOS** (`shipped`): `PersonaIntegrations` (`IntegrationsClient`, `IntegrationsStore`) and `Features/Integrations/` ship the unified GA Settings › Integrations entry without a Labs switch, consuming per-assistant `integrations_projection_v1` with server counts, capability-composed details, `expected_revision` channel routing and full extension configuration editors with 409 `settings_moved` draft preservation and merge recovery, and seamless legacy domain fallback.
   - **Android** (`gap`): Settings has a unified Integrations entry. Extension and channel configuration still lack full `expected_revision` locking and projection parity.
   - **Harmony** (`shipped`): `IntegrationsV2.ts` and `IntegrationsV2Page.ets` use the selected assistant’s capabilities catalog or the `integrations_projection_v1` fallback. `ManagementModel.ets` uses `expected_revision` with draft-preserving conflict recovery.
5. **Exit bar**: Native clients scope integration reads and writes to the assistant, preserve drafts on `expected_revision` conflicts, and consume the Server projection contract.
6. **Evidence**:
   - Issues: [#14802](https://github.com/nwverse/persona/issues/14802), [#22476](https://github.com/nwverse/persona/issues/22476), [#18024](https://github.com/nwverse/persona/issues/18024), [#28451](https://github.com/nwverse/persona/issues/28451)
   - Paths: `server/internal/assistant/integrationscompat/integrations_compat.go`, `server/internal/assistant/capability_routes.go`, `server/internal/assistant/channelroute/integration/revision_root_test.go`, `server/internal/extmgr/extension_compat.go`, `web/src/lib/integrations-projection.ts`, `web/src/lib/extensions.ts`, `web/src/lib/channels.ts`, `apple/Packages/PersonaIntegrations/Sources/PersonaIntegrations/IntegrationsClient.swift`, `apple/Packages/PersonaIntegrations/Sources/PersonaIntegrations/IntegrationsStore.swift`, `apple/Persona/Features/Integrations/IntegrationsAdapter.swift`, `apple/Persona/Features/Integrations/IntegrationsView.swift`, `apple/Persona/Features/Integrations/IntegrationDetailView.swift`, `apple/Persona/Features/Integrations/IntegrationEditorSheet.swift`, `apple/Persona/Views/Settings/ChannelsModel.swift`, `android/feature/settings/src/main/kotlin/persona/feature/settings/LabsState.kt`, `harmony/entry/src/main/ets/core/IntegrationsV2.ts`, `harmony/entry/src/main/ets/components/IntegrationsV2Page.ets`, `harmony/entry/src/main/ets/models/ManagementModel.ets`, `harmony/entry/src/main/ets/components/LabsSettingsPage.ets`, `harmony/entry/src/main/ets/components/SettingsPage.ets`

### counts-view

**Title:** Authoritative server `counts_view` consumption across primary navigation · **Priority:** `P1` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Advertise `counts_view` in client capabilities and consume relayed per-manager `counts` WebSocket snapshots across primary tabs, sidebar badges, and summary counters.
   - Restore and save views by pairing credential on iOS. Use the whole legacy count only when every hub in scope omits `counts_view` from its authenticated hello.
2. **Impact**: Clients computing badges locally disagree with Web and Android on Needs you, Inbox, and To-dos counts and block retiring legacy client-side count derivation code.
3. **Rollout**: Additive capability `counts_view` advertised by hub and managers; clients without `counts_view` support continue falling back to legacy local derivation without wire breakage.
4. **Client status**:
   - **Server** (`shipped`): Managers publish authoritative `counts_view` snapshots and the hub relays per-manager `counts` frames ahead of list payloads.
   - **Web** (`shipped`): Advertises `counts_view` in `CLIENT_FEATURES` and drives sidebar and tab counts from server `counts_view` snapshots.
   - **iOS** (`shipped`): iPhone and iPad read `agents_needs_you` and `persona_cards` for primary navigation, and `todos_needs_you` for the drawer and sidebar. The Inbox keeps its existing source. The app icon and assistant switcher withhold totals that require a missing Inbox field. Agent list headings, widgets, watch, and Siri are outside this rollout.
   - **Android** (`shipped`): `CountsViewRepository` and `ShellCounts` consume server `counts_view` snapshots across primary navigation surfaces with old-hub fallback.
   - **Harmony** (`shipped`): `CountsView.ts` and `ClientModel.ets` advertise `counts_view` and consume per-manager `counts` snapshots across primary navigation and summary counters with legacy fallback. The home Needs you dock and the widgets draw the same `agents_needs_you` and `persona_cards` numbers (issue 31053).
5. **Exit bar**: Primary navigation reads authoritative snapshots for the available count IDs. The iOS fallback requires an old-hub hello, and composite counts require every input.
6. **Evidence**:
   - Issues: [#15397](https://github.com/nwverse/persona/issues/15397), [#18022](https://github.com/nwverse/persona/issues/18022)
   - Paths: `server/internal/hub/counts_view.go`, `web/src/lib/counts-view.ts`, `apple/Packages/PersonaWire/Sources/PersonaWire/CountsViewStore.swift`, `apple/Persona/App/NavigationCounts.swift`, `apple/PersonaTests/NavigationCountsTests.swift`, `android/core/data/src/main/kotlin/persona/core/data/CountsViewRepository.kt`, `android/app/src/main/java/persona/android/ui/ShellCounts.kt`, `harmony/entry/src/main/ets/core/CountsView.ts`, `harmony/entry/src/main/ets/models/ClientModel.ets`, `docs/protocol/counts.md`

### question-reads-sync

**Title:** Per-question read sync between mobile clients and Web · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Read and advance per-question read receipts through the server `question-reads` API alongside existing session `/seen` updates.
   - Reconcile live `question_reads` updates so viewing a question on mobile clears unread question markers on Web and vice versa.
2. **Impact**: Opening a conversation on Android posts session `/seen` without advancing per-question read state, leaving stale unread question badges on Web and other devices.
3. **Rollout**: Additive manager `question-reads` endpoints and persistence; older hubs omitting the route degrade safely to session-level `/seen`.
4. **Client status**:
   - **Server** (`shipped`): Persists per-question read state and exposes manager `question-reads` HTTP/wire routes.
   - **Web** (`shipped`): Tracks and syncs per-question read receipts via `web/src/lib/question-reads.ts` and `useQuestionMarks`.
   - **iOS** (`shipped`): Chat loads Hub marks on a foreground opening and reports completed answers through the paired Hub client when sufficiently visible or selected in question navigation. Session `/seen` remains independent, and HTTP 404 or 405 keeps receipts local.
   - **Android** (`shipped`): Chat loads Hub marks on foreground opening via `GET`/`POST /api/v1/sessions/{mid}/{sid}/question-reads` through `HttpChatActions` (with multi-hub suffix stripping), marks completed answers read at >= 50% visibility (or >= 50% of viewport for tall answers) while active or on jump-to-answer, deduplicates locally, batches <= 200 with retry, isolates sessions, and degrades to local-only on HTTP 404 or 405.
   - **Harmony** (`shipped`): `QuestionReads.ts`, `ClientModel.ets`, and `Conversation.ets` read and advance per-question read state through the server `question-reads` API alongside session `/seen`.
5. **Exit bar**: Viewing a question on iOS, Android, or Harmony updates `question-reads` on the hub and clears the matching unread marker on Web (and the reverse) across reconnects.
6. **Evidence**:
   - Issues: [#18592](https://github.com/nwverse/persona/issues/18592), [#23394](https://github.com/nwverse/persona/issues/23394), [#31597](https://github.com/nwverse/persona/issues/31597)
   - Paths: `server/internal/assistant/questionreads/question_reads.go`, `server/internal/assistantwire/question_reads.go`, `web/src/lib/question-reads.ts`, `web/src/views/chat/useQuestionMarks.ts`, `apple/Persona/App/HubLinks.swift`, `apple/Persona/Views/Chat/ChatQuestionReads.swift`, `apple/Persona/Views/Chat/ChatView.swift`, `apple/PersonaTests/ChatQuestionReadsTests.swift`, `apple/PersonaTests/ChatQuestionReadLayoutTests.swift`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/ChatActions.kt`, `android/core/hub/src/main/kotlin/persona/core/hub/HttpChatActions.kt`, `android/app/src/main/java/persona/android/di/GroupTranslation.kt`, `android/app/src/main/java/persona/android/di/MergedServices.kt`, `android/feature/chat/src/main/kotlin/persona/feature/chat/QuestionReads.kt`, `android/feature/chat/src/main/kotlin/persona/feature/chat/ChatQuestionReads.kt`, `android/feature/chat/src/test/kotlin/persona/feature/chat/QuestionReadsTest.kt`, `android/feature/chat/src/test/kotlin/persona/feature/chat/ChatScreenQuestionReadsUiTest.kt`, `harmony/entry/src/main/ets/core/QuestionReads.ts`, `harmony/entry/src/main/ets/models/ClientModel.ets`, `harmony/entry/src/main/ets/components/Conversation.ets`

### archived-agent-deeplink-search

**Title:** Cold-start deep links, archive origin metadata, and `include_archived=1` search · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Query exact archived sessions with `include_archived=1` on cold-start deep links (falling back to `/info` on older hubs) instead of failing when the session is absent from the active list.
   - Surface archive origin metadata on archived Agent rows and details.
   - Pass `include_archived=1` in unified Agent search so archived sessions are discoverable alongside active ones.
2. **Impact**: Opening a link to an archived Agent from a cold start fails or lands on a missing-session state on mobile clients, and users cannot find archived Agents through unified search.
3. **Rollout**: Gated by hub capability `agent_session_archives` with additive `include_archived=1` query parameter; older hubs ignore or omit archive lookup and fall back cleanly.
4. **Client status**:
   - **Server** (`shipped`): Supports `agent_session_archives`, archive origin metadata, and `include_archived=1` on exact session lookup and ranked search.
   - **Web** (`shipped`): Resolves cold-start archived deep links via `include_archived=1` (`runtime-session.ts`), renders archive views (`AgentArchives.tsx`), and includes archived rows in unified search (`runtime-search.ts`).
   - **iOS** (`shipped`): Resolves cold-start archive links, including short IDs, with archive-aware exact lookup and an older-hub `/info` fallback. Unified Agents search includes archived matches, and the archive list, transcript, and Session Overview show localized archive provenance.
   - **Android** (`shipped`): Resolves cold-start archived Agent deep links (including short IDs) via `include_archived=1` with an older-hub `/info` fallback, queries unified Agents search with `include_archived=1` across single- and multi-hub setups, and displays localized archive origin metadata with transcript Restore in `AgentArchivesScreen`, `ChatScreen`, and `SessionOverviewSheet`.
   - **Harmony** (`shipped`): `AssistantSearch.ts`, `ClientModel.ets`, `AgentWorkspace.ets`, and `Conversation.ets` resolve cold-start archived deep links via `include_archived=1` (with `/info` fallback), render archive origin metadata, and include archived matches in unified search.
5. **Exit bar**: Cold-start deep links to archived Agents open directly with origin metadata, and unified search returns archived matches via `include_archived=1` on iOS, Android, and Harmony.
6. **Evidence**:
   - Issues: [#19902](https://github.com/nwverse/persona/issues/19902), [#31537](https://github.com/nwverse/persona/issues/31537)
   - Paths: `server/internal/hub/sessions_read.go`, `server/internal/sessionlist/index.go`, `server/internal/sessionlist/params.go`, `web/src/lib/runtime-session.ts`, `web/src/lib/runtime-search.ts`, `web/src/views/agents/AgentArchives.tsx`, `apple/Persona/App/HubPageRouting.swift`, `apple/Persona/Views/Assistant/AssistantFullSearch.swift`, `apple/Persona/Views/Chats/ArchivedAgentsView.swift`, `android/core/contracts/src/main/kotlin/persona/core/contracts/ArchiveSource.kt`, `android/core/hub/src/main/kotlin/persona/core/hub/HttpChatActions.kt`, `android/core/hub/src/main/kotlin/persona/core/hub/HubChatTransport.kt`, `android/feature/chat/src/main/kotlin/persona/feature/chat/ChildSessionCards.kt`, `android/feature/chat/src/main/kotlin/persona/feature/chat/SessionOverviewSheet.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/AssistantFullSearch.kt`, `android/feature/agents/src/main/kotlin/persona/feature/agents/AgentArchivesScreen.kt`, `harmony/entry/src/main/ets/core/AssistantSearch.ts`, `harmony/entry/src/main/ets/models/AgentWorkspace.ets`, `harmony/entry/src/main/ets/models/ClientModel.ets`

### remote-file-conflict-edit-zip

**Title:** Conflict-safe remote text editing and multi-item/directory ZIP download · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Require `expected_mtime` and `expected_sha256` optimistic-lock tokens when saving remote text edits via `/files/write`, surfacing conflict diff/reload recovery on 409 responses.
   - Call `POST /api/v1/machines/{mid}/files/zip` for multi-item and directory archive downloads with operation cancellation support.
2. **Impact**: Android and Harmony users cannot safely edit remote text files without risking silent overwrites and cannot download directories or multi-file selections as ZIP archives.
3. **Rollout**: Additive machine file endpoints (`/files/write` with required `expected_mtime` + `expected_sha256`, and `/files/zip`); no feature switch required.
4. **Client status**:
   - **Server** (`shipped`): Enforces `expected_mtime` and `expected_sha256` on `/files/write` and serves cancellable multi-item/directory `/files/zip` archives.
   - **Web** (`shipped`): `FileBrowserPanel` and `file-ops.ts` support CAS-checked remote text edits (with conflict handling) and multi-item/directory ZIP downloads.
   - **iOS** (`shipped`): `DevModels.swift`, `FolderEdits.swift`, and `FolderTransfers.swift` implement `/files/write` conflict-safe editing and `/files/zip` downloads.
   - **Android** (`shipped`): `HubSessionFiles.kt`, `FileTextEditor.kt`, `FileCopyAndZip.kt`, `FileDownload.kt`, and `FilesScreen.kt` implement revision/SHA-256-checked `/files/write` with 409 conflict recovery plus cancellable `/files/copy`, `/files/zip`, `/files/operations/{oid}`, and multi-item/directory ZIP downloads.
   - **Harmony** (`shipped`): `RemoteFileEdit.ts`, `FileEditSheet.ets`, `SessionWorkspace.ets`, and `SessionTools.ets` enforce `expected_mtime`/`expected_sha256`-checked `/files/write` with conflict recovery and cancellable `/files/zip` multi-item/directory archive downloads.
5. **Exit bar**: Android and Harmony support `expected_mtime`/`expected_sha256`-verified remote text editing with conflict recovery and `/files/zip` directory/multi-item downloads.
6. **Evidence**:
   - Issues: [#5947](https://github.com/nwverse/persona/issues/5947), [#31467](https://github.com/nwverse/persona/issues/31467), [#31509](https://github.com/nwverse/persona/issues/31509)
   - Paths: `server/internal/hub/machine_files.go`, `server/internal/devices/fileoperation.go`, `web/src/lib/file-ops.ts`, `web/src/views/machines/FileBrowserPanel.tsx`, `apple/Shared/DevModels.swift`, `apple/Persona/Views/Session/FolderEdits.swift`, `apple/Persona/Views/Session/FolderTransfers.swift`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/SessionFiles.kt`, `android/core/hub/src/main/kotlin/persona/core/hub/HubSessionFiles.kt`, `android/feature/files/src/main/kotlin/persona/feature/files/FileTextEditor.kt`, `android/feature/files/src/main/kotlin/persona/feature/files/FileCopyAndZip.kt`, `android/feature/files/src/main/kotlin/persona/feature/files/FileDownload.kt`, `android/feature/files/src/main/kotlin/persona/feature/files/FileEdits.kt`, `android/feature/files/src/main/kotlin/persona/feature/files/FilesScreen.kt`, `harmony/entry/src/main/ets/core/RemoteFileEdit.ts`, `harmony/entry/src/main/ets/components/FileEditSheet.ets`, `harmony/entry/src/main/ets/models/SessionWorkspace.ets`, `harmony/entry/src/main/ets/components/SessionTools.ets`

### agent-engine-switch

**Title:** Running terminal Agent switch between Claude Code and Codex · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Expose engine-switch controls on eligible terminal Agents and send `apply_switch: true` on the handoff message while a switch is pending.
   - Stitch and lazy-load prior session legs from `Session.engine_history` with unavailable/retry states, and resolve deep links pointing at earlier leg IDs to the active session.
2. **Impact**: iOS and Harmony users cannot switch a running terminal Agent between Claude Code and Codex or read earlier transcript legs after a switch started on Web or Android.
3. **Rollout**: Additive session fields (`engine_history`) and `session.send` `apply_switch` parameter; older clients ignore `engine_history` and see only the latest leg.
4. **Client status**:
   - **Server** (`shipped`): `agent_switch.go` orchestrates Claude Code ↔ Codex transitions via `apply_switch` and emits `Session.engine_history` metadata.
   - **Web** (`shipped`): Supports pending switch handoff (`apply_switch`), `engine_history` transcript stitching, and earlier-leg route redirection (`engine-switch.ts`).
   - **iOS** (`shipped`): `PersonaAgentSwitch`, `AgentSwitchCoordinator.swift`, `AgentSwitchViews.swift`, `AppModel+AgentSwitch.swift`, `EngineSwitchTimeline.swift`, and `EngineSwitchDividerView.swift` implement Claude Code ↔ Codex switching, outbox `apply_switch: true` handoff, `engine_history` multi-leg stitching with handoff dividers, and parked-leg redirection.
   - **Android** (`shipped`): Persists `apply_switch` in the outbox (`HttpMessageTransport.kt`) and stitches prior legs in `EarlierEngineHistory.kt`.
   - **Harmony** (`shipped`): `EngineSwitch.ts`, `HubRepository.ets`, and `Conversation.ets` implement Claude Code ↔ Codex handoff (`apply_switch: true`), `Session.engine_history` transcript stitching, and earlier-leg redirection.
5. **Exit bar**: iOS and Harmony can trigger Claude Code ↔ Codex switches with `apply_switch` and render/redirect `Session.engine_history` legs matching Web and Android.
6. **Evidence**:
   - Issues: [#5302](https://github.com/nwverse/persona/issues/5302), [#23393](https://github.com/nwverse/persona/issues/23393)
   - Paths: `server/internal/assistant/agent_switch.go`, `web/src/lib/engine-switch.ts`, `apple/Packages/PersonaAgentSwitch/README.md`, `apple/Persona/Views/Chat/AgentSwitchCoordinator.swift`, `apple/Persona/Views/Chat/AgentSwitchViews.swift`, `apple/Persona/App/AppModel+AgentSwitch.swift`, `apple/Persona/Views/Chat/EngineSwitchTimeline.swift`, `apple/Persona/Views/Chat/EngineSwitchDividerView.swift`, `android/core/hub/src/main/kotlin/persona/core/hub/HttpMessageTransport.kt`, `android/feature/chat/src/main/kotlin/persona/feature/chat/EarlierEngineHistory.kt`, `harmony/entry/src/main/ets/core/EngineSwitch.ts`, `harmony/entry/src/main/ets/models/HubRepository.ets`, `harmony/entry/src/main/ets/components/Conversation.ets`, `docs/integrations/claude-integration.md`

### scheduled-cron-editor

**Title:** Visual and custom Cron schedule editing preserving complex expressions · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Add visual preset and custom 5-field Cron expression editing with validation and plain-language schedule preview.
   - Preserve existing complex Cron expressions round-trip when editing non-schedule fields instead of truncating them to `once`/`daily`/`interval`.
2. **Impact**: iOS users cannot edit Cron schedules at all, and Harmony's `once`/`daily`/`interval` model cannot author or safely edit complex Cron routines created on Web or Android.
3. **Rollout**: Server already accepts and validates standard Cron expressions on scheduled task routes; client changes are additive and backward-compatible.
4. **Client status**:
   - **Server** (`shipped`): `schedule_cron.go` parses, validates, and executes full Cron expressions alongside interval and one-off schedules.
   - **Web** (`shipped`): `cron-schedule.ts` and `CronScheduleFields.tsx` provide visual presets, custom Cron editing, validation, and lossless preservation.
   - **iOS** (`shipped`): `PersonaNavigationSchedules`, `CronScheduleEditorModel.swift`, `CronScheduleEditorView.swift`, `AssistantRoutinesModel.swift`, and `AssistantProactiveViews.swift` provide visual Cron presets (daily, weekdays, weekly, monthly, clock steps), custom 5-field Cron editing with localized validation, debounced `/api/v1/assistant/tasks/cron` previews, `task_cron` hub feature gating, elapsed interval compatibility, and lossless complex-expression preservation.
   - **Android** (`shipped`): `CronSchedule.kt` and `CronScheduleSection.kt` ship visual and custom Cron editing with validation and complex-expression preservation.
   - **Harmony** (`shipped`): `CronSchedule.ts`, `CronScheduleEditor.ets`, `ScheduleTemplates.ts`, and `SettingsPage.ets` provide visual presets, custom 5-field Cron editing with server `/tasks/cron` validation, and lossless preservation of complex Cron expressions.
5. **Exit bar**: iOS and Harmony provide visual and custom Cron editors with client-side validation and lossless round-trip preservation of arbitrary server-valid Cron expressions.
6. **Evidence**:
   - Issues: [#18026](https://github.com/nwverse/persona/issues/18026), [#23392](https://github.com/nwverse/persona/issues/23392)
   - Paths: `server/internal/cronrule/cronrule.go`, `server/internal/assistant/schedule/schedule_cron.go`, `web/src/views/assistant/cron-schedule.ts`, `web/src/views/assistant/CronScheduleFields.tsx`, `apple/Packages/PersonaNavigationSchedules/Sources/PersonaNavigationSchedules/CronSchedule.swift`, `apple/Packages/PersonaNavigationSchedules/Sources/PersonaNavigationSchedules/CronValidator.swift`, `apple/Persona/Features/NavigationSchedules/CronScheduleEditorModel.swift`, `apple/Persona/Features/NavigationSchedules/CronScheduleEditorView.swift`, `apple/Persona/Views/Settings/AssistantRoutinesModel.swift`, `apple/Persona/Views/Settings/AssistantProactiveViews.swift`, `apple/PersonaTests/CronScheduleEditorTests.swift`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/proactive/CronSchedule.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/proactive/CronScheduleSection.kt`, `harmony/entry/src/main/ets/core/CronSchedule.ts`, `harmony/entry/src/main/ets/components/CronScheduleEditor.ets`, `harmony/entry/src/main/ets/core/ScheduleTemplates.ts`

### sidebar-navigation-sync

**Title:** Cross-device bidirectional `/api/v1/navigation` sidebar arrangement sync · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read full sidebar page order, visibility, and placement from `GET /api/v1/navigation` and subscribe to live `navigation` WebSocket updates.
   - Persist user arrangement edits via `PUT /api/v1/navigation` while keeping Settings as the fixed recovery entry and preserving unknown fields (`start`, `overview`).
2. **Impact**: Sidebar customizations made on Web or Android do not sync bidirectionally with iOS or Harmony, and iOS only honors three hidden page flags instead of the full arrangement.
3. **Rollout**: Additive `/api/v1/navigation` endpoint and `navigation` WebSocket broadcast; older hubs returning 404/405 fall back cleanly to local defaults.
4. **Client status**:
   - **Server** (`shipped`): The compatibility adapter binds `/api/v1/navigation` to the original settings store and broadcast contract.
   - **Web** (`shipped`): `sidebar-api.ts` reads, edits, and live-syncs full sidebar page order and visibility through `/api/v1/navigation`.
   - **iOS** (`shipped`): `PersonaNavigationSchedules`, `SidebarNavigationController.swift`, `SidebarPagesSettingsView.swift`, `AssistantSidebar.swift`, `HubPageVisibility.swift`, and `LiveConnection.swift` implement bidirectional `GET`/`PUT /api/v1/navigation` sync, drag-to-reorder and shown/hidden/default visibility editing, live `navigation` WebSocket updates, and old-hub 404/405 fallback while keeping Settings fixed and Assistant/Agents primary.
   - **Android** (`shipped`): `SidebarNavigationRepository.kt` and `SidebarPagesSettingsPage.kt` implement bidirectional `/api/v1/navigation` sync and live updates.
   - **Harmony** (`shipped`): `SidebarNavigation.ts`, `NavigationOrderSheet.ets`, and `ClientModel.ets` implement bidirectional `GET`/`PUT /api/v1/navigation` sync with live WebSocket updates while keeping Settings fixed and preserving unknown fields.
5. **Exit bar**: iOS and Harmony support full bidirectional `GET`/`PUT /api/v1/navigation` sync with live WebSocket updates, matching Web and Android canonical page keys.
6. **Evidence**:
   - Issues: [#18026](https://github.com/nwverse/persona/issues/18026), [#23392](https://github.com/nwverse/persona/issues/23392)
   - Paths: `server/internal/assistant/uiplacements_compat.go`, `server/internal/assistant/navprefs/navprefshttp/routes.go`, `server/internal/assistant/navprefs/navprefs.go`, `web/src/lib/sidebar-api.ts`, `apple/Packages/PersonaNavigationSchedules/Sources/PersonaNavigationSchedules/NavigationStore.swift`, `apple/Packages/PersonaNavigationSchedules/Sources/PersonaNavigationSchedules/NavigationClient.swift`, `apple/Persona/App/HubPageVisibility.swift`, `apple/Persona/Features/NavigationSchedules/SidebarNavigationController.swift`, `apple/Persona/Features/NavigationSchedules/SidebarPagesSettingsView.swift`, `apple/PersonaTests/SidebarNavigationSyncTests.swift`, `android/core/data/src/main/kotlin/persona/core/data/SidebarNavigationRepository.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/SidebarPagesSettingsPage.kt`, `harmony/entry/src/main/ets/core/SidebarNavigation.ts`, `harmony/entry/src/main/ets/components/NavigationOrderSheet.ets`, `harmony/entry/src/main/ets/models/ClientModel.ets`

### inbox-folders

**Title:** Inbox folder browsing, filtering, moving, and manual-classification precedence · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Fetch and display server-defined Inbox folders with folder filter controls and item-to-folder move actions.
   - Honor manual-classification precedence when items are moved across folders so subsequent triage rounds do not revert user placement.
2. **Impact**: Mobile users see a flat Inbox without folder organization or move controls, losing folder curation performed on Web.
3. **Rollout**: Additive Inbox folder endpoints and folder fields on Inbox items; clients unaware of folders continue showing the flat feed without breaking triage.
4. **Client status**:
   - **Server** (`shipped`): `inbox_folders.go` implements folder definitions, item folder assignment, filtering, and manual-classification precedence.
   - **Web** (`shipped`): `inbox-folders.ts` and `inbox-folder-filter.ts` provide folder browsing, filtering, move actions, and folder settings management.
   - **iOS** (`shipped`): `PersonaWire` (`InboxFolders.swift`, `InboxFoldersWire.swift`), `InboxModels.swift`, `InboxFoldersModel.swift`, `InboxFoldersViews.swift`, `InboxProjection.swift`, and `InboxView.swift` ship `/api/v1/inbox/folders` and `/api/v1/inbox/{id}/folder` APIs, folder breadcrumb/child/Unfiled browsing, row folder badges, Move-to-Folder picker (path, manual Unfiled, Let AI decide), Folder Settings, and 404/405 old-hub degradation.
   - **Android** (`gap`): `InboxEntries.kt` lacks Inbox folder browsing, filtering, and move-to-folder controls.
   - **Harmony** (`shipped`): `InboxFolders.ts`, `InboxWorkspace.ets`, and `InboxWorkspacePage.ets` support `/api/v1/inbox/folders` tree browsing, folder filtering, Move-to-Folder / Unfile / AI re-classify actions honoring `folder_by` manual precedence, and Folder Settings.
5. **Exit bar**: iOS, Android, and Harmony support listing Inbox folders, filtering by folder, moving items between folders, and reflecting manual-classification precedence.
6. **Evidence**:
   - Issues: [#18027](https://github.com/nwverse/persona/issues/18027), [#23577](https://github.com/nwverse/persona/issues/23577)
   - Paths: `server/internal/assistant/inbox_folders.go`, `web/src/lib/inbox-folders.ts`, `web/src/lib/inbox-folder-filter.ts`, `apple/Packages/PersonaWire/Sources/PersonaWire/InboxFolders.swift`, `apple/Packages/PersonaWire/Sources/PersonaWire/InboxFoldersWire.swift`, `apple/Shared/InboxModels.swift`, `apple/Persona/Views/Inbox/InboxFoldersModel.swift`, `apple/Persona/Views/Inbox/InboxFoldersViews.swift`, `apple/Persona/Views/Inbox/InboxView.swift`, `apple/PersonaTests/InboxFoldersModelTests.swift`, `android/feature/inbox/src/main/kotlin/persona/feature/inbox/InboxEntries.kt`, `harmony/entry/src/main/ets/core/InboxFolders.ts`, `harmony/entry/src/main/ets/models/InboxWorkspace.ets`, `harmony/entry/src/main/ets/components/InboxWorkspacePage.ets`, `docs/assistant/inbox.md`

### rust-core-continuity

**Title:** Production continuity and session recovery driven by `native/app-core` Rust Core · **Priority:** `P2` · **Kind:** `arch-migration`

1. **Client changes** (`arch-migration`):
   - Promote `native/app-core` Rust continuity and session-recovery adapters from DEBUG shadow/opt-in paths to production Release builds on iOS, Android, and Harmony.
   - Keep shared `spec/fixtures/continuity/` parity passing before switching each platform's Release adapter default and retiring duplicated native continuity state machines.
2. **Impact**: Continuity bugs and recovery edge cases must be fixed separately across Swift, Kotlin, and ArkTS until Release builds share one Rust Core implementation.
3. **Rollout**: Staged platform cutover gated by shadow-comparison telemetry and shared continuity fixtures; each platform switches independently with zero wire format changes.
4. **Client status**:
   - **Server** (`n/a`): Server owns HTTP/WebSocket event streams and replay contracts; `native/app-core` is a shared client-side Rust core library for mobile platforms.
   - **Web** (`n/a`): Web runs TypeScript in the browser/Electron renderer and does not embed the native mobile `native/app-core` FFI library.
   - **iOS** (`gap`): `ProductionContinuityShadow.swift` links `PersonaCore` in `#if DEBUG && os(iOS)` shadow mode only; Release builds remain on Swift continuity code.
   - **Android** (`gap`): `RustContinuityAdapter.kt` exists and runs in DEBUG/tests, but Release `ContinuityAdapters.kt` hardcodes `KotlinContinuityAdapter`.
   - **Harmony** (`shipped`): `CoreContinuityDriver.ts`, `NativeCore.ets`, `PersonaCore.ts`, and `TranscriptModel.ets` drive production chat continuity, gap-fill recovery, `ListOp` item deltas, and snapshot continuity through `native/app-core` (`libpersona_core_ohos.so`), alongside `CoreProjections.ts` and `AgentListAdapter.ts`.
5. **Exit bar**: iOS, Android, and Harmony Release builds drive production chat continuity and recovery through `native/app-core` with zero shadow parity regressions.
6. **Evidence**:
   - Issues: [#6793](https://github.com/nwverse/persona/issues/6793)
   - Paths: `native/app-core/Cargo.toml`, `apple/Persona/App/ProductionContinuityShadow.swift`, `apple/Packages/PersonaCore/Sources/PersonaCore/CoreContinuityShadow.swift`, `android/core/data/src/release/kotlin/persona/core/data/ContinuityAdapters.kt`, `android/core/data/src/main/kotlin/persona/core/data/RustContinuityAdapter.kt`, `harmony/entry/src/main/ets/core/CoreContinuityDriver.ts`, `harmony/entry/src/main/ets/core/CoreProjections.ts`, `harmony/entry/src/main/ets/core/PersonaCore.ts`, `harmony/entry/src/main/ets/core/AgentListAdapter.ts`, `harmony/entry/src/main/ets/platform/NativeCore.ets`, `harmony/entry/src/main/ets/models/TranscriptModel.ets`, `docs/plans/plan-rust-core.md`

### extension-client-platforms

**Title:** Extension client platforms and declarative fallback pages · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Send the rendering platform when discovering and opening extension pages.
   - Show declared client platforms with the existing marketplace and management actions.
2. **Impact**: People can install and manage extensions across devices and open compatible pages from the same navigation entry.
3. **Rollout**: Optional manifest fields and additive response metadata. Undeclared extensions keep the same behavior on every client.
4. **Client status**:
   - **Server** (`shipped`): The manager negotiates discovery and page routing, and projects the selected release's client platforms.
   - **Web** (`shipped`): The marketplace and installed details show supported clients, and direct links display the hub's unsupported-device notice.
   - **iOS** (`shipped`): `ExtensionClientSupport.swift`, `ExtensionMarketModel.swift`, `ExtensionMarketViews.swift`, `ExtensionsModel.swift`, and `ExtensionsViews.swift` decode declared `clients` in canonical `ExtensionPlatform` order, render localized platform badges in marketplace and installed rows/details/previews, and display the unsupported-device notice while preserving all install and management actions.
   - **Android** (`shipped`): `ExtensionClientSupport.kt`, `ExtensionMarketScreen.kt`, `ExtensionsScreen.kt`, `ExtensionUiState.kt`, `ExtensionUiScreen.kt`, and `HttpExtensionManagement.kt` decode declared `clients` in canonical `ExtensionPlatform.ALL` order, render localized platform badges and unsupported-device notices across marketplace/preview/installed views, and display the hub's `404 unsupported_client` notice on direct extension pages while preserving all install and management actions.
   - **Harmony** (`n/a`): The extension platform contract does not declare Harmony as a separate renderer.
   - **Desktop**: The desktop shell uses the Web platform. The contract accepts mac for native Mac renderer requests.
5. **Exit bar**: Native clients display platform support while preserving their existing install and management actions.
6. **Evidence**:
   - Issues: [#22675](https://github.com/nwverse/persona/issues/22675), [#23620](https://github.com/nwverse/persona/issues/23620), [#31671](https://github.com/nwverse/persona/issues/31671), [#31701](https://github.com/nwverse/persona/issues/31701)
   - Paths: `schema/extension/manifest.schema.json`, `server/internal/extmgr/extension_ui.go`, `server/internal/extmgr/extension_market_catalog.go`, `web/src/views/settings/ExtensionClientSupport.tsx`, `apple/Persona/Views/Settings/ExtensionClientSupport.swift`, `apple/Persona/Views/Settings/ExtensionMarketModel.swift`, `apple/Persona/Views/Settings/ExtensionMarketViews.swift`, `apple/Persona/Views/Settings/ExtensionsModel.swift`, `apple/Persona/Views/Settings/ExtensionsViews.swift`, `apple/PersonaTests/ExtensionClientSupportTests.swift`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/ExtensionMarkets.kt`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/HubExtension.kt`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/ExtensionUi.kt`, `android/core/hub/src/main/kotlin/persona/core/hub/HttpExtensionManagement.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/ExtensionClientSupport.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/ExtensionMarketScreen.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/ExtensionsScreen.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/ExtensionUiState.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/ExtensionUiScreen.kt`, `android/feature/settings/src/test/kotlin/persona/feature/settings/ExtensionClientSupportTest.kt`, `docs/extensions/extensions.md`

### extension-compose-handoff

**Title:** `persona://compose` extension action handoff into scoped editable drafts · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Parse `persona://compose?prompt=<id>&text=<encoded>` results from extension actions with strict query validation and length bounds.
   - Route the handoff into the owning assistant's composer as an editable draft (creating no conversation and never auto-sending).
2. **Impact**: Extension quick-prompt actions prefill the owning assistant's composer across clients, leaving the user in control of sending.
3. **Rollout**: Additive declarative extension `open_url` action target validated by Server (`compose_link.go`); unsupported clients ignore unknown URLs without side effects.
4. **Client status**:
   - **Server** (`shipped`): `compose_link.go` validates `persona://compose?prompt=<id>&text=<text>` links emitted by extension actions.
   - **Web** (`shipped`): `extension-ui-app-stream.ts` and `extension-prompts.ts` prefill the scoped assistant composer draft without auto-sending.
   - **iOS** (`shipped`): Validates `persona://compose` action links and opens the owning assistant's main composer or new-conversation composer with an unsent draft.
   - **Android** (`shipped`): `ExtensionCompose.kt` routes `persona://compose` links into the owning assistant's composer draft without auto-sending.
   - **Harmony** (`shipped`): `ExtensionLinks.ts`, `ExtensionUI.ets`, and `Index.ets` validate `persona://compose?prompt=...&text=...` URLs and populate the owning assistant's editable composer draft without auto-sending.
5. **Exit bar**: Each client validates `persona://compose` action URLs and prefills the owning assistant's editable composer draft without sending.
6. **Evidence**:
   - Issues: [#16714](https://github.com/nwverse/persona/issues/16714)
   - Paths: `server/internal/extmgr/compose_link.go`, `web/src/lib/extension-ui-app-stream.ts`, `web/src/lib/extension-prompts.ts`, `apple/Packages/PersonaWire/Sources/PersonaWire/ExtensionComposeLink.swift`, `apple/Persona/App/ExtensionSystemPresentation.swift`, `apple/PersonaTests/ExtensionComposeHandoffTests.swift`, `android/app/src/main/java/persona/android/ui/ExtensionCompose.kt`, `harmony/entry/src/main/ets/core/ExtensionLinks.ts`, `harmony/entry/src/main/ets/models/ExtensionUI.ets`, `harmony/entry/src/main/ets/pages/Index.ets`, `docs/extensions/extensions.md`

### new-agent-pin-default-model

**Title:** Explicitly pinning the current default model on New Agent creation · **Priority:** `P2` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Keep the current default model selectable as a concrete model ID in New Agent model pickers rather than filtering it out or clearing it back to empty/follow-default.
   - Preserve an explicit concrete `model` value in the `session.start` payload when the user pins the current default so later default-model changes do not drift the selection.
2. **Impact**: Mobile users cannot explicitly pin the model that happens to be the current default when starting a New Agent or saving a setup, causing starts to drift silently when defaults change.
3. **Rollout**: Client-side picker and start-payload fix using existing `AgentModel.default` / `model` fields; Server already accepts explicit model IDs matching the current default.
4. **Client status**:
   - **Server** (`shipped`): `session.start` honors any explicit `model` ID unchanged even when it matches the launcher's current default model.
   - **Web** (`shipped`): `launcher-models.ts` and `NewAgent.tsx` keep the current default's concrete ID selectable alongside follow-default so pinned starts do not drift.
   - **iOS** (`shipped`): `LauncherModelPicker.swift` keeps concrete `isDefault` models selectable with a Current Default badge alongside follow-default (`picked == ""`) and preserves their concrete ID in `LauncherModelChoice.sent`.
   - **Android** (`gap`): `NewAgentViewModel.kt` strips `entry.isDefault` selections back to empty string instead of pinning the concrete model ID.
   - **Harmony** (`shipped`): `AgentLaunchChoices.ets` and `AgentStartPicker.ets` keep concrete default model IDs selectable alongside follow-default so pinned New Agent starts send the explicit `model` ID and do not drift.
5. **Exit bar**: iOS, Android, and Harmony distinguish follow-default from explicitly pinning the current default model ID and send the concrete `model` ID on `session.start`.
6. **Evidence**:
   - Issues: [#18912](https://github.com/nwverse/persona/issues/18912)
   - Paths: `web/src/lib/launcher-models.ts`, `web/src/views/NewAgent.tsx`, `apple/Persona/Views/NewChat/LauncherModelPicker.swift`, `android/feature/agents/src/main/kotlin/persona/feature/agents/NewAgentViewModel.kt`, `harmony/entry/src/main/ets/models/AgentLaunchChoices.ets`

### reply-language-translate-button

**Title:** No Translate button under a reply already in the interface language · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read the optional `text_lang` on assistant text items ("zh", "ja" or "en"; set by the node, forwarded by the hub; absent when it cannot tell and from older nodes).
   - Hide the reply's Translate button when `text_lang` is in the interface language's family (zh-Hans and zh-Hant are both zh); offer Translate in the reply's long-press / overflow menu instead, and bring the button back while a translation runs or shows.
   - Replay `spec/fixtures/reply-language/cases.json` for the button decision in every interface language.
2. **Impact**: Without it, a client keeps a Translate button under replies already in the reader's language, which only answers "already in your language".
3. **Rollout**: Additive optional item field; an older hub or a client that ignores it keeps today's button under every finished reply.
4. **Client status**:
   - **Server** (`shipped`): `server/internal/textlang` reads a reply's language off its words; the node sets `text_lang` on assistant text items on every path to the hub, which forwards it (`node/text_lang.go`).
   - **Web** (`shipped`): `offersTranslation` in `lib/reply-translation.ts`; Translate moves into the reply's ⋯ / context menu (`views/shell/chat/MessageActions.tsx`).
   - **iOS** (`shipped`): `ReplyLanguage.offersTranslation` and `ReplyTranslations.menuAction` in `Views/Chat/ReplyUsage.swift`; Translate in the long-press bar.
   - **Android** (`shipped`): `Item.textLang`, `ReplyLanguage.offersTranslation`, `HttpTranslationTransport` streaming `/api/v1/translate/message`, `ReplyTranslationManager`, and `MessageActionBar`/`MessageMenu` hide the inline Translate button when `text_lang` matches the interface language family, offer Translate in the reply menu instead, bring the button back while translating/showing, and replay the shared fixture (#21713).
   - **Harmony** (`shipped`): `ReplyTranslation.ts` (`offersReplyTranslation`), `ClientModel.ets`, and `Conversation.ets` read `text_lang`, hide the inline Translate button when matching the interface language family, keep Translate in the reply menu, and pass the shared fixture.
5. **Exit bar**: Android and Harmony hide the button for a reply in the interface language, keep Translate in the reply's menu, and pass the shared fixture.
6. **Evidence**:
   - Issues: [#21695](https://github.com/nwverse/persona/issues/21695), [#21713](https://github.com/nwverse/persona/issues/21713)
   - Paths: `server/internal/textlang/textlang.go`, `server/internal/node/text_lang.go`, `web/src/lib/reply-translation.ts`, `apple/Persona/Views/Chat/ReplyUsage.swift`, `android/core/domain/src/main/kotlin/persona/core/domain/translate/ReplyLanguage.kt`, `android/core/domain/src/test/kotlin/persona/core/domain/translate/ReplyLanguageFixtureTest.kt`, `android/feature/chat/src/main/kotlin/persona/feature/chat/ReplyTranslationManager.kt`, `harmony/entry/src/main/ets/core/ReplyTranslation.ts`, `harmony/entry/src/main/ets/components/Conversation.ets`, `harmony/tests/reply-translation-protocol.test.mjs`, `spec/fixtures/reply-language/cases.json`

### translation-switched-off

**Title:** No Translate while the owner keeps translation switched off · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read `disabled` from `GET /api/v1/model-config/purposes/translate` (absent means on, also from an older hub) as a chat opens or on connect.
   - While it is true, offer no Translate under a reply or in its menu; keep the button of a translation already running or shown, so it can be put away.
   - Show the sentence of a 409 `model_switched_off` where someone pressed Translate, and the original without an error where a mail was to be translated by itself.
2. **Impact**: Without it, a client keeps a Translate button whose press only answers that translation is switched off.
3. **Rollout**: A client from before shows the 409 as an error. An older hub has no switch and never sends it.
4. **Client status**:
   - **Server** (`shipped`): `translate` is one of the purposes `PurposeCanDisable` names; the routes answer 409 `model_switched_off` and what was translated before is still read (#42561).
   - **Web** (`shipped`): Allow translation in Settings › General and Settings › Background AI; `lib/translation-switch.ts` hides Translate under replies, in their menus and on selected words (#42561).
   - **iOS** (`gap`): `TranslationSwitch` hides Translate under replies and in the long press (#42561); written without an Xcode build, so compile, tests and screenshots remain. The switch itself is on the web.
   - **Android** (`gap`): `ReplyTranslationManager.readSwitch` hides Translate in the footer and the menu (#42561); written without a Gradle build, so compile, tests and screenshots remain. The switch itself is on the web, and SpacePro still offers Translate.
   - **Harmony** (`gap`): `ReplyTranslationStore.readSwitch` and `ConversationMessages.offersTranslation` hide Translate in the footer and the menu (#42561), host-tested; an ArkTS build remains. The mail page keeps its Translate button and says it is switched off. The switch itself is on the web.
5. **Exit bar**: Every client hides Translate while it is switched off and shows the hub's sentence when a press is refused.
6. **Evidence**:
   - Issues: [#42561](https://github.com/nwverse/persona/issues/42561)
   - Paths: `server/internal/assistant/inboxtranslate/switch_off_test.go`, `web/src/lib/translation-switch.ts`, `web/src/views/chat/MessageActions.translation.test.tsx`, `apple/Persona/App/ReplyTranslation.swift`, `android/feature/chat/src/main/kotlin/persona/feature/chat/ReplyTranslationManager.kt`, `harmony/entry/src/main/ets/models/ReplyTranslationStore.ets`, `harmony/tests/reply-translation-prefs-race.test.mjs`

### voice-playout-reports

**Title:** Voice calls report what the speaker actually played · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - When `ready.features` lists `playout`, send `{"type":"playout","reply_id":N,"played_ms":M}` for the reply whose `reply{start}` carried `id` N (audio received since then, less what is held, queued or still on its way to the speaker), about every 500 ms while it plays, once when it played out, and just before `interrupt` or applying `clear`.
   - Send none on a call with the avatar, a meeting call, or for a reply without an id.
2. **Impact**: Without it, the extension times the model's speech from the bytes it sent, so what it says by itself can talk over a reply still in the app's jitter buffer, and it cannot tell how much of a cut reply was heard.
3. **Rollout**: Additive protocol 2 feature; an app that sends nothing, or an extension that does not list it, keeps the byte estimate.
4. **Client status**:
   - **Server** (`shipped`): Built-in voice module: `pacing.report` in `gate.go` moves the play end to the reported position, at most 4 s past the byte estimate; `reply` frames carry `id`; a cut reply records what was heard (#38071).
   - **Web** (`shipped`): `PlayoutTracker` in `modules/voice/playout.ts`, `BrowserVoiceAudio.pending`, reported from `conversation.ts` (#38071).
   - **iOS** (`shipped`): `VoicePlayoutReport` and `PhoneVoiceAudio.pending`, reported from `VoiceConversation` (#38071).
   - **Android** (`shipped`): `VoicePlayoutReport` and `AndroidVoiceAudio.pending`, reported from `VoiceSession` (#38071).
   - **Harmony** (`shipped`): DeviceFeatures.ets negotiates playout by default and reports every 500 ms. VoiceRendererClock and VoicePlayoutTracker use renderer frame positions, flush on reply rollover and report before interrupt or clear (#38817). Host tests verify report timing and ordering; on-device verification against the voice extension log remains follow-up.
5. **Exit bar**: Every client that plays the voice reports playout, verified on a device against the extension's log.
6. **Evidence**:
   - Issues: [#33179](https://github.com/nwverse/persona/issues/33179), [#38071](https://github.com/nwverse/persona/issues/38071)
   - Paths: `server/internal/modules/voice/gate.go`, `server/internal/modules/voice/playout_test.go`, `web/src/modules/voice/playout.ts`, `apple/Persona/Voice/VoicePlayout.swift`, `android/module/voice/src/main/kotlin/persona/module/voice/VoiceProtocol.kt`, `harmony/entry/src/main/ets/core/VoicePlayoutReport.ts`, `harmony/entry/src/main/ets/platform/device/VoiceAudioBridge.ets`, `harmony/entry/src/main/ets/models/DeviceFeatures.ets`, `harmony/tests/wave116-voice-playout-banners-polish.test.mjs`

### main-accept-all-verifications

**Title:** Accept all for verification-only tasks in the main conversation · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Show "Accept all N" beside All in the main conversation's verification tray when two or more tasks wait only on the owner's optional check (`user_check`).
   - Confirm once with the count, then call `POST /api/v1/todos/accept-verifications` with the rounds the tray showed and report accepted and left-over items.
2. **Impact**: Owners with many finished tasks to verify must press Accept on each one; clients without the button keep that one-by-one flow.
3. **Rollout**: No setting. The hub refuses other conversations and re-checks every item, so a client only offers the button; older hubs without the route answer 404 and the single Accept still works.
4. **Client status**:
   - **Server** (`shipped`): `POST /api/v1/todos/accept-verifications` accepts only plain verification rounds in the main conversation and reports each item.
   - **Web** (`shipped`): Accept all button in the main conversation's To verify tray.
   - **iOS** (`shipped`): Accept All in the main conversation's To Verify tray, with confirmation, result counts and a fallback on older hubs.
   - **Android** (`gap`): Tray has no Accept all; owners verify one by one.
   - **Harmony** (`shipped`): `AcceptVerifications.ts`, `AssistantFeed.ets`, and `Conversation.ets` offer confirmed Accept all in the main conversation's verification tray calling `POST /api/v1/todos/accept-verifications`.
5. **Exit bar**: iOS, Android and HarmonyOS offer Accept all in the main conversation's verification tray against the same hub route.
6. **Evidence**:
   - Issues: [#21863](https://github.com/nwverse/persona/issues/21863), [#26839](https://github.com/nwverse/persona/issues/26839)
   - Paths: `server/internal/assistant/todo_accept_verifications.go`, `web/src/lib/accept-verifications.ts`, `web/src/views/shell/overlays/AssistantTrayContents.tsx`, `apple/Persona/Views/Assistant/Tasks/AcceptAllVerifications.swift`, `apple/Persona/Views/Assistant/Tasks/AssistantActionBar.swift`, `apple/PersonaTests/AcceptAllVerificationsTests.swift`, `harmony/entry/src/main/ets/core/AcceptVerifications.ts`, `harmony/entry/src/main/ets/models/AssistantFeed.ets`, `harmony/entry/src/main/ets/components/Conversation.ets`, `docs/assistant/todos.md`

### assistant-watches

**Title:** Watching for you (plain-language watches the assistant keeps) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - List the shown assistant's watches from `GET /api/v1/assistant/watches` with the hub's plain-language labels (what is watched, what happens on a match, standing or one-time, state, last match), never `external_ref`, bindings, filters or ids.
   - Pause and resume with `POST /api/v1/assistant/watches/{id}/pause` and `…/resume`, delete with `DELETE /api/v1/assistant/watches/{id}` after a confirmation, naming the assistant's manager (`X-Persona-Manager`).
   - Reload on `assistant_watches` for the shown assistant, and show an empty state.
2. **Impact**: Watches created in chat stay on until turned off; on a client without this screen the owner cannot see or stop them there.
3. **Rollout**: No setting. Older hubs answer 404 on the list and clients say the hub needs an update (Web hides the section).
4. **Client status**:
   - **Server** (`shipped`): Manager-scoped list, pause, resume and delete routes with localized labels and server-computed counts; mutations and matches broadcast `assistant_watches`.
   - **Web** (`shipped`): Watching for you section on `/routines` with a Settings › Assistant link.
   - **iOS** (`shipped`): Watching for You page under Assistant Profile › On Its Own and a row on Scheduled Tasks (`AssistantWatchesView`).
   - **Android** (`shipped`): `ExternalWatch.kt`, `HttpAssistantManagement.kt`, and `AssistantWatchesScreen.kt` add the Watching for you screen under Settings › Assistant and Scheduled tasks with pinned per-manager routing and `assistant_watches` reloads.
   - **Harmony** (`shipped`): `AssistantWatches.ts`, `AssistantWatchesModel.ets`, and `AssistantWatchesPage.ets` add the Watching for you screen under Settings › Assistant and next to Scheduled Tasks with sticky per-manager routing and `assistant_watches` reloads.
5. **Exit bar**: Android and HarmonyOS list, pause, resume and delete watches against the same hub routes with the same plain-language labels.
6. **Evidence**:
   - Issues: [#21594](https://github.com/nwverse/persona/issues/21594), [#22694](https://github.com/nwverse/persona/issues/22694), [#22696](https://github.com/nwverse/persona/issues/22696)
   - Paths: `server/internal/assistant/externalsources/external_watches_routes.go`, `server/internal/assistantwire/external_watches.go`, `web/src/views/assistant/ExternalWatches.tsx`, `apple/Persona/Views/Assistant/AssistantWatches.swift`, `apple/Persona/Views/Assistant/AssistantWatchesView.swift`, `docs/apple/ios.md`, `android/core/contracts/src/main/kotlin/persona/core/contracts/ExternalWatch.kt`, `android/core/hub/src/main/kotlin/persona/core/hub/HttpAssistantManagement.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/watches/AssistantWatchesModel.kt`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/watches/AssistantWatchesScreen.kt`, `android/feature/assistant/src/test/kotlin/persona/feature/assistant/watches/AssistantWatchesTest.kt`, `harmony/entry/src/main/ets/core/AssistantWatches.ts`, `harmony/entry/src/main/ets/models/AssistantWatchesModel.ets`, `harmony/entry/src/main/ets/components/AssistantWatchesPage.ets`, `harmony/tests/wave31a-watching-for-you.test.mjs`

### file-archive-preview

**Title:** Read-only archive directory tree and single-entry preview (`file_archive`) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Gate archive inspection on the hub `file_archive` capability (`GET /api/v1/machines/{mid}/file/archive` and `/file/archive/entry`); fall back to whole-archive download when `file_archive` is absent or the node returns `409 node_outdated`.
   - Display a collapsible directory tree (name, size, modified time, symlink/encrypted indicators) and let users preview an individual entry with existing viewers or download either one entry or the whole archive.
   - Never expose raw internal RPC names or error codes in user-facing copy; ship localized strings in `en`, `zh-Hans` and `ja`.
2. **Impact**: Without native archive browsing, mobile clients show an archive icon with whole-file download only, requiring users to download the entire archive to inspect its contents.
3. **Rollout**: No setting. Capability-gated via `file_archive` in hub `hello` and node capabilities; older hubs and nodes keep the existing download-only behavior.
4. **Client status**:
   - **Server** (`shipped`): Node RPCs `file.archive_list` and `file.archive_entry` plus hub routes `GET /api/v1/machines/{mid}/file/archive` and `/file/archive/entry`, gated by `file_archive` with traversal/symlink/bomb/encryption guards.
   - **Web** (`shipped`): Lazy-loaded `ArchiveView` in session file preview and machine file browser with collapsible virtualized tree, single-entry preview/download, and whole-archive fallback.
   - **iOS** (`shipped`): `ArchivePreview.swift`, `ArchiveFileView.swift`, and `FileViewer.swift` gate archive browsing on `file_archive`, render the collapsible directory tree off the main actor with encrypted/symlink/too-large markers and search filter, open individual entries in existing previewers with single-entry and whole-archive download/share, localize plain-language errors in en/zh-Hans/ja, and fall back to download-only on older hubs/nodes.
   - **Android** (`shipped`): `ArchivePreview.kt`, `ArchiveView.kt`, `ArchiveEntryView.kt`, `FilesState.kt`, `FilesScreen.kt`, and `HubSessionFiles.kt` gate archive browsing on `file_archive`, build and filter the collapsible directory tree off the main thread with encrypted/symlink/too-large badges, open single entries in existing viewers with single-entry and whole-archive download/share and temp-cache cleanup, map errors into plain en/zh-Hans/ja copy, and fall back to whole-archive download on older hubs or `409 node_outdated` (#24132).
   - **Harmony** (`shipped`): `ArchivePreviewView` (backed by `FileArchive.ts`, `SessionWorkspace`, `SessionTools`, and `RemoteDocumentPage`) renders a filterable collapsible directory tree, single-entry preview (`RichFileContentView` / `previewDocument`) and download, plain-language localized errors, and whole-archive download fallback when `file_archive` is absent or the node returns `409 node_outdated` (#24113).
5. **Exit bar**: All clients render an archive directory tree and preview/download individual entries against the `file_archive` hub routes with download-only fallback on older hubs/nodes.
6. **Evidence**:
   - Issues: [#23801](https://github.com/nwverse/persona/issues/23801), [#24113](https://github.com/nwverse/persona/issues/24113), [#24132](https://github.com/nwverse/persona/issues/24132)
   - Paths: `server/internal/proto/archive.go`, `server/internal/proto/features_file_archive.go`, `server/internal/nodeproto/file_archive.go`, `server/internal/node/file_archive.go`, `server/internal/hub/archive.go`, `web/src/views/session/files/archive.ts`, `web/src/views/session/files/ArchiveView.tsx`, `apple/Persona/Views/Chat/ArchivePreview.swift`, `apple/Persona/Views/Chat/ArchiveFileView.swift`, `apple/Persona/Views/Chat/FileViewer.swift`, `apple/PersonaTests/ArchivePreviewTests.swift`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/SessionFiles.kt`, `android/core/hub/src/main/kotlin/persona/core/hub/HubSessionFiles.kt`, `android/app/src/main/java/persona/android/di/GroupTranslation.kt`, `android/app/src/main/java/persona/android/di/MergedServices.kt`, `android/feature/files/src/main/kotlin/persona/feature/files/ArchivePreview.kt`, `android/feature/files/src/main/kotlin/persona/feature/files/ArchiveView.kt`, `android/feature/files/src/main/kotlin/persona/feature/files/ArchiveEntryView.kt`, `android/feature/files/src/test/kotlin/persona/feature/files/ArchivePreviewTest.kt`, `android/feature/files/src/test/kotlin/persona/feature/files/ArchiveViewUiTest.kt`, `harmony/entry/src/main/ets/core/FileArchive.ts`, `harmony/entry/src/main/ets/components/ArchivePreviewView.ets`, `harmony/entry/src/main/ets/components/RemoteDocumentPage.ets`, `harmony/entry/src/main/ets/components/SessionTools.ets`, `harmony/entry/src/main/ets/models/SessionWorkspace.ets`, `harmony/tests/archive-preview.test.mjs`, `docs/protocol/protocol.md`, `docs/web/web.md`, `docs/apple/ios.md`

### home-terminal-space

**Title:** Terminal page and My terminals (each computer's home space) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer a Terminal entry where the hub has `pane_home_space` that opens a shell in the computer's home space (`POST /api/v1/machines/{mid}/panes` with `home` and `reuse`) and comes back to the last one.
   - Read the home space from the pane listing (`role` home, `abilities.home_space`), show it as My terminals and never by the node's own label, and list only its plain shells.
   - Say an older hub, an older node (409 `node_outdated`), an offline computer and one without a terminal app plainly instead of moving to another computer.
   - Rename and close My terminals' tabs where the host does them (`abilities.rename`, `abilities.close_tab`; `tabs/rename`, `tabs/close`), ask before closing a tab where something other than a plain shell runs, and never ask for a new shell after a close.
   - Offer saved commands on the page with every pointer, a shell's defaults until the user edits them, a pick typing the command without Return.
   - Offer Put in terminal on a chat reply's shell code blocks (full devices, a computer that keeps My terminals) that types the command into a shell of My terminals without Enter, an Agent's chat in a new tab in the Agent's folder (`cwd`).
2. **Impact**: People who want a shell on their own computer from a phone or another device have to pick a workspace of an Agent's repository first; the home space gives them their own shells, kept apart from Agents.
3. **Rollout**: Additive hub feature `pane_home_space` and node capability; a hub or node without it keeps today's terminals, and clients offer no entry or say what to update.
4. **Client status**:
   - **Server** (`shipped`): The node's `panes.home` (the home space labelled `Persona ~/`), the listing's role and ability, sessions' `space_role`, the catalog's space role, and the hub's `home` request (#24420).
   - **Web** (`shipped`): `/shell` (`ShellPage.tsx`, `home-terminal.ts`): the sidebar row, Mod+Alt+`, ⌘K places and commands, the computer switcher, the My terminals strip, a phone bottom bar, and the sidebar shell listing's My terminals group (#24421); each tab's menu renames and closes it, and saved commands with a shell's defaults (browser-local) sit in the header or key bar (`ShellTabs.tsx`, `home-tabs.ts`, #24422); Put in terminal on chats' shell code blocks (`PutInTerminal.tsx`, `put-in-terminal.ts`, #24423).
   - **iOS** (`shipped`): Native Terminal entry and My terminals UI (`HomeTerminal.swift`, `HomeTerminalView.swift`, `MyTerminalsStrip`, `TerminalsView.swift`, `NodeActions.swift`, #25055, Refs #24425): `pane_home_space` / `abilities.home_space`-gated entries in Sidebar, More tab, Agents menu, and Machine detail; reopen-by-default via `HomeTerminalRecents` (`reuse: true`) and `+` new shell (`reuse: false`); localized My terminals workspace/session naming and dedicated strip while keeping ordinary `~` workspaces intact; clear localized status for older hubs/nodes, offline computers, and unsupported engines.
   - **Android** (`gap`): No Terminal page or My terminals yet; the native follow-up is #24425.
   - **Harmony** (`shipped`): `HomeTerminal.ts`, `HomeTerminalPage.ets`, `TerminalsSheet.ets`, `SpacesSheet.ets`, `DevicePage.ets`, and `Index.ets` (#25611, Refs #24425) gate Terminal entry on `pane_home_space` / `abilities.home_space === true`, reopen/create home shells (`POST /api/v1/machines/{mid}/panes`), localize My terminals labels, handle tab rename/close with plain-shell checks and saved commands, put chat shell code blocks into terminal, and report `409 node_outdated`, offline, and missing-engine errors cleanly.
5. **Exit bar**: Every client opens and comes back to a shell in the home space against the hub's `pane_home_space`, shows it as My terminals, and handles an older hub or node without asking it for a shell.
6. **Evidence**:
   - Issues: [#24419](https://github.com/nwverse/persona/issues/24419), [#24420](https://github.com/nwverse/persona/issues/24420), [#24421](https://github.com/nwverse/persona/issues/24421), [#24422](https://github.com/nwverse/persona/issues/24422), [#24423](https://github.com/nwverse/persona/issues/24423), [#24425](https://github.com/nwverse/persona/issues/24425)
   - Paths: `web/src/lib/home-terminal.ts`, `web/src/lib/home-tabs.ts`, `web/src/views/terminal/ShellPage.tsx`, `web/src/views/terminal/ShellTabs.tsx`, `web/e2e/home-terminal.mjs`, `web/e2e/shell-tabs.mjs`, `scripts/mock/home_terminal_mock.py`, `web/src/lib/put-in-terminal.ts`, `web/src/views/chat/PutInTerminal.tsx`, `web/e2e/put-in-terminal.mjs`, `scripts/mock/put_in_terminal_mock.py`, `apple/Persona/App/HomeTerminal.swift`, `apple/Persona/Views/Chats/HomeTerminalView.swift`, `apple/Persona/Views/Chats/TerminalsView.swift`, `apple/Persona/Views/Chats/NodeActions.swift`, `apple/PersonaTests/HomeTerminalTests.swift`, `harmony/entry/src/main/ets/core/HomeTerminal.ts`, `harmony/entry/src/main/ets/components/HomeTerminalPage.ets`, `harmony/entry/src/main/ets/components/TerminalsSheet.ets`, `docs/integrations/terminal.md`, `docs/web/web.md`

### withdrawn-messages

**Title:** Messages Claude Code took back before answering them · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Decode `withdrawn` on transcript items and never draw a withdrawn message as a sent message or let it start a turn or an awaiting-reply state.
   - Settle the send's pending bubble and feedback by its `client_msg_id`, and put the words, pictures and attachments back into the composer of the device that sent it, once, while it is the newest message of the owner's.
   - Do not recall a withdrawn prompt with edit-last-message.
2. **Impact**: A message interrupted before Claude Code answered stays as a sent bubble with "Thinking", and its words are only in the terminal's input box; sending again could glue them to the new message.
3. **Rollout**: Additive item field from the node; older clients keep drawing the message as sent, as before. No setting.
4. **Client status**:
   - **Server** (`shipped`): The node judges a withdrawn turn from the transcript and the terminal together, marks the items `withdrawn`, closes the turn, keeps the send as `withdrawn`, and empties Claude's input box before the next send when it still holds exactly those words.
   - **Web** (`shipped`): `lib/turns.ts` leaves withdrawn items out of the chat; `lib/own-sends.ts` and `views/chat/queue-restore.ts` put a tab's own withdrawn message back into its composer.
   - **iOS** (`shipped`): `ChatStore.buildRows` leaves withdrawn items out; `WithdrawnMessages.swift` puts the device's own withdrawn message back into its composer.
   - **Android** (`shipped`): `Item.withdrawn` decoding, `WithdrawnMessages.kt`, `ChatLines.kt`, `OutboxMessageSender.kt`, `MessageSendReceiptState.kt`, `Rewind.kt`, and `WithdrawnMessagesController.kt` (#24370) keep withdrawn items in the store while hiding withdrawn text and sibling `#` image items from rendered lines/Thinking/header Working state, settle pending outbox/send receipts by `client_msg_id`, restore the sending device's newest withdrawn text/images/attachments/contexts once without overwriting new typing, and skip withdrawn prompts in edit-last/rewind.
   - **Harmony** (`shipped`): `WithdrawnMessages.ts`, `ClientModel.ets`, `SessionRevision.ets`, and `Conversation.ets` (#25609) filter `withdrawn: true` items from transcript rows and awaiting-reply state, settle pending outbox/feedback `client_msg_id`, restore clean user text, multi-image attachments, and `sourceContext` once on the sending device, and exclude withdrawn prompts from edit-last/rewind recall.
5. **Exit bar**: On every client, a message Claude Code took back is not drawn as sent, the sending device gets the words back once, and no client shows the turn as working.
6. **Evidence**:
   - Issues: [#24231](https://github.com/nwverse/persona/issues/24231), [#24370](https://github.com/nwverse/persona/issues/24370)
   - Paths: `server/internal/node/withdrawn.go`, `server/internal/transcript/withdrawn.go`, `web/src/lib/own-sends.ts`, `apple/Persona/App/WithdrawnMessages.swift`, `android/core/domain/src/main/kotlin/persona/core/domain/WithdrawnMessages.kt`, `android/feature/chat/src/main/kotlin/persona/feature/chat/WithdrawnMessagesController.kt`, `harmony/entry/src/main/ets/core/WithdrawnMessages.ts`, `harmony/entry/src/main/ets/models/ClientModel.ets`, `harmony/entry/src/main/ets/components/Conversation.ets`

### card-reply-plan-b

**Title:** A card's answer drawn as a quiet line under its card · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Draw a message ending in the hub's strict `<persona-action>` tag as one quiet line right under the card it answers, or as a one-line receipt elsewhere, instead of a full user bubble.
   - Open either on tap to the whole reply text and the form's values; scroll back to the card when it is loaded; keep the bubble for outbox states.
2. **Impact**: A card's answer repeats what the card already shows as a tall user bubble, so short card exchanges fill the screen.
3. **Rollout**: Presentation only; the hub, the message text, the model's context and chat search are unchanged. Clients without it keep the bubble with "From a card".
4. **Client status**:
   - **Server** (`n/a`): No change; the hub keeps writing the card's answer with its trailing `<persona-action>` tag.
   - **Web** (`shipped`): `lib/card-reply-place.ts` places each answer against its card; `views/chat/CardReplyNote.tsx` draws the line or the receipt.
   - **iOS** (`shipped`): `CardReplyPlace.swift` places each answer against its card; `CardReplyNote.swift` and `UserBubble` draw the quiet line or one-line receipt.
   - **Android** (`shipped`): `CardReplyNote.kt` places and draws the answer the same way on Glass, Brief and Board.
   - **Harmony** (`shipped`): `CardReplyPlace.ts`, `CardReplyNote.ets`, `ClientModel.ets`, and `Conversation.ets` (#25609) extract trailing `<persona-action>` replies, render immediate-preceding-line replies as quiet notes under feed cards or inline `<persona-view>` cards and one-line receipts elsewhere with tap-to-open and jump-to-card, while preserving bubbles for outbox/failed/editing/media items.
5. **Exit bar**: Every client draws a card's answer as one line under its card or a one-line receipt, keeps outbox states and attachments, and leaves ordinary messages unchanged.
6. **Evidence**:
   - Issues: [#24844](https://github.com/nwverse/persona/issues/24844), [#24998](https://github.com/nwverse/persona/issues/24998)
   - Paths: `web/src/lib/card-reply-place.ts`, `web/src/views/chat/CardReplyNote.tsx`, `apple/Persona/Views/Chat/CardReplyPlace.swift`, `apple/Persona/Views/Chat/CardReplyNote.swift`, `android/feature/chat/src/main/kotlin/persona/feature/chat/CardReplyNote.kt`, `harmony/entry/src/main/ets/core/CardReplyPlace.ts`, `harmony/entry/src/main/ets/components/CardReplyNote.ets`, `docs/assistant/assistant-views.md`

### sent-quote-bar

**Title:** A sent message's leading quote drawn as a compact bar over the typed words · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Split a sent message's leading `> ` blocks from the words typed under them and draw each as a compact bar at the top of the bubble that opens to the whole passage on tap.
   - Show the typed words in full under the bar; the bubble's fold counts only them. A message of only a quote shows the bar alone; ordinary messages are unchanged.
2. **Impact**: A long quote drawn as raw `> ` lines folds the whole bubble and pushes the short reply the user typed behind "Show more".
3. **Rollout**: Presentation only; the hub, the message text and the model's context are unchanged. Copy, Quote and Edit keep the whole message.
4. **Client status**:
   - **Server** (`n/a`): No change; the message keeps its leading `> ` blocks as sent.
   - **Web** (`shipped`): `lib/drafts.ts` `splitQuotes` splits the blocks; `views/chat/Quote.tsx` `QuoteBlock` draws the card.
   - **iOS** (`shipped`): `MessageComments.split` splits the blocks; `QuoteViews.swift` draws them at the top of the bubble.
   - **Android** (`shipped`): `SentQuotes.kt` splits the blocks and draws the bar in `MergedUserBubble` on Glass, Brief and Board.
   - **Harmony** (`shipped`): `SentQuotes.ts`, `QuoteBarView.ets`, and `Conversation.ets` (#25609) split leading `> ` quote blocks into collapsible top bars (caching per message and resetting expansion across `messageId` reuse), count only typed words for `BubbleFold`, and render quote-only sends without an empty prose bubble.
5. **Exit bar**: Every client draws a sent message's leading quote as a compact bar that opens in place and shows the typed words in full under it.
6. **Evidence**:
   - Issues: [#24874](https://github.com/nwverse/persona/issues/24874)
   - Paths: `web/src/lib/drafts.ts`, `web/src/views/chat/Quote.tsx`, `apple/Persona/Views/Chat/MessageComments.swift`, `android/feature/chat/src/main/kotlin/persona/feature/chat/SentQuotes.kt`, `harmony/entry/src/main/ets/core/SentQuotes.ts`, `harmony/entry/src/main/ets/components/QuoteBarView.ets`

### machine-remove

**Title:** Remove paired computers from full devices (`machine_remove`) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Gate the destructive Remove computer entry on hello feature `machine_remove` and `kind != "hub"`.
   - Require destructive confirmation, call `DELETE /api/v1/machines/{id}`, surface inline refusals or restart-required notices, refresh the computer list, and clear stale selections.
2. **Impact**: People on mobile devices cannot remove paired computers without opening the Web admin console.
3. **Rollout**: Additive hub feature `machine_remove` sharing `Hub.removeMachine` with `DELETE /api/v1/admin/machines/{id}`; older hubs omit the feature and clients keep the entry hidden.
4. **Client status**:
   - **Server** (`shipped`): Exposes full-device `DELETE /api/v1/machines/{id}` (`machine_remove`), sharing `Hub.removeMachine` with `DELETE /api/v1/admin/machines/{id}`.
   - **Web** (`shipped`): Admin console removes computers via `DELETE /api/v1/admin/machines/{id}` (`web/src/admin/pages/Machines.tsx`).
   - **iOS** (`shipped`): `RemovalRules.machine`, `AppModel.removeMachine`, and `MachineRemoveSection` remove paired computers from `MachineDetailView` behind `machine_remove` and `kind != "hub"`, with destructive confirmation, `409 link_switch_in_progress` localized errors, and restart-required notices.
   - **Android** (`shipped`): `MachineManagement.remove`, `MachineActionsViewModel.remove`, and `RemoveMachineDialog` remove paired computers across Glass, Brief, and Board with feature and `kind != "hub"` gating.
   - **Harmony** (`shipped`): `RemovalRules.ts`, `RemovalActions.ets`, `MachineDirectory.ets`, `DevicePage.ets`, `HubRepository.ets`, and `Index.ets` (#25611) gate Remove computer on `machine_remove` and `kind != "hub"`, require destructive confirmation, call `DELETE /api/v1/machines/{id}`, surface localized hub refusals and restart-required notices, and clear stale machine selections.
5. **Exit bar**: Every full client offers Remove computer when `machine_remove` is advertised, requires destructive confirmation, surfaces localized hub refusals, and refreshes its computer list immediately.
6. **Evidence**:
   - Issues: [#15257](https://github.com/nwverse/persona/issues/15257), [#24997](https://github.com/nwverse/persona/issues/24997)
   - Paths: `server/internal/hub/machine_remove.go`, `apple/Shared/Removal.swift`, `apple/Persona/Views/Machines/MachineRemovalView.swift`, `apple/Persona/Views/Machines/MachineDetailView.swift`, `android/feature/machines/src/main/kotlin/persona/feature/machines/MachineManagementSections.kt`, `android/feature/machines/src/main/kotlin/persona/feature/machines/MachineActions.kt`, `harmony/entry/src/main/ets/core/RemovalRules.ts`, `harmony/entry/src/main/ets/components/RemovalActions.ets`, `docs/protocol/protocol.md`

### assistant-conversation-delete

**Title:** Permanent deletion of non-main assistant conversations (`assistant_conversation_delete`) · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Gate permanent Delete on hello feature `assistant_conversation_delete`, hiding it on the main conversation, built-in background supervisor, and busy/working/queued conversations.
   - Filter `deleted: true` tombstones from active and archived lists, call `DELETE /api/v1/assistant/conversations/{id}` with `machine_id`, accept idempotent `conversation_deleted`, and switch back to main if the open chat is deleted.
2. **Impact**: People on mobile devices can only archive obsolete assistant conversations instead of permanently removing them.
3. **Rollout**: Gated on hub feature `assistant_conversation_delete`; hubs without it keep Delete hidden, and server tombstones retain linked tasks, agents, knowledge, and computer transcripts.
4. **Client status**:
   - **Server** (`shipped`): `DELETE /api/v1/assistant/conversations/{id}` (`assistant_conversation_delete`) writes manager-owned tombstones and guards main, background supervisor, direction leads, and busy chats.
   - **Web** (`shipped`): `conversationDeleteAllowed` and `DeleteConversationDialog` permanently delete eligible chats from the sidebar and archived lists (`web/src/lib/conversation-delete.ts`).
   - **iOS** (`shipped`): `RemovalRules.conversation`, `AppModel.deleteAssistantConversation`, and `ConversationDeleteView` permanently delete eligible chats from the Assistant sidebar, conversation menus, and Archived sheet while dropping `deleted: true` tombstones and falling back to routed main.
   - **Android** (`shipped`): `HttpAssistantManagement.deleteConversation`, `ConversationDelete.kt`, and `ConversationHistory.kt` delete eligible open and archived chats across Glass, Brief, and Board while protecting main, background supervisor, and busy chats.
   - **Harmony** (`shipped`): `RemovalRules.ts`, `RemovalActions.ets`, `AssistantDetailPage.ets`, `ArchivedConversationsSheet.ets`, `HubRepository.ets`, `ClientModel.ets`, and `Index.ets` (#25611) gate permanent Delete on `assistant_conversation_delete`, guard main, `background_supervisor`, `leaders`, and busy states, drop `deleted: true` tombstones across active and archived lists, call `DELETE /api/v1/assistant/conversations/{id}`, and switch safely back to main when the open chat is deleted.
5. **Exit bar**: Every client deletes eligible non-main and archived assistant chats behind `assistant_conversation_delete`, drops `deleted: true` tombstones everywhere, and switches safely back to main when the open chat is deleted.
6. **Evidence**:
   - Issues: [#6172](https://github.com/nwverse/persona/issues/6172), [#15257](https://github.com/nwverse/persona/issues/15257), [#24997](https://github.com/nwverse/persona/issues/24997)
   - Paths: `server/internal/assistant/conversation_delete.go`, `web/src/lib/conversation-delete.ts`, `apple/Shared/Removal.swift`, `apple/Persona/Views/Assistant/ConversationDeleteView.swift`, `apple/Persona/Views/Assistant/AssistantSidebar.swift`, `apple/Persona/Views/Assistant/AssistantTopBar.swift`, `apple/Persona/Views/Assistant/ArchivedConversationsView.swift`, `android/feature/assistant/src/main/kotlin/persona/feature/assistant/ConversationDelete.kt`, `harmony/entry/src/main/ets/core/RemovalRules.ts`, `harmony/entry/src/main/ets/components/RemovalActions.ets`, `harmony/entry/src/main/ets/components/ArchivedConversationsSheet.ets`, `docs/protocol/protocol.md`

### extension-hosted-connectors

**Title:** Extension-hosted connectors listed once, and the phone settings link from extension actions · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read the optional `extension_id` on `GET /api/v1/connectors` and list a connector it names under that extension instead of as a row of its own.
   - Accept exactly `persona://settings/connectors/phone` as an extension action's `open_url` and open the phone's own settings there, or say where it is on a client without that page.
2. **Impact**: An extension whose connector has a different id appears once in the integrations list, and an extension page can send the user straight to the phone's own settings.
3. **Rollout**: Additive optional field omitted for built-in connectors and by older hubs; the link is matched exactly by the hub and clients without support ignore it as an unknown URL.
4. **Client status**:
   - **Server** (`shipped`): `extmgr/connectors_list.go` reports `extension_id` (runtime owner, else installation identity); `extmgr/extension_ui.go` allows exactly `extension.PhoneSettingsURL`.
   - **Web** (`shipped`): The integrations list already groups connectors by the hub projection's owner; `NativeExtensionUI.tsx`, `extension-ui.ts` and `extension-ui-app-stream.ts` accept the exact phone settings link and show a localized note to open it on the Android phone.
   - **iOS** (`shipped`): Integrations uses the hub projection when available. Legacy lists group connectors under installed extensions by `extension_id` with a connector-ID fallback, and extension actions open This iPhone or This iPad settings for the exact phone link.
   - **Android** (`shipped`): `HubConnector.extensionId` decodes `extension_id`; `IntegrationsState.kt` groups a connector under the extension it names (id and `contributes` fallback); `ExtensionUiScreen.kt` and `NativeExtensionStreamPage.kt` open Settings › Connectors › This Phone for the exact `persona://settings/connectors/phone` (`ExtensionViewText.isPhoneSettings`).
   - **Harmony** (`shipped`): `IntegrationsV2.ts`, `IntegrationsV2Page.ets`, `ExtensionLinks.ts`, `ExtensionUI.ets`, `ExtensionPage.ets`, and `Index.ets` (#25611) group connectors under installed extensions by `extension_id` (with `contributes.connectors` fallback and deduplicated counts), and route exact `persona://settings/connectors/phone` extension `open_url` actions to HarmonyOS phone settings.
5. **Exit bar**: Every client that lists connectors from `GET /api/v1/connectors` groups them by `extension_id`, and the Android app opens its phone settings page for the exact link.
6. **Evidence**:
   - Issues: [#24928](https://github.com/nwverse/persona/issues/24928), [#25439](https://github.com/nwverse/persona/issues/25439), [#28917](https://github.com/nwverse/persona/issues/28917)
   - Paths: `server/internal/extmgr/connectors_list.go`, `server/internal/extmgr/extension_ui.go`, `server/internal/extension/ui.go`, `web/src/lib/extension-ui.ts`, `web/src/views/settings/NativeExtensionUI.tsx`, `apple/Persona/Views/Settings/ConnectorsViews.swift`, `apple/Persona/Views/Settings/ExtensionsViews.swift`, `apple/Persona/Views/Settings/ExtensionUIModel.swift`, `apple/Persona/Views/Settings/ExtensionComponents.swift`, `apple/Persona/App/ExtensionSystemPresentation.swift`, `apple/Packages/PersonaIntegrations/Sources/PersonaIntegrations/IntegrationsClient.swift`, `harmony/entry/src/main/ets/core/IntegrationsV2.ts`, `harmony/entry/src/main/ets/components/IntegrationsV2Page.ets`, `harmony/entry/src/main/ets/core/ExtensionLinks.ts`, `android/feature/settings/src/main/kotlin/persona/feature/settings/IntegrationsState.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/ExtensionUiScreen.kt`, `docs/extensions/extensions.md`

### machine-op-guard-switch

**Title:** Per-machine switch for the 1Password CLI guard · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Show the switch per computer from `GET /api/v1/machines/{mid}/op-guard` and change it with `PUT {"on"}`, on by default, with the risk of turning it off in its footer.
   - Hide the switch when the hub answers 404 (a hub older than the route).
2. **Impact**: An owner at their desk can let Agents run the 1Password CLI and approve it themselves, while unattended computers keep the guard.
3. **Rollout**: Additive route and node.configure field; a hub or node that never says keeps the guard on, and the assistant can already change it through `persona_settings` with a phone card.
4. **Client status**:
   - **Server** (`shipped`): `devices/op_guard.go` keeps the switch and sends `node.configure op_guard`; `node/secgate/op_guard.go` applies it to the environment, the PATH shim and the PreToolUse gate; `hub/httpauth/self_settings_opguard.go` adds `agents.op_guard`.
   - **Web** (`gap`): No settings row yet; the switch is reachable through the API and the assistant's `persona_settings`.
   - **iOS** (`gap`): No settings row yet; the switch is reachable through the API and the assistant's `persona_settings`.
   - **Android** (`gap`): No settings row yet; the switch is reachable through the API and the assistant's `persona_settings`.
   - **Harmony** (`gap`): No settings row yet; the switch is reachable through the API and the assistant's `persona_settings`.
5. **Exit bar**: Every client with machine settings shows the switch for each computer, reads and writes the route, and hides it on a hub without the route.
6. **Evidence**:
   - Issues: [#25340](https://github.com/nwverse/persona/issues/25340)
   - Paths: `server/internal/devices/op_guard.go`, `server/internal/node/secgate/op_guard.go`, `server/internal/hub/httpauth/self_settings_opguard.go`, `docs/extensions/secret-providers.md`

### model-names-and-reply-model

**Title:** Friendly model names, the answering model on each reply, and switches that are no message · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Name models through the shared formatter checked against `spec/fixtures/model-names`; the composer button and lists name the model picked, never the gateway's echo.
   - Under each reply, name the model that answered; its exact reported id and a copy button one tap away; say plainly when it is not the model picked.
   - Compare each reply with its own optional `turn_model` before using the session request or switch history. A dedicated supervision turn leaves the next message’s pick intact.
   - Draw a `model_switch` notice as "Switched to ..." on the next reply instead of a user message; keep the thinking effort across a switch where the model takes it.
2. **Impact**: People choose and read models by name, see which model actually answered, and never see a switch as a message they did not type.
3. **Rollout**: The new `model_switch` notice field is optional; older clients show it as a notice, and newer clients keep drawing an older hub's `/model` user message as before.
4. **Client status**:
   - **Server** (`shipped`): `server/internal/modelname` names models for share pages; the transcript parser turns a newer Claude Code's `/model` system line into one `model_switch` notice.
   - **Web** (`shipped`): Composer button, picker rows, reply model label and detail, mismatch note, switch marker, kept effort, one context format and Session info's model chain.
   - **iOS** (`shipped`): Shared `ModelNames` formatter pinned to `spec/fixtures/model-names/names.json`, picked-model composer pill and picker rows, reply answering-model label with detail copy sheet and mismatch warning, `model_switch` marker on the next reply, preserved compatible effort, and Session info model chain (#31884).
   - **Android** (`gap`): Tracked in #26575.
   - **Harmony** (`shipped`): The composer names the pick and each reply names the answering model, including switches and fallbacks (#26576, #31228). Node tests cover attribution. The emulator suite verified catalog discovery, handoff confirmation and refusal, then a successful pick. `ohosTest` against live `mock_hub.py` on the API 26 Mate 90 Pro emulator (#37339) passed 2/2 (`VISUAL_PASS`).
5. **Exit bar**: Every client passes the shared model-names fixture, names the picked model on its composer, labels each reply with the model that answered (loud when it differs from the pick), and draws a switch as a marker on the next reply.
6. **Evidence**:
   - Issues: [#26534](https://github.com/nwverse/persona/issues/26534), [#26575](https://github.com/nwverse/persona/issues/26575), [#26576](https://github.com/nwverse/persona/issues/26576), [#31884](https://github.com/nwverse/persona/issues/31884), [#31228](https://github.com/nwverse/persona/issues/31228), [#37339](https://github.com/nwverse/persona/issues/37339), [#40370](https://github.com/nwverse/persona/issues/40370)
   - Paths: `apple/Shared/ModelNames.swift`, `apple/Persona/Views/Chat/SessionModes.swift`, `apple/Persona/Views/Chat/ModelChange.swift`, `apple/Persona/Views/Chat/ReplyModelViews.swift`, `apple/Persona/Views/Chat/ChatView.swift`, `apple/Persona/Views/Chat/ReplyUsage.swift`, `apple/PersonaTests/ModelNamesFixtureTests.swift`, `apple/PersonaTests/ReplyModelTests.swift`, `apple/PersonaUITests/ReplyModelUITests.swift`, `harmony/entry/src/main/ets/core/ModelDisplay.ts`, `harmony/entry/src/main/ets/core/ReplyModels.ts`, `harmony/entry/src/main/ets/components/ReplyModelLabel.ets`, `harmony/entry/src/main/ets/components/AssistantModelSheet.ets`, `harmony/entry/src/main/ets/components/ComposerModelLabel.ets`, `harmony/entry/src/main/ets/models/AssistantModelSwitch.ets`, `harmony/entry/src/main/ets/models/ManagementModel.ets`, `harmony/entry/src/ohosTest/ets/test/ModelCatalogSwitchAllE2E.test.ets`, `harmony/tests/wave85-model-catalog-override-switchall-e2e.test.mjs`, `harmony/tests/reply-model.test.mjs`, `spec/fixtures/model-names/names.json`, `server/internal/modelname/modelname.go`, `server/internal/transcript/user_text.go`, `server/internal/devices/sharing.go`, `web/src/lib/model-display.ts`, `web/src/views/chat/ReplyModel.tsx`, `docs/assistant/model-config.md`

### model-inheritance-catalog

**Title:** Read-only model inheritance and reset previews · **Priority:** `P2` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Use `layout_version` from the selected Manager to identify the inheritance catalog.
   - Share model roots, override counts and reset previews through the generated contract.
   - Keep the six legacy slots, detail redirects and platform grouping compatible.
2. **Impact**: Model Settings can explain what a use follows and preview its reset from the same Manager-owned facts on each client.
3. **Rollout**: Clients that request the inheritance view can use version 1. An older Manager omits the version.
4. **Client status**:
   - **Server** (`shipped`): Projects the opt-in catalog and purpose detail from saved settings and capability snapshots.
   - **Web** (`shipped`): Optional types and legacy-selector fixtures for the read contract.
   - **iOS** (`shipped`): PersonaWire types and compatibility fixtures for the existing decoder and Settings grouping.
   - **Android** (`shipped`): Generated contract and compatibility fixtures for the existing decoder and Settings grouping.
   - **Harmony** (`shipped`): Settings shows each purpose’s inheritance, reset target and compatibility from the versioned catalog. Shared fixtures cover reset previews; ModelCatalogSwitchAllE2E checks the live catalog (#38660).
5. **Exit bar**: The shared fixture reads through the legacy selectors and the generated types preserve verified, incompatible and unknown reset targets.
6. **Evidence**:
   - Issues: [#29747](https://github.com/nwverse/persona/issues/29747), [#29753](https://github.com/nwverse/persona/issues/29753), [#35412](https://github.com/nwverse/persona/issues/35412), [#37339](https://github.com/nwverse/persona/issues/37339)
   - Paths: `schema/wire/model-inheritance.schema.json`, `spec/fixtures/model-inheritance/catalogs.json`, `harmony/entry/src/main/ets/core/ModelSwitchAll.ts`, `harmony/entry/src/main/ets/models/ModelSwitchAllModel.ets`, `harmony/entry/src/main/ets/models/ManagementModel.ets`, `harmony/entry/src/main/ets/components/SettingsPage.ets`, `harmony/entry/src/main/ets/components/AssistantModelSheet.ets`, `harmony/entry/src/ohosTest/ets/test/ModelCatalogSwitchAllE2E.test.ets`, `harmony/tests/wave61-models-switch-all-quota.test.mjs`, `docs/assistant/model-config.md`, `harmony/entry/src/main/ets/components/PhoneAgentSettingsPage.ets`, `harmony/tests/wave108-settings.mjs`

### model-override-reset-restore

**Title:** Atomic model override reset and undo · **Priority:** `P2` · **Kind:** `api-migration`

1. **Client changes** (`api-migration`):
   - Read `override_writes` from the selected Manager's inheritance catalog before opening reset or undo.
   - Submit the catalog revision with a reset and return the opaque receipt to the same Manager for undo.
   - Render planned, applied and skipped uses with the counts returned by the Manager.
2. **Impact**: People can review a reset, keep overrides needed for compatibility, and undo a committed reset from Settings.
3. **Rollout**: The selected Manager advertises both write routes only with a supporting Hub. The existing editors work with older peers.
4. **Client status**:
   - **Server** (`shipped`): Plans parent first and applies or restores the accepted records in one transaction.
   - **Web** (`gap`): The generated contract is available. Settings interaction follows in #29755.
   - **iOS** (`shipped`): Generated PersonaWire contract for the new commands.
   - **Android** (`shipped`): Generated Kotlin contract for the new commands.
   - **Harmony** (`shipped`): Settings previews and commits an atomic reset at the reviewed revision and keeps Undo bound to the same manager. ModelCatalogSwitchAllE2E covers live override edits and Switch All undo (#38660).
5. **Exit bar**: A real Postgres run covers an interrupted transaction, concurrent revisions, compatibility skips and a Manager-bound undo.
6. **Evidence**:
   - Issues: [#29747](https://github.com/nwverse/persona/issues/29747), [#29754](https://github.com/nwverse/persona/issues/29754), [#29755](https://github.com/nwverse/persona/issues/29755), [#35412](https://github.com/nwverse/persona/issues/35412), [#37339](https://github.com/nwverse/persona/issues/37339)
   - Paths: `schema/wire/model-inheritance.schema.json`, `spec/fixtures/model-inheritance/commands.json`, `harmony/entry/src/main/ets/models/ManagementModel.ets`, `harmony/entry/src/main/ets/models/ModelSwitchAllModel.ets`, `harmony/entry/src/main/ets/components/PhoneAgentSettingsPage.ets`, `harmony/entry/src/main/ets/components/AssistantModelSheet.ets`, `harmony/entry/src/ohosTest/ets/test/ModelCatalogSwitchAllE2E.test.ets`, `docs/assistant/model-config.md`, `harmony/entry/src/main/ets/core/ModelSwitchAll.ts`, `harmony/tests/wave108-settings.mjs`

### model-switch-all

**Title:** Switch all models, defaults only, with one Undo · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Read `switch_all` from the selected Manager's inheritance catalog before offering Switch all models.
   - Preview with `dry_run`, show each change and skipped row, then apply with the same catalog revision.
   - Keep "Make all current conversations follow the defaults" a separate, off-by-default choice.
   - Return the opaque receipt to the override restore route for Undo.
   - List a pinned direction lead (`pinned_direction`) as skipped; pins are set through `/api/v1/model-config/direction-pins`.
   - Say each source's health (`health_note`) and remaining quota (`quota_left_percent`) where it is chosen.
   - List the preview's conversations that will follow, folded, with their role, model, `source`, `picked_at` and whether the next turn changes launcher (`launcher_change`) or hands off to another kind of agent (`other_engine`).
   - Offer `assistant.follow_defaults_across_agents` beside follow_defaults as a setting saved at once (`PUT /api/v1/assistant`), with a note when conversation segments are off (`GET /api/v1/assistant/segments`).
   - When `GET /api/v1/model-config/switch-sources` advertises `balanced: true`, allow choosing 2–3 sources (`sources[]`, at least two launcher or managed sources) to build a cross-family, remaining-quota-paced balanced pool (auto-creating a profile when none is active, removed on Undo).
   - Offer an off-by-default "Also replace balanced pools" sub-option (`tiers_mode`: `all` vs `keep_balanced`) under Agent presets in single-source mode (enabled only when Agent presets are checked, omitted in balanced-pool mode, and noted in the preview).
2. **Impact**: People can move every default to another model source in one reviewed step and undo it, without a conversation silently changing its model.
3. **Rollout**: The selected Manager advertises the route only with a supporting Hub. An older Hub or Manager hides the entry (404).
4. **Client status**:
   - **Server** (`shipped`): Plans the defaults, overrides, scheduled tasks and presets with the override evaluator and writes them in one transaction.
   - **Web** (`shipped`): The Everyday models card previews, applies and undoes; a 409 reloads the catalog for the new revision, and a failed Undo is said on its banner (#30107, #30154). It says each source's health and quota, supports balanced-pool mode (2-3 sources) when advertised, exposes tiers_mode (Also replace balanced pools) under Agent presets in single-source mode, folds out the conversations that will follow with pick source and time, and has the cross-agent switch.
   - **iOS** (`shipped`): Settings › Model configuration › Switch all models (single-source or 2–3 source balanced-pool mode when advertised, source health/quota, off-by-default options including tiers_mode under Agent presets, cross-agent switch with segments check, preview with folded conversations and separated pinned skips, apply with 409 reload, and single-step Undo handling expired/outdated receipts).
   - **Android** (`shipped`): Settings › Model configuration has a Switch all models page (single-source or balanced-pool mode with 2-3 sources when advertised, model, thinking level, options off by default including tiers_mode under Agent presets in single-source mode, preview, apply) and Undo on its result; a 409 reloads the catalog, and an expired or outdated receipt is said and takes Undo away. Sources say their health and quota, the preview folds out the conversations that will follow with pick source and time, and the cross-agent switch sits under the options.
   - **Harmony** (`shipped`): Settings previews affected conversations, offers balanced tier replacement and saves handoff defaults separately. ModelCatalogSwitchAllE2E verifies live preview, apply and undo (#38660).
5. **Exit bar**: A real Postgres run covers a preview, an apply with overrides, scheduled tasks and presets, an Undo, a stale revision and follow_defaults staying off by default.
6. **Evidence**:
   - Issues: [#30020](https://github.com/nwverse/persona/issues/30020), [#29747](https://github.com/nwverse/persona/issues/29747), [#29754](https://github.com/nwverse/persona/issues/29754), [#35412](https://github.com/nwverse/persona/issues/35412), [#37339](https://github.com/nwverse/persona/issues/37339)
   - Paths: `schema/wire/model-switch-all.schema.json`, `spec/fixtures/model-switch-all/commands.json`, `harmony/entry/src/main/ets/core/ModelSwitchAll.ts`, `harmony/entry/src/main/ets/models/ModelSwitchAllModel.ets`, `harmony/entry/src/main/ets/components/PhoneAgentSettingsPage.ets`, `harmony/entry/src/main/ets/models/ManagementModel.ets`, `harmony/entry/src/main/ets/components/AssistantModelSheet.ets`, `harmony/entry/src/ohosTest/ets/test/ModelCatalogSwitchAllE2E.test.ets`, `docs/assistant/model-config.md`, `harmony/tests/wave108-settings.mjs`, `harmony/tests/wave85-model-catalog-override-switchall-e2e.test.mjs`

### model-pick-pin

**Title:** Pin a conversation's model so Switch all models leaves it alone · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - With `assistant_model_pick_pin`, show a pin switch in a conversation's model panel while it keeps a pick of its own; send `PUT …/conversations/{id}/model` with `{"pinned"}` alone, and keep the pin when another model is picked.
   - Say on the Switch all models entry how many directions and conversations are pinned, and before a preview how many a switch will skip (conversations only with follow_defaults on).
   - List direction leads from `GET /api/v1/model-config/direction-pins` (`leads`) with Pin, Edit and Follow the defaults; say "Pinned X to Y" and "X now follows the global defaults".
   - Show `pinned_direction` and `pinned_conversation` skips apart from the rest in the preview and the result.
2. **Impact**: A conversation or direction lead someone keeps on a chosen model is not moved by Switch all models with follow_defaults on, and the settings entry for direction pins left out when the upstream PRs were split is back.
3. **Rollout**: Additive; nothing is pinned by default, and an older Hub has no `assistant_model_pick_pin` feature, no `leads` and no `pinned`, so clients show nothing about pins.
4. **Client status**:
   - **Server** (`shipped`): `server/internal/assistant/models/model_pick_pins.go`: a lead's pin is its direction pin; other conversations keep a mark in `assistant.model_pick_pins`; `planFollow` skips them as `pinned_conversation`.
   - **Web** (`shipped`): `web/src/views/chat/AssistantModelPanel.tsx` (pin switch) and `web/src/views/settings/ModelSwitchAllCard.tsx` (direction pins, pinned counts, will-skip line, pinned skips in the preview).
   - **iOS** (`shipped`): `apple/Persona/Views/Chat/AssistantModelSheet.swift` (pin switch gated on `assistant_model_pick_pin`, sending `{"pinned"}` alone and keeping pin across model picks) and `apple/Persona/Views/Settings/ModelSwitchAllView.swift` (direction lead pins, pinned counts, pre-preview will-skip line, separated pinned skips in preview).
   - **Android** (`shipped`): `android/feature/chat/.../ChatModelPill.kt` (pin switch) and `android/feature/settings/.../ModelSwitchAllPage.kt` (direction pins, pinned counts, will-skip line, pinned skips in the preview).
   - **Harmony** (`shipped`): AssistantModelSheet.ets lets people pin a conversation’s model. Switch All separates skipped pins by target in preview and results. ModelCatalogSwitchAllE2E verifies live pin skips (#38660).
5. **Exit bar**: A real Postgres run pins a conversation and a lead, previews and applies follow_defaults with both skipped, keeps their picks, undoes, and unpins.
6. **Evidence**:
   - Issues: [#30020](https://github.com/nwverse/persona/issues/30020), [#35412](https://github.com/nwverse/persona/issues/35412), [#37339](https://github.com/nwverse/persona/issues/37339)
   - Paths: `schema/wire/model-switch-all.schema.json`, `server/internal/assistant/models/model_pick_pins.go`, `harmony/entry/src/main/ets/models/ManagementModel.ets`, `harmony/entry/src/main/ets/models/AssistantModelSwitch.ets`, `harmony/entry/src/main/ets/components/AssistantModelSheet.ets`, `harmony/entry/src/main/ets/models/ModelSwitchAllModel.ets`, `harmony/entry/src/main/ets/components/PhoneAgentSettingsPage.ets`, `harmony/entry/src/main/ets/core/ModelSwitchAll.ts`, `harmony/entry/src/ohosTest/ets/test/ModelCatalogSwitchAllE2E.test.ets`, `harmony/tests/wave61-models-switch-all-quota.test.mjs`, `docs/assistant/model-config.md`, `harmony/tests/wave108-queue.mjs`, `harmony/tests/wave108-settings.mjs`

### share-first-use-and-one-dialog

**Title:** First share on a single-owner hub, one Share entry, and the prerequisite-first Share dialog · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Keep conversation Share first in the Persona conversation title menu and in the `⋯` / More menu by default (no standalone top-right Share button in conversation headers by default); developer items in one Developer submenu.
   - When the share sheet opens, read the links, the share catalog and `GET /api/v1/sharing/site` together, list every missing prerequisite at once with its fix, and show the form only when a link can be made.
   - Let the owner set the sharing address with `PUT /api/v1/sharing/site` from the sheet and from Settings.
   - Show each link as one row with Copy and Stop sharing; render previews as Markdown without dropping characters; offer Include work details for Persona conversations too.
2. **Impact**: Without it, an owner on a fresh hub hits hidden administrator steps and a hub.json edit before the first link, and the mobile sheets show raw Markdown and bury revoking.
3. **Rollout**: Additive server routes and behaviour; older clients keep working, and a single-owner hub now enrolls the owner's device on its first share request.
4. **Client status**:
   - **Server** (`shipped`): First-share enrollment (`AutoEnrollFirstShareDevice`), the sharing site setting (`server/internal/hub/publicshare/sharing_site.go`) and `show_tools` for Persona conversation shares (#26515).
   - **Web** (`shipped`): `web/src/sharing/SharingDialog.tsx`, `web/src/sharing/model.ts`, the menu layout (`web/src/views/agent-menu-layout.ts`), and Settings › Hub › Sharing links (#26515). Share defaults to the `⋯` menu (including old-hub/fallback headers, #30772) unless explicitly pinned in Interface Layout.
   - **iOS** (`shipped`): `AgentSharingSheet`, `AgentSharingModel`, `AssistantTopBar`, `ChatView`, `AgentActionMenu`, and Settings › Hub › Sharing links (`SharingSiteSettingsView`) (#26838, #26899). Neither Persona conversations (#29040, #31232) nor Agent sessions (#30772) render a standalone top-bar Share button; Persona opens Share as the title menu's first item (`assistant-share`), and Agent sessions open Share from the `⋯` menu (`agent-share`).
   - **Android** (`shipped`): `AgentShareSheet`, `AgentShareModel`, `SharePreviewMarkdown`, `ChatChrome`, `AssistantMenu`, `AgentsScreen`, and Settings › Hub › Sharing links (`SharingSiteSettingsScreen`) (#26554, #31548). Share defaults to the Persona title menu's first item and the `⋯` / More menu (`core/conversation.share` default `more`) unless explicitly pinned in Interface Layout; developer items fold into one Developer submenu.
   - **Harmony** (`shipped`): One sheet checks links, catalog, and sharing address on open, and Settings and the sheet offer address setup. The Share action defaults to More in both Persona and Agent chats unless pinned; verified live on Mate 90 Pro (#37862, ShareHubAddressStarterCallE2E.test.ets).
5. **Exit bar**: Every client opens one Share sheet from the conversation menu that lists missing prerequisites with their fixes, sets the sharing address, shows links with Stop sharing, and previews Markdown losslessly.
6. **Evidence**:
   - Issues: [#26515](https://github.com/nwverse/persona/issues/26515), [#26554](https://github.com/nwverse/persona/issues/26554), [#26555](https://github.com/nwverse/persona/issues/26555), [#26838](https://github.com/nwverse/persona/issues/26838), [#30772](https://github.com/nwverse/persona/issues/30772), [#31232](https://github.com/nwverse/persona/issues/31232), [#31003](https://github.com/nwverse/persona/issues/31003), [#37862](https://github.com/nwverse/persona/issues/37862)
   - Paths: `server/internal/hub/publicshare/sharing_site.go`, `server/internal/db/owner_subjects.go`, `web/src/sharing/SharingDialog.tsx`, `web/src/views/settings/SharingSiteSettings.tsx`, `docs/server/agent-sharing.md`, `apple/Persona/Features/AgentSharing/AgentSharingSheet.swift`, `apple/Persona/Views/Settings/SharingSiteSettingsView.swift`, `android/feature/chat/src/main/kotlin/persona/feature/chat/AgentShareSheet.kt`, `harmony/entry/src/main/ets/components/AgentSharingSheet.ets`, `harmony/entry/src/main/ets/components/SharingAddress.ets`, `harmony/entry/src/main/ets/core/AgentSharing.ts`, `harmony/entry/src/ohosTest/ets/test/ShareHubAddressStarterCallE2E.test.ets`, `harmony/tests/wave88-share-default-hub-direct-call-e2e.test.mjs`, `harmony/tests/share-opening.test.mjs`

### share-default-hub-address

**Title:** Default conversation sharing to the hub's own public address · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Accept valid same-origin `/share/<64-char-token>` URLs (do not reject links whose origin matches the hub's own address).
   - Read `default_origin`, `private_network`, and `source: "default"` from `GET /api/v1/sharing/site`; open straight to creating links when ready without requiring a separate sharing domain.
   - Show a plain private-network notice when `private_network` is true with no active origin, offering a one-click "Use this address" action when connected through a public reverse-proxy URL and mapping `site_private_address`.
   - Present the separate sharing address in Settings › Hub › Sharing links as optional, with a one-click "Use hub address" revert when a custom address overrides a hub default.
2. **Impact**: Without it, iOS rejects same-origin share links returned by newly installed hubs and mobile sheets still prompt for a separate sharing address instead of treating it as optional.
3. **Rollout**: Additive server fields (`default_origin`, `private_network`, `source: "default"`) and same-origin `/share/...` dispatch; separate `sharing.public_origin` deployments and published pages (`artifacts.public_origin`) keep existing behaviour.
4. **Client status**:
   - **Server** (`shipped`): Defaults conversation sharing to the hub's or entry hub's public address, propagates sharing dispatch targets across mesh entry hubs, and keeps strict CSP/noindex/no-credential protections (#26752).
   - **Web** (`shipped`): Accepts same-origin share links (`web/src/sharing/model.ts`), adds private-network guidance and one-click fix (`web/src/sharing/SharingDialog.tsx`), and makes separate sharing address optional with revert (`web/src/views/settings/SharingSiteSettings.tsx`) (#26752).
   - **iOS** (`shipped`): Accepts same-origin share links (`AgentSharePublicURLValidator`), reads `default_origin`/`private_network`/`source`, guides private-network hubs with one-click Use this address, and makes separate sharing address optional with Use hub address revert in Settings › Hub › Sharing links (#26838, #26899).
   - **Android** (`shipped`): Accepts same-origin HTTP(S) share links, reads `default_origin`/`private_network`/`source`, guides private-network hubs with one-click Use this address and `site_private_address` mapping in `AgentShareSheet`, and presents optional separate sharing address with one-click Use hub address revert in Settings › Hub › Sharing links (#26768).
   - **Harmony** (`shipped`): Share and Settings offer the Hub default or a separate sharing address and distinguish private networks from an unavailable viewer (#26769, #31043). The suite rechecked a private site and created a same-origin link without saving an override. `ohosTest` against live `mock_hub.py` on the API 26 Mate 90 Pro emulator (#37862) passed 1/1 (`VISUAL_PASS`).
5. **Exit bar**: Every client accepts same-origin share links, shares out of the box when the hub has a public address, treats a separate sharing address as optional, and explains private-network hubs with a one-click fix where available.
6. **Evidence**:
   - Issues: [#26752](https://github.com/nwverse/persona/issues/26752), [#26768](https://github.com/nwverse/persona/issues/26768), [#26769](https://github.com/nwverse/persona/issues/26769), [#26838](https://github.com/nwverse/persona/issues/26838), [#31043](https://github.com/nwverse/persona/issues/31043), [#37862](https://github.com/nwverse/persona/issues/37862)
   - Paths: `server/internal/hub/publicshare/sharing_site.go`, `server/internal/hub/publicshare/sharing_http.go`, `web/src/sharing/model.ts`, `web/src/sharing/SharingDialog.tsx`, `web/src/views/settings/SharingSiteSettings.tsx`, `docs/server/agent-sharing.md`, `apple/Persona/Features/AgentSharing/AgentSharingTypes.swift`, `apple/Persona/Views/Settings/SharingSiteSettingsView.swift`, `android/feature/chat/src/main/kotlin/persona/feature/chat/AgentShareModel.kt`, `android/feature/chat/src/main/kotlin/persona/feature/chat/AgentShareSheet.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/SharingSiteSettingsScreen.kt`, `harmony/entry/src/main/ets/core/AgentSharing.ts`, `harmony/entry/src/main/ets/components/AgentSharingSheet.ets`, `harmony/entry/src/main/ets/components/SharingAddress.ets`, `harmony/entry/src/main/ets/pages/Index.ets`, `harmony/entry/src/ohosTest/ets/test/ShareHubAddressStarterCallE2E.test.ets`, `harmony/tests/share-opening.test.mjs`

### question-option-previews

**Title:** Question option previews from Claude Code's AskUserQuestion · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Decode the optional additive `questions[].options[].preview` on question interactions.
   - Show each preview under its option as monospace plain text with its lines and indentation kept, folded when long, outside the option's answer control so reading it never answers.
2. **Impact**: Without it a question whose options are mockups or snippets arrives without them, and the owner chooses without seeing what the options are.
3. **Rollout**: Additive wire field with no feature flag; clients that do not know it keep showing labels and descriptions. Questions with previews offer no one-tap notification answer.
4. **Client status**:
   - **Server** (`shipped`): `proto.QuestionOption.Preview`; the Claude Code hook decodes it and the T3 Code bridge copies it; `OneTapQuestion` excludes questions with previews (#27102).
   - **Web** (`shipped`): `QuestionCard` draws each preview under its option with the question body's well and fold (`web/src/views/chat/Interactions.tsx`, #27102).
   - **iOS** (`gap`): Ignores the field; the question card shows labels and descriptions only.
   - **Android** (`gap`): Ignores the field; the question card shows labels and descriptions only.
   - **Harmony** (`experiment`): HarmonyOS shows each preview in a separate foldable monospace block in question forms, the stepper and delegated replies from live events or history. The queue and XiaoYi leave illustrated choices to the full card (#30859).
5. **Exit bar**: Every client shows an option's preview under it, lines kept and folded when long, without making the preview an answer control.
6. **Evidence**:
   - Issues: [#27102](https://github.com/nwverse/persona/issues/27102), [#30859](https://github.com/nwverse/persona/issues/30859)
   - Paths: `server/internal/proto/interaction.go`, `server/internal/node/agentexec/t3code/t3codebridge_questions.go`, `web/src/views/chat/Interactions.tsx`, `docs/protocol/protocol.md`, `harmony/entry/src/main/ets/models/InteractionDecision.ets`, `harmony/entry/src/main/ets/components/QuestionOptionPreview.ets`, `harmony/entry/src/main/ets/components/InteractionDecisionForm.ets`, `harmony/entry/src/main/ets/components/BeautifulUI.ets`, `harmony/entry/src/main/ets/components/DelegateViews.ets`, `harmony/entry/src/main/ets/core/XiaoYiInteractiveCardState.ts`, `harmony/entry/src/main/ets/core/DelegateDecisions.ts`, `harmony/tests/wave27b-secrets-diff-delegate.test.mjs`, `harmony/entry/src/main/ets/components/Conversation.ets`, `harmony/entry/src/main/ets/components/InteractionHistoryPage.ets`, `harmony/entry/src/main/ets/models/InteractionHistory.ets`, `harmony/tests/interaction-history.test.mjs`, `harmony/tests/interaction-decision.test.mjs`, `harmony/tests/agent-decision-queue.test.mjs`, `harmony/tests/wave34c-xiaoyi2-lockscreen-liveform.test.mjs`

### published-pages-in-place-versions

**Title:** Upload a new version of a published page at the same link · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Let an owner choose HTML, a ZIP archive or pasted HTML from an active page and review a draft bound to that page.
   - Keep the public link and current expiry unless the owner changes the expiry. Label owner versions and offer rollback only while online.
2. **Impact**: Uploading a replacement as a new page leaves visitors with an outdated link.
3. **Rollout**: Available in Published Pages when publishing is configured. Reject an update if the server did not return the requested target.
4. **Client status**:
   - **Server** (`shipped`): Accepts target_artifact_id in the query or JSON and retains the page link and expiry on update.
   - **Web** (`shipped`): PublishedPages supports owner updates and version history.
   - **iOS** (`shipped`): UploadArtifactModel carries the selected artifact through preview and publication.
   - **Android** (`n/a`): Android has no Published Pages management screen.
   - **Harmony** (`shipped`): WebPublishPage reuses the owner's active page and supports a new version through file or paste.
5. **Exit bar**: An update shows an owner version, keeps its original link and allows a restore while the page is active.
6. **Evidence**:
   - Issues: [#26440](https://github.com/nwverse/persona/issues/26440), [#26444](https://github.com/nwverse/persona/issues/26444), [#26825](https://github.com/nwverse/persona/issues/26825)
   - Paths: `server/internal/hub/artifacts_http.go`, `server/internal/hub/artifacts_test.go`, `web/src/views/artifacts/PublishedPages.tsx`, `apple/Persona/Views/WebPublishing/UploadArtifactModel.swift`, `harmony/entry/src/main/ets/components/WebPublishPage.ets`, `harmony/entry/src/main/ets/core/WebPublish.ts`, `harmony/tests/web-publish-versions.test.mjs`

### published-pages-owner-device-enrollment

**Title:** Published pages enroll the owner's device on a single-owner hub and explain approval on other hubs · **Priority:** `P2` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Treat `403 owner_enrollment_required` from an owner artifact endpoint as the page's state, not a failure; say that the device isn't approved yet, that the person who manages the hub allows it under Hub Admin › Devices (each new device on a hub with more than one owner needs this), and offer Retry.
2. **Impact**: Without it, a device that still needs approval on a multi-owner hub sees a generic failure or a technical message on Published pages, with no reason or next step.
3. **Rollout**: The hub change needs no client change; on a single-owner hub the owner's browser or phone is enrolled on its first owner artifact request, audited like the first share. Clients that don't know the new code show the hub's localized message.
4. **Client status**:
   - **Server** (`shipped`): `AutoEnrollArtifactOwnerDevice` (the first share's transaction) and `403 owner_enrollment_required` with a localized message (#27892).
   - **Web** (`shipped`): `PublishedPages` shows a needs-approval notice with Retry; `ArtifactSignIn` has a needs-approval state (#27892).
   - **iOS** (`gap`): Published pages shows the hub's localized message; the availability probe hides the entry while the config call is refused.
   - **Android** (`n/a`): Android has no Published pages screen.
   - **Harmony** (`shipped`): mapWebPublishConflict maps 403 owner_enrollment_required to localized explanation copy and Retry across all locales in WebPublishPage (#27909, #34037).
5. **Exit bar**: Every client with a Published pages screen explains `owner_enrollment_required` with who can allow the device and a Retry, in its own localized text.
6. **Evidence**:
   - Issues: [#27892](https://github.com/nwverse/persona/issues/27892), [#27909](https://github.com/nwverse/persona/issues/27909)
   - Paths: `server/internal/db/owner_subjects.go`, `server/internal/hub/artifacts_http.go`, `web/src/views/artifacts/PublishedPages.tsx`, `web/src/views/artifacts/ArtifactSignIn.tsx`, `docs/server/web-publishing.md`, `harmony/entry/src/main/ets/core/WebPublish.ts`, `harmony/entry/src/main/ets/components/WebPublishPage.ets`, `harmony/tests/wave47-automation-guards-enrollment.test.mjs`

### meeting-bot-attendance-switch

**Title:** Switch Persona between Participant and Listener on a live meeting-bot recording · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Show Persona's role (Participant / Listener) in a meeting-bot recording's facts, kept current by `GET /api/v1/recordings/{id}/live?parts=room` (`attendance`, `can_speak`) and `meeting_live` with `room`.
   - While the meeting runs and `can_speak` is true, offer the switch through `PUT /api/v1/recordings/{id}/attendance`, shown at once and rolled back with the hub's reason on failure; otherwise show the role only.
2. **Impact**: Without it, the owner can't let Persona speak, or silence it, from that client during an online meeting the hub's meeting bot attends.
3. **Rollout**: The hub exposes `can_speak` only while a live server-hosted capture negotiated speaking support; clients show the switch only then, so older extensions and ended meetings keep a read-only role.
4. **Client status**:
   - **Server** (`shipped`): `PUT /api/v1/recordings/{id}/attendance`, `can_speak` on `…/live`, and the Feishu DM card's switch (#27632).
   - **Web** (`shipped`): `MeetingAttendance` on the meeting page with optimistic switch, inline rollback and `meeting_live` sync (#27632).
   - **iOS** (`shipped`): `KBRecordingMetaSection` Persona row with a menu picker while switchable; `HubMeetingAttendance` follows `meeting_live`, reconnects and foreground (#28480).
   - **Android** (`gap`): No role row or switch on a meeting-bot recording yet (#28521).
   - **Harmony** (`shipped`): The recording shows the live bot role and offers a switch when the Hub allows speaking (#28522, #31144, #31174). The suite changed `attendance` from listener to participant, then verified rollback and an error when the Hub refused the reverse switch. `ohosTest` against live `mock_hub.py` on the API 26 Mate 90 Pro emulator (#37919) passed 2/2 (`VISUAL_PASS`).
5. **Exit bar**: Every client that opens a meeting-bot recording shows Persona's role and offers the switch exactly while the meeting runs and the hub reports `can_speak`.
6. **Evidence**:
   - Issues: [#27480](https://github.com/nwverse/persona/issues/27480), [#28480](https://github.com/nwverse/persona/issues/28480), [#28521](https://github.com/nwverse/persona/issues/28521), [#28522](https://github.com/nwverse/persona/issues/28522), [#31144](https://github.com/nwverse/persona/issues/31144), [#31174](https://github.com/nwverse/persona/issues/31174), [#37919](https://github.com/nwverse/persona/issues/37919)
   - Paths: `extensions/recording/internal/recording/capturelive/capture_commands.go`, `extensions/recording/internal/recording/capturelive/routes.go`, `web/src/modules/recording/RecordingConversation.tsx`, `apple/Persona/Recording/HubMeetingAttendance.swift`, `apple/Persona/Views/Knowledge/KBRecordingDetailSections.swift`, `harmony/entry/src/main/ets/models/MeetingAttendance.ets`, `harmony/entry/src/main/ets/components/MeetingAttendanceRow.ets`, `harmony/entry/src/main/ets/components/KnowledgeWorkspacePage.ets`, `harmony/entry/src/ohosTest/ets/test/MeetingsAutoJoinBotE2E.test.ets`, `harmony/tests/wave86-meetings-autojoin-bot-switch-e2e.test.mjs`, `harmony/tests/meeting-attendance.test.mjs`

### cursor-agent-acp-runtime

**Title:** First-class Cursor CLI runtime via cursor-agent ACP · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Drive cursor-agent acp over stdio with initialize/session/new/load/prompt/cancel, surfacing approvals, _cursor/ask_question, images and classified turn errors.
   - Decode queue_edit/queue_send_now capabilities and gate native queue edit and send-now controls on Android and iOS.
   - Add discovered-local-tools enablement plus Cursor default permission mode and model/effort settings on Android, iOS and Web.
2. **Impact**: Cursor CLI users get the same supervised chat, approval, queue and image experience as Claude and Codex instead of read-only disk history.
3. **Rollout**: Additive optional wire fields and node configuration; Cursor stays off until enabled in Settings > Discovered tools; older hubs and clients keep the prior behavior.
4. **Client status**:
   - **Server** (`experiment`): ACP bridge and protocol, per-conversation AlwaysKeys approvals, injected Persona MCP servers with worker PID reporting, queue edit/send_now, image persistence and turn_error/stop_cause classification; Go tests pass on Go 1.27.1.
   - **Web** (`experiment`): Discovered-tools enablement, Cursor default permission mode and model/effort wiring, plus settings search copy; focused settings tests pass.
   - **iOS** (`experiment`): Queue capability gating, Discovered Tools screen and Cursor launcher/permission/model settings; real Xcode 27.2 simulator build and queue/discovered-tools unit tests pass.
   - **Android** (`experiment`): Wire capabilities, ChatQueueStrip gating, DiscoveredTools screen and permission/model settings; Robolectric/Compose tests run in GitHub Actions because no Android SDK exists on the Linux build box.
   - **Harmony** (`experiment`): Cursor ACP queue/permission handling, blocked launcher fleet health, and safe Switch-all model contract landed in SettingsPage and ComposerTopStrip (#34046) with Host/HAP tests.
5. **Exit bar**: Land on main and pass upstream CI on every platform; device-level Android/iOS acceptance and usage/quota metering remain follow-up work.
6. **Evidence**:
   - Issues: [#199](https://github.com/nwverse/persona/issues/199), [#20082](https://github.com/nwverse/persona/issues/20082)
   - Paths: `server/internal/node/agentexec/cursor/cursoracp_bridge.go`, `server/internal/node/agentexec/cursor/cursoracp_protocol.go`, `server/internal/node/cursoracp_route_wire.go`, `android/core/contracts/src/main/kotlin/persona/core/contracts/Models.kt`, `apple/Shared/Models.swift`, `harmony/entry/src/main/ets/core/LauncherFleetHealth.ts`, `harmony/tests/wave48-cursor-acp-model-health.test.mjs`

### accept-landing-guards

**Title:** Deterministic goal-vs-delivery and structured-handoff acceptance guards · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Expose three independent default-off switches (`assistant.accept_goal_landing_check`, `assistant.accept_unlanded_followup_required`, `assistant.handoff_requires_structure`) through `persona_settings` and the sparse Assistant settings API.
   - Show the three reversible automation switches on Web (v2 Automation and legacy AssistantSettings) with en/zh-Hans/ja copy; add native Apple/Android/Harmony rows later if owners want parity.
2. **Impact**: Prevents accepting a task against `done_when` while its merge/release/deploy goal is unmet, and makes cross-conversation closeout a structural to-do/transfer instead of a chat sentence.
3. **Rollout**: All three are opt-in and off when omitted, so existing hubs keep the exact acceptance behavior; each switch rolls back independently. The shared server rule and `persona_settings` key already work from every client; native settings rows are follow-up work.
4. **Client status**:
   - **Server** (`experiment`): Leaf package `internal/assistant/acceptlanding` with deterministic multilingual keyword/mode/delivery-state rules; wired once in the `task_review` accepted block; targeted rule and wiring tests pass. Draft PR pending review/merge; local hub deployment and enablement pending.
   - **Web** (`experiment`): Three Switch rows in Settings v2 Automation and legacy AssistantSettings, three-locale strings, search index and compat routes; tsc and 90 targeted vitest cases pass. Light/dark visual review remains.
   - **iOS** (`gap`): No native switch yet; the shared server setting and `persona_settings` remain available, and unknown settings are ignored by existing clients.
   - **Android** (`gap`): No native switch yet; same shared-server availability as iOS.
   - **Harmony** (`experiment`): Native default-off acceptance guard switches wired in PhoneAgentSettingsPage and AutomationGovernanceGuards with en/zh-Hans/ja copy (#30002, #34037); awaiting hub deployment.
5. **Exit bar**: Merge the server+Web PR, deploy the hub, enable the switches, then add native Apple/Android/Harmony rows or record a product decision for shared-settings-only delivery.
6. **Evidence**:
   - Issues: [#30002](https://github.com/nwverse/persona/issues/30002)
   - Paths: `server/internal/assistant/profile.go`, `server/internal/assistant/settings_tool.go`, `server/internal/assistant/settings/catalog.go`, `server/internal/assistant/supervise_review.go`, `web/src/views/settings-v2/AutomationPage.tsx`, `web/src/views/settings/AssistantSettings.tsx`, `docs/operations/config.md`, `harmony/entry/src/main/ets/core/AutomationGovernanceGuards.ts`

### collaboration-role-contract

**Title:** Configurable collaboration-role policy and runtime read-only contract · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Persist and validate `delegation_mode` (prefer/always) and `readonly` on a role or Agent preset, keeping omitted fields for older clients.
   - Resolve a read-only role to the read-only capability and Plan mode, refusing an explicit write dispatch before start.
   - Expose fallback strategy, delegation mode, read-only and role permission in the Web and HarmonyOS role editors, and mark non-default policies on the role list.
   - Add the same role-editor controls and list tags on iOS, macOS and Android, with the unified chat role card and dispatch attempts kept in the work fold.
2. **Impact**: People can say how a role should fall back, when work should be handed to it, and be sure a read-only role cannot be widened by a dispatch.
3. **Rollout**: Optional role fields with existing defaults; untouched roles and saved profiles keep their current behavior, and the existing Collaboration roles Labs switch still gates the UI.
4. **Client status**:
   - **Server** (`experiment`): Wire, live role and profile persistence, persona_settings, approval diff and the shared launch resolver enforce the contract; Go tests cover refusal, auto-lock, compatibility and ordered/pace picks.
   - **Web** (`experiment`): Role editor and list controls with en/zh-Hans/ja strings and a non-blocking fallback-diversity hint; TypeScript, Vitest and production builds verified.
   - **iOS** (`experiment`): Role editor and list carry fallback strategy, delegation, read-only and permission controls with en/zh-Hans/ja strings; chat uses one role activity card, keeps dispatch attempts in the work fold and drops a spawned child's duplicate handoff row. Simulator builds and persona tests verified.
   - **Android** (`experiment`): `ModelProfiles.kt` and `ModelRoles.kt` carry `delegation_mode`/`readonly` and a role save sends all three policy fields canonically; `CollaborationRolesState.kt`, `CollaborationRolesScreen.kt` and `CollaborationRoleBinding.kt` add fallback strategy, delegation, a read-only switch that locks Plan with the runtime hint, the role permission, the non-blocking fallback-diversity hint and restrained read-only / always / ordered tags; `CollaborationCalls.kt`, `ChatLines.kt`, `ChildSessionCards.kt` and `ChatContent.kt` keep only a successful `task_spawn` standalone, fold `task_plan`/`agent_start` attempts (including failed retries) into the work summary, and resolve role names through recorded name → catalog → handle; en / zh-Hans / ja strings are complete.
   - **Harmony** (`experiment`): The native role editor and list expose fallback strategy, delegation, read-only and role permission with en/zh-Hans/ja strings; chat keeps dispatch attempts in the work fold and resolves role labels through the shared fallback order. Host tests and the API 26 HAP build are the evidence.
5. **Exit bar**: Server, Web, HarmonyOS, iOS and Android ship with the same role controls and chat presentation.
6. **Evidence**:
   - Issues: [#30331](https://github.com/nwverse/persona/issues/30331), [#30391](https://github.com/nwverse/persona/issues/30391), [#30392](https://github.com/nwverse/persona/issues/30392), [#30395](https://github.com/nwverse/persona/issues/30395)
   - Paths: `server/internal/assistantwire/model_profiles.go`, `server/internal/assistant/models/tier_pick.go`, `server/internal/assistant/models/launch_catalog.go`, `server/internal/assistant/tasks_plan.go`, `server/internal/assistant/task_spawn.go`, `web/src/views/settings/CollaborationRoleEditor.tsx`, `web/src/views/settings/CollaborationRoles.tsx`, `web/src/lib/collaboration-roles.ts`, `apple/Shared/ModelRoles.swift`, `apple/Shared/ModelProfiles.swift`, `apple/Persona/Views/Settings/CollaborationRoleDraft.swift`, `apple/Persona/Views/Settings/CollaborationRolesViews.swift`, `apple/Persona/Views/Chat/SubagentCard.swift`, `harmony/entry/src/main/ets/core/CollaborationRoles.ts`, `harmony/entry/src/main/ets/core/CollaborationTranscript.ts`, `harmony/entry/src/main/ets/components/CollaborationRolesSection.ets`, `android/core/contracts/src/main/kotlin/persona/core/contracts/api/ModelProfiles.kt`, `android/feature/settings/src/main/kotlin/persona/feature/settings/CollaborationRolesState.kt`, `android/core/domain/src/main/kotlin/persona/core/domain/lines/CollaborationCalls.kt`, `docs/assistant/model-profiles.md`

### assistant-direction-mentions

**Title:** Mention directions from the Assistant composer · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer directions in the Assistant mention and attachment pickers. Match names, titles and IDs, excluding the current conversation.
   - Keep the direction ID and the linked conversation or Agent together. Preserve the current recipient for text and images.
2. **Impact**: People can ask about work in another direction without leaving the current conversation.
3. **Rollout**: Reuse the existing direction list and context blocks. Keep the Agent picker and older context readers compatible.
4. **Client status**:
   - **Server** (`shipped`): Provides the existing Assistant leaders and conversation data. No new API is needed.
   - **Web** (`shipped`): AssistantComposerPanel and MentionDirections tests cover both pickers, identity and image sending (#29064).
   - **iOS** (`shipped`): MentionMenu keeps direction mentions distinct from links to the same Agent (#29161).
   - **Android** (`gap`): ComposerMentions still needs a separate direction choice and context identity (#29051).
   - **Harmony** (`shipped`): Assistant keeps direction context separate from Agent references and opens history targets (#29051, #31098). The suite selected an @mention, checked the context chip and sent the direction reference without changing the recipient, then verified the history echo. `ohosTest` against live `mock_hub.py` on the API 26 Mate 90 Pro emulator (#36764) passed 1/1 (`VISUAL_PASS`).
5. **Exit bar**: All chat clients can reference another direction with an optional image while keeping the current chat as the recipient.
6. **Evidence**:
   - Issues: [#29051](https://github.com/nwverse/persona/issues/29051), [#29064](https://github.com/nwverse/persona/issues/29064), [#29161](https://github.com/nwverse/persona/issues/29161), [#31098](https://github.com/nwverse/persona/issues/31098), [#36764](https://github.com/nwverse/persona/issues/36764)
   - Paths: `web/src/views/chat/AssistantComposerPanel.tsx`, `web/src/views/chat/MentionDirections.test.tsx`, `apple/Persona/Views/Chat/MentionMenu.swift`, `android/feature/chat/src/main/kotlin/persona/feature/chat/ComposerMentions.kt`, `harmony/entry/src/main/ets/core/MentionMenu.ts`, `harmony/entry/src/main/ets/models/MentionMenuModel.ets`, `harmony/entry/src/main/ets/components/MentionReferences.ets`, `harmony/entry/src/main/ets/components/Conversation.ets`, `harmony/entry/src/main/ets/components/MentionMenuOverlay.ets`, `harmony/entry/src/ohosTest/ets/test/ChatQueueSteerE2E.test.ets`, `harmony/tests/wave83-chat-queue-steer-markdown-e2e.test.mjs`, `harmony/tests/direction-mentions.test.mjs`

### assistant-conversation-pins

**Title:** Unified conversation pinning and resident direction membership · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Resolve pins in manager order before Recent limits and show each chat once in a unified **Pinned** section (keeping separate sections only on pre-orthogonal hubs).
   - Expose instant **Pin** / **Unpin** (`POST`/`PUT`/`DELETE /api/v1/assistant/conversations/{id}/pin`) with no confirmation dialog: pinning atomically syncs `pinned_conversations` and `assistant.leaders` (shared cap 100), and unpinning drops both without handing open tasks back to Main (live side supervision continues).
   - Retire 3-state `Direction…` sheets/dialogs, `Move to direction…` menus on conversations and Agents, inline direction badges, and the All Chats `Directions` filter chip; show sidebar task-tree disclosure chevrons only when open work exists and omit taskless pinned chats from task-board groupings by default.
2. **Impact**: Every Assistant conversation works equally; pinning is the single explicit resident switch without extra direction modals, badges, or destructive unpin handbacks.
3. **Rollout**: Require `conversation_pins_supported: true` for writes and `conversation_pins_orthogonal: true` for the unified section. Keep legacy direction endpoints (`/directions/{id}/make`, `/end`, `/end-and-pin`) and read-only `direction_sessions` paths on the server for rolling-upgrade compatibility. Completed across all platforms under #44826.
4. **Client status**:
   - **Server** (`shipped`): Atomically syncs `pinned_conversations` and `assistant.leaders` on `POST`/`PUT`/`DELETE /api/v1/assistant/conversations/{id}/pin` under a unified cap of 100, preserves live side supervision on unpin (`convpins.TaskKeepsConversation`), and retains legacy endpoints for rolling upgrades (#31313, #32533, #44914).
   - **Web** (`shipped`): Unified instant Pin / Unpin across Sidebar, ChatView header, AllChatsPopover, and History; retired `MoveToDirectionDialog`, `DirectionAssignmentDialog` UI, direction-filing/leader menus, inline direction badges, All Chats `Directions` filter, and taskless Kanban columns (#31358, #44914).
   - **iOS** (`shipped`): Unified instant Pin / Unpin on iPhone and iPad; deleted `DirectionMembershipSheet` / `DirectionRowIndicator` / `MoveToMenu`, removed All Chats `Directions Only` filter and role-confirmation dialogs, and gated disclosure chevrons and task-board columns on open tasks (#31365, #44883).
   - **Android** (`shipped`): Unified instant Pin / Unpin; deleted `DirectionMembershipSheet`, `DirectionActionConfirmDialog`, and `MoveToDirectionSheet`, removed inline badges and All Chats `Directions` filter, gated disclosure on tasks, and preserved Core UI Governance visibility bindings (#31372, #44895, #44921).
   - **Harmony** (`shipped`): Unified instant Pin / Unpin in a single `Pinned` section; deleted `DirectionMembershipSheet`, retired direction-filing menus/badges/filter chip, and filtered taskless pinned chats from task-board groupings (#31350, #44850).
   - **Desktop**: Electron follows Web (#31358, #44914). The former Loom-based standalone macOS client was removed in #45641.
5. **Exit bar**: All clients expose unified instant Pin / Unpin without manual direction-filing UI, unpinning preserves live side supervision, and legacy hubs/clients continue to interoperate during rolling upgrades.
6. **Evidence**:
   - Issues: [#31269](https://github.com/nwverse/persona/issues/31269), [#32533](https://github.com/nwverse/persona/issues/32533), [#44826](https://github.com/nwverse/persona/issues/44826), [#44914](https://github.com/nwverse/persona/issues/44914), [#44883](https://github.com/nwverse/persona/issues/44883), [#44895](https://github.com/nwverse/persona/issues/44895), [#44921](https://github.com/nwverse/persona/issues/44921), [#44850](https://github.com/nwverse/persona/issues/44850)
   - Paths: `server/internal/assistant/convpins/integration/service_test.go`, `server/internal/assistant/convpins/integration/postgres_test.go`, `web/src/views/SidebarConversationPins.test.tsx`, `apple/PersonaTests/ConversationPinsTests.swift`, `android/core/data/src/test/kotlin/persona/core/data/AssistantConversationPinsTest.kt`, `harmony/tests/conversation-pins.test.mjs`

### new-conversation-call

**Title:** Call Persona from the new-conversation screen · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer the composer's call button where there is no conversation yet, on the same terms as in a conversation.
   - On press show Calling at once, open the conversation with an empty prompt and the page's picks, and bind the call to it.
2. **Impact**: People can start a voice call before typing anything, and the call lands in a listed conversation.
3. **Rollout**: Uses the existing empty-prompt start. A slow start must not end the call; count any hand-off wait from when the conversation is open.
4. **Client status**:
   - **Server** (`shipped`): An empty prompt opens an idle conversation; tests pin it as the call-first start (#31271).
   - **Web** (`experiment`): The Starter's starter.trailingAction slot and the voice module's dialing hand-off (#31271).
   - **iOS** (`shipped`): The composer's phone icon opens the conversation with an empty prompt and calls it: a system call on the iPhone, the voice chat in the app on the iPad. Refused at the tap while another voice chat in the app is on; Opening and Still opening, and a 2-minute limit; the iPad's dial given up when the starter leaves the screen; Siri's Ask Persona takes the same one-start hold before it opens the main conversation.
   - **Android** (`gap`): NewChatPage has no call button and voice speaks protocol 1 (#31272, #31058).
   - **Harmony** (`shipped`): The starter dialer is enabled by default and handles slow conversation starts (#37862). ShareHubAddressStarterCallE2E checked protocol 2 routing to a newly opened conversation on API 26 (#37862, #38817, #38736, #38961); >20s start and continuous audio verification remain follow-up.
5. **Exit bar**: Every client calls from the new-conversation screen and the call connects in a listed conversation, also when its start takes over 20 seconds.
6. **Evidence**:
   - Issues: [#31254](https://github.com/nwverse/persona/issues/31254), [#31271](https://github.com/nwverse/persona/issues/31271), [#31272](https://github.com/nwverse/persona/issues/31272), [#31273](https://github.com/nwverse/persona/issues/31273), [#34101](https://github.com/nwverse/persona/issues/34101), [#37862](https://github.com/nwverse/persona/issues/37862)
   - Paths: `server/internal/assistant/start_voice_test.go`, `server/internal/modules/voice/empty_target_test.go`, `apple/PersonaTests/StarterCallTests.swift`, `apple/PersonaUITests/StarterCallUITests.swift`, `web/src/modules/voice/dialing.ts`, `web/src/views/shell/overlays/PersonaAssistant.tsx`, `docs/assistant/voice.md`, `harmony/entry/src/main/ets/core/StarterCallCoordinator.ts`, `harmony/entry/src/main/ets/components/ConversationVoiceHost.ets`, `harmony/entry/src/main/ets/models/DeviceFeatures.ets`, `harmony/entry/src/main/ets/entryability/EntryAbility.ets`, `harmony/entry/src/ohosTest/ets/test/ShareHubAddressStarterCallE2E.test.ets`, `harmony/tests/wave88-share-default-hub-direct-call-e2e.test.mjs`, `harmony/entry/src/main/ets/models/HubRepository.ets`, `harmony/entry/src/main/ets/components/ShellOverlayHost.ets`

### lark-bot-token-source

**Title:** Lark bot tokens from an extension instead of the App Secret · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer a token source choice (App Secret, or an installed extension declaring the app's cloud) in the Lark bot's folded credentials, disabled with a hint when none is installed.
   - Test and switch through the hub; show the provider and its last result and time, never a value; switching back means entering an App Secret.
   - In extension mode offer Use another app (confirm that the pairing ends, then clear the app), show the hub's hints (lark-cli's managed profile still holding the App Secret, an invalid token_source in the server's configuration file), and show the provider extension's turn_off_warnings in its turn-off and uninstall confirmations.
2. **Impact**: An organization that does not hand out app secrets can still run the Lark bot, the daily sync and meeting audio through an extension that supplies the tokens.
3. **Rollout**: Additive bot view fields and one route; App Secret stays the default and existing configurations are unchanged. An older hub omits the fields and clients show the secret form as before. Not deployed.
4. **Client status**:
   - **Server** (`experiment`): The lark_token_providers extension point, the token source of the bot's app with no fallback to a secret, configured / secret_stored in the bot view, and POST /api/v1/bots/feishu/token-source and …/test (#31910); larkcli.managed_profile_kept / managed_profile_active, config_token_source_invalid and the extension detail's turn_off_warnings (#32121).
   - **Web** (`experiment`): Token source choice, provider picker, test-and-switch and status in the bot's credentials; en, zh-Hans and ja strings (#31910). Use another app, the kept lark-cli profile and invalid configuration hints, and the turn-off and uninstall warnings (#32121).
   - **iOS** (`gap`): No token source choice; has_secret stays true in extension mode, so the bot still shows as set up.
   - **Android** (`gap`): No token source choice; has_secret stays true in extension mode, so the bot still shows as set up (#31924).
   - **Harmony** (`experiment`): Lark bot token source selection, extension-backed setup detection, and turn-off warnings landed in LarkBotTokenSource and SettingsPage (#31925, #34056); awaiting hub deployment.
5. **Exit bar**: Every client shows and switches the token source, and a bot on an extension counts as set up everywhere.
6. **Evidence**:
   - Issues: [#31910](https://github.com/nwverse/persona/issues/31910), [#31924](https://github.com/nwverse/persona/issues/31924), [#31925](https://github.com/nwverse/persona/issues/31925), [#32121](https://github.com/nwverse/persona/issues/32121)
   - Paths: `server/internal/extmgr/bots_tokens.go`, `server/internal/extmgr/token_providers.go`, `web/src/views/settings/integrations/FeishuBotTokenSource.tsx`, `docs/extensions/lark-token-providers.md`, `harmony/entry/src/main/ets/core/LarkBotTokenSource.ts`

### meetings-booking

**Title:** Join and book online meetings at any provider, one meeting or a whole series · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer the upcoming meetings (next 14 days, grouped by day, more on demand) while hello carries meetings_join, with one action per meeting (join now when live, book when future, this meeting or every occurrence for a repeating one) and the provider as a small label.
   - Paste a link or number with an optional start; show the bookings with their next meeting, source and overlaps, with skip and cancel; show joining, waiting, in the meeting, failed with the hub's words, and the calendar authorization link.
2. **Impact**: The owner books tomorrow's, next week's and every weekly meeting once instead of picking each just before it starts, without the flow being tied to one meeting provider.
3. **Rollout**: Additive provider-neutral routes and hello feature; an older hub omits meetings_join and clients keep the Feishu-only flow (lark_meeting_join). Not deployed; series instances, moved occurrences and occurrence ids are to be confirmed on a live calendar.
4. **Client status**:
   - **Server** (`experiment`): Provider-neutral meetings layer with persisted bookings, series following, overlap rule and the Feishu provider behind the meetingwire.Provider seam (#33037).
   - **Web** (`experiment`): Online meetings card on /meetings against the generic API: upcoming meetings by day with one action each, a pasted link or number with an optional start, the bookings with skip and cancel, and the join's states; an optional placement (module/recording/online-meetings) the owner turns on in Settings › Labs › Integrations, hidden by default; while it is off the Feishu meeting option keeps working on the Feishu-only routes.
   - **iOS** (`gap`): Follows in a separate task.
   - **Android** (`gap`): Not started (#33038).
   - **Harmony** (`experiment`): Recordings supports one-off and series bookings, joining, skipping and cancellation when `meetings_join` is available (#33039, #35367). The placement is web-only. Harmony hides unavailable meetings and shows guidance rather than a native provider settings page. The suite booked one occurrence, cancelled it and verified the empty list. `ohosTest` against live `mock_hub.py` on the API 26 Mate 90 Pro emulator (#37919) passed 2/2 (`VISUAL_PASS`).
5. **Exit bar**: Every client offers upcoming meetings, joining now, booking one meeting or a series, and the bookings list against the generic API.
6. **Evidence**:
   - Issues: [#33037](https://github.com/nwverse/persona/issues/33037), [#33038](https://github.com/nwverse/persona/issues/33038), [#33039](https://github.com/nwverse/persona/issues/33039), [#35367](https://github.com/nwverse/persona/issues/35367), [#37919](https://github.com/nwverse/persona/issues/37919)
   - Paths: `schema/wire/meetings.schema.json`, `server/internal/meetings/bookings.go`, `server/internal/meetingwire/provider.go`, `server/internal/modules/lark/meetingbot/meeting_provider.go`, `harmony/entry/src/main/ets/models/MeetingsWire.ets`, `harmony/entry/src/main/ets/core/MeetingsBooking.ts`, `harmony/entry/src/main/ets/models/MeetingsBookingModel.ets`, `harmony/entry/src/main/ets/components/KnowledgeWorkspacePage.ets`, `harmony/entry/src/ohosTest/ets/test/MeetingsAutoJoinBotE2E.test.ets`

### meetings-auto-join-rules

**Title:** Owner rules that make the assistant join meetings automatically · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Under the Feishu bot's Join online meetings, show the owner's auto-join rules from GET /api/v1/meetings/rules (organizer, title words, accepted; every rule off until turned on) with the exclusions (title words, skip private, skip not answered) and send the whole set with PUT /api/v1/meetings/rules; inactive with the reason while joining is off.
   - List the meetings the rules booked (source rule) with when and why, each with Skip; say when none matches yet or the calendar cannot be read.
2. **Impact**: The owner stops picking the meetings they always want the assistant in (the ones they organize, a recurring review), and still skips any one of them.
3. **Rollout**: Additive routes and wire fields on the meetings layer; every rule is off by default, so nothing joins unless the owner turns a rule on. Not deployed; the Feishu answer status (self_rsvp_status) is to be confirmed on a live calendar.
4. **Client status**:
   - **Server** (`experiment`): Rule sets per provider account in the bookings store, evaluated by the meetings sweep into rule bookings; owner bookings win overlaps; skips and cancels stick (#34154).
   - **Web** (`experiment`): Rules, exclusions and the coming-up list with Skip in the Feishu bot's Advanced tuning, behind the optional placement module/lark/meeting-auto-join (hidden by default, turned on in Settings › Labs); en, zh-Hans and ja strings (#34154).
   - **iOS** (`gap`): Not started.
   - **Android** (`gap`): Not started (#34164).
   - **Harmony** (`experiment`): Recordings supports organizer, title and acceptance rules, exclusions and skipping a match (#34165, #35367). The placement is web-only. Harmony hides unavailable rules, disables edits for unknown rule kinds and rolls back failed saves. The suite enabled the organizer rule, checked the PUT payload and read the saved rule back. `ohosTest` against live `mock_hub.py` on the API 26 Mate 90 Pro emulator (#37919) passed 2/2 (`VISUAL_PASS`).
5. **Exit bar**: Every client sets the rules and skips a match against the generic API.
6. **Evidence**:
   - Issues: [#34154](https://github.com/nwverse/persona/issues/34154), [#34164](https://github.com/nwverse/persona/issues/34164), [#34165](https://github.com/nwverse/persona/issues/34165), [#35367](https://github.com/nwverse/persona/issues/35367), [#37919](https://github.com/nwverse/persona/issues/37919)
   - Paths: `schema/wire/meetings.schema.json`, `server/internal/meetings/rules.go`, `web/src/views/settings/integrations/MeetingRules.tsx`, `harmony/entry/src/main/ets/core/MeetingsAutoJoinRules.ts`, `harmony/entry/src/main/ets/models/MeetingsAutoJoinRulesModel.ets`, `harmony/entry/src/main/ets/components/KnowledgeWorkspacePage.ets`, `harmony/entry/src/ohosTest/ets/test/MeetingsAutoJoinBotE2E.test.ets`

### lark-meeting-join

**Title:** Send the Feishu meeting bot into a meeting the owner picks · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Offer a Feishu meeting choice next to the sound source while hello carries lark_meeting_join, with today's Feishu meetings from the hub and a meeting number field (9 digits or a pasted link, optional password).
   - Send the bot with POST /api/v1/meetings/lark/join and show joining, in the meeting, waiting for the start (cancel through the recording's stop) and failed with the hub's words and a fallback to recording with the device; name a lark recording elsewhere as the Feishu meeting bot.
2. **Impact**: The owner sends the meeting bot into the one Feishu meeting they pick without inviting it from inside the meeting, and it never joins a meeting on its own.
3. **Rollout**: Additive routes and hello feature; an older hub omits lark_meeting_join and clients show nothing new. Off unless the bot is paired with Join online meetings on. Not deployed; the live join by number, the calendar's meeting links and the in-meeting message are to be confirmed on a real meeting.
4. **Client status**:
   - **Server** (`experiment`): Join by number with the invite's dedup, waiting for a meeting that has not started across restarts, per-call-site reasons, the owner's calendar through their grant, the one-line notice and lark_meeting_join (#32149).
   - **Web** (`experiment`): Feishu meeting choice on /meetings with the picker, the main button Let Persona join and the status card; the Feishu meeting bot named in the recording-elsewhere notice; en, zh-Hans and ja strings (#32149).
   - **iOS** (`experiment`): Feishu meeting row in Quick Start with picker (upcoming calendar meetings, Allow / grant_pending with grant_link, meeting number/link, optional SecretField password), Let Persona Join, status card (joining / joined / waiting / failed with hub retryable and action + Record on This Device Instead), 15s polling, lost-state check, relaunch persistence without password, and Recording Elsewhere naming device lark as Feishu meeting bot; en, zh-Hans and ja strings (#32149).
   - **Android** (`gap`): No Feishu meeting choice yet (#32151).
   - **Harmony** (`experiment`): Harmony supports joining by number or calendar event when available (#32152, #34056). The suite joined a simulated Feishu calendar event through the meetings API, checked `joined` and opened the recording. This does not verify a real provider call. `ohosTest` against live `mock_hub.py` on the API 26 Mate 90 Pro emulator (#37919) passed 2/2 (`VISUAL_PASS`).
5. **Exit bar**: Every client with a Meetings page sends the bot into a picked meeting by number or calendar event, shows each state, and never sends it unasked.
6. **Evidence**:
   - Issues: [#32149](https://github.com/nwverse/persona/issues/32149), [#32151](https://github.com/nwverse/persona/issues/32151), [#32152](https://github.com/nwverse/persona/issues/32152), [#34056](https://github.com/nwverse/persona/issues/34056), [#37919](https://github.com/nwverse/persona/issues/37919)
   - Paths: `server/internal/modules/lark/meetingbot/meeting_join.go`, `server/internal/extmgr/bots_meeting_join.go`, `schema/wire/lark-meeting-join.schema.json`, `apple/Packages/PersonaWire/Sources/PersonaWire/LarkMeetingJoinWire.swift`, `apple/Persona/Recording/LarkMeetingJoinModel.swift`, `apple/Persona/Recording/LarkMeetingJoinViews.swift`, `docs/protocol/protocol.md`, `harmony/entry/src/main/ets/core/LarkMeetingJoin.ts`, `harmony/entry/src/main/ets/models/LarkMeetingJoinModel.ets`, `harmony/entry/src/main/ets/components/SettingsPage.ets`, `harmony/entry/src/main/ets/models/MeetingsBookingModel.ets`, `harmony/entry/src/ohosTest/ets/test/MeetingsAutoJoinBotE2E.test.ets`

### live-swarm-board

**Title:** Read-only Live Swarm Board for Antigravity Swarms · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Show a compact native top-bar Swarm entry (with live status dot and worker count) only when a Coding Agent session or Persona Assistant conversation has Swarm state; render zero chrome when absent.
   - Open a read-only Live Swarm Board view showing goal/threads, member roster (with jump-to-worker session navigation), and incremental board.jsonl message feed via GET /api/v1/sessions/{machine_id}/{session_id}/swarm and GET /api/v1/assistant/conversations/{id}/swarm.
2. **Impact**: People running multi-agent Antigravity Swarms can follow goals, worker progress, and live board messages directly from Persona without switching to a terminal TUI.
3. **Rollout**: Additive read-only endpoints and optional SessionInfo.swarm summary alongside existing swarm_workers; older hubs omit Swarm endpoints and clients gracefully hide the entry.
4. **Client status**:
   - **Server** (`shipped`): Typed proto Swarm Board contracts, multi-account Antigravity discovery in server/internal/node/agyswarm, and read-only session & assistant Swarm routes (#34448).
   - **Web** (`shipped`): Lazy-loaded Live Swarm Board dialog and native header entry across ChatView, SplitStage, TaskPanel, SubagentPanel, and Messages; en, zh-Hans, and ja catalogs (#34448).
   - **iOS** (`gap`): Not yet implemented on Apple clients; planned as a follow-up using the same read-only Swarm Board routes.
   - **Android** (`shipped`): Native Compose Live Swarm Board sheet, multi-hub GroupTranslation routing, and top-bar entry across :feature:chat and :feature:assistant; en, zh, and ja resources (#34448).
   - **Harmony** (`shipped`): The compact entry opens a read-only sheet with guarded worker navigation (#38660). FoldableSwarmMatrixE2E verifies the wide inspector and phone fallback on two device profiles.
5. **Exit bar**: Every client supporting Coding Agent sessions and Assistant conversations exposes the read-only Live Swarm Board with consistent member states and incremental message sync.
6. **Evidence**:
   - Issues: [#34448](https://github.com/nwverse/persona/issues/34448), [#35367](https://github.com/nwverse/persona/issues/35367), [#35713](https://github.com/nwverse/persona/issues/35713), [#37980](https://github.com/nwverse/persona/issues/37980)
   - Paths: `server/internal/proto/swarm.go`, `server/internal/node/agyswarm/swarm.go`, `server/internal/hub/swarmhttp/swarmhttp.go`, `server/internal/assistant/swarmboard/routes.go`, `web/src/lib/swarm-board.ts`, `web/src/views/chat/SwarmBoardDialog.tsx`, `android/core/contracts/src/main/kotlin/persona/core/contracts/SwarmBoard.kt`, `harmony/entry/src/main/ets/core/SwarmBoard.ts`, `harmony/entry/src/main/ets/models/SwarmBoardModel.ets`, `harmony/entry/src/main/ets/components/SwarmBoardPanel.ets`, `harmony/entry/src/main/ets/core/SwarmFoldInspector.ts`, `harmony/entry/src/main/ets/components/FoldInspectorPanel.ets`, `harmony/entry/src/ohosTest/ets/test/FoldableSwarmMatrixE2E.test.ets`, `harmony/tests/wave66-swarm-fold-inspector.test.mjs`, `android/feature/chat/src/main/kotlin/persona/feature/chat/SwarmBoardSheet.kt`, `harmony/entry/src/main/ets/models/SwarmCompact.ets`, `harmony/tests/wave108-swarm.mjs`

### long-picture-slices

**Title:** Long screenshots sent as ordered slices · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Cut a picture only when all three readability gates hold (#36170): an orientation-aware ratio past 2.5:1 tall or 3:1 wide, a whole-picture max_side scaling that leaves the short side under 600 px, and a slice short side whose scaled long side reaches at least 1.5 × max_side; the slices keep the short side, are max_side long and overlap by 48 px. Moderate diagrams and barely-over-max_side images stay whole.
   - Fit the slices to per_message and request_bytes by lowering JPEG quality, then the short side (never under 720), then sending only the first slices with a notice.
   - Show the long picture as one thumbnail with a slice-count badge and add a short note for the Agent after the words.
2. **Impact**: A scrolling screenshot reaches the Agent with readable text instead of a strip about 205 px wide.
3. **Rollout**: Automatic for long pictures only. Ordinary photos take the old path unchanged; older hubs need nothing new.
4. **Client status**:
   - **Server** (`n/a`): The slices are ordinary pictures under the existing image limits; the hub is unchanged.
   - **Web** (`shipped`): `lib/image-slices.ts` with `fitPicture`, the tray's slice-count label and the slice note (#35106).
   - **iOS** (`gap`): `MessagePhotos` still scales long pictures as a whole; follow-up with the same constants.
   - **Android** (`shipped`): `LongImageSlices.kt` in the chat composer, the thumbnail badge and the slice note (#35106).
   - **Harmony** (`shipped`): LongImageSlices.ts applies three integer readability checks. ChatAttachments.ets sends JPEG slices in order, falls back to the original on failure and releases native pixel maps and packers (#38808).
5. **Exit bar**: Every client that sends pictures in a message cuts long ones with the constants in docs/protocol/protocol.md "Pictures in a message".
6. **Evidence**:
   - Issues: [#35106](https://github.com/nwverse/persona/issues/35106), [#35218](https://github.com/nwverse/persona/issues/35218), [#35244](https://github.com/nwverse/persona/issues/35244)
   - Paths: `android/feature/chat/src/main/kotlin/persona/feature/chat/LongImageSlices.kt`, `web/src/lib/image-slices.ts`, `docs/protocol/protocol.md`, `harmony/entry/src/main/ets/core/LongImageSlices.ts`, `harmony/entry/src/main/ets/models/ChatAttachments.ets`, `harmony/tests/wave115-rich-media-long-picture-slices.test.mjs`

### main-background-to-notifications

**Title:** Opt-in detachment of routine background rounds and scheduled conclusions from Main Chat · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Gate detachment behind `assistant.main_background_to_notifications` (default false) so default-off timelines remain unchanged.
   - Move verified routine non-owner background rounds off the Main Chat timeline into Background Activity with a per-conversation monotonic `main_seen_by_session` watermark (`POST /api/v1/assistant/notifications/seen`), while keeping owner provenance, pending interactions, errors/refusals, and attempted owner-facing alerts/reviews/escalations inline.
   - Surface attention-first scheduled-task failures and completed non-quiet updates in Scheduled tasks with monotonic `routines_seen_at`, backed by atomic `ScheduleRun.Summary` and `CompletedAt` persistence.
2. **Impact**: Main Chat stays focused on interactive owner conversation and agent dispatch instead of recurring background patrol/relay chatter, while scheduled-task exceptions remain immediately actionable.
3. **Rollout**: Opt-in behind `assistant.main_background_to_notifications` (default false). Turning it off restores every round inline without mutating transcript items.
4. **Client status**:
   - **Server** (`shipped`): Setting, settings tool/profile wiring, strict fail-open transcript classifier (with `owner_alert` and `unrecovered_error` fold enums), atomic `ScheduleRun.Summary`/`CompletedAt` conclusion detachment, per-conversation `main_seen_by_session` and `routines_seen_at` watermarks, and `unhandled_routine_count` / `schedule_incomplete` / `handled_run_ids_complete` completeness signals (#24004).
   - **Web** (`shipped`): Strict Main Chat projection detachment, per-conversation Background Activity unseen badges and explicit Mark seen, attention-first Scheduled tasks tiers and quiet-run toggle, and Settings › Automation preview toggle (#24004).
   - **iOS** (`gap`): Follow-up needed to read `main_background_to_notifications`, `background_seen`, `owner_alert`, and `unrecovered_error`, detach eligible Main Chat rounds, and expose per-conversation Mark seen (#24004).
   - **Android** (`gap`): Follow-up needed to read `main_background_to_notifications`, `background_seen`, `owner_alert`, and `unrecovered_error`, detach eligible Main Chat rounds, and expose per-conversation Mark seen (#24004).
   - **Harmony** (`experiment`): MainChatBackgroundDetach.ts matches every shared fixture. ClientModel.ets and BackgroundActivity.ts route eligible Main Chat rounds to PhoneBackgroundActivity.ets with per-conversation Mark seen, and SettingsPage.ets partitions Scheduled Tasks runs via projectRoutineRunOutcomes/partitionScheduledRunOutcomes with unseen badges and monotonic routines_seen_at acknowledgement on opening settled runs.
5. **Exit bar**: Server, Web, iOS, and Android honor `assistant.main_background_to_notifications`, the shared `spec/fixtures/main-chat-background/cases.json` fail-open rules, and server-backed per-conversation seen watermarks.
6. **Evidence**:
   - Issues: [#24004](https://github.com/nwverse/persona/issues/24004)
   - Paths: `spec/fixtures/main-chat-background/cases.json`, `server/internal/assistantwire/background_seen.go`, `server/internal/assistant/scheduledrun/detach_policy.go`, `server/internal/transcript/background_reply.go`, `server/internal/assistant/schedule/schedule_conclusion_relay.go`, `server/internal/assistant/notifylog/notifications_log.go`, `web/src/lib/main-chat-fold.ts`, `web/src/lib/background-seen.ts`, `web/src/views/chat/BackgroundActivity.tsx`, `web/src/views/assistant/RoutinesAttentionSection.tsx`, `harmony/entry/src/main/ets/core/MainChatBackgroundDetach.ts`, `harmony/entry/src/main/ets/core/BackgroundActivity.ts`, `harmony/entry/src/main/ets/components/PhoneBackgroundActivity.ets`, `harmony/entry/src/main/ets/components/SettingsPage.ets`, `harmony/entry/src/main/ets/models/ClientModel.ets`, `harmony/tests/wave77-cross-client-zero-gap.test.mjs`, `harmony/tests/wave120-zero-gap-certification.test.mjs`

### plan-owner-confirm-unverified

**Title:** The owner's own confirmation of an unverified plan task · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - On a plan task previewed as `unverified` with `owner_confirmable`, offer "I confirm — start with {mode}"; a plan of one task starts at once, a plan of several marks the row for Start with Undo.
   - Send the confirmed rows as `confirm_unverified` with the reviewed permissions to `permission-start`.
2. **Impact**: Plan tasks on launchers whose agent the hub cannot prove (Claude Code wrappers since
3. **Rollout**: On wherever the hub marks a row `owner_confirmable`. Without the owner's press the row stays blocked, as before.
4. **Client status**:
   - **Server** (`shipped`): `owner_confirmable` in the permission preview; `permission-start` accepts `confirm_unverified` on the same revision and records source `owner_confirmed` (#36342).
   - **Web** (`shipped`): Plan card confirm button, confirmed state and Undo (#36342).
   - **iOS** (`shipped`): Plan card confirm button, confirmed state and Undo (#36342).
   - **Android** (`gap`): Only the generated wire type has `ownerConfirmable`; the plan card still shows the row as blocked (#36342).
   - **Harmony** (`shipped`): Owners can confirm unverified tasks on the plan card (#36417) or pinned tray (#36437). `ohosTest` against live `mock_hub.py` on the API 26 Mate 90 Pro emulator (#36719) passed 1/1 per mode (`VISUAL_PASS`). Light/EN card confirmation and Dark/ZH tray Confirm → Undo → Confirm → Start sent `confirm_unverified`, verified at `/mock/plan-unverified/starts`. Plain rows showed no confirmation button. The rerun confirmed `perm_all_blocked` wraps without clipping (#37893).
5. **Exit bar**: Every client that shows plan cards offers the confirmation on an `owner_confirmable` row and sends `confirm_unverified`.
6. **Evidence**:
   - Issues: [#36342](https://github.com/nwverse/persona/issues/36342), [#36417](https://github.com/nwverse/persona/issues/36417), [#36437](https://github.com/nwverse/persona/issues/36437), [#36719](https://github.com/nwverse/persona/issues/36719), [#37893](https://github.com/nwverse/persona/issues/37893)
   - Paths: `server/internal/assistant/task/permconfirm/owner_confirm.go`, `schema/wire/plan-permissions.schema.json`, `web/src/views/assistant/PlanPermissionPreview.tsx`, `web/src/views/assistant/AssistantPlanCard.tsx`, `apple/Persona/Views/Assistant/Tasks/TaskViews.swift`, `harmony/entry/src/main/ets/components/AssistantPlanCard.ets`, `harmony/entry/src/main/ets/components/AssistantCards.ets`, `harmony/entry/src/main/ets/components/TaskTrayStartActions.ets`, `harmony/entry/src/ohosTest/ets/test/PlanOwnerConfirmE2E.test.ets`, `harmony/tests/wave82-plan-owner-confirm-e2e.test.mjs`, `harmony/tests/wave91-assistant-plan-card-extract.test.mjs`

### queued-model-change

**Title:** A model picked while an Agent works waits for its turn · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - On a session with `capabilities.model_queue`, keep the model picker open while the Agent works or asks, and send a pick as `{model, effort?, queue: true}`; picking the model it runs sends `{cancel_queued_model: true}`.
   - Show `pending_model` (the pick that waits, or its error) until the session's row drops it.
2. **Impact**: A model picked during a reply is no longer refused; it applies once the turn is over.
3. **Rollout**: Gated on `capabilities.model_queue` from the node (Claude Code terminals; Antigravity conversations from
4. **Client status**:
   - **Server** (`shipped`): The node forwards `model_queue`, `queue` and `cancel_queued_model` for runtime sessions (#38354); the Antigravity runtime keeps the pick for the next turn (#38181, #38360).
   - **Web** (`shipped`): `session-panel.ts` `pickPlan` queues a pick while the Agent works; the pill and the model panel draw `pending_model` (#38280).
   - **iOS** (`shipped`): `SessionModes.queuedPick` queues a model picked while the Agent works (an Antigravity effort as its variant); the mode menus show the pick that waits or failed, with Keep Current Model (#38346).
   - **Android** (`gap`): Does not read `capabilities.model_queue` or `pending_model`.
   - **Harmony** (`shipped`): When the node advertises model_queue, the composer and Assistant sheet queue model and effort changes, show the pending pick and send cancel_queued_model to keep the current pick (#38660).
5. **Exit bar**: Every client sends a model picked while the Agent works as a queued change and shows the pick that waits.
6. **Evidence**:
   - Issues: [#38181](https://github.com/nwverse/persona/issues/38181), [#38215](https://github.com/nwverse/persona/issues/38215), [#38280](https://github.com/nwverse/persona/issues/38280), [#38346](https://github.com/nwverse/persona/issues/38346), [#38360](https://github.com/nwverse/persona/issues/38360), [#38384](https://github.com/nwverse/persona/issues/38384)
   - Paths: `integrations/antigravity/src/pending-model.ts`, `server/internal/node/runtimes_events.go`, `web/src/lib/session-panel.ts`, `web/src/lib/session-models.ts`, `apple/Persona/Views/Chat/SessionModes.swift`, `apple/Persona/App/AppModel+QueuedModel.swift`, `harmony/entry/src/main/ets/core/QueuedModelChange.ts`, `harmony/entry/src/main/ets/models/SessionComposerModes.ets`, `harmony/entry/src/main/ets/components/SessionComposerModeChip.ets`, `harmony/entry/src/main/ets/components/AssistantModelSheet.ets`, `harmony/tests/wave108-queue.mjs`

### decision-reply-images

**Title:** Support image attachments in Needs-you decision custom replies · **Priority:** `P2` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Check `hello.features` for `decision_reply_images` before offering image attachments in a Needs-you decision custom reply composer.
   - Send validated, scaled `images` (`[{mime, data, name?}]`) on `POST /api/v1/todos/{id}/asks/{ask}/answer` (or `/tasks/{id}/asks/{ask}/answer` / `POST /api/v1/assistant/conversations/{id}/route`), supporting image-only or text+image replies.
   - Show thumbnail preview, preparing state, and removal before send, and retain draft + images on recoverable failures.
2. **Impact**: People answering a Needs-you decision card in their own words can attach screenshots or reference images directly without leaving the card.
3. **Rollout**: Gated on `decision_reply_images` advertised by the Hub when all connected managers support it. Older managers reject image-bearing replies fail-closed with `501 decision_reply_images_unsupported` (`delivered: "none"`); image-less replies stay unchanged.
4. **Client status**:
   - **Server** (`shipped`): Accepts `images` on `TodoAskAnswer` and conversation route decision answers, validates against Hub image limits, persists in `decision_images` under the `reply:` namespace, enforces replay digest matching, and forwards images to live/resumed/successor Agents and supervisor handoffs (#45841).
   - **Web** (`shipped`): Supports clipboard paste, drag-and-drop, opt-in file picker (`core/conversation.decision-reply-images`, default hidden), thumbnail preview/removal, and image-only or text+image sends in `DecisionReply.tsx` (#45841).
   - **iOS** (`gap`): Decision custom reply UI still accepts text only; generated `TodoAskAnswer.images` wire field is available.
   - **Android** (`gap`): Decision custom reply UI still accepts text only; generated `TodoAskAnswer.images` wire field is available.
   - **Harmony** (`gap`): Decision custom reply UI still accepts text only; generated `TodoAskAnswer.images` wire field is available.
5. **Exit bar**: Every client supporting Needs-you custom replies allows attaching scaled images when `decision_reply_images` is advertised.
6. **Evidence**:
   - Issues: [#45841](https://github.com/nwverse/persona/issues/45841)
   - Paths: `schema/wire/todo-view.schema.json`, `server/internal/assistant/task/taskapp/decision_reply_images.go`, `server/internal/hub/httpauth/side_images.go`, `web/src/views/assistant/DecisionReply.tsx`, `web/src/views/assistant/DecisionReply.images.test.tsx`

### partial-plan-dismissal

**Title:** Dismiss remaining tasks on a partially started plan · **Priority:** `P2` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - Keep a started plan actionable while a task has `permission_deferred`, even with an existing to-do ID.
   - Accept the settled plan as started and preserve the tasks already running.
2. **Impact**: Owners can clear a blocked plan without stopping work or closing a to-do.
3. **Rollout**: Uses the existing dismissal route. Older servers may return the unchanged partial plan, which stays pending.
4. **Client status**:
   - **Server** (`shipped`): Versioned dismissal and withdrawal skip deferred tasks, and the feed carries the settled plan.
   - **Web** (`shipped`): The dismissal button shows the number of deferred tasks.
   - **iOS** (`shipped`): The existing plan footer and store already support dismissal on pending plans.
   - **Android** (`shipped`): Both card styles use the deferred flag for pending rows and leave skipped tasks out of the started count.
   - **Harmony** (`shipped`): The card and tray share the deferred flag and accept a settled started response.
5. **Exit bar**: Dismissal removes the plan from pending work and preserves every started assignment.
6. **Evidence**:
   - Issues: [#6739](https://github.com/nwverse/persona/issues/6739), [#35807](https://github.com/nwverse/persona/issues/35807)
   - Paths: `server/internal/assistant/task/taskapp/integration/partial_plan_test.go`, `web/src/views/assistant/PlanPermissionPreview.test.tsx`, `apple/Persona/Views/Assistant/Tasks/TaskViews.swift`, `android/core/contracts/src/main/kotlin/persona/core/contracts/Tasks.kt`, `harmony/tests/assistant-feed.test.mjs`

### assistant-computer-migration

**Title:** Move an assistant setup between computers with preview and rollback · **Priority:** `P1` · **Kind:** `feature`

1. **Client changes** (`feature`):
   - Expose read-only preflight, durable progress, safe retries and conditional rollback through the manager API.
   - Add a lazy Web wizard under Assistant Runs on, with explicit personal-file opt-in and preserved copies on undo.
   - Offer the native migration wizard beside the iOS default computer setting.
2. **Impact**: Owners can move conversations, scheduled tasks, the Inbox execution computer and selected personal notes without editing internal settings.
3. **Rollout**: Web and iOS ship the experimental entry hidden by default. Android and HarmonyOS remain later slices.
4. **Client status**:
   - **Server** (`experiment`): Migration batches, snapshots, retries and rollback are implemented for the experimental owner-confirmed flow.
   - **Web** (`experiment`): The lazy settings wizard covers preflight, confirmation, progress, retry and undo behind the governed entry.
   - **iOS** (`experiment`): Interface Layout enables the native wizard for preview, confirmation, progress, retry and undo.
   - **Android** (`gap`): No migration entry or client flow is implemented yet.
   - **Harmony** (`gap`): No migration entry or client flow is implemented yet.
5. **Exit bar**: Every supported client presents the same server-computed readiness, failure and rollback states, and the optional entries are explicitly enabled.
6. **Evidence**:
   - Issues: [#48620](https://github.com/nwverse/persona/issues/48620)
   - Paths: `apple/Persona/Views/Settings/AssistantMigrationSheet.swift`, `apple/Persona/Views/Settings/AssistantMigrationModel.swift`, `apple/PersonaTests/AssistantMigrationTests.swift`, `server/internal/assistant/settings/migrate/state.go`, `server/internal/assistant/settings/migrate/migrate_rapid_test.go`, `server/internal/assistantwire/migration.go`, `web/src/views/settings-v2/AssistantPage.tsx`, `web/src/views/settings-v2/AssistantMigrationWizard.tsx`, `spec/cross-client-tracking.yaml`

### passed-up-conversation-cards

**Title:** Show cards passed up from another conversation in the main chat · **Priority:** `P1` · **Kind:** `sync-fix`

1. **Client changes** (`sync-fix`):
   - List a card passed up to the owner (no longer `delegating`, with `delegate` words) from another Persona conversation in the main chat's Needs you, count it once and answer it in place.
   - Keep a card its reviewer still holds, and a question asked of the owner in that conversation, out of the main chat.
   - Keep out a card whose asking session is muted, by itself or with its space, or hidden, by an Agent-folder rule or by hand, as `persona_cards` does.
2. **Impact**: A direction's question no longer waits unseen after the main chat was told that the user is asked.
3. **Rollout**: The rule reads existing wire fields, so no hub change is needed and older clients keep today's behavior.
4. **Client status**:
   - **Server** (`shipped`): The hand-over fields and the `persona_cards` count already cover these cards.
   - **Web** (`shipped`): Main chat docks, lists, counts and answers the card under the asking conversation's name.
   - **iOS** (`gap`): The main conversation's tray reads only its own session's cards.
   - **Android** (`shipped`): The main chat tray, its card pager and the home-screen widget share the rule.
   - **Harmony** (`gap`): The tray skips every Assistant session but the open conversation.
5. **Exit bar**: Every client replays spec/fixtures/passed-up-cards and lists the card in the main chat exactly once.
6. **Evidence**:
   - Issues: [#49160](https://github.com/nwverse/persona/issues/49160)
   - Paths: `spec/fixtures/passed-up-cards/cases.json`, `web/src/lib/main-chat-cards.ts`, `android/core/domain/src/main/kotlin/persona/core/domain/tasks/TrayNeedsYou.kt`
