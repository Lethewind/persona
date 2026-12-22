# Extension capability map

A single-page, source-verified lookup for humans and Agents: **which extension point
already covers this feature**, how it runs, and how to build and mount it. The full
contracts, field tables and examples live in [`extensions.md`](extensions.md); this page
is the index. It is checked against the manifest schema and the Go registry (49
contribution points today).

> **Marketplace first.** A new vertical feature is an extension in the official
> marketplace [`nwverse/persona-extensions`](https://github.com/nwverse/persona-extensions),
> under `extensions/<id>/`. It ships from that repository and is installed and updated by
> Persona. Writing `server/extensions/<id>` in this repository is the **exception** for a
> hard requirement an external package cannot meet (offline first use, startup before
> install, migration of an existing install); it needs Core approval and a
> `builtin_standard` allowlist entry. Adding code under `server/internal/` is the last
> resort and goes through the Core change gate. See
> [Extension admission](extensions.md#extension-admission).

## 30-second decision

1. **Find the point** in the tables below by what the feature does.
2. **It exists?** Build it as a marketplace extension using that point and the granted
   scopes. Keep business rules, data and vendor specifics in the extension. Scaffold with
   [`scripts/gen/new_extension.py`](../../scripts/gen/new_extension.py).
3. **No point fits?** First reuse a generic point or an existing scope. Only if the gap is
   real, add the smallest domain-neutral Core seam under the
   [admission ladder](extensions.md#extension-admission). A **new stable** SDK method, hub
   RPC, permission or contribution key is gated by
   `TestPublicContractTwoDomains` and needs two independent production domains; an
   "experimental" label is a review status, not a waiver. The business body still ships in
   the marketplace extension.

Runtime legend: **D** = declarative (manifest/files only, no process call), **RPC** = the
process speaks the stdio extension protocol, **HTTP** = it also serves on the hub-supplied
unix socket.

## Tools, skills and Agent runtime

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `mcp_tools` | The assistant needs callable tools with JSON schema, `read`/`write`/`mixed` access and sensitivity; a `human_external` write takes the owner's own answer, and an `external_data` read taints its turn. Methods `mcp_tools.*` | RPC |
| `mcp_servers` | Ship a declarative MCP server command installed on the assistant computer; tools appear as `mcp__<id>__*` | D |
| `assistant` | Add skills directories (`SKILL.md`), an instructions `.md`, or one command gate | D / RPC for credentials |
| `skills` | Deliver `SKILL.md` folders, optionally `programs` per OS and `agents: true` to reach every computer's Agents | D |
| `prompts` | Add instructions, quick prompts, project or Inbox context prompts | D |
| `prompt_sections` | Inject up to three localized Markdown sections into the assistant's `CLAUDE.md` / `AGENTS.md` | D |
| `agent_sources` | Register a Personal Agent runtime/source on the Agents page (`agentsrc.*`) | RPC + `on_startup` |
| `agent_filters` | Decide which Agent sessions on a computer stay out of Agents | D |

## Inbox, connectors and data sources

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `connectors` | Connect a mail/chat/SaaS source into Inbox, knowledge and tools (connector protocol v2: capabilities, hosts, kinds, poll, write gates, `cli`, catalog recipes) | RPC |
| `triage_templates` | Offer one-click Inbox triage-rule templates | D |
| `inbox_scopes` | Name sets of connector channels the Inbox can narrow to (`inbox_scope.*`) | RPC |
| `memory_sources` | Feed the extension's graded memory entries (`memory.entries`); one per extension | RPC |
| `repository_providers` | Add a code host to Repositories and to to-do links (`repo.parse/check/link/describe/pr_status`) | RPC |
| `text_lookup` | Provide a dictionary for tapped words (`text_lookup.*`; English only today) | RPC |
| `code_intelligence` | Provide definition/reference/hover/symbols for the file viewer (`code_intel.*`) | RPC |

## HTTP, channels and messaging

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `api` | Serve an App-facing block under `/api/v1/<prefix>/…`, with optional `events` and write `receipts` | HTTP (+ RPC for events) |
| `channel` | Transport an IM/mention channel into the shared chat pipeline (`channel.*`) | RPC + `on_startup` |
| `messaging` | Add a native Messages entry with conversations and sending under `/api/v1/messaging/<id>/…` | HTTP + `on_startup` |

## Outbound writing and delivery

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `outbound` | Prepare neutral, domain-neutral candidate text or annotations for an outbound `message` or `document` before adoption, and observe `sent` / `doc_write` events (`outbound.prepare`, `outbound.observe`). Slots carry metadata only, never raw values; results are candidates, never sends | RPC |

## Events, notifications, jobs and shortcuts

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `events` | Receive hub events your extension subscribes to (`event.*`) | RPC + `on_startup` |
| `notification_categories` | Declare owner-toggleable alert kinds (needs the `notify` hub scope) | D |
| `schedules` | Run cron/interval jobs (`schedule.run`); up to 8 per extension | RPC |
| `routine_facts` | Supply facts and report sections for scheduled briefings (`routine_facts.*`) | RPC |
| `shortcuts` | Expose Shortcuts/Siri actions with parameters (`shortcut.run`) | RPC |

## UI, themes and surfaces

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `ui` | Pages, cards, sections, widgets and watch faces. Placements: `extension_page`, `nav_page`, `launcher_section`, `overview_card`, `capsule_card`, `machine_section`, `inbox_item`, `widget`, `side_panel`, `meetings_section` (UI v18) | RPC (or static web bundle) |
| `themes` | Ship light/dark role colors and optional Settings v2 tokens | D |
| `looks` | Add a Persona avatar/identity package (images, colors, dot, app icon) | D |
| `web_shells` | Provide a custom full web/desktop shell as a bounded static `index.html` bundle | D |
| `web_surfaces` | Add read-only Settings v2 web surfaces from a link-free bundle directory | D |

Settings forms are not a contribution point: declare `configuration` (the JSON-schema form subset)
and, for credentials, `secrets`. See [extension settings](extension-settings.md).

## Models, quota and usage

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `providers` | Add a static or dynamic model provider to Settings › Model Providers (`provider.*`) | D / RPC for dynamic |
| `model_channels` | Add live model channels with sealed keys and last-known-good snapshots (`model_channel.*`) | D / RPC for dynamic |
| `quota` | Show launcher quota rows (`quota.*`; needs `launcher_keys`) | RPC |
| `usage` | Show subscription usage bars or direct gateway usage (`usage.*`) | RPC |

## Voice and media

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `voice` | Provide a voice-chat provider | HTTP |
| `transcription` | Provide meeting transcription | HTTP |
| `meeting_audio` | Stream realtime meeting audio into the capture port (needs `permissions.meeting_audio`) | HTTP |
| `speech` | Provide text-to-speech read-aloud | HTTP |

## Devices, machines and compute

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `computer` | Computer-control tools/toggle (currently the built-in `cua` slot) | D slot |
| `browser` | Browser tools `browser_run` / `browser_look` (built-in `ego` slot) | D slot |
| `iphone` | Phone-control tools (built-in `iphone` slot) | D slot |
| `terminal_sessions` | Provide interactive PTY sessions (`terminal.*`, isolated frames) | RPC |
| `tunnels` | Declare an in-app tunnel target via required `target_host` config | D |
| `cloud_hosts` | Manage rented computers (`cloud.instances/action/…`; vendor calls need `network`) | RPC |
| `disk_offload` | Offload/restore files on a computer's disk map (`offload.*`) | RPC |

## Security, secrets and identity

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `secret_providers` | Resolve references such as `op://vault/item/field` (`secrets.describe/resolve`) | RPC |
| `auth_relay` | Complete Agent authorization links on declared hosts/paths (`auth_relay.complete`) | RPC |
| `lark_token_providers` | Supply Feishu/Lark app tokens instead of an App Secret (`lark_tokens.*`) | RPC |

## Operations and tracking

| Point | Use it when… | Runtime |
| --- | --- | --- |
| `error_reports` | Receive scrubbed hub/device errors and crashes (`error_reports.deliver`) | RPC + `on_startup` |
| `track_kinds` | Declare a headless assistant track kind (template/config; read-only through the custom-kind API) | D |

Unknown contribution keys still install (the schema allows them) but have no effect and show a
preview warning, so a newer hub can read a newer package. The authoritative list is
`Contributes` in [`manifest.schema.json`](../../schema/extension/manifest.schema.json) and
`Points` in [`points.go`](../../server/internal/extension/points.go).

## Permissions and approval

Permissions are declared explicitly and shown at install time (Chrome-style). The closed
vocabulary is in the `Permissions` schema and
[`perm.go`](../../server/internal/extension/perm.go); an unknown permission fails install.

- **Network egress:** `network` list of hosts (`*.example.com`), `config:<field>` references,
  optional `:http`. Sandboxed programs reach vendors only through these.
- **Hub access:** `hub_api: true` for the legacy full token, or the narrower `hub: [<scope>]`
  list. Scopes are a closed enum in the schema, including `inbox.read/write`, `kb.read/write`,
  `agents.read/control`, `machines.read/exec`, `machines.usage.read`, `assistant.ask`,
  `assistant.memory.read`, `todos.read/write`, `appointments.*`, `notify`, `browser.run`,
  `models`, `transcription`, `spaces`, `review.run` and parameterized forms
  (`activity.read:<kind>`, `extensions.call:<id>`, `device.relay:<channel>`).
- **Other capability flags:** `browser.sites`, `launcher_keys`, `gh_login`, `usage_gateways`,
  `agent_runtimes`, `routine_facts`, `meeting_audio`, `error_reports`, `auth_relay`.
- **Storage and secrets grants:** `storage: {keys, patterns, queues, blobs}` and
  `secrets: {keys:[…]}` are separate, default-deny grants; `hub_api` does not cover them.
- **Approval gates:** write connector operations can set `confirm_always` globs (always
  confirm on the phone); `mcp_tools` carry `access` and `sensitivity`; install preview
  discloses schedules, notifications, skills and UI placements.

## State and storage

- **Data directory:** `initialize.extension.data_dir` / `ext.Env().Data` for local files;
  reserve top-level `cache/` for rebuildable content.
- **Business storage:** installation-owned, Postgres-backed bounded store via
  `permissions.storage` and the `storage.request/get/list/transaction`, queue and blob RPCs
  (SDK `storage.go`). Retained by default on uninstall; the owner can purge.
- **Managed secrets:** user credential fields declared under manifest `secrets` arrive in
  `initialize`/env; installation-owned key/value secrets use `permissions.secrets` and the
  `secrets.*` RPCs (SDK `secrets.go`).
- Connector credentials stay in the sealed connector stores, not business storage.

## Scaffold

```sh
python3 scripts/gen/new_extension.py <id> --out <dir> \
  --name "Display Name" --summary "One sentence."
```

It writes a schema-valid `manifest.json` plus the canonical `persona-extension.json`, a
standalone Go module replacing the SDK at a local path, an `ext.Serve` entry point with one UI
page, an `exttest` conformance test and a README. The generated Go has no
`server/internal/*` import and builds and passes `go test` offline when the replace points at
this repository's `sdk/go`. Generation into `server/extensions/` is refused unless
`--allow-bundled` is passed after `builtin_standard` approval.

## Build and local mount loop

Build `personad` from this repository, then use the extension CLI (no hub needed for `test`):

```sh
cd server && go build -o personad ./cmd/personad
personad extension test /path/to/extension      # build + manifest/protocol/View checks
personad extension dev /path/to/extension       # attach to the local hub/manager; watch/rebuild
personad extension pack /path/to/extension       # build all platforms and make the tarball
```

`dev` attaches over loopback with the owner token, runs from the directory (no copy or
database row; gone on restart), grants the declared permissions for local development,
rebuilds on file change and streams logs and hub calls. Dev config/secrets live in
`extension.dev.json` (never commit). To debug a process yourself, run its binary and attach
with a socket: `personad extension attach <id> remote:rpc=<rpc.sock>,http=<http.sock>`.

## Publish to the marketplace

The official repository is `nwverse/persona-extensions`; extensions live under
`extensions/<id>/` with their own `go.mod` and a shared SDK at the repository root
(`replace …/sdk/go => ../../sdk/go`, populated by
[`sync-sdk.sh`](../../scripts/gen/sync-sdk.sh)). Add the extension, run the repository
packaging script (or `personad extension pack`), update the marketplace index with its
sha256, and open a pull request there. Signing and index generation are owned by that
repository's CI and `personad extension sign-index`.

## When a new contract is unavoidable

Read the [extension admission](extensions.md#extension-admission) ladder and the two-domain
guard [`public_contract_two_domain_test.go`](../../server/internal/archguard/public_contract_two_domain_test.go).
Every new stable SDK method, hub RPC, permission scope or contribution key must be registered
in `two_domain.txt` with production consumers in two independent domains; the frozen
`public_contract.txt` only shrinks. Single-domain needs reuse an existing point or a
Core-approved controlled seam that adds no new guarded stable contract, with the business
logic in the extension and a promotion/removal plan.
