# Documentation

Read the [super rules](SUPER_RULES.md) before acting. They take precedence over all other guidance.
For changes to those rules, follow the approval process in [rule 1](SUPER_RULES.md#rules).

[Get started](operations/getting-started.md) · [Configure Persona](operations/config.md) ·
[Trace a request](architecture/overview.md) · [Contribute](operations/development-workflow.md) ·
[Find a guide](#docs-index) · [Check past pitfalls](lessons/README.md)

<!-- moved-from: CLAUDE.md "Layout" -->
## Layout

Start with the directory you plan to change. Follow the topic link to its guides and the source link to the implementation.
Read the local `CLAUDE.md` when present. For reviews, apply [review guidance](../REVIEW.md) from the root down to that directory.

| Source | Responsibility | Guides |
| --- | --- | --- |
| [`server/cmd/`](../server/cmd/) | Go programs, including `personad` and `persona-link` | [Server](#server) |
| ↳ [`server/internal/hub/`](../server/internal/hub/) | Client connections, routing and event delivery | [Protocol](#protocol) |
| ↳ [`server/internal/assistant/`](../server/internal/assistant/), [`prompts/`](../server/internal/prompts/) | Chats, tasks and model instructions | [Assistant](#assistant) |
| ↳ [`devices/`](../server/internal/devices/), [`node/`](../server/internal/node/), [`host/`](../server/internal/host/) | Computers, sessions and local execution | [Agents and runtimes](#agents-and-runtimes) |
| ↳ [`extmgr/`](../server/internal/extmgr/), [`modules/`](../server/internal/modules/) | Extension host and feature modules | [Extensions](#extensions) |
| ↳ [`db/migrations/`](../server/internal/db/migrations/), [`upgrade/`](../server/internal/upgrade/) | Storage, version gates and rollback | [Upgrades](#upgrades) |
| [`extensions/`](../extensions/) | Standalone extensions, the default for new vertical features | [Individual guides](#standalone-extensions) |
| [`server/extensions/`](../server/extensions/) | Approved bundled extensions | [Sources and channels](#sources-and-channels) |
| [`sdk/`](../sdk/), [`pluginkit/`](../pluginkit/), [`catalog/`](../catalog/) | Extension SDKs, Go helpers and marketplace metadata | [SDK guide](../sdk/README.md) |
| [`schema/`](../schema/), [`spec/`](../spec/) | Schemas, shared behavior, fixtures and UI governance | [Architecture](#architecture) |
| [`integrations/`](../integrations/) | Runtime adapters and runtime SDKs | [Agents and runtimes](#agents-and-runtimes) |
| [`apple/`](../apple/) | iOS, Apple Watch, visionOS, widgets and shared packages | [Apple](#apple) |
| ↳ [`apple/PersonaLink/`](../apple/PersonaLink/) | Separate Mac connector (menu bar app and recording helper) | [Desktop](#desktop) |
| [`android/`](../android/) | Android and PICO Space Pro clients | [Android and PICO](#android-and-pico) |
| [`harmony/`](../harmony/) | HarmonyOS phone and foldable client | [HarmonyOS](#harmonyos) |
| [`native/app-core/`](../native/app-core/) | Shared Rust client core | [Build and bindings](../native/app-core/README.md) |
| [`native/iphone-bridge/`](../native/iphone-bridge/) | Optional Rust bridge on the node | [Device control](#device-control) |
| [`native/persona-screen/`](../native/persona-screen/) | Capture and encode live video | [Screen helper](../native/persona-screen/README.md) |
| [`native/pico-spatial-cockpit/`](../native/pico-spatial-cockpit/) | Standalone PICO OS 6 Spatial Cockpit prototype | [Prototype guide](../native/pico-spatial-cockpit/README.md) |
| [`native/terminal-vt/`](../native/terminal-vt/) | Parse terminal data and produce viewport snapshots | [Terminal library](../native/terminal-vt/README.md) |
| [`.claude/skills/`](../.claude/skills/), [`.agents/skills`](../.agents/skills) | Reusable Agent instructions (symlinked via `.agents/skills`) | [Space Pro setup](../.claude/skills/persona-spacepro/SKILL.md) |
| [`web/`](../web/), [`browser-extension/`](../browser-extension/) | Hub web app and browser extension | [Web](#web) |
| [`desktop/`](../desktop/) | Electron shell for the hub web app on macOS and Windows | [Desktop](#desktop) |
| [`scripts/`](../scripts/), [`tools/`](../tools/) | Builds, generators, tests, deployment and checks | [Development](#development) |
| [`deploy/`](../deploy/), [`Dockerfile`](../Dockerfile), [`site/`](../site/) | Distribution, Docker and the public site | [Installation](#installation) |
| [`docs/`](./) | Module guides, proposals and dated records | [Maintenance](#keeping-this-tree-small) |

<!-- moved-from: CLAUDE.md "Docs index" -->
## Docs index

Find a feature in the [feature map](feature-map.md) and check its review date before relying on it.
For implementation details, use the module guide and linked source. [Plans](#plans) and
[proposals](#design-proposals) describe intent. [Archive records](archive/README.md) preserve evidence from their stated dates.

[Layout](#layout) · [Installation](#installation) · [Extensions](#extensions) · [Development](#development) · [Design](#design) · [Operations](#operations) ·
[Lessons](lessons/README.md) · [Archive](archive/README.md)

### Start here

- [`docs/README.md`](#docs-index) Guide index and repository layout
- [`docs/SUPER_RULES.md`](SUPER_RULES.md) Highest-priority rules and approval requirements
- [`docs/feature-map.md`](feature-map.md) Feature entry points, source, tests and evidence gaps
- [`docs/cross-client-tracking.md`](cross-client-tracking.md) Cross-client alignment matrix

### Installation

- [`docs/operations/getting-started.md`](operations/getting-started.md) Install a hub and pair your phone
- [`docs/operations/config.md`](operations/config.md) Find build and runtime settings and see which values take precedence
- [`docs/operations/core-install.md`](operations/core-install.md) Install and update Persona Core alone
- [`docs/operations/docker.md`](operations/docker.md) Run the hub on Docker or a NAS
- [`docs/operations/link.md`](operations/link.md) Connect your computers with Persona Link
- [`docs/operations/harmonyos.md`](operations/harmonyos.md) Run Persona Link in HiShell on a HarmonyOS PC
- [`docs/operations/persona-link-install.md`](operations/persona-link-install.md) Install the Mac connector independently
- [`docs/operations/mac-node-signing.md`](operations/mac-node-signing.md) Preserve Mac privacy permissions across node updates
- [`docs/operations/windows.md`](operations/windows.md) Run a node on Windows
- [`docs/operations/site.md`](operations/site.md) Website and hosting

### Development

See the [script catalog](../scripts/README.md), [PR review standard](../REVIEW.md) and [UI review invariants](review/ux-invariants.md).

- [`docs/operations/collaboration.md`](operations/collaboration.md) Claim an issue and use the PR templates
- [`docs/operations/development-workflow.md`](operations/development-workflow.md) Follow the change process and run the affected checks
- [`docs/operations/testing.md`](operations/testing.md) Test against a mock hub, use simulators and check privacy · [CI selection](../scripts/ci/paths.py) · [Lane tests](../scripts/ci/test_ci.py)
- [`docs/operations/dual-track-verification.md`](operations/dual-track-verification.md) Verify Core and UX changes
- [`docs/operations/pr-review-automation.md`](operations/pr-review-automation.md) Managed review and merge
- [`docs/operations/main-verification.md`](operations/main-verification.md) Check main and prepare repairs
- [`docs/operations/release.md`](operations/release.md) Signing, distribution and TestFlight

### Architecture

- [`docs/architecture/overview.md`](architecture/overview.md) Trace messages, tasks and storage to their implementations
- [`docs/architecture/evolution-guide.md`](architecture/evolution-guide.md) Read before changing code on any platform
- [`docs/architecture/server-first-logic.md`](architecture/server-first-logic.md) Allocate logic between server and clients
- [`docs/architecture/core-and-modules.md`](architecture/core-and-modules.md) Register and switch feature modules
- [`docs/architecture/control-plane-evolution.md`](architecture/control-plane-evolution.md) Control plane boundaries and migrations
- [`docs/architecture/core-panel-contract.md`](architecture/core-panel-contract.md) Typed Core panel contract
- [`docs/architecture/core-ui-governance.md`](architecture/core-ui-governance.md) UI slots, entry ownership and upgrade defaults
- [`docs/architecture/feature-channels.md`](architecture/feature-channels.md) Development, beta and stable channels

### Protocol

See [shared behavior and fixtures](../spec/README.md) and the [wire schemas](../schema/wire/).

- [`docs/protocol/protocol.md`](protocol/protocol.md) HTTP, WebSocket and node RPC contracts · [Protocol types](../server/internal/proto/) · [Wire checks](../scripts/test/test_doc_wire.py)
- [`docs/protocol/agent-states.md`](protocol/agent-states.md) Agent states and spaces
- [`docs/protocol/counts.md`](protocol/counts.md) Ownership and meaning of user-visible counts
- [`docs/protocol/deep-links.md`](protocol/deep-links.md) Web and app routes
- [`docs/protocol/file-transfer.md`](protocol/file-transfer.md) Receive folders and transfers between computers
- [`docs/protocol/connector-protocol.md`](protocol/connector-protocol.md) Connector v2
- [`docs/protocol/multi-hub.md`](protocol/multi-hub.md) Multiple hub groups on a device
- [`docs/protocol/i18n.md`](protocol/i18n.md) Localization resources and checks
- [`docs/protocol/rolling-upgrade-compatibility.md`](protocol/rolling-upgrade-compatibility.md) Client declarations, server admission and compatibility checks · [Release policy](../server/internal/upgrade/release_policy.go) · [Policy tests](../server/internal/upgrade/release_policy_test.go)

### Server

Read the [server domain rules](../server/internal/CLAUDE.md) and [server review guide](../server/REVIEW.md).

- [`docs/server/architecture.md`](server/architecture.md) Process boundaries, package ownership and the [domain model](server/architecture.md#domain-model) · [Server packages](../server/internal/)
- [`docs/server/server.md`](server/server.md) Program modes, storage and operations
- [`docs/server/mesh.md`](server/mesh.md) Linked hubs
- [`docs/server/collab.md`](server/collab.md) Multi-agent collaboration
- [`docs/server/agent-sharing.md`](server/agent-sharing.md) Session sharing and ownership
- [`docs/server/assistant-sharing.md`](server/assistant-sharing.md) Assistant conversation sharing
- [`docs/server/agent-sandbox.md`](server/agent-sandbox.md) Agent sandbox
- [`docs/server/machines.md`](server/machines.md) Computer monitoring
- [`docs/server/machine-usage-map.md`](server/machine-usage-map.md) Disk usage, cleanup and offloading
- [`docs/server/launcher-health.md`](server/launcher-health.md) Launcher checks and recovery
- [`docs/server/usage-windows.md`](server/usage-windows.md) Subscription usage
- [`docs/server/web-publishing.md`](server/web-publishing.md) Web publishing

### Assistant

- [`docs/assistant/assistant.md`](assistant/assistant.md) Main chat, side chats and capabilities
- [`docs/assistant/onboarding.md`](assistant/onboarding.md) Set up the first conversation
- [`docs/assistant/unified-entry.md`](assistant/unified-entry.md) Routes into the main chat
- [`docs/assistant/assistant-views.md`](assistant/assistant-views.md) Rich chat content
- [`docs/assistant/dashboards.md`](assistant/dashboards.md) Pages created and kept from a conversation
- [`docs/assistant/approval-clarification.md`](assistant/approval-clarification.md) Questions on prepared approvals
- [`docs/assistant/quiet-relay-delivery.md`](assistant/quiet-relay-delivery.md) Deliver kept relays
- [`docs/assistant/managers.md`](assistant/managers.md) Manager responsibilities
- [`docs/assistant/manager-handover.md`](assistant/manager-handover.md) Hot handover between managers
- [`docs/assistant/agent-work.md`](assistant/agent-work.md) Work states and triage
- [`docs/assistant/collaboration-roles.md`](assistant/collaboration-roles.md) Roles and turn checkpoints
- [`docs/assistant/owner-utterances.md`](assistant/owner-utterances.md) Queue the owner's own words
- [`docs/assistant/north-star.md`](assistant/north-star.md) Interruption and availability metrics
- [`docs/assistant/todos.md`](assistant/todos.md) To-do lifecycle, supervision and external waits
- [`docs/assistant/todo-status-sop.md`](assistant/todo-status-sop.md) To-do status sections
- [`docs/assistant/model-config.md`](assistant/model-config.md) Providers and model configuration
- [`docs/assistant/model-profiles.md`](assistant/model-profiles.md) Model profiles
- [`docs/assistant/execution-spec.md`](assistant/execution-spec.md) Runtime, channel, model and effort
- [`docs/assistant/execution-pools.md`](assistant/execution-pools.md) Cross-machine routing and execution pools
- [`docs/assistant/prompts.md`](assistant/prompts.md) Prompt sources, composition and language · [Templates](../server/internal/prompts/) · [Assistant goldens](../server/internal/prompts/assistant_prompt_goldens_test.go)
- [`docs/assistant/tone-cards.md`](assistant/tone-cards.md) Tone cards
- [`docs/assistant/rulebooks.md`](assistant/rulebooks.md) Managed rules
- [`docs/assistant/factbooks.md`](assistant/factbooks.md) Managed facts
- [`docs/assistant/inbox.md`](assistant/inbox.md) Inbox and triage
- [`docs/assistant/knowledge.md`](assistant/knowledge.md) Knowledge files, indexes and search
- [`docs/assistant/office.md`](assistant/office.md) Generate Office files
- [`docs/assistant/voice.md`](assistant/voice.md) Voice conversations
- [`docs/assistant/urgent-call.md`](assistant/urgent-call.md) Urgent calls and fallbacks
- [`docs/assistant/meeting-minutes.md`](assistant/meeting-minutes.md) Recorded meetings · [Bundled minutes and tests](../server/extensions/recording/minutesalgo/)
- [`docs/assistant/day-recap.md`](assistant/day-recap.md) All-day recording and daily recap
- [`docs/assistant/weekly-review.md`](assistant/weekly-review.md) Weekly review
- [`docs/assistant/health.md`](assistant/health.md) Health space
- [`docs/assistant/health-archive.md`](assistant/health-archive.md) Health sample backup and read access

### Agents and runtimes

For optional remote desktop integration, see [Guacamole deployment and verification](../integrations/guacamole-rdp/README.md).

- [`docs/integrations/engines.md`](integrations/engines.md) Host engines, capabilities and selection
- [`docs/integrations/runtimes.md`](integrations/runtimes.md) Add an Agent runtime
- [`docs/integrations/launchers.md`](integrations/launchers.md) Model providers and launcher aliases
- [`docs/integrations/terminal.md`](integrations/terminal.md) Terminal control
- [`docs/integrations/agent-goal.md`](integrations/agent-goal.md) Agent goals
- [`docs/integrations/a2a.md`](integrations/a2a.md) Agent addresses, delivery and A2A JSON-RPC
- [`docs/integrations/script-cli.md`](integrations/script-cli.md) Ask, notify and request decisions from scripts
- [`docs/integrations/daemons.md`](integrations/daemons.md) Daemon runtimes
- [`docs/integrations/managed-agents.md`](integrations/managed-agents.md) Managed Agents sessions
- [`docs/integrations/claude-integration.md`](integrations/claude-integration.md) Claude Code
- [`docs/integrations/codex.md`](integrations/codex.md) Codex support
- [`docs/integrations/codex-app-server.md`](integrations/codex-app-server.md) Codex app-server
- [`docs/integrations/dsh.md`](integrations/dsh.md) DeepSeek Harness
- [`docs/integrations/pi.md`](integrations/pi.md) pi and pi-web
- [`docs/integrations/omp.md`](integrations/omp.md) Oh My Pi
- [`docs/integrations/opencode.md`](integrations/opencode.md) OpenCode
- [`docs/integrations/herdr-core.md`](integrations/herdr-core.md) Herdr App
- [`docs/integrations/orca.md`](integrations/orca.md) Orca
- [`docs/integrations/paseo.md`](integrations/paseo.md) Paseo

### Extensions

Start with [extension admission](extensions/extensions.md#extension-admission), the [extension schema](../schema/extension/README.md) and [SDK](../sdk/README.md).
See also [individual extension guides](#standalone-extensions).

- [`docs/installation.md`](installation.md) Install an extension
- [`docs/development.md`](development.md) Develop an extension
- [`docs/releases.md`](releases.md) Extension releases and compatibility
- [`docs/extensions/extensions.md`](extensions/extensions.md) Admission, manifest and lifecycle
- [`docs/extensions/capability-map.md`](extensions/capability-map.md) Extension points, permissions, storage and publication
- [`docs/extensions/core-only-features.md`](extensions/core-only-features.md) Add features to a Core install through the SDK
- [`docs/extensions/extension-settings.md`](extensions/extension-settings.md) Host-owned settings layout
- [`docs/extensions/secret-providers.md`](extensions/secret-providers.md) Secret references and resolution
- [`docs/extensions/repository-providers.md`](extensions/repository-providers.md) Code hosting and repository operations
- [`docs/extensions/hostmodule/eventbus.md`](extensions/hostmodule/eventbus.md) Durable event subscriptions
- [`docs/extensions/hostmodule/jobrunner.md`](extensions/hostmodule/jobrunner.md) Storage queue job runner
- [`docs/extensions/hostmodule/nodecallback.md`](extensions/hostmodule/nodecallback.md) Call the hub from a node extension
- [`docs/extensions/hostmodule/xcall.md`](extensions/hostmodule/xcall.md) Versioned cross-extension services

### Standalone extensions

Find the extension under [`extensions/`](../extensions/) by its folder name. For shared setup and version checks,
see [Extensions](#extensions).

#### Connect accounts and manage approvals

- [`docs/extensions/agent-bypass-allow.md`](extensions/agent-bypass-allow.md) Claude Code confirmation rules
- [`docs/extensions/chatgpt-apps.md`](extensions/chatgpt-apps.md) Connected apps and actions
- [`docs/extensions/onepassword.md`](extensions/onepassword.md) Vault access and write approvals
- [`docs/extensions/persona-phone.md`](extensions/persona-phone.md) Target phone and handoffs
- [`docs/extensions/personal-profile.md`](extensions/personal-profile.md) When profile details are shared

#### Receive messages and route replies

- [`docs/extensions/discord.md`](extensions/discord.md) Initial history import
- [`docs/extensions/feishu-sidebar.md`](extensions/feishu-sidebar.md) Sidebar link destinations
- [`docs/extensions/hpc-mail.md`](extensions/hpc-mail.md) Mailbox selection
- [`docs/extensions/larkx.md`](extensions/larkx.md) Message formats, attachments and triggers
- [`docs/extensions/telegram.md`](extensions/telegram.md) Personal Telegram account and Inbox
- [`docs/extensions/telegram-bot.md`](extensions/telegram-bot.md) Chat through a Telegram bot
- [`docs/extensions/whatsapp.md`](extensions/whatsapp.md) Message sync and assistant triggers

#### Follow feeds and events

- [`docs/extensions/hackernews.md`](extensions/hackernews.md) Post filters
- [`docs/extensions/linuxdo.md`](extensions/linuxdo.md) Pinned topics
- [`docs/extensions/macro-radar.md`](extensions/macro-radar.md) Event reminders
- [`docs/extensions/markets.md`](extensions/markets.md) Gain and loss display
- [`docs/extensions/rsshub.md`](extensions/rsshub.md) Feed URLs and routes
- [`docs/extensions/v2ex.md`](extensions/v2ex.md) Nodes and keywords
- [`docs/extensions/x.md`](extensions/x.md) Digest sources

#### Run services and review changes

- [`docs/extensions/cloud-hosts.md`](extensions/cloud-hosts.md) Cloud regions and service coverage
- [`docs/extensions/cursor-cloud.md`](extensions/cursor-cloud.md) Automated pull requests
- [`docs/extensions/disklessly.md`](extensions/disklessly.md) Cache cleanup and session offload
- [`docs/extensions/github.md`](extensions/github.md) Pull requests outside the Inbox
- [`docs/extensions/magpie-usage.md`](extensions/magpie-usage.md) Sidebar allowances
- [`docs/extensions/direction-workspace.md`](extensions/direction-workspace.md) Direction briefs, decisions, handoffs and reviewed suggestions
- [`docs/extensions/project-hub.md`](extensions/project-hub.md) Project coordination, causal evolution topology and controlled KB write-back
- [`docs/extensions/model-vitals.md`](extensions/model-vitals.md) Local model speed, reasoning and tool telemetry
- [`docs/extensions/sentry.md`](extensions/sentry.md) Log collection

#### Organize conversations and knowledge

- [`docs/extensions/enkeep-memory.md`](extensions/enkeep-memory.md) Background memory updates
- [`docs/extensions/relingo.md`](extensions/relingo.md) Saved words
- [`docs/extensions/search-as-code.md`](extensions/search-as-code.md) Archived conversation search
- [`docs/extensions/space-conversations.md`](extensions/space-conversations.md) Conversations by topic
- [`docs/extensions/spaces.md`](extensions/spaces.md) Boards for structured records
- [`docs/extensions/study.md`](extensions/study.md) Note sources and review limits

#### Personalize the interface

- [`docs/extensions/avatar2d.md`](extensions/avatar2d.md) Listening motions
- [`docs/extensions/custom-looks.md`](extensions/custom-looks.md) Avatar sources
- [`docs/extensions/showcase.md`](extensions/showcase.md) Components across client versions
- [`docs/extensions/starter-kit.md`](extensions/starter-kit.md) Skills and themes

#### Plan daily activities

- [`docs/extensions/amap.md`](extensions/amap.md) Map request limits
- [`docs/extensions/household.md`](extensions/household.md) Household reminders
- [`docs/extensions/opengym.md`](extensions/opengym.md) Missing workouts
- [`docs/extensions/steam.md`](extensions/steam.md) Steam connection options
- [`docs/extensions/water.md`](extensions/water.md) Move tracking to Health
- [`docs/extensions/weather.md`](extensions/weather.md) Pollen data

### Sources and channels

- [`docs/extensions/channels.md`](extensions/channels.md) Conversation channels
- [`docs/extensions/connectors.md`](extensions/connectors.md) Connector inventory and lifecycle
- [`docs/extensions/subscriptions.md`](extensions/subscriptions.md) Source subscriptions
- [`docs/extensions/extension-messaging.md`](extensions/extension-messaging.md) Messaging sources
- [`docs/extensions/source-api-handlers.md`](extensions/source-api-handlers.md) Proposed source API and assistant handler contracts
- [`docs/extensions/mail.md`](extensions/mail.md) Email
- [`docs/extensions/wechat.md`](extensions/wechat.md) WeChat bot
- [`docs/extensions/feishu.md`](extensions/feishu.md) Lark integration
- [`docs/extensions/bots.md`](extensions/bots.md) Lark bot
- [`docs/extensions/lark-agent.md`](extensions/lark-agent.md) Start an Agent in Lark
- [`docs/extensions/lark-attachments.md`](extensions/lark-attachments.md) Send images and files
- [`docs/extensions/lark-token-providers.md`](extensions/lark-token-providers.md) Lark token providers
- [`docs/extensions/lark-encryption.md`](extensions/lark-encryption.md) Encrypted-message migration
- [`docs/extensions/lark-migration.md`](extensions/lark-migration.md) Feature migration history
- [`docs/extensions/lark-migration-inventory.md`](extensions/lark-migration-inventory.md) Source ownership and migration checklist
- [`docs/extensions/deepseek-speech.md`](extensions/deepseek-speech.md) DeepSeek speech
- [`docs/extensions/doubao-asr.md`](extensions/doubao-asr.md) Doubao ASR (unofficial private endpoint)
- [`docs/extensions/openai-speech.md`](extensions/openai-speech.md) OpenAI-compatible speech
- [`docs/extensions/volcengine-speech.md`](extensions/volcengine-speech.md) Volcengine speech

| Transport design | Scope |
| --- | --- |
| [Telegram](extensions/telegram-mtproto-session-transport.md) | `docs/extensions/telegram-mtproto-session-transport.md` proposed controlled MTProto sessions and synthetic-only design evidence |

### Device control

- [`docs/extensions/computer-use.md`](extensions/computer-use.md) Computer control
- [`docs/extensions/iphone.md`](extensions/iphone.md) iPhone control overview
- [`docs/extensions/iphone-bridge.md`](extensions/iphone-bridge.md) Node bridge
- [`docs/extensions/iphone-pairing.md`](extensions/iphone-pairing.md) Pairing and sessions
- [`docs/extensions/iphone-control.md`](extensions/iphone-control.md) Elements, actions and approvals

### Design

For settings and familiar interactions, check [copy, live previews and Labs](design/PRINCIPLES.md#settings-copy-live-previews-and-habit-changing-labs-guardrail).

- [`docs/design/AGENT_CHECKLIST.md`](design/AGENT_CHECKLIST.md) Checklist before UI work
- [`docs/design/PRINCIPLES.md`](design/PRINCIPLES.md) Product principles and acceptance criteria
- [`docs/design/DESIGN_SYSTEM.md`](design/DESIGN_SYSTEM.md) Shared tokens, components, interaction and content
- [`docs/review/ux-invariants.md`](review/ux-invariants.md) Cross-client UX review checks
- [`docs/design/DECISIONS.md`](design/DECISIONS.md) Design decisions and superseded rules
- [`docs/design/HIG_AUDIT.md`](design/HIG_AUDIT.md) Apple HIG audit
- [`docs/design/sidebar-navigation.md`](design/sidebar-navigation.md) iPhone and iPad navigation
- [`docs/design/task-cards.md`](design/task-cards.md) Task cards on iOS and web
- [`docs/design/web-prototyping.md`](design/web-prototyping.md) Browser prototypes and implementation comparisons
- [`docs/design/machine-cloud-ops.md`](design/machine-cloud-ops.md) Cloud host operations

### Apple

See the [Apple project](../apple/project.yml), [Apple guidance](../apple/CLAUDE.md) and [desktop clients](#desktop).

- [`docs/apple/ios.md`](apple/ios.md) iOS and watchOS
- [`docs/apple/package-slices.md`](apple/package-slices.md) Apple package boundaries, test migration and build-cache checks
- [`docs/apple/performance.md`](apple/performance.md) Budgets and measurements before Apple changes
- [`docs/apple/ios-state.md`](apple/ios-state.md) State and redraws
- [`docs/apple/shell.md`](apple/shell.md) Frontmost page and shell state
- [`docs/apple/sidebar.md`](apple/sidebar.md) Sidebar rows and navigation
- [`docs/apple/icons.md`](apple/icons.md) Apple icon catalog
- [`docs/apple/persona.md`](apple/persona.md) Avatars
- [`docs/apple/integrations.md`](apple/integrations.md) Integration data and settings
- [`docs/apple/vision.md`](apple/vision.md) visionOS
- [`docs/apple/home-widgets.md`](apple/home-widgets.md) Home Screen and Lock Screen widgets
- [`docs/apple/live-activity.md`](apple/live-activity.md) Lock Screen and Dynamic Island
- [`docs/apple/intents.md`](apple/intents.md) App Intents and Shortcuts
- [`docs/apple/siri.md`](apple/siri.md) Siri integration
- [`docs/apple/calls.md`](apple/calls.md) System and urgent calls
- [`docs/apple/carplay.md`](apple/carplay.md) CarPlay voice conversations
- [`docs/apple/meta-glasses.md`](apple/meta-glasses.md) Smart glasses
- [`docs/apple/phone-tools.md`](apple/phone-tools.md) Phone data tools
- [`docs/apple/recording.md`](apple/recording.md) Recordings in the knowledge base
- [`docs/apple/recording-rolling.md`](apple/recording-rolling.md) Rolling recording and health bookmarks

### Android and PICO

See [Android guidance](../android/CLAUDE.md), [Space Pro guidance](../android/spacepro/CLAUDE.md) and the [Spatial Cockpit prototype](../native/pico-spatial-cockpit/README.md).

- [`docs/android/android.md`](android/android.md) Android app, build and verification
- [`docs/android/android-design.md`](android/android-design.md) Interface styles and design system
- [`docs/android/agents-session-lists.md`](android/agents-session-lists.md) Android bounded Agents lists, revision recovery and status/grouping capsule
- [`docs/android/pico-space-pro.md`](android/pico-space-pro.md) PICO Space Pro APK, WebSpatial and publishing

### HarmonyOS

See [HarmonyOS guidance](../harmony/CLAUDE.md), the [build guide](../harmony/README.md) and [historical design preview](archive/harmony/prototype.html).

- [`docs/harmony/harmony.md`](harmony/harmony.md) Native app, architecture and verification
- [`docs/harmony/device-validation.md`](harmony/device-validation.md) Device setup and physical validation
- [`docs/harmony/xiaoyi.md`](harmony/xiaoyi.md) XiaoYi integration

### Web

See [Web guidance](../web/CLAUDE.md) and [implementation tokens and variants](../DESIGN.md).

- [`docs/web/web.md`](web/web.md) Hub web app · [Module host](../web/src/core/module-host.ts) · [Host tests](../web/src/core/module-host.test.ts)
- [`docs/web/browser-extension.md`](web/browser-extension.md) Selection and comments
- [`docs/web/workspace-board.md`](web/workspace-board.md) Workspace board
- [`docs/web/review.md`](web/review.md) Review session changes
- [`docs/web/preview.md`](web/preview.md) Dev server previews
- [`docs/web/screenshots/lark-inbox/README.md`](web/screenshots/lark-inbox/README.md) Lark Inbox fixture
- [`docs/web/screenshots/task-execution/README.md`](web/screenshots/task-execution/README.md) Scheduled execution fixture
- [`docs/web/screenshots/task-workspace/README.md`](web/screenshots/task-workspace/README.md) Workspace policy fixture

### Desktop

The [Electron shell](../desktop/) is the Mac and Windows desktop client; [Persona Link](operations/link.md) is a separate project.

- [`docs/desktop/desktop.md`](desktop/desktop.md) Electron shell, packaging and local Link controls
- [`docs/desktop/mac-acceptance.md`](desktop/mac-acceptance.md) Physical Mac checks for Electron

### Operations

- [`docs/operations/admin.md`](operations/admin.md) Admin console
- [`docs/operations/network.md`](operations/network.md) Direct access, TLS, pinning and private networks
- [`docs/operations/net.md`](operations/net.md) Tunnels between computers
- [`docs/operations/ports.md`](operations/ports.md) Port forwarding
- [`docs/operations/clipboard.md`](operations/clipboard.md) Clipboard sharing
- [`docs/operations/auth-relay.md`](operations/auth-relay.md) Authentication relay
- [`docs/operations/push-relay.md`](operations/push-relay.md) Push relay
- [`docs/operations/node-repository-adapters.md`](operations/node-repository-adapters.md) Repository adapters
- [`docs/operations/profile-export.md`](operations/profile-export.md) Move an assistant to another hub
- [`docs/operations/developing-persona.md`](operations/developing-persona.md) Device diagnostics and exports
- [`docs/operations/profiling.md`](operations/profiling.md) CPU profiles
- [`docs/operations/telemetry.md`](operations/telemetry.md) Errors and OpenTelemetry
- [`docs/operations/runtime-cli.md`](operations/runtime-cli.md) DEBUG command channel
- [`docs/operations/logical-input-reconciliation.md`](operations/logical-input-reconciliation.md) Audit blocked inputs and resolutions

### Upgrades

Check the [rolling-upgrade contract](protocol/rolling-upgrade-compatibility.md) before changing a compatibility boundary.

- [`docs/operations/runtime-layout.md`](operations/runtime-layout.md) Runtime paths and backup policy
- [`docs/operations/hub-backup.md`](operations/hub-backup.md) Scheduled backups
- [`docs/operations/upgrade.md`](operations/upgrade.md) In-place upgrades
- [`docs/operations/hub-restart.md`](operations/hub-restart.md) Seamless hub restart
- [`docs/operations/hub-update.md`](operations/hub-update.md) Hub releases and automatic updates · [Update logic](../server/internal/hub/updateprogram/) · [Ordinary confirmation and rollback tests](../server/internal/hub/selfupdate_test.go)
- [`docs/operations/node-update.md`](operations/node-update.md) Update a node through Persona Link
- [`docs/operations/n1-compatibility.md`](operations/n1-compatibility.md) N-1 compatibility gates
- [`docs/operations/rename.md`](operations/rename.md) Naming and registered identities
- [`docs/operations/persona-cutover.md`](operations/persona-cutover.md) Historical cutover plan and approval boundaries

### Design proposals

- [`docs/assistant/work-items.md`](assistant/work-items.md) Shared work item model
- [`docs/design/proposals/owner-at-a-glance.md`](design/proposals/owner-at-a-glance.md) Directions and tasks at a glance
- [`docs/design/proposals/owner-utterances.md`](design/proposals/owner-utterances.md) Owner requests and progress
- [`docs/design/proposals/assistant-instructions.md`](design/proposals/assistant-instructions.md) Instruction ownership and behavior checks
- [`docs/design/proposals/assistant-search.md`](design/proposals/assistant-search.md) Conversation search
- [`docs/design/proposals/main-chat-availability.md`](design/proposals/main-chat-availability.md) Background work and availability
- [`docs/design/proposals/continuous-improvement-loop.md`](design/proposals/continuous-improvement-loop.md) Verification and execution loop
- [`docs/design/proposals/hub-token-boundary.md`](design/proposals/hub-token-boundary.md) Separating hub access from owner approval
- [`docs/design/proposals/inbox-sources-migration.md`](design/proposals/inbox-sources-migration.md) Inbox source migration
- [`docs/design/proposals/meeting-recording.md`](design/proposals/meeting-recording.md) Recording interactions
- [`docs/design/proposals/model-settings-ux.md`](design/proposals/model-settings-ux.md) Model settings
- [`docs/design/proposals/todos-redesign.md`](design/proposals/todos-redesign.md) To-do workspace
- [`docs/design/proposals/ux-core-verification-dual-track.md`](design/proposals/ux-core-verification-dual-track.md) UX and Core verification
- [`docs/design/prototypes/todos/README.md`](design/prototypes/todos/README.md) To-do prototypes
- [`docs/design/prototypes/todos/v1/notes.md`](design/prototypes/todos/v1/notes.md) Paper and Pane
- [`docs/design/prototypes/todos/v2/notes.md`](design/prototypes/todos/v2/notes.md) Rounds
- [`docs/design/prototypes/todos/v3/notes.md`](design/prototypes/todos/v3/notes.md) Spine

### Plans

Check the corresponding guide and source to see which phases have shipped.

- [`docs/plans/plan-typed-core.md`](plans/plan-typed-core.md) Typed Core boundary
- [`docs/plans/plan-kb-recording-port.md`](plans/plan-kb-recording-port.md) Recording storage
- [`docs/plans/plan-lark-remaining-ports.md`](plans/plan-lark-remaining-ports.md) Lark ownership boundaries
- [`docs/plans/plan-inbox-vertical-slice.md`](plans/plan-inbox-vertical-slice.md) Inbox domain
- [`docs/plans/plan-derived-counts.md`](plans/plan-derived-counts.md) Manager-owned counts
- [`docs/plans/plan-extensions.md`](plans/plan-extensions.md) Extension architecture
- [`docs/plans/plan-feature-placement.md`](plans/plan-feature-placement.md) Which features become extensions, modules or stay in Core
- [`docs/plans/plan-connectors.md`](plans/plan-connectors.md) Connector architecture
- [`docs/plans/plan-lark-cli.md`](plans/plan-lark-cli.md) Lark CLI
- [`docs/plans/plan-discord.md`](plans/plan-discord.md) Discord
- [`docs/plans/plan-x.md`](plans/plan-x.md) X
- [`docs/plans/plan-ego-browser.md`](plans/plan-ego-browser.md) Ego browser
- [`docs/plans/plan-agent-dispatch.md`](plans/plan-agent-dispatch.md) Cross-machine delegation
- [`docs/plans/plan-session-search.md`](plans/plan-session-search.md) Session search
- [`docs/plans/plan-zero-block-harness-interaction.md`](plans/plan-zero-block-harness-interaction.md) Nonblocking Agent interaction
- [`docs/plans/plan-agy-desktop-persona-tools.md`](plans/plan-agy-desktop-persona-tools.md) Scoped Persona tools in Antigravity Desktop
- [`docs/plans/plan-antigravity.md`](plans/plan-antigravity.md) Antigravity
- [`docs/plans/plan-orca-support.md`](plans/plan-orca-support.md) Orca terminals
- [`docs/plans/plan-tmux-support.md`](plans/plan-tmux-support.md) tmux
- [`docs/plans/plan-persona-screen-delivery.md`](plans/plan-persona-screen-delivery.md) Windows live-screen helper delivery
- [`docs/plans/plan-persona-screen-delivery-implementation.md`](plans/plan-persona-screen-delivery-implementation.md) Windows helper implementation steps
- [`docs/plans/plan-rust-core.md`](plans/plan-rust-core.md) Shared Rust core
- [`docs/plans/plan-rust-core-sync.md`](plans/plan-rust-core-sync.md) Sync driver
- [`docs/plans/plan-rust-core-phase4-storage.md`](plans/plan-rust-core-phase4-storage.md) Local caches

#### Android and iOS alignment

- [`docs/plans/android-ios-alignment/README.md`](plans/android-ios-alignment/README.md) Plan and phases
- [`docs/plans/android-ios-alignment/phase-0-decisions-and-baseline.md`](plans/android-ios-alignment/phase-0-decisions-and-baseline.md) Baseline
- [`docs/plans/android-ios-alignment/phase-1-tokens-and-guards.md`](plans/android-ios-alignment/phase-1-tokens-and-guards.md) Tokens and guards
- [`docs/plans/android-ios-alignment/phase-2-interactions.md`](plans/android-ios-alignment/phase-2-interactions.md) Interaction rules
- [`docs/plans/android-ios-alignment/phase-3-feature-gaps.md`](plans/android-ios-alignment/phase-3-feature-gaps.md) Feature gaps
- [`docs/plans/android-ios-alignment/phase-4-staying-aligned.md`](plans/android-ios-alignment/phase-4-staying-aligned.md) Maintenance
- [`docs/plans/android-ios-alignment/agents-page.md`](plans/android-ios-alignment/agents-page.md) Agents page
- [`docs/plans/android-ios-alignment/chats.md`](plans/android-ios-alignment/chats.md) Conversations

## Keeping this tree small

- Give a maintained guide one entry under [Docs index](#docs-index). Use a relative link with the repository path
  in backticks as its label. Keep each entry on its own line and update incoming links when a file moves.
- Record pitfalls in the [lessons index](lessons/README.md) by topic. Keep design trade-offs in the module guide.
  Keep [dated evidence](archive/README.md) only for unique measurements, unresolved checks or decisions missing from a guide.
- Keep images and verification media out of `docs/` and attach review screenshots to the PR.
  See [README assets](lessons/readme-assets.md), [the asset generator](../scripts/assets/make_readme_assets.py) and its [tests](../scripts/assets/test_readme_assets.py).
- Run the [documentation checks](operations/development-workflow.md#build-and-verify), including [index checks](../scripts/test/test_doc_paths.py). For document or asset moves,
  also run `python3 scripts/test/test_readme_languages.py`. Check [tracker numbering](operations/collaboration.md#rules)
  before following issue references in older lines.
