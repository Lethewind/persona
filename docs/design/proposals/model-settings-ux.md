# Proposal: Model Settings, Model Schemes, and Antigravity Orchestrator UX Redesign

Tracking issues:

- **P0 (#18753)**: Codex `config.toml` model validation, fail-fast startup guards, validated pickers replacing free-text model inputs across Web, Apple, and Android, and display-name-to-slug suggestion.
- **P1 (#18754)**: Server-first resolved default chain (concrete provider, model, thinking effort, origin, jump links, invalid local config alerts), model-filtered effort pickers on Apple and Android, and concrete model pinning on scheme capture/creation.
- **P2 (#18755)**: Unified cross-platform page hierarchy, Effective Overview card, active-scheme Save & Apply, pinned child-override indicators with one-click reset, plain-language wording, unified trilingual terminology (`en`, `zh-Hans`, `ja`), and mobile scheme lifecycle parity.
- **P3 (#18756)**: Antigravity (`agy`) Orchestrator custom Planner/Executor model + thinking effort configuration and launch pass-through.

## Intended audience

Everyday Persona users (`Assistant`, `docs/SUPER_RULES.md` rules 0 and 4) who want to choose a performance or economy model scheme and understand at a glance what each feature runs on, alongside Agent users (`Agents`) who customize per-computer CLI defaults, presets, or dual-model Orchestrator pairs. Everyday controls stay clear and picker-driven; raw model IDs, launcher overrides, and candidate policies sit progressively behind secondary or advanced controls (`docs/design/PRINCIPLES.md`, principles 1–6).

## Root causes identified

1. **Four-layer implicit inheritance with opaque "Default" labels**:
   A call's effective model and thinking effort pass through `Model Profile` → `Category` → `Child purpose / Preset` → `Launcher / Local CLI config file` → `CLI / Model native default`. Empty fields render only `"Default"` or `"Follow default"` without naming the resolved model, resolved effort, or configuration source.
2. **Silent ignoring of invalid local Codex defaults**:
   `server/internal/node/agentexec/codex/codexhome/settings.go` exposes Codex's `model` key as an unvalidated free-text `string`. Writing a display name such as `"GPT-6.2 Sol"` into `~/.codex/config.toml` succeeds, while `server/internal/node/codex_models_cache_shim.go` silently drops values that fail `proto.ValidModelID`. Empty-model automatic conversations and scheduled tasks then invoke Codex without `-m`, failing inside Codex CLI instead of preventing or surfacing the broken config.
3. **Free-text model fields in mobile and API settings**:
   `apple/Persona/Views/Settings/ModelProfilesViews.swift`, `apple/Persona/Views/Settings/ModelConfigurationView.swift`, `android/feature/settings/src/main/kotlin/persona/feature/settings/ModelProfilesScreen.kt`, and `android/feature/settings/src/main/kotlin/persona/feature/settings/ModelConfigurationScreen.kt` still expose raw text fields for profile purpose bindings, Agent presets, and Direct API purposes instead of searchable model pickers.
4. **Terminology overlap and dual-step scheme editing**:
   In `zh-Hans`, four distinct concepts (`ModelProfile`, `ModelTier`, Claude alias mappings, and Android `Effort`) share the word `"档位"`. Editing an active profile requires saving the template and applying it separately, and separately pinned child purposes (`assistant.main`, `assistant.supervise`, `inbox.agent`, `lark.agent`) stay unaffected by profile switches without warning or quick reset.
5. **No Planner/Executor configuration for Antigravity Orchestrator**:
   `integrations/antigravity/lib/models.js` parses only trailing effort suffixes, leaving Orchestrator entries with empty effort lists and no Planner/Executor controls in `server/internal/node/agyompconfig.go`, `ModelBinding`, `ModelTier`, or client pickers.

## Milestone breakdown

### P0 (#18753): Codex config hardening & validated pickers everywhere

- **Node (`server/internal/node/agentexec/codex/codexhome/settings.go`, `server/internal/node/codex_models_cache_shim.go`)**:
  - Populate Codex `model` dropdown options dynamically from `readCodexHomeModels` (slugs from `models_cache.json` / `config.toml`), mirroring `server/internal/node/agyompconfig.go`.
  - When `config.toml` already holds a `model` failing `proto.ValidModelID`, preserve the file untouched on read, set `IgnoredValue` and an actionable `Detail` warning (suggesting a matching catalog slug when one matches the normalized display name), and reject invalid `setCodexSetting("model", ...)` writes with the same slug suggestion.
  - Guard empty-model Codex launches (`server/internal/node/assistant_codex_thread.go`, `server/internal/node/codex_start.go`) before starting the CLI so broken local defaults fail fast with an actionable remediation message.
- **Clients (`web/`, `apple/`, `android/`)**:
  - Replace raw text inputs in Apple/Android Model Profile editors (Purpose Bindings & Agent Presets) and Direct API purpose editors with searchable pickers backed by `providerModels` and `POST /api/v1/launchers/discover`.
  - Place manual model ID entry behind a secondary `"Other Model…"` / `"Enter other model ID…"` entry whenever a catalog is present, enforce real-time ID validation, and offer one-tap display-name-to-slug suggestions (`"GPT-6.2 Sol"` → `gpt-6.2-sol`).
  - Surface Codex `ignored_value` warnings clearly in Agent Settings across Web, Apple, and Android.

### P1 (#18754): Server-first resolved defaults & thinking effort clarity

- **Node & Hub (`server/internal/node/`, `server/internal/assistant/`)**:
  - Report local CLI default model, effort, origin file, and config warnings from Node, reconciling Codex `config.toml` `model_reasoning_effort` with `models_cache.json`.
  - Compute additive `effective_resolved` metadata on model configuration, profile, and launcher-model endpoints so all clients display the exact resolved model, resolved effort, origin label, jump target, and local config alerts without duplicating resolution rules (`docs/architecture/server-first-logic.md`).
  - Pin concrete resolved model IDs by default when capturing or creating a profile.
- **Clients**:
  - Replace bare `"Default"` / `"Follow default"` labels with explicit resolved summaries (`Follow Conversation defaults (gpt-6.2-sol · High)` / `Local Codex default (gpt-6.2-sol · Medium, from ~/.codex/config.toml)`) and add origin jump links.
  - Filter thinking effort pickers on Apple and Android to levels supported by the selected model.

### P2 (#18755): Unified hierarchy, Effective Overview, terminology & mobile parity

- **Unified cross-platform layout** (`web/`, `apple/`, `android/`):
  1. Top: Model Scheme selector (create, switch, edit, deactivate, delete across all three platforms).
  2. Effective Overview card: shows resolved model + thinking effort for Main Chat, Scheduled Tasks, New Agent, Background Processing, and Agent Presets.
  3. Per-Purpose Tuning: plain-language cards highlighting separately pinned child overrides (e.g., `assistant.main`) with one-click reset to follow the active scheme.
  4. Bottom collapsed Advanced section: Model Providers, managed launcher field overrides, and extension candidate policies.
- **Active-scheme ergonomics & terminology**:
  - Active-scheme editor primary action becomes `"Save & Apply"` (keeping rollback history), with `"Save template only"` secondary.
  - Replace engineering terms (`"drift"`, `"capture"`) with plain language; standardize `zh-Hans` terminology (`ModelProfile` → `"模型方案"`, `ModelTier` → `"Agent 预设"`, `Effort` → `"思考深度"`, Claude alias fields → `"模型别名映射"`).
  - Coordinate settings layout cleanup with `#18024`.

### P3 (#18756): Antigravity (`agy`) Orchestrator Planner & Executor controls

- **Capability verification & fail-closed design**:
  - Verify `agy` `settings.json` / `--settings` `"orchestrator"` schema and `agy acp` support (`session/set_config_option` / `agentCapabilities`) prior to implementation.
  - Terminal/CLI launches pass structured `"orchestrator"` settings via `--settings`; ACP sessions use native session config when supported and otherwise fail/warn explicitly rather than silently dropping Planner/Executor choices.
- **Full-stack delivery**:
  - Identify Orchestrator models in `integrations/antigravity/lib/models.js` and expose valid Planner/Executor model families + effort levels.
  - Extend `server/internal/node/agyompconfig.go`, `ModelBinding` / `ModelTier` (additively for rolling upgrades), and Web/Apple/Android pickers with grouped **Planner (Thinking) Model + Effort** and **Executor Model + Effort** controls whenever an Orchestrator model is chosen.

## Rolling-upgrade & compatibility boundaries

All wire additions across P0–P3 are strictly additive and optional (`docs/architecture/evolution-guide.md`, `docs/protocol/rolling-upgrade-compatibility.md`). Older clients ignore new resolved-default or Orchestrator metadata, and older hubs omit them cleanly while keeping P0 client-side pickers and validation functional.
