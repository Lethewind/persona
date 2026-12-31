# CLAUDE.md
## Product positioning: an Agent product for everyone

Name the audience for every design. **Assistant** uses plain language, simple defaults and no jargon. Planning a trip must never require
choosing a runtime or repository. **Agents** supports direct work with Claude Code and other Agents. Keep engineering detail and advanced
options there or in advanced settings. Show details only when needed.

**Fast, local-first and stateful.** Show local feedback immediately and Processing on hub receipt, before scheduling or model output.
Distinguish receipt, delivery and execution. Keep failures recoverable. Measure feedback and execution latency separately
(`docs/design/PRINCIPLES.md`, principle 7, super rule 5).

## Highest-priority rules

Read [the super rules](docs/SUPER_RULES.md) before acting. They take precedence over this file, `AGENTS.md`, and all
other repository documentation. Changes to the super-rules file, including additions and deletions, require a
GitHub issue and explicit approval from administrator `chyroc` in that issue before editing or opening a PR.
The PR must link the approved issue. No Agent or delegated task may bypass this requirement, even to fix a failing check.

Persona is self-hosted. All clients talk only to the always-on Go hub (`personad`), which owns the state. Persona Link connects each
computer's node, where coding Agents run. Clients can watch live, answer questions and approve plans and tools. Assistant delegates work
and uses knowledge, Inbox, mail, phone tools and extensions (`README.md`, `docs/server/architecture.md`).

Keep machine and account details in uncommitted `CLAUDE.local.md` (`docs/operations/config.md`). Use Persona, `personad`, `persona-link`,
`~/.persona` and `PERSONA_*`. Support old names across versions, with literals only in platform compatibility files
(`docs/protocol/rolling-upgrade-compatibility.md`). Registered bundle IDs, App Groups and keychain groups come from private config and never change.

## Development workflow

For code, docs and config, [claim the issue](docs/operations/development-workflow.md#development-workflow), work on a branch,
open one PR per issue, verify locally and leave the Ready PR for `ma-review` / `ma-merge`. Never commit or push directly to `main`.
Only designated maintainers with explicit emergency authorization may bypass `ma-merge`. Commands are in `docs/operations/collaboration.md`.

Stay within the issue. List other worthwhile work at the end of the PR and leave it alone. Judge other bots' advice independently.

## Conventions (mandatory)

### Change control

- **[Extension admission](docs/extensions/extensions.md#extension-admission)** comes before coding. Take the first fit.
  1. For new vertical features, extend a matching top-level `extensions/<id>/` here or create one. The official marketplace handles distribution.
  2. If a hook is missing, add only the smallest generic or explicitly experimental Core hook. Keep the business logic in the extension.
     New guarded stable public contracts need production evidence from two independent domains, even for experimental work.
  3. Bundle in `server/extensions/<id>` only for a documented hard requirement an external package cannot meet. Get Core approval,
     add a `builtin_standard` allowlist entry and use the same public SDK.
     - Next, before 4: a built-in module, `server/internal/modules/<id>`, only on [three conditions](docs/architecture/core-and-modules.md#how-to-add-a-module).
  4. Core is the last resort. Keep vertical features out of Core files and any other new `server/internal/` package. Never add `internal_temp` code.
- **Core review.** Any non-test change in the `core` tier of `schema/core-paths.txt` requires the `core-change` label and falsifiable
  Q1–Q3 answers under `## Why this must change the core`. Module directories are unaffected, but registering a module is a Core change.
  `ma-review` / `ma-merge` enforce this (`CONTRIBUTING.md`, "Changing Persona Core").
- Leave old tracker references (`#N` through 2026-11-07 by `git blame`) intact. Cite current issue numbers in new text
  (`docs/operations/collaboration.md`, "Rules"). For crash reports or tester feedback, scrub the issue, include a dedupe
  marker and add `testflight` or, without label permission, a `[TestFlight]` title prefix ("TestFlight feedback").

### Public repository

- Treat filenames, fixtures, code, comments, docs, commits, issues and PRs as public. Edits leave the original visible.
- Keep internal services, repositories, tools and intranet setups out. Put features that need them in a private extension repository.
  Only generic names and extension points belong here. Open issues here only for work in this repository and omit private work.
- Never include intranet domains, IPs or URLs, hostnames, real names or messages, personal accounts, email addresses,
  tokens, keys or project IDs. Use placeholders (`<hub address>`, `me@example.com`). Enable commit and push scans
  with `git config core.hooksPath scripts/hooks` (`docs/operations/testing.md`, "Privacy scan").
- Configure machine names, domains, accounts, paths, launchers and preferences in `~/.config/persona/config.json`
  for builds and deployment or `~/.persona/hub.json` at runtime. Say "the Persona server" and "your computers" in the UI.
- Secrets never enter the repository. Store the hub token and database password only in `~/.persona/hub.json` (0600).
  Encrypt mail credentials with AES-GCM in Postgres and store the key file outside the database.

### Language

- Use natural English throughout, including comments, docs (`scripts/ci/docs_english_ratchet.py`), commits, PR titles and bodies,
  issues and discussions. Keep `README.md` and `README.zh-CN.md` equivalent in the same PR, without committing images under `docs/`.
- All user-facing strings ship together in `en`, `zh-Hans` and `ja` through [localization resources](docs/protocol/i18n.md).
  Use `apple/Shared/Localization/Localizable.xcstrings`, `web/src/i18n/locales/`, Android `res/values*/strings.xml`
  and `server/internal/i18n/locales/`. On Apple use `String(localized:)` / `Text`, run
  `scripts/i18n/apple_l10n.py sync <DerivedData>` after building and fill in en and ja. Apple tests run in zh-Hans.
- Keep Chinese only in exact data (hub or third-party output, model inputs, fixtures). Mark it `// i18n-ignore` where required.

### Architecture

Before changing code on any platform, read `docs/architecture/evolution-guide.md`. Core never references modules.
Disabling a module preserves user data. Clients consume typed Core values without deriving them. Preserve rolling upgrades.
Enforce each rule in the strongest available type or check. Baselines can only fall (`scripts/hooks/merge-pr.sh`).

### Domain code

Server cores hold value objects, never primitives, and have no exported fields, getters or setters. Use only parse,
new or restore, with a staged builder beyond four inputs. Export data only via `Accept(visitor)` and adapter `Wire()`.
Pass in clocks and IDs. Return failures as `outcome.Of` (`server/internal/CLAUDE.md`, `docs/server/architecture.md`, "Domain model").
Declare `//persona:layer` in each new server package. Use `python3 scripts/gen/new_domain_slice.py go <dir> --doc "…"`. Run focused tests in `server/`.

### Server and data

- Store server state in Postgres on the hub (`persona-postgres` container), never JSON state files under `~/.persona/`
  (`docs/server/server.md`). The exception is the file-based knowledge base in `~/.persona/data`, with a database index
  and disposable `.search/` cache (`docs/assistant/knowledge.md`, "Search index (#1273)").
- Assess whether Hub or Manager upgrades can change each new runtime path and whether rollback needs it.
  Register it in the upgrade-backup registry and [runtime layout](docs/operations/runtime-layout.md#adding-a-new-runtime-path).
- The hub handles communication only. Keep host business logic in the `assistant`, `devices` and `extmgr` managers.
  `server/internal/hub/architecture_guard_test.go` pins routes, dependencies and Store.
- The Go server owns shared truth and domain rules, including transitions, validation, idempotency, queries, windows,
  projections, counts, permissions, affordances, orchestration and cross-device state. Clients own presentation,
  transient UI state, native capabilities and offline or low-latency UX (`docs/architecture/server-first-logic.md`).
- Keep one prompt per file in `server/internal/prompts/` (MCP descriptions in `mcp/`). Use templates, never Go `fmt`
  or `+`. Update goldens and inspect the diff. Model prompts and built-in skills (`server/internal/assistantskills/builtin/`)
  use one English source. Specify the output language for user-facing prose. Preserve quoted data, protocol markers and
  parser identifiers. The CJK prompt inventory only shrinks. Product copy stays trilingual (`docs/assistant/prompts.md`, "Language migration").
- Phones reach the hub directly over the internet via TLS, preferring IPv6. Keep LAN support. Users choose their own VPN.
  Organizations can set `security.private_network_only` (`docs/operations/network.md`, "Office network mode").

### Platform and UI

- Before changing UI or interactions, read `docs/design/AGENT_CHECKLIST.md` and relevant parts of `docs/design/PRINCIPLES.md` and
  `docs/design/DESIGN_SYSTEM.md`. Read `docs/apple/performance.md` before changing `apple/`. Mobile clients (iOS, Android, HarmonyOS)
  unify on iOS for interactions, layouts, experiments and visual feel, keeping only documented platform-mandated differences.
- Preserve layouts and visibility on upgrade. Register new optional UI entries and all new entries into conversations or the root shell
  in `spec/ui-governance/slots.json`. Use the unified slots and ship entries **hidden by default**. Scope explicit default or layout
  changes in both issue and PR with light/dark before-and-after screenshots.
- Put standalone business and secondary settings pages in audited `page_roots` (`web/src/pages/` on Web,
  `spec/ui-governance/page-exemptions.json`). Eligible pages skip per-page control checks. Enforce the public `core/ui-contracts` import boundary
  ([Core UI governance](docs/architecture/core-ui-governance.md#directory-level-roots-page_roots)).
  The [PICO Space Pro APK](android/spacepro/CLAUDE.md) stands alone outside phone `feature` and `module` directories. Its temporary
  `android` root at `android/spacepro/` keeps all 22 exclusions governed, including 11 registered window hosts, conversation/composer,
  top-level Settings, host control builders and 5 protected names.
- Meet the quality bar of a top App Store app. Check changed screens on every affected client, OS and form factor (including watch).
  Headless Linux cannot replace real OS/device checks. Inspect scrubbed light/dark screenshots for each target and attach them
  to the PR body or comments, never in git. Missing coverage or screenshots must block merge (P1).
  See [UI evidence](docs/review/ux-invariants.md#ui-acceptance-by-platform-p1) and `docs/operations/testing.md` for Apple captures.

## Build and verify

While developing, run only the tests your change is about. Before pushing, run `scripts/check-fast.sh` once. It picks the checks for
your diff (privacy and docs included), queues heavy steps and prints rerun commands. For lanes it names but does not run, use
`scripts/ci/<lane>.sh`. Add `-race` only for changed concurrency. Do not repeat passing checks or benchmark unless asked.
See [commands and exceptions](docs/operations/development-workflow.md#build-and-verify).

## Most common pitfalls

Read your [topic](docs/lessons/README.md) first. Record pitfalls as you go in `docs/lessons/<topic>.md` and trade-offs in the module doc.
[Common pitfalls](docs/lessons/common.md#most-common-pitfalls) span modules.

## Design system (iOS)

See the [checklist](docs/design/AGENT_CHECKLIST.md#design-system-ios) for tokens, components, style rules, tests and Android checks.
Follow the [cross-client contract](docs/design/DESIGN_SYSTEM.md).

## Layout

See the [repository map](docs/README.md#layout).

## Docs index

List every maintained doc under `docs/` in the [index](docs/README.md#docs-index) (`scripts/test/test_doc_paths.py`).
Archive completed plans, reports and audits in `docs/archive/`. This guide only shrinks (`scripts/ci/claude_md_size_ratchet.py`).
