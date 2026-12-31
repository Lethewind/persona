# Architecture

The phone connects to the hub directly: HTTPS / WSS over the public internet (TLS + public key pinning), with HTTP / WS kept for the LAN / VPN. Public access prefers IPv6; the VPN is set up by the user. See the [network doc](../operations/network.md).

## Goals

- On the phone (and watch), talk to Claude like in a chat app, but Claude itself is always an **interactive Claude Code** inside herdr on some machine:
  open `herdr` at the computer and it is the same session, so you can take over seamlessly; the phone is just another "terminal".
- Pick a launcher at start (`cc_ds` / `cc_max` / `ccc` … from `~/.zshrc`; in essence this picks the model and gateway).
- See the chat as it happens on the phone: text, thinking, tool calls and results, the current screen.
- Every step that needs a person (AskUserQuestion, plan approval, tool permissions, trust-folder and other TUI dialogs) can be handled on the phone / watch.
- Claude can use the iPhone's data (contacts, calendar, reminders, photos, health, location, clipboard…) and mail.

## Components

```
 phone / watch ─┐  HTTPS/WSS (public internet, clients that support pinning)
                ┤  HTTP/WS (LAN / VPN, compatible with older apps)
                ┤ ─────────────────────────►  personad hub (HTTP + optional TLS)
                │                                   │  ├─ session index, event fan-out, push delivery
                │  WS: tool.call ◄──────────────────┤  └─ manager (`personad assistant`, the hub's child by default):
                │      (phone data tools)            │       interactions (questions / plans / permissions), mail (IMAP/SMTP)
                                                    │
                     stdio JSON-RPC over `ssh <host> personad node --stdio`
                     (on the hub machine itself, started directly as a child process)
                                                    ▼
                              resident node (one per machine, serves successive manager sessions)
                               ├─ node-attach.sock ◄── local and SSH relays
                               ├─ herdr socket API (~/.config/herdr/herdr.sock, CLI fallback): create tab, start claude, prompt,
                               │   send-keys, read, agent status; events.subscribe pushes changes
                               ├─ tail ~/.claude/projects/*/<session>.jsonl → structured events
                               ├─ unix socket ~/.persona/node.sock ◄── personad hook (Claude Code hooks)
                               │                                 ◄── personad mcp (MCP tools for claude)
                               ├─ unix socket ~/.persona/runtime.sock ◄── runtime: Agent runtimes without a terminal (DSH's web plugin, docs/integrations/runtimes.md)
                               └─ launcher list: zsh -ic (`_claude_launchers` + aliases that call claude)
```

The hub keeps `listen` (HTTP `:18660` by default); TLS is enabled separately with `public.tls_listen`, on a port the user picks. Both listeners share the API and the source-based auth rules. The master token is only accepted from loopback / LAN sources; the public internet uses temporary pairing tokens or device tokens. The public response of `health` contains no version, capabilities or candidate addresses.

Candidate addresses come from config and the local network interfaces, ordered IPv6, domain names, LAN, public IPv4. After auth they are sent through `/api/v1/endpoints` and the WS `hello`; address change events go only to connections that declare the `endpoints` capability. An address on an interface does not mean the modem or firewall lets traffic in; it still has to be verified from outside. Existing iOS / Watch apps, without code changes, keep using the original LAN / VPN address.

The same `personad` binary provides these modes.

| Mode | Where it runs | What it does |
| --- | --- | --- |
| `hub` | An always-on machine, resident under systemd --user | The app's API, event fan-out, push delivery, forwarding to the managers (the built-in manager keeps the interactions and mail and connects to the nodes) |
| `node --attach` | Each computer with the resident service installed | Owns the local protocol endpoints and serves successive manager sessions |
| `node --stdio` | Every machine, started by the manager over SSH | Relays to the resident node or serves the manager directly when the resident is absent |
| `hook <event>` | Called by Claude Code hooks | Hands events to the node; for things a person must decide (questions, plans, permissions) it blocks waiting for the phone's answer |
| `mcp` | Claude Code MCP (stdio) | Exposes phone data, mail and other tools; a phone tool's call goes node → manager → hub → phone |

## Resident node and manager sessions

The resident process holds the run lock and owns three independent local protocol listeners through
`ResidentTransport` and `AttachWithTransport`. Each endpoint has one accept loop for the resident's lifetime.

- `node-attach.sock` accepts local and SSH relays. A remote transport can also deliver a manager session to the resident.
- `node.sock` serves hooks, MCP, CLI requests, plugin HTTP and terminal output. The connection keeps the identity of
  the listener that accepted it and the handler selected at admission. Windows keeps this endpoint in the
  DACL-protected socket directory and checks restricted peers before interpreting their requests.
- `runtime.sock` serves runtime registration and streaming. Windows companions can also use the host's private
  named pipe. The `RuntimeHost` holds registrations across manager reconnects.

The node startup configuration provides the data directory and the three addresses separately. Runtime configuration,
packages and runner data live under the data directory. The default disk layout and addresses stay compatible with
older nodes and clients. Standalone stdio claims its local endpoints under the same write lock and yields through the
restart barrier when a resident arrives and the work is safe to move.

`Node.Serve` serves one manager session with injected local services. Authorization, pending RPCs and subscriptions
belong to that session. A successful `rpc.resume` replaces its transport and keeps the session. A fresh manager
connection replaces the session. During an outage the resident dispatches local requests to standby, which can
spool notifications. When the manager returns, already accepted standby requests finish writing the spool and
the session replays it before opening online dispatch. Entries the replay cannot deliver are retained for retry under
the spool's delivery rules. An admitted MCP operation finishes or is canceled with its original session.

A Unix executable update pauses accept so new connections stay in the kernel backlog. Upgrade checks answer three
separate questions.

1. The resident transport checks ownership of the public listeners and the binding identities of retained optional slots.
2. `sessionhost/handover` verifies the worker identities and their applied cursors.
3. `RuntimeHost` observes `runtime.hello` from the expected runtime instance in the replacement image. A slow companion
   can continue reconnecting while the resident and the handed-over workers are running.

## Why it is designed this way

- **No `claude -p --output-format stream-json`**: that is a one-shot headless mode; you cannot take over at the computer, and there is no TUI interaction. What the user wants is
  "a claude inside herdr on the server / Mac".
- **Structured content comes from the transcript JSONL**: Claude Code appends a line as each content block (thinking / text / tool_use / tool_result) completes,
  so tailing it gives a reliable structured stream. **Character-by-character in-progress output** comes from `herdr pane read` (screen sampled every 400 ms, only while someone is subscribed and the agent is working),
  shown in the app as the "live screen" strip. The two combined = real-time streaming.
- **Interaction goes through hooks, not simulated keystrokes**: a hook gets the question / plan as structured data, and the answer is structured too (tested, see `docs/integrations/claude-integration.md`).
  Simulated keystrokes (`herdr agent send-keys`) are only a fallback: for any TUI dialog hooks cannot cover (trust folder, model picker…), the app shows a screen snapshot +
  a key panel.
- **Hooks are injected only into sessions Persona starts** (a plugin loaded only for that session, `--plugin-dir ~/.persona/claude-hooks`; older Claude Code uses
  `--settings ~/.persona/claude-settings.json`). Global settings are not changed, and claude sessions the user opens themselves are not affected. A plugin is used because `--plugin-dir` stacks,
  while `--settings` only honors the last one and would override the launcher's own (gateway, key, model; `docs/integrations/claude-integration.md` ("Hooks")).
  herdr claude sessions not started by Persona can still be viewed in the app (the transcript is found by the session id herdr reports), sent messages and answered with keys.
- **Hook delivery and approval**. For people answering Agent requests, a delayed event can restore activity on the screen without reopening an approval.
  `server/internal/nodecmd/localrpc` reads the local socket and identifies its caller. The socket and plugin share the live `hooks.Authorizer`.
  The `hooks.Observer` queues typed events. Offline replay can update turn and question state and report events by spool ID. It has no grant store or authorization callback.
- **Execution policy**. The node fetches the manager's configuration and publishes it to `execpolicy.PolicyStore`. A check takes the rules, verification state and
  generation together. The proxy consumes a one-use grant only for that generation and the actual request. Reconnecting keeps launch protection.
  Recovery records carry no writable directories. A protected conversation with an unknown policy can still read while writes stay blocked.
- **node over SSH stdio**: reuses existing aliases such as `ssh <machine>` from `~/.ssh/config`; no new ports, no new auth surface; the hub reconnects automatically when the connection drops.
  Computers SSH cannot reach (behind NAT, on another LAN) fall back to tailcat hole punching (`docs/server/server.md` ("tailcat hole punching")): SSH first, tailcat if that fails.
- **An Agent without a terminal is a runtime, not a host**: the host is "where the terminal is open" (herdr / Herdr App / Orca, one engine per machine, `docs/integrations/engines.md`), and the node recognizes sessions from panes and
  transcripts. Agent runtimes like DSH, which manage their own sessions and have no terminal, plug in through the runtime protocol on `runtime.sock`: they report their own sessions, push content, ask the phone,
  and coexist with the engine this machine picked. The hub and app need no changes, and new runtimes need no changes to Persona either (`docs/integrations/runtimes.md`: protocol + SDK + acceptance checklist).
  Paseo is the exception: it has no terminal and connects through the runtime protocol (the node runs its bridge itself), yet it is an engine a machine can pick, and both new and resumed sessions are handed to it (`docs/integrations/paseo.md`).
- **The hub is on an always-on machine**: it is always online and can reach Gmail (verified: imap.gmail.com:993 / smtp.gmail.com:465 reachable directly), and every Mac is relayed through it.

## The hub is only a communication center

The hub only handles communication: app and other clients ↔ managers, hub ↔ hub (linked hubs), connections (WebSocket, node / connector links), pairing and auth, the admin UI, push delivery, and various relays.
Business logic lives in the managers (`server/internal/assistant`, `devices`, `extmgr`; see `docs/server/machines.md`, `docs/extensions/extensions.md` ("Who owns what"), `docs/assistant/assistant.md`, and `docs/architecture/server-first-logic.md` for the server-first / thin-client boundary):
the data for the assistant, Inbox, to-dos, usage limits, board, extensions and devices, plus model calls (triage, titles, summaries, judgments). The hub forwards these endpoints to the managers as-is (`assistantwire.Routes`, `devicewire.Routes`, `extwire.Routes`), except the merged lists, which it joins, adding up the to-dos' `counts` and joining their places over the JSON as the managers send it (`server/internal/hub/ownership_lists.go`, `server/internal/hub/todo_view.go`); it never works out a to-do's phase. A few relayed writes keep an operation receipt at the hub (`client_ops`): a meeting's Just me and follow-up (`server/internal/assistantwire/recording_routes.go` declares their receipt kinds and rules, which the hub's receipt middleware applies), and the answer to a to-do's ask and a message to a to-do on its conversation's route (`server/internal/hub/todo_receipts.go`); the hub keeps the manager's reply for the same op id, while the manager decides the answer. For the two to-do writes the hub also says on the socket that it has the write (`todo_send_state`) before the manager answers, as it does for a session's message (`message_send_state`): transport only, never the to-do's state.
An ordinary route goes as one `http.request` on the bus, its body read whole (a body of 1 MiB or more goes on a relay stream of its own beside the bus, `http.request_streamed`, so the bus is not held up behind it: `docs/protocol/protocol.md` "Forwarding App requests"); a route that upgrades to a WebSocket cannot, so the extensions' routes and the assistant's
WebSocket routes (`assistantwire.SocketRoutes`: a meeting's audio socket, `docs/assistant/meeting-minutes.md` "Audio from the phone") go over a relay stream instead
(`extwire.MethodAccept`): the manager dials the relay and serves the request there, and later ones while the hub keeps the stream open (`docs/extensions/extensions.md` ("Who owns what")), and the manager's extensions layer hands the assistant's to it
(`extmgr.Options.AssistantSocket`). Who asked goes in the hub's headers, the caller's credential stays at the hub, and revoking the device ends the socket.

`server/internal/hub/architecture_guard_test.go` pins down what the hub looks like now and fails if it grows in the wrong direction:

- **Routes the hub answers itself** = `testdata/hub_routes_allowed.txt` (registered by the root package or a directly mounted hub subpackage registrar listed in `mountedRouteSourceDirs`, with a string literal, or a loop over a literal string list, and not in the forwarding tables: the three above, plus `assistantwire.InboxRoutes`, `assistantwire.SocketRoutes`, `devicewire.ShareRoutes`, `devicewire.MetricsRoutes`, `devicewire.TransferRoutes`, `devicewire.UsageRoutes` and `devicewire.AdminUsageRoutes`). A loop over any other name fails the guard. New business endpoints go in a manager,
  and the route is added to the matching forwarding table; only routes that truly belong to the hub (connections, pairing / auth, admin, push delivery, relays) get a line added to the list by hand. Removing a route means removing its line too (extra lines fail as well).
  While a piece of business logic is being moved into a manager, its line can be marked `# moving to the manager` at the end, and the line is removed once the move is done (usage windows `docs/server/usage-windows.md` ("Who owns this") and the workspace board `docs/web/workspace-board.md` ("Who owns the board") have both been moved).
- **Dependencies**: the hub's dependencies must not include manager packages (`assistant`, `assistantskills`, `devices`, `extmgr`, `extension/host`, `agents`, `mail`, `office`, `feishubot`, `wechat`, `node`, `mcpserver`),
  the knowledge base (`kb`), the connectors (`connector` and everything under it) or the model client (`ai`): the types it carries for them come from the contract packages below.
- **No model calls**: the hub imports nothing of `internal/ai` (a model setting it hands on is an `aiwire.Config`), and no model API addresses appear in its code.
- **Store** methods = `testdata/hub_store_methods.txt`: new business tables go in the manager's own storage, not in `hub.Store`.

The lists are edited by hand, with no auto-rewrite switch: the changed line shows up in the PR diff, so a reviewer can see whether it really belongs to the hub.

### External source bindings

The assistant manager owns external source bindings and forwarding policies for people who want to connect incoming
updates to their work. The hub relays the full-credential routes through `assistantwire`. The manager's
`externalbinding` core validates canonical paths and resolves policy inheritance. Its adapter uses the existing
repository identity contract to normalize GitHub references. [External source bindings](../protocol/protocol.md#external-source-bindings)

The manager migration stores canonical reference keys and sparse policies in PostgreSQL. Each reference can have
multiple target bindings, and each target can have multiple references. A GIN index on the existing
`todo_repository_sets.repositories` data supplies the GitHub issue and pull request projection. This indexes existing
rows and follows committed edits, including role changes, without maintaining a second copy of repository links.
The lookup reads explicit bindings and projected links from one snapshot. The repository write paths and delivery
gate keep their own existing contracts.

For opted-in sources, the manager commits Inbox writes and routing receipts together. The receipt uses the
canonical object and provider event identity. The worker resolves a policy from the store snapshot, reserves a
single action owner, and uses the existing conversation relay or task activity feed for delivery. Each routed
source version bypasses the automatic legacy task routes. The worker owns its Postgres journal and schedules
digest work independently of the hub's source collections.

## Browser cookie isolation

When hosted pages or other untrusted web content run on a sibling subdomain under the same registrable domain as the Persona web App, any script on that sibling subdomain can set a cookie scoped to the parent registrable domain (`Domain=<registrable-domain>`). Browsers then send that parent-domain cookie to the Persona origin alongside host-only cookies, and the HTTP server cannot tell which host set a given cookie entry.

Persona enforces the following boundaries against parent-domain cookie tossing:

- **App auth and public sharing do not use cookies**: the web App stores its bearer token in origin-isolated `localStorage` (`web/src/lib/api.ts`) and sends `Authorization: Bearer …`; the public share viewer authenticates via URL capability tokens and `server/internal/shareproxy/shareproxy.go` strips inbound `Cookie` and rejects upstream `Set-Cookie`; isolated dev previews already use host-only `__Host-persona_preview` (`server/internal/hub/preview_origin.go`).
- **`__Host-` prefix over HTTPS**: every cookie the hub accepts over HTTPS uses the `__Host-` prefix (`Secure`, `Path=/`, no `Domain` attribute), which browsers refuse to accept from any sibling subdomain:
  - Hub admin session (`server/internal/hub/admin_auth.go`, `server/internal/hub/httpauth/admin_service.go`, `server/internal/compat/legacy.go`): `__Host-persona_admin` (`HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/`, host-only; [admin.md](../operations/admin.md) ("Admin password and sessions")).
  - Web shell selection (`server/internal/hub/web_shells.go`, `web/src/views/settings/WebShellPicker.tsx`, `web/src/sw.ts`): `__Host-persona_web_shell` (`Secure`, `SameSite=Lax`, `Path=/`, host-only; [extensions.md](../extensions/extensions.md) ("Web shells")).
  - Published-page owner sign-in, on the publishing origin only (`server/internal/hub/artifacts/artifacts_state.go`): `__Host-persona_owner` (`HttpOnly`, `Secure`, `SameSite=Lax`, `Path=/`, host-only, 30-day sliding expiry; [web-publishing.md](web-publishing.md) ("Owner sign-in")). The hub passes this one cookie, by its exact name, only to a page's `__persona/` and `__state/` routes and drops every other cookie a page sets; a request with two of them is a visitor. A plain-HTTP loopback publishing origin in development uses `persona_owner_dev` (`HttpOnly`, `SameSite=Lax`, `Path=/`).
- **Duplicate cookie names fail closed**: cookie readers inspect `r.CookiesNamed(...)` instead of first-match `r.Cookie(...)`. If a request carries more than one cookie with the active relevant name (in any order, in one or multiple `Cookie` headers), it is treated as tampered: hub admin treats the request as signed out (`401` / `logged_in: false`), and web shell selection falls back to the built-in Web UI.
- **Upgrade migration**:
  - Hub admin over TLS checks `__Host-persona_admin` first and reads legacy TLS names (`persona_admin_tls`, then the pre-cutover TLS alias) only when `__Host-persona_admin` is absent, so already-signed-in admins are not logged out by an upgrade. This fallback is safe because admin cookie values are 256-bit server-issued secrets verified against Postgres, and once `__Host-persona_admin` is present, tossed legacy cookies are ignored. Sign-in writes only the canonical name; sign-out clears both `__Host-persona_admin` (`Path=/`) and legacy names (`Path=/api/v1/admin/`).
  - Web shell selection carries a predictable `<extension>/<shell-id>` identifier rather than a secret. Over HTTPS (`r.TLS != nil`, `X-Forwarded-Proto: https`, or `Forwarded: proto=https`), the hub therefore accepts only `__Host-persona_web_shell` and ignores unprefixed `persona_web_shell`; otherwise a sibling subdomain could switch any built-in-UI user to another installed shell. HTTPS reverse proxies in front of the hub must forward `X-Forwarded-Proto: https` (or `Forwarded: proto=https`). Recovery URLs (`?shell=builtin`, `?safe_ui=1`) clear both `__Host-persona_web_shell` (`Path=/`) and legacy `persona_web_shell`.
- **Plain HTTP (LAN / localhost forwarding)**: browsers cannot store `__Host-` cookies on HTTP origins. Plain HTTP continues to use `persona_admin` (`Path=/api/v1/admin/`, reading its legacy alias only when absent) and `persona_web_shell` (`Path=/` or `<prefix>/`), both enforcing the duplicate-name fail-closed rule.
- **Outbound proxy sanitization**: `stripPreviewOutboundCredentials` (`server/internal/hub/preview_origin.go`) strips `__Host-persona_preview`, all canonical and legacy admin cookie names, and both web shell cookie names case-insensitively before forwarding requests to proxied dev servers.

## Contract packages

The parts (the hub, the managers, the node on each computer, extensions) talk only through contracts, and the Go packages that define them hold only types, constants and trivial pure helpers:

| Package | What it carries |
| --- | --- |
| `assistantwire`, `devicewire`, `extwire` | The bus between the hub and a manager: methods, events, routes the hub relays, extension scopes and manifest types the bus carries; in `assistantwire` also the To-dos view, counts and places, generated from `schema/wire/todo-view.schema.json` (`server/internal/assistantwire/todo_view_gen.go`, never edited by hand) |
| `kbwire` | Knowledge-base entities, identity hints, updates and chat context as they cross the bus and the connector protocol |
| `recordingwire` | A meeting recording's data types (the recording, its upload and timeline, meeting.json, minutes, day recap, photos, live log, meeting room, hub segments), their constants, sentinel errors, pure accessors and lenient JSON readers; `kb` aliases and re-exports them and keeps its own rules as functions over them (`docs/plans/plan-kb-recording-port.md`) |
| `connectorwire` | The connector SPI: `Connector`, its `Manifest` and capability interfaces, statuses, sign-in prompts, threads and recall errors; inbox things and replies, conversation batches, posts and snapshots from connectors (`docs/protocol/connector-protocol.md`, `docs/extensions/connectors.md`) |
| `wireids` | The contract's ID types (`MachineID`, `SessionID`, `TodoID`, …) and `AgentRef`, generated from `schema/wire/ids.schema.json` (`ids_gen.go`, never edited by hand); core's opaque `agentref` types are separate (`docs/plans/plan-typed-core.md` 2.3) |
| `aiwire` | A model setting (`aiwire.Config`) |
| `dialogwire` | A terminal dialog read off a screen, as the node and the apps see it |
| `repositorywire` | A task's requested refs, repository layouts and the preparation snapshot a manager hands to a node, with the alias and ref rules both apply; `assistant/repository` aliases them |
| `noderunner/runnerproto` | Local `runner_v1` handshake, output/control frames, runtime metadata and the reserved off-by-default runner configuration; no business state (`docs/operations/node-update.md` "Internal runner foundation") |
| `sessionhost` | The session host contract: the `Host` interface both host kinds (stdio, pty) implement, what a host reports about a session, the input sequence that makes a replay idempotent, and the frozen `persona.handover/v2` snapshot with its digest; the hot-handover state machine that uses them is `sessionhost/handover` (application) |
| `nodeproto` | The node protocol handshake: the protocol version and capability names a node announces (`docs/protocol/protocol.md` "Node handshake") |
| `proto`, `rpc`, `relayproto` | The client API and node protocol types, the JSON-RPC framing, the push relay |
| `githubwire` | What the extension manager and the GitHub connector module pass (manager.json's `github` section, the token source, the CI-check snapshot the assistant reads) and the `Connector` the manager drives (`docs/architecture/core-and-modules.md` "Provider seams") |
| `imessagewire` | What the extension manager, the node and the iMessage connector module pass (manager.json's `imessage` section, the `Caller` to a Mac's node and its errors) and the `Remote` the manager drives and the node's `connector.*` handler (`docs/architecture/core-and-modules.md` "Provider seams") |
| `mailwire` | What the extension manager and the mail module pass (accounts, messages, sends) and the `Service` the manager reaches mail through (`docs/architecture/core-and-modules.md` "Provider seams") |
| `orcart/journalwire` | The rows of an Orca chat's journal as Orca writes them (messages, tool calls, file changes, its notes), read by the Orca client, the node's chat bridge and the bot reads (`docs/integrations/orca.md` "Structured sessions") |
| `modapi` | The feature-module contract: a module's manifest, its registration and the `Host` it reaches the core through (`docs/architecture/core-and-modules.md`) |
| `outboundhookwire` | The neutral outbound hook contract: `Surface`/`Purpose`/`Channel` and other DTOs, enumerations and the `Provider` interface that prepare outbound text and observe delivery carry; the bounded fail-open `Dispatcher` that fans providers out is the application-layer package `outboundhook`, not a contract |
| `sdk/go/wire` (the SDK's module) | The extension protocol's types generated from its schema (an error report the bus carries, say), shared with extensions written against the SDK |

The business packages alias the contract types so their callers keep the old names (`type InboxThing = connectorwire.InboxThing` in `connector`, `type Update = kbwire.Update` in `kb`).
A contract type cannot carry business methods: logic moves into the business package as a function (`kb`'s `tagUpdate`, `screen`'s `hash`).
Where the business type needs fields of its own, it stays a separate type with the same JSON and a converter (`kb.Item` keeps store bookkeeping; connectors hand over a `kbwire.Item`, and `kb.ItemFromWire` turns it into one; `kb`'s `TestItemMatchesTheContract` keeps the two in step).

`server/internal/archguard` (tests only) keeps it that way:

- **Pure contracts**: every package in `testdata/contracts.txt` depends only on the standard library and other listed packages (the SDK's `sdk/go/wire` is listed by its full import path), and every package named `*wire` must be listed.
- **Part boundaries**: the hub (`hub`, `hubedge`) depends on no manager (`assistant`, `devices`, `extmgr`, `manager`) or node package, a manager on no hub package, and the node (`node`) on neither.
  Known violations would go into `testdata/boundary_allowed.txt` (shrink-only, each line naming the step that removes it); it is empty, and a line that no longer applies fails too.
- **Core and modules**: no core package imports a feature module (`internal/modules/<id>`), and a module imports only
  `modapi`, the contract packages and the modules it needs (`TestCoreImportsNoModule`, `TestModulesUseOnlyTheSPI`;
  `docs/architecture/core-and-modules.md` "Guards").
- **Reap first**: every production `osproc.ReapInherited` call (the hub's `claimInherited`, the manager's `runManager`, `managercli.Assistant`, the node's `runNode`) comes before anything that could start a child, and the hub's `Run`, `Serve` and `RunSlot` call `claimInherited` first (`reap_test.go`).
  Only the calls its list names, each with why it starts no process, may run ahead; a new call site has to be listed.

## Domain model

Domain code on the server is strict, and the rules are code: each one below is a check in
`server/internal/archguard/domainrules`, with a failing case and a compliant twin under
`server/internal/archguard/testdata/domainrules/planted`, a tree laid out like `server/`. Every Go example in this
section is copied from a compliant twin there, and archguard's `TestDomainModelExamples` keeps them the same. New
domain code follows the rules from its first line. Code that predates them is held by shrink-only counts and frozen
names in `server/internal/archguard/testdata/domain_layers`, which only fall: copy the domain kit
(`server/internal/domainkit`), the first shared kernel (`server/internal/agentref` and its adapter), the first core
(`server/internal/assistant/fleetcount`: the agents' and cards' Needs you, with its adapter `fleetcountadapt`, which
fills the Live Activity's state and Persona Link's summary, and its testkit `fleetcounttest`) and the planted twins,
never the packages those lists hold. A new domain package starts from the scaffold,
`python3 scripts/gen/new_domain_slice.py go <dir> --doc "<one sentence>" [flags]`, which writes the compliant shape with
its black-box tests and its hook; its output with every flag but `--shared` is the golden
`server/internal/archguard/testdata/scaffold`, which archguard's `TestScaffoldGoldenPasses` holds to the rules and
`scripts/test/test_new_domain_slice.py` writes again and compares byte for byte, then compiles, vets and tests in a
temporary module together with the flag combinations its `COMBINATIONS` table lists (the package's own types and the
shared kernel's as parts and payloads among them), each through its own rules hook.

The Swift and Kotlin clients follow the same rules in their domain modules: "Client modules", the last section here,
names those modules and the checks that hold them.

Each sentence below states a rule, and the rule holds whether or not a check sees a breach. The checks read syntax
only (`go/ast`, no type information) and enforce each rule where the source shows it: in names, declarations,
signatures, literals, imports and the calls they can resolve; archguard's `TestDomainTyped`
(`server/internal/archguard/domain_typed_test.go`) adds the rules that take a value's type to see, with `go/types` over
the gc export data of what the packages import (`go list -export -deps`), for the cores the baseline does not hold and
every package whose production imports reach one, directly or through another package such as the core's adapter
(the `typed-*` rows below). The routes neither sees yet are listed in #15088. A route found later is a bug in the
check, never permission to take it.

Why the rules exist, in this repository's own code:

- **One type plays three roles.** `InboxItem` (`server/internal/assistant/inbox/record/item.go`) is the wire shape, the stored row
  and the domain type at once, with exported, json-tagged fields (`awk '/^type InboxItem struct/,/^}/'
  server/internal/assistant/inbox/record/item.go`), so callers decide from its fields:
  `git grep -nE '\.(DoneAt|DoneBy) = ' -- 'server/internal/assistant/*.go' ':!*_test.go'` lists writes of an item's or
  a to-do's done state, each with its own meaning.
- **Validating constructors are skipped.** `sessionhistory` validates input in `Parse`, yet
  `git grep -nE '[^A-Za-z0-9_]sessionhistory\.[A-Z][A-Za-z0-9_]*\{' -- server` lists literals of its types built
  outside it.
- **A named primitive is only a name.** `git grep -nE '^type [A-Z][A-Za-z0-9]* (string|int|int64|bool)( |$)' --
  'server/*.go' ':!*_test.go'` lists the server's named basic types; any package converts into them and `string(x)`
  unwraps them.

### Layers

Every package under `server/` states its layer on a line of its own in its package comment. go/ast leaves such
directive lines out of a comment's text, so godoc does not show it:

```go
// Package fleetcount decides which agents and cards need the owner, and why: the Needs you count every surface
// shows.
//
//persona:layer core
package fleetcount
```

| Layer | What it is | Where | May import |
| --- | --- | --- | --- |
| `kit` | the building blocks every core uses | `server/internal/domainkit` only | the standard library a core may import, the other kit packages, and `time` in `instant` |
| `core` | one bounded context: values, entities, deciders, failures, events, domain services and its visitors | the context's home (`assistant/<domain>`, `node/<domain>`), and the legacy top-level packages | `bytes`, `cmp`, `iter`, `maps`, `math`, `math/bits`, `slices`, `sort`, `strconv`, `strings`, `unicode`, `unicode/utf8`; the kit's `outcome`, `fail`, `instant`, `opt`, `defect` and `slot`; shared kernels |
| `core shared` | a shared kernel: value objects and closed sets only | directly under `server/internal`, outside the managers', the node's and the hub's trees | as a core |
| `adapter` | the only code that converts between a core and contracts, rows, prompt inputs or log text | `<core>/<core>adapt`, and the edge adapters such as the HTTP failure writer | its core, shared kernels and their adapters, the kit, contracts, libraries, the standard library, third-party code |
| `application` | orchestration: the clock, ids, IO, locks, goroutines, routes, retries and model calls | package `assistant`, the hub, the node, `cmd/*`, the managers, `domainkit/clock` | every layer but `testkit` |
| `application seam` | a typed registration seam between application modules | `assistant/kernel/seam` and later seams | as application |
| `library` | technical code with no domain concept; its records and named primitives are counted as application code's | `lazyre`, `osproc`, `db`, `prompts`, `apierr`, `i18n` and the like | the standard library, third-party code, libraries, contracts |
| `contract` | plain wire data | exactly the packages `server/internal/archguard/testdata/contracts.txt` lists | the standard library and contracts |
| `testkit` | test support, never a program (`package main`) | `domainkit/domaintest`, `domainkit/clock/clocktest`, `*test` packages | anything; imported only by tests and other testkit |

A declaration is checked, or it would be a way around the rules: `application` must show an effect use (a call into
`os`, `net`, `net/http`, `database/sql`, `os/exec`, `log`, `log/slog`, `syscall`, `crypto/rand`, `math/rand` or an
application package, a clock call, a goroutine, a channel, a select, or a field or parameter typed from `net/http`,
`database/sql`, `net`, `os`, `os/exec` or `sync`; a `context.Context` parameter or an adapter import alone is none),
`kit` lives only under `server/internal/domainkit`, `contract` if and only if `contracts.txt` lists the package,
`core shared` holds only values, a library imports no core, kit or adapter and is counted like application code (so
declaring `library` holds no domain concept either), an adapter's named basic types are counted as application code's
and it exports no named collection, func or chan type, alias or constant (so declaring `adapter` exports no raw shape;
where an adapter lives is not checked yet, #15088), and testkit is imported only by tests and other testkit and is no
program (`package main`, which nothing imports), so its code reaches no binary. A core is imported only by application
code, adapters, testkit and tests (a shared kernel by cores too). The hub (`internal/hub`, `internal/hubedge`,
`cmd/persona-hub`) relays contracts and imports no core, kit or adapter, and neither do `db` and `prompts`, libraries
the hub links. A manager is application plus adapters, with its cores in its own tree; the node is application plus
engine adapters, with any core under `node/<domain>`.

A package that declares nothing counts as application. The packages that declared nothing when the rules landed are
frozen by name in `server/internal/archguard/testdata/domain_layers/undeclared.txt`; a new package has to declare, and
a frozen one that gains its line prints a notice, after which its line can go. The packages open PRs were adding come
from `python3 scripts/test/name_freezes.py pending --write`.

### Values

One value object per concept: a struct whose state is unexported, made only by its own package. A one-field struct names
its field for its type in lower camel case (an `ID` suffix may go: `MachineID{machine}`), and no two exported structs of
a package share a field list, so no value converts into a sibling (`fleetcount.Role(state)` does not compile). There are
no named primitives, aliases or conversions from outside, and a struct with more than one field holds no primitive, a
kit type's argument included (a field of `opt.Option[string]` holds a `string`). A name of the package's own, exported
or not, is what it names: a field of `type label = string` or `type label string` holds a `string`, and a parameter of
`type rows []row` is a slice. Every exported struct and sealed
interface documents its zero value ("The zero Ref is no session"); where the zero is not a valid value, constructors
refuse it and functions handed it raise a defect. Absence inside a core is `opt.Option`, never a nil pointer or a zero
marker.

```go
// MachineID is one of the owner's computers. The zero MachineID is no machine; ParseRef never makes one.
type MachineID struct{ machine string }

// SessionID is one session on a machine. The zero SessionID is no session; ParseRef never makes one.
type SessionID struct{ session string }

// InteractionID is one pending card. The zero InteractionID is no card; ParseInteractionID never makes one.
type InteractionID struct{ interaction string }

// Ref is one session on one machine. It is comparable, so it keys maps. The zero Ref is no session; ParseRef never
// makes one.
type Ref struct {
	machine MachineID
	session SessionID
}
```

```go
// State is where an agent's turn stands. The zero State is no state; Build refuses it.
type State struct{ state uint8 }

// StateWorking is an agent at work.
func StateWorking() State { return State{state: 1} }

// StateNeedsYou is an agent waiting for the owner.
func StateNeedsYou() State { return State{state: 2} }
```

### Tell, don't ask

Code outside a core never reads or writes its state. A core has no exported fields, package variables or exported
constants, and every exported method returns nothing, a bool, the receiver's own type or an outcome of it, whatever
its parameters. The exceptions are `ID()` (the package's own `<X>ID` type, or a shared kernel's, which other
aggregates and stores refer to it by), `Wire()`, `Build()` on a builder (an outcome of the package's type), a builder
stage's next stage and `Accept`. A computation that yields another type is a domain service, a package-level function
taking core values, never a method. No exported function or method but `ID` and `Wire` hands a field out as it is: a
body that returns an input's field — directly (`return n.title`), through a local variable or named return, on every
branch of an `if`/`switch`, through a type conversion or `Clone`, or through a same-package forwarding helper — is a
getter whatever it is named, a `NewX` or a domain service included. Receivers
are values, and a method writes no slice or map it shares with the receiver: it clones first. Ask ahead of an action
with a `CanX` beside `X`. A change that removes a getter adds, in the same change, the behaviour that answers the
caller's question.

```go
// ID is the session the agent is.
func (a Agent) ID() agentref.Ref { return a.ref }

// Counts says whether the agent counts on a surface: a muted agent never does, and the Live Activity leaves subtasks
// out.
func (a Agent) Counts(on Surface) bool {
	if a.muting == MutingMuted() {
		return false
	}
	return !(on == SurfaceLiveActivity() && a.lineage == LineageSubtask())
}
```

### Building always-valid objects

A value exists only in a valid state, from birth and from storage. `ParseX` is the only way in from raw input and the
only exported function that takes primitives, a kit type's argument included (`opt.Option[string]` is raw input as
`string` is); `NewX` builds from domain values; both make a type of their own package (or an outcome of one); `RestoreX`
rebuilds stored state and always returns an outcome; a closed set's values are `<Type><Value>`. Make, Create, Build,
Init, From, To, Get, Set, Reconstruct and Must are refused as prefixes. No exported function takes more than four
parameters: more inputs make a staged builder, whose stages are distinct types named for themselves (so they cannot
convert into each other) and whose last stage, `XBuilder`, has `Build`. `Build` refuses a zero value in every part and
reports every one, in order (`fail.Invalids`): Go cannot stop a stage from being declared zero, so a skipped stage fails
at `Build`, never silently. Nothing fills in a default the caller did not pass.

```go
// ParseRef is the session a machine id and a session id name; either one empty is invalid.
func ParseRef(machine, session string) (out outcome.Of[Ref, Fail]) {
	switch {
	case strings.TrimSpace(machine) == "":
		return out.Err(wrong("agentref.machine.empty", "machine"))
	case strings.TrimSpace(session) == "":
		return out.Err(wrong("agentref.session.empty", "session"))
	}
	return out.Ok(Ref{machine: MachineID{machine: machine}, session: SessionID{session: session}})
}
```

```go
// AgentStateStep is the builder's first stage: the agent's state. The zero AgentStateStep is a skipped stage, and
// Build refuses what it leaves out.
type AgentStateStep struct{ agentStateStep Agent }

// AgentRoleStep is the builder's second stage: the agent's role. The zero AgentRoleStep is a skipped stage, and Build
// refuses what it leaves out.
type AgentRoleStep struct{ agentRoleStep Agent }

// AgentBuilder is the builder's last stage. The zero AgentBuilder is a skipped stage, and Build refuses what it leaves
// out.
type AgentBuilder struct{ agentBuilder Agent }

// NewAgentBuilder starts an agent: the session it is and the caller's place for it.
func NewAgentBuilder(ref agentref.Ref, at slot.Slot) AgentStateStep {
	return AgentStateStep{agentStateStep: Agent{ref: ref, at: at}}
}
```

### Visitors and acting on decisions

Every read of a core's data from outside goes through `Accept(XVisitor)`. Every method of an exported visitor
interface starts with `Visit` and takes domain values, and only adapters, testkit and the core's own tests implement
one: application code that wants an answer calls behaviour. A `Visit` method of a generic type names only its type
parameters, yet an instance of the type implements a core's visitor, so in a package that imports a core or the kit it
counts as implementing one, whichever of the package's files declares it. A core that renders rows for its caller
keeps the caller's place per entry as a kit `slot.Slot`, which only adapters mint, and hands it back through the
visitor; a core declares no type parameters. An adapter keeps nested visitor targets as fields, so nested `Accept`
calls do not allocate, and offers `Act(decision, effects)` when the application must carry out a decision that holds
data.

```go
// TallyVisitor is told every row of a tally, then the total.
type TallyVisitor interface {
	VisitAgent(agent slot.Slot, why Why, since instant.Instant) // an agent that waits with no card
	VisitCard(card slot.Slot, why Why)                          // a card on no session
	VisitAgentByCard(agent, card slot.Slot, why Why)            // an agent its oldest card stands for
	VisitTotal(total RowCount)
}

// Accept tells v every row, then the total.
func (t Tally) Accept(v TallyVisitor) {
	for i := range t.tally {
		r := &t.tally[i]
		switch r.kind {
		case agentRow():
			v.VisitAgent(r.agent, r.why, r.since)
		case cardRow():
			v.VisitCard(r.card, r.why)
		case agentByCardRow():
			v.VisitAgentByCard(r.agent, r.card, r.why)
		}
	}
	v.VisitTotal(RowCount{rowCount: len(t.tally)})
}
```

```go
func (r *renderer) VisitAgent(agent slot.Slot, why fleetcount.Why, since instant.Instant) {
	s := &r.sessions[agent.Wire()]
	r.list.Rows = append(r.list.Rows, assistantwire.NeedsYouRow{Machine: s.MachineID, Session: s.SessionID,
		Why: r.word(why), Since: time.Unix(0, since.Wire()).UTC()})
}
```

```go
// Act stores what a decision decided: the item's record after it, written through save.
func Act(d item.Decided, save func(Record) error) error {
	var r recorder
	d.Accept(&r)
	return save(r.record)
}
```

### Closed sets and lifecycles

Every closed set is a closed type: states, roles, reasons, surfaces, commands, events and failures. Without data it is
a struct over its own field with one constructor per value (`StateWorking()` above) and `Accept` for exhaustive
mapping; a flag is a two-value closed type (`MutingHeard`, `MutingMuted`), never a `bool` field. With data it is an
exported sealed interface (one with an unexported method, so only its package implements it) over unexported variants:

```go
// Package quiethours decides whether a notice is delivered now or held.
//
//persona:layer core
package quiethours

import "github.com/nwverse/persona/server/internal/domainkit/instant"

// Decision is what to do with a notice. The zero Decision is nil; Decide never returns it.
type Decision interface {
	Accept(v DecisionVisitor) // only adapters implement DecisionVisitor
	decision()                // sealed: only this package implements Decision
}

type DecisionVisitor interface {
	VisitDeliver()
	VisitHoldUntil(until instant.Instant)
}

type deliver struct{}
type hold struct{ until instant.Instant }

func DecisionDeliver() Decision                        { return deliver{} }
func DecisionHoldUntil(until instant.Instant) Decision { return hold{until: until} }

func (deliver) Accept(v DecisionVisitor) { v.VisitDeliver() }
func (h hold) Accept(v DecisionVisitor)  { v.VisitHoldUntil(h.until) }
func (deliver) decision()                {}
func (hold) decision()                   {}
```

A lifecycle keeps each state's data only in that state (an Inbox item's done time exists only while it is done). An
aggregate whose changes others react to is a decider: commands are sealed values named for the action, `Decide`
returns the next state with its events, `Decided.Then` decides a further command, and `Decided.Accept` hands both to
an adapter. Evolving a state by an event stays unexported, so no caller applies an event to the wrong state. A wire
value a newer peer sends stops in the adapter as its own unknown case and never enters the set.

```go
// Decide is what a command does to an item at now: the next item with its events, or why the item refuses it.
func Decide(i Item, c Command, now instant.Now) outcome.Of[Decided, Fail] {
	if c == nil {
		defect.Raise("item.Decide", "the zero Command")
	}
	return c.decide(i, now)
}
```

### The functional core

A core computes only from its arguments. It imports only the packages in the layer table, and has no goroutine,
channel, select, `panic`, `recover`, `print` or `init`, no clock call (`time.Now`, `Since`, `Until`, `Sleep`, `After`,
`AfterFunc`, `Tick`, `NewTimer`, `NewTicker`, `LoadLocation`, `math/rand`), no `any`, no func or foreign interface
parameter, no service object and no range over a map (range over `slices.Sorted(maps.Keys(m))`). It receives now as an
`instant.Now`, which only the application's clock (`domainkit/clock`) reads, ids as values an adapter made, and the
owner's wall-clock time as a value an adapter computed in the owner's time zone. The application around it loads
through adapters, reads the clock once, calls the core and acts on what it decided:

```go
// MarkDone marks a new item done for the owner: load, read the clock, decide, act.
func (s *Service) MarkDone(w http.ResponseWriter, id string) {
	it, f := outcome.Unpack(itemadapt.Open(id))
	if f != nil {
		failhttp.Write(w, f)
		return
	}
	decided, f := outcome.Unpack(item.Decide(it, item.CommandMarkDone(item.DoerOwner()), s.clock.Now()))
	if f != nil {
		failhttp.Write(w, f)
		return
	}
	if err := itemadapt.Act(decided, s.save); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
```

### Failures

An expected failure is a value: a fallible core API returns `outcome.Of[T, F]` through a named result, `return
out.Ok(v)` or `return out.Err(f)` on every path, and an outcome nobody set raises a defect wherever it is read. No
core discards what a call returns, with `_` or by writing the call as a statement: a value changes only by becoming
the next value, so `all.With(f)` alone loses the failure `all = all.With(f)` keeps. The check resolves a call through
the declarations it parses (the package's own, the kit's and those of the cores it imports); a call of the standard
library, of a func value, or of a method name those declarations also give without results is left alone. Each core
seals one failure family on the kit's bases:

```go
// Fail is every failure agentref returns. The zero Fail is nil; no Parse returns it as a failure.
type Fail interface {
	fail.Fail
	agentrefFail()
}

// invalid is input that names no session.
type invalid struct{ fail.Invalid }

func (invalid) agentrefFail() {}
```

A failure is read only by visiting it (`fail.FailVisitor`), so nothing decides on a code's text: codes and parts
cannot be compared, and only cores and the kit make them. A part names the wrong input in the core's own words
(`machine`, never `machine_id`). An adapter that returns failures of two families widens them (`outcome.Widen`,
`outcome.Then`). At the HTTP edge one adapter maps failures to answers:

```go
// Write answers w with f.
func Write(w http.ResponseWriter, f fail.Fail) {
	var a answer
	f.Accept(&a)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": a.code, "part": a.part})
}
```

A programmer error is a defect (`defect.Raise`), never a returned failure, and only listed sites recover one, through
`defect.Catch` (`server/internal/archguard/testdata/catch_sites.txt`, rule `catch-site`), and every production call of
`recover()` is listed too (`server/internal/archguard/testdata/recover_sites.txt`, rule `recover-site`; "Validated and
sealed" below). A stored row that fails to restore is skipped and logged with its code, never rebuilt half-valid.

### Data objects and adapters

Stored rows, wire types, prompt inputs and fixture shapes are plain data and live outside cores: in contracts, in `db`
or `prompts`, or in the adapter that owns them, named `Record`. A core has no struct tags and no codec method
(`String`, `Error`, `GoString`, `Format`, `MarshalJSON` and the other marshal and unmarshal methods, `AppendText`,
`Scan`, `Value`, `LogValue`). A single value leaves through `Wire()`, which returns its field and which only adapters
and testkit name, called or not; a composite leaves through `Accept`. Outside the core, its tests, adapters and
testkit, nothing calls its `Parse` or `Restore`; nothing outside it builds its types by literal (the zero literal
included: `var x pkg.T` names the documented zero), converts into them, aliases them, dot-imports the package, or
reads them with `unsafe` or `reflect` (`reflect.DeepEqual` aside). An adapter returns nothing, core values (as
outcomes), contracts, `db` rows, prompt inputs, its `Record`, `error`, or `Log`'s string, which goes straight into a
log call; a pointer, slice, map or channel of them holds only them, a map's keys included. A contract's, `db`'s or
`prompts`' type is plain data only in what it holds: what can be called on it is read from its declaration, and the
methods of an interface (those it embeds included), a func type, and the func- and interface-typed exported fields of
a struct, through the types of those packages it holds, take and return only what an adapter may hand out, or the type
is a getter one layer out (`kbwire.ItemSource`, whose `DocTitle` returns a `string`). A field or element of type `any`
or `interface{}` in a contract's, `db`'s or `prompts`' type (including an embedded `any` or `interface{}` in an
interface) is refused too, as it can carry a pointer or callback; structured raw JSON passes as `json.RawMessage`. It
hands out nothing else through its parameters either: what it writes through a pointer, slice, map or channel, passes
to a callback, writes into what a callback returns, or passes to an interface it declares or to a contract's, `db`'s or
`prompts`' interface, func or func field, or to what those return, is one of those (`Act`'s `save func(Record) error`
passes; `mailwire.Store`, whose `PutSetting` takes `any`, does not, and neither does `connectorwire.Items`, whose
`ItemSource` returns a `kbwire.ItemSource` whose `DocTitle` takes text). It takes no parameter of type `any`,
`interface{}` or a type parameter, which can carry a pointer to anything, and no parameter of another package's type but
one it may hand out: a named map or slice (`http.Header`, `url.Values`), a struct with a map inside (`*http.Request`) or
an interface whose methods take what the adapter passes them (`context.Context`'s `Value`) all reach the caller, and the
rule does not read other packages' declarations. No exported struct of its own but `Record` has an exported field, and
it has no exported variable (a getter any caller can also replace) or constant, and no exported alias or named slice,
map, array, func or chan type; its named basic types are counted as application code's. It exports no type named like
one of its core's.

What the rule does not read is a review's to check, and the adapter's signature still names the domain value it starts
from: `io.Writer` and `http.ResponseWriter`, which an answer is written to (`sinks` in
`server/internal/archguard/domainrules/outside.go`); a contract of another module that `server/go.mod` does not replace
locally (contracts in locally replaced modules such as `sdk/go/wire` are resolved through `server/go.mod`'s `replace`
directives and read like in-tree contracts); and, inside a contract's, `db`'s or `prompts`' type, a field or element of
a type from an external package outside the tree and local `replace` directives, read as data (`time.Time`) unless
`knownInterfaces` in `server/internal/archguard/domainrules/core.go` lists it by full import path (`io.Reader`,
`io/fs.FS`, `net/http.RoundTripper`, …; `TestContractExternalInterfacesListed` pins that every external interface named
by a real contract, `db` or `prompts` type is listed there), in which case it is refused (types from other in-tree or
locally replaced packages are read like contracts). #15088 tracks reading the remaining ones.

```go
// FromWire is the session a wire reference names.
func FromWire(r assistantwire.SessionRef) outcome.Of[agentref.Ref, agentref.Fail] {
	return agentref.ParseRef(r.MachineID, r.SessionID)
}

// Wire is r as the wire carries it.
func Wire(r agentref.Ref) assistantwire.SessionRef {
	var w refWire
	r.Accept(&w)
	return assistantwire.SessionRef{MachineID: w.machine, SessionID: w.session}
}

// Log is r for a log line, and only for one: "<machine>/<session>".
func Log(r agentref.Ref) string {
	var w refWire
	r.Accept(&w)
	return w.machine + "/" + w.session
}
```

```go
// Record is the stored item: plain and tagged, owned by this adapter.
type Record struct {
	ID     string     `json:"id"`
	DoneAt *time.Time `json:"done_at,omitempty"`
	DoneBy string     `json:"done_by,omitempty"`
}
```

### Bounded contexts

One core is one bounded context. Inside it, peer types read each other's unexported state; across contexts, never: a
core imports no other context's core, and an adapter imports no other context's adapter (a shared kernel's adapter
aside). A concept another context owns is either this context's own value object or a value of a shared kernel,
which holds only value objects and closed sets (no entity with an `ID()`, no builder, no `Decide`, no domain service).
Contexts meet in the application.

### Typed seams

Where application modules meet, the seam is an `application seam` package: it exports no field or variable and takes
no `any`, `interface{}` or map of them, so a wrong port is a compile error, never a nil branch at run time. Hooks
receive domain values. Exported seam structs (and non-alias defined types over local structs) also follow
`core-field-name` and `core-distinct-shape`: a one-field struct names its field for the type (`ModuleName{moduleName}`
or `ModuleID{module}`) and no two exported structs share a field list, so callers cannot convert one seam value into
another across packages. An exported method on an exported seam struct keeps its receiver's fields private.
For example, a loop name can answer whether it matches a name, and a registry can run its loops. Returning
the name's text or the registry's loop list lets another module read that state directly.
The check follows local type definitions and receiver aliases. When build variants declare the same type,
it uses the declaration in the method's file if present. Otherwise it reports a field only when the declarations
agree that the selector names a field.
The registration rules for the central lists are in "Registering a domain's entries" below.

```go
// TurnSettled calls fn whenever an agent's turn settles: hooks receive the session as a domain value.
func (r *Registry) TurnSettled(fn func(ctx context.Context, agent agentref.Ref)) {
	r.settled = append(r.settled, fn)
}
```

### Tests

A core's tests are black-box (`package <name>_test`): they build through Parse, New, Restore and the builders, act
through behaviour, and assert through predicates, whole-value equality, a test visitor, or the kit's `domaintest`
(`domaintest.Ok`, and `domaintest.Fails` for a failure's kind and code). Fixtures replay through adapters.

```go
// rows is the test's own visitor: it keeps each row's reason and the total.
type rows struct {
	whys  []fleetcount.Why
	total fleetcount.RowCount
}

func (r *rows) VisitAgent(_ slot.Slot, why fleetcount.Why, _ instant.Instant) {
	r.whys = append(r.whys, why)
}
func (r *rows) VisitCard(_ slot.Slot, why fleetcount.Why)           { r.whys = append(r.whys, why) }
func (r *rows) VisitAgentByCard(_, _ slot.Slot, why fleetcount.Why) { r.whys = append(r.whys, why) }
func (r *rows) VisitTotal(total fleetcount.RowCount)                { r.total = total }
```

```go
func TestBuildListsEveryPartASkippedStageLeftOut(t *testing.T) {
	var skipped fleetcount.AgentRoleStep // a skipped stage still compiles; Build refuses it
	got := domaintest.Fails(t, skipped.Role(fleetcount.RoleWorker(), fleetcount.LineageRoot(), fleetcount.MutingHeard()).Build())
	const want = "invalid fleetcount.agent.no_session agent; invalid fleetcount.agent.no_state state; " +
		"invalid fleetcount.agent.no_update updated"
	if got != want {
		t.Errorf("Build = %q, want %q", got, want)
	}
}
```

### The rules and their checks

The rules run in two places. archguard's `TestDomainLayers` (`server/internal/archguard/domain_test.go`) checks the
whole server, and check-fast runs `./internal/archguard` for every server change; it prints how many packages of each
layer it checked and how many files it parsed in full, a count that is its budget, and fails when it inspected
nothing. Every declared core, shared kernel, kit, adapter and seam package also runs them in its own `go test`
through a `rules_test.go`, for its own code and for what its importers do to it:

```go
// The domain rules for this package and the code that imports it (docs/server/architecture.md "Domain model").
func TestDomainRules(t *testing.T) { domainrules.Check(t) }
```

Every finding is one line, `RULE <id> <what>. WHY <why>. FIX <the change>. GOOD <code that does it right>. see
docs/server/architecture.md "Domain model"`. There is no ignore marker. Code that predates the rules is held by three
lists under `server/internal/archguard/testdata/domain_layers`: `undeclared.txt` (the packages frozen without a
layer), `legacy_edges.txt` (imports frozen by name, `<pkg> imports <path>`) and `baseline.txt` (shrink-only counts,
`<key> <rule> <count>`). Core, seam and outside counts are kept only for the five cores that predate the rules
(`legacyCores` in `server/internal/archguard/domainrules/lists.go`): a line for any other package is refused, so a
core declared since starts at zero. A count may not rise above its line. Given a base, `TestDomainLayers` (which
reads it from `CI_BASE_SHA`; check-fast's diff mode sets it to its merge base) also holds every count to its count at
the merge base, a package the merge base's baseline has no line for included. It also fails on a name in
`undeclared.txt` or `legacy_edges.txt` and an allowance that the merge base's lists lack, and on a count whose line
and allowances give more room than the merge base's did, a raised or new line included, so no later change adds
itself to a list or widens a line. The server lane and the `rules_test.go` hooks run without a base, and there only
the lines hold. A count that falls prints a notice, and `python3 scripts/ci/lower_baselines.py --only
domain-rules` lowers the lines ("Count ratchets" in `docs/operations/testing.md`). A rule marked "fails at once" takes
no count.

Code that moves takes its lines along. A change that moves a package's files with `git mv`, whole or split, runs
`python3 scripts/test/name_freezes.py moves`: from git's renames of `.go` files under `server/` since its merge base
with `origin/main`, it puts the packages a frozen one's files went to in `undeclared.txt` in its place, renames the
moved imports in `legacy_edges.txt`, and sets the counts of the packages files moved between to their counts now,
provided their total has not risen beyond what the move carried (below); a waiting allowance of a package that is
gone goes to the package most of its files went to. With a base, the packages files moved between are held
together: their total no higher than at the merge base, their lines' room no more than it was, and a name the merge
base's lists lack passes only as one a move carried. A record a move exports is carried too, since code that leaves a
package must export what the package still uses (#23574): a struct type one of those packages declared with an
unexported name or no exported field that another declares now as a record, named alike (`Foo` for `foo`, its fields
renamed or not) or, in a file git renamed, with the same fields, while no copy stays (the type under its name, a
function's with its fields, or one the moved file keeps under another name). The records a move unexports the same way
take as many off, so the total rises by the move's net exports only and gives no room for a new record: any other
record fails, named as new, unless the change removes as many (a removal makes room, as it always did). The merge
gate holds the group to the same carry (#23961): `scripts/ci/changed_ratchets.py`, run by `scripts/hooks/merge-pr.sh`
from its own clone, has that clone's archguard (`TestDomainCarry`, the same `domainrules` code) count the moved
packages' files at the base and as the merge leaves them; their record lines may rise by what the moves carried, their
count may not pass the base's and that, and they take no new allowance, so a change cannot relax the check with its
own code. The failures of a moved package whose lines were not carried name the command, and a legacy core that moves
is renamed in `legacyCores` in the same change.

The day the rules landed, the open PRs' additions to the record and named-primitive counts became allowances,
`<key> <rule> <Type> #PR ...`, each naming the type a PR adds. An allowance adds one to its count's limit only while
a type of its name is in the package, so the room is for that type alone (the check reads names, so another change
that adds a type of the same name to the package spends it too; #15088); with a base, the merge base's
count already holds the allowed types it has, and an allowance the merge base's baseline does not list gives no room
and fails. Allowances only leave: once the type is on main, `lower_baselines.py`
takes it into the count and removes the line (`TestDomainLayers` says so in a notice), and once its PRs have all closed
without it, `python3 scripts/test/name_freezes.py pending --write --only domain_layers_baseline`, run on a checkout of
main, drops it. That script also wrote them, the day the baseline landed; it adds none to a baseline main has, and a
run that does not name the baseline with `--only` leaves it out once main has it, as it does `undeclared.txt`.

The table says what each check reads in the source. A breach the source does not show is still a breach of the rule
stated above; #15088 lists the ones known.

| Rule | Checks | Counted against |
| --- | --- | --- |
| `layer-declared` | the package comment declares one known layer, or `undeclared.txt` lists the package | frozen names |
| `layer-one` | the package's files agree on one layer | fails at once |
| `layer-kit` | `kit` only under `server/internal/domainkit` | fails at once |
| `layer-contract` | `contract` if and only if `contracts.txt` lists the package | fails at once |
| `layer-shared` | a shared kernel's place and that it holds only values | fails at once |
| `layer-application` | an application or seam package shows an effect use | fails at once |
| `layer-library` | a library imports no core, kit or adapter | fails at once |
| `layer-testkit` | testkit is imported only by tests and other testkit, and no program (`package main`) declares it | fails at once |
| `core-importers` | a core is imported only by application code, adapters, testkit and tests | fails at once |
| `adapter-no-application` | an adapter imports no application package | fails at once |
| `adapter-import` | an adapter imports another adapter only if it is a shared kernel's | fails at once |
| `path-no-core` | the hub, `hubedge`, `db`, `prompts` and `cmd/persona-hub` import no core, kit or adapter | frozen names |
| `core-import` | a core or the kit imports only what the layer table lists | frozen names |
| `core-effect` | no goroutine, channel, select, `panic`, `recover`, `print`, `println` or `init` in a core or the kit (`defect`'s `Raise` and `Catch` aside) | the package |
| `core-clock-call` | no clock function of `time` and no `math/rand` in a core or the kit, called or not | the package |
| `core-package-var` | no package-level variable in a core or the kit | the package |
| `core-exported-const` | no exported constant in a core or the kit | the package |
| `core-type-param` | no type parameter in a core (the kit's documented generics aside) | the package |
| `core-any` | no `any` or `interface{}` in a core or the kit (the kit's type parameter constraints and `outcome`'s nil check aside) | the package |
| `core-exported-field` | no exported field, and no embedded field but a fail base | the package |
| `core-tag` | no struct tags in a core or the kit | the package |
| `core-bare-type` | no exported type over a basic, slice, map, array, func or chan type | the package |
| `core-alias` | no exported alias | the package |
| `core-field-name` | in a core or seam, an exported one-field struct's field is named for its type | the package |
| `core-distinct-shape` | in a core or seam, no two exported structs (including non-alias defined types over a local struct) share a field list | the package |
| `core-primitive-field` | a struct with more than one field holds no primitive, a kit type's argument, a name of the package's own and a computing standard-library named primitive type (`sort.StringSlice`, `strings.Builder`, `bytes.Buffer`, …) included | the package |
| `core-primitive-signature` | primitives, a kit type's argument, a name of the package's own and a computing standard-library named primitive type included, only as `ParseX` parameters, `bool` results and `Wire`'s result | the package |
| `core-collection` | slices and maps in exported signatures, a kit type's argument, a name of the package's own and a computing standard-library named slice type (`sort.StringSlice`, `bytes.Buffer`, …) included, only as `NewX` and `RestoreX` parameters | the package |
| `core-interface-param` | no func or interface parameter, a func type of the package's own included, but the package's own visitors and sealed interfaces | the package |
| `core-accessor` | in a core, every exported method returns nothing, a bool, its receiver's type or an outcome of it, and no exported function or method but `ID` and `Wire` has a body whose returns only hand out its inputs' fields (directly, via local variables or named returns, across `if`/`switch` branches, through type conversions or `Clone`, or through same-package forwarding helpers). On an exported seam struct, an exported method cannot hand out a field declared on its receiver in the same ways | the package |
| `core-pointer-receiver` | no pointer receivers | the package |
| `core-receiver-write` | no write through a receiver's slice or map | the package |
| `core-codec-method` | no codec method | the package |
| `core-wire-method` | `Wire` only on a one-field struct, returning the field | the package |
| `core-constructor` | exported functions are Parse, New, Restore, builder entries, `<Type><Value>` or domain services; Parse and New make their package's type | the package |
| `core-params` | four parameters at most | the package |
| `core-outcome-return` | every return sets the outcome, no outcome literal, no call result discarded with `_` or dropped by a call statement (one the package, the kit or an imported core declares with results), in a core or the kit | the package |
| `core-fail-family` | one sealed `Fail` family, and every failure type in it | the package |
| `core-part-name` | a `fail.NewPart` name has no underscore | the package |
| `core-visitor-name` | every visitor method starts with `Visit` | the package |
| `core-public-evolve` | no exported `Evolve` or `Apply` | the package |
| `core-service-name` | no exported service, manager, repository, store, port, client, gateway or handler struct | the package |
| `core-map-range` | no range over a map; `maps.Keys`, `Values` and `All` only inside `slices.Sorted` | the package |
| `core-zero-doc` | every exported struct and sealed interface says what its zero value is | the package |
| `core-doc` | a core, kit or adapter package has a package comment starting `Package <name>` | the package |
| `core-test-package` | a core's and the kit's tests are black-box | the package |
| `core-hook` | a declared domain or seam package has the `rules_test.go` hook | fails at once |
| `seam-exported-field` | a seam exports no field or variable | the package |
| `seam-any` | a seam's exported function and method signatures, including interface methods, and its exported non-struct port types carry only typed values | the package |
| `out-dot-import` | no dot import of a core or the kit | the core |
| `out-alias` | no alias of a core's or the kit's type | the core |
| `out-literal` | no literal of a core's or the kit's type outside it, tests and the zero literal included | the core |
| `out-conversion` | no conversion to a core's or the kit's type outside it | the core |
| `out-wire-ref` | no `.Wire` outside adapters and testkit, called or not | the package it is in |
| `out-parse-call` | a core's `Parse` and `Restore` (direct calls, calls through a core's package variables or aliases to them, and method expressions on a core's types) only from it, its tests, adapters and testkit | the core |
| `out-visitor-impl` | a `Visit` method that takes a core's or the kit's type, a parameterless `Visit` method matching an imported core's or the kit's visitor interface, or any `Visit` method of a generic type in a package that imports a core or the kit, only in adapters, testkit and the core's own tests | the core |
| `out-clock-read` | `instant.ReadClock` only in `domainkit/clock` and its testkit | `domainkit/instant` |
| `out-slot-mint` | `slot.NewSlot` only in adapters and testkit | `domainkit/slot` |
| `out-code-mint` | `fail.NewCode` and `fail.NewPart` only in cores, the kit and testkit | `domainkit/fail` |
| `out-unsafe` | no `unsafe`, and `reflect` only for `DeepEqual`, in a file that imports a core or the kit | the first core it imports |
| `out-rules-import` | only tests import `domainrules` | fails at once |
| `out-log-use` | an adapter's `Log` result only as an argument of a logging call | the package it is in |
| `recover-site` | every production `.go` file under `server/` that calls the builtin `recover()` has a line with its reason in `server/internal/archguard/testdata/recover_sites.txt`, and every line's file still calls it; archguard's `TestRecoverOnlyAtListedSites` checks it ("Validated and sealed") | fails at once |
| `catch-site` | every production `.go` file under `server/` that refers to `defect.Catch` has a line with its reason in `server/internal/archguard/testdata/catch_sites.txt`, and every line's file still does; archguard's `TestCatchOnlyAtListedSites` checks it ("Validated and sealed") | fails at once |
| `typed-visitor-impl` | a type that implements a core's `*Visitor` interface, whatever its methods' parameters are spelled, only in adapters, testkit and cores: read across every non-adapter, non-testkit, non-core package of the tree (including helpers that reach no core and convert a concrete or embedded-struct visitor at run time inside generic code), and where a package that reaches the core uses a type declared elsewhere, a generic one instantiated included | fails at once |
| `typed-discard` | no `outcome.Of` or failure dropped, by a call written as a statement or an assignment to `_`, outside cores | fails at once |
| `typed-codec` | no core value, nor a value that holds one, passed to `fmt`, `log`, `slog`, `json.Marshal`, `MarshalIndent` or `Encode`, or a template's `Execute`, or passed to an `any` / `...any` parameter (such as a custom `logf func(string, ...any)`) or converted, assigned, returned, sent or placed into `any` (`context.WithValue`'s value argument aside) | fails at once |
| `typed-map-range` | no range over a value whose type is a map in a core, a field or a named map type included | fails at once |
| `typed-fail-compare` | no `==` or `!=` between two failures (a failure's code cannot be compared, so it panics); comparing with `nil` is fine | fails at once |
| `typed-seam-contract` | every type argument of an exported generic function or type declared in an `application seam` package (such as `seam.NewBusMethod` and `seam.NewTypedBusMethod`, explicit or inferred) is an exported named type declared in a package listed in `contracts.txt` (recursively for generic contract types); forwarding a type parameter is allowed only from an exported generic declaration in the same seam package | fails at once |
| `adapter-name` | an adapter exports no type named like one of its core's | the adapter |
| `adapter-exported-result` | an adapter hands out only what the section above lists, in results (a map's keys included, and what a contract's, `db`'s or `prompts`' type can be called with), through parameters (none of type `any`, `interface{}`, a type parameter or another package's type but `io.Writer` and `http.ResponseWriter`; a contract's, `db`'s or `prompts`' type only where what it can be called with takes what an adapter may hand out, what is called on what its methods and funcs return included) and in exported fields; it has no exported variable or constant, and no exported alias or named slice, map, array, func or chan type. What it does not read is listed above | the adapter |
| `app-exported-record` | exported structs with an exported field, in undeclared, application and library packages (contracts, `db` and `prompts` aside) | the package |
| `app-named-primitive` | named basic types, in undeclared, application and library packages and adapters | the package |
| `app-lifecycle-write` | assignments to a `DoneAt` or `DoneBy` field, in undeclared, application and library packages | the package |
| `app-bridge-call` | uses of an adapter's `Wire` function, called or passed on, in undeclared, application and library packages' production code | the package |
| `contract-bare-id` | in a contract package's production files, a struct field of plain `string` or `[]string` named `*ID`, `*Id` or `*IDs` whose `<Type>.<Field>` the wire-types baseline (`scripts/ci/wire_types_baseline.json`, bare-id in `metrics`, `wide` or `exceptions`) does not hold. Strict, no count: a field that moved between contract packages or was lifted from a Core package or module keeps its name and passes; one written anew fails at its line, a rename is a new name (add it to the baseline's `exceptions` with a PR reference) | strict |

The `app-*` counts hold the habits this model replaces from spreading in code that has not moved yet, and, given a
base, a new package starts at zero; they run only in `TestDomainLayers`, as does `layer-declared`. The `typed-*` rules
run only in `TestDomainTyped`, over production files, with a planted case and a compliant twin each under
`server/internal/archguard/testdata/domaintyped` (`TestDomainTypedPlanted`); it fails when it inspected nothing and
logs its time.

### The domain kit

`server/internal/domainkit` is held to every rule a core is, since every core imports it: it imports only the
standard library a core may import, the other kit packages and, in `instant`, `time` (`At` and `ReadClock` take a
`time.Time`). Its listed API needs a few exceptions, and `kitAPI` in `server/internal/archguard/domainrules/core.go`
names each one by package, function, method or field: type parameters constrained by `any` or `fail.Fail`; the
callbacks of `outcome`'s `Fold`, `Then` and `Map` and `opt`'s `Match` and `Fold`; the functions that are neither a
constructor nor a domain service in a core's sense (`outcome`'s `Unpack`, `Fold`, `Widen`, `Then`, `Map` and `Must`,
`opt`'s `Some`, `None` and `Fold`, `instant`'s `At` and `ReadClock`, `defect`'s `Raise` and `Catch`); the raw input
of `NewCode`, `NewPart`, `NewSlot`, `Raise` and `Must`'s operation name; `Of`'s pointer receivers, so that
`Of{}.Ok(v)` does not compile and a producer sets its named result; `outcome`, which carries every core's failure
family and declares none; `Defect`'s text fields and its `Error`; `Option`'s presence flag; and `Now.Stamp`, which
hands a core the instant the clock was read at. Every other rule runs over the kit, and `TestKitAPIIsNeeded` fails on
an exception nothing needs, so a new kit type or function meets every rule until a reviewed line says why not.
The hub links none of it.

- `outcome`: `Of[T, F]`, a value or a failure of family `F`; producers write `return out.Ok(v)` or `out.Err(f)`, and
  `IsOk`, `Unpack`, `Fold`, `Map`, `Widen`, `Then` and `Must` raise a defect on an outcome nobody set. `Widen` and
  `Then` let an adapter return two families as `fail.Fail`; `Must` is for input the program made itself.
- `fail`: `Fail`, sealed to the kit's bases `Invalid` (a code and the part that was wrong), `Refusal`, `Absence`,
  `Conflict` and `Invalids`; `FailVisitor`; `Code` and `Part`, made by `NewCode` and `NewPart` and not comparable. A
  base's zero value is no failure: visiting it raises a defect, and `outcome`'s `Err` visits what it is given, so a
  family type built empty fails where it is made.
- `instant`: `Instant` (UTC nanoseconds; the zero is unknown), `Span`, and `Now`, the application's reading of the
  clock, which only `domainkit/clock` and its testkit make (`ReadClock`); `At`, `ParseMinutes`, `ParseSeconds`,
  `Elapsed`, and `Wire` for adapters.
- `opt`: `Option` with `Some`, `None`, `IsNone`, `Match` and `Fold`; no `Get` and no `Or`.
- `defect`: `Raise` for programmer errors, `Catch` for the sites that recover one.
- `slot`: `Slot`, the caller's place for an entry; `NewSlot` for adapters.
- `clock` (application): `Clock`, read once per operation, and `System`; `clock/clocktest` (testkit) has `Fixed` and
  `Fake`.
- `domaintest` (testkit): `Ok`, `Fails` and `Describe`.

### Client modules

The Swift and Kotlin clients hold their domain code to the same rules, and the web joins them with its first domain
folder. A client domain module is a functional core in a module of its own, so its compiler refuses much of what the
rules forbid; `scripts/test/test_client_domain_modules.py` (the rules are in `scripts/test/client_domain_rules.py`)
checks most of the rest, and the end of this section lists what it does not read yet. It finds the modules by
their names, never through a list, so a module is checked from the day it exists. A folder, source file or import that
is named like a domain module the manifests do not declare fails (`swift-discovery`, `kotlin-discovery`) rather than
passing unseen, and so does a Swift target that ends in `Domain` or `Adapt` without the `Persona<Ctx>` form, which is
checked all the same. No client has a domain module yet: #10613 plans the first ones (items 6.1 for the web, 6.5 for
Swift and 6.11 for Kotlin), and until then the guard finds none and says so. Client domain modules hold only bounded
client-side logic that cannot live on the server (offline or low-latency UX per
`docs/architecture/server-first-logic.md`); shared product truth and cross-client rules belong in the Go server first.

| | Swift | Kotlin | TypeScript |
| --- | --- | --- | --- |
| Core | target `Persona<Ctx>Domain` in `apple/Packages/Persona<Ctx>/Package.swift` | Gradle module `:core:<ctx>:domain` in `android/core/<ctx>/domain`, package `persona.core.<ctx>.domain` | `web/src/features/<ctx>/domain` |
| Adapter | target `Persona<Ctx>Adapt` in the same package | package `persona.core.<ctx>.adapt` of `:core:<ctx>`, in `android/core/<ctx>/src/main/kotlin/persona/core/<ctx>/adapt` | `web/src/features/<ctx>/adapt` |
| Kit | package `PersonaDomainKit` in `apple/Packages`: target `PersonaDomainKit`, and `PersonaDomainKitAdapt` with the clocks | Gradle module `:core:domainkit` in `android/core`, with the clocks in `persona.core.domainkit.adapt` | `domain-kit` in `web/src` |
| Tests | `Persona<Ctx>DomainTests`, black-box | `android/core/<ctx>/domain/src/test` | beside the domain files |

The `:core:domain` module (package `persona.core.domain`) predates these names and is not a domain module.

**Each rule on each platform.** What the compiler refuses, and the guard's rules for the rest (the table under "The
guard's rules" says what each reads). The TypeScript column gives the shape; the web's checks, its domain folder's
own `tsconfig.json`, eslint blocks and a boundary test, come with its first domain folder, and so does its paragraph
here.

| Rule | Swift | Kotlin | TypeScript |
| --- | --- | --- | --- |
| Layers and bounded contexts | A Domain target depends on `PersonaDomainKit` only, and an `*Adapt` target on no other context's `*Adapt` target. Compiler: the manifest's dependencies. Guard: `swift-manifest`, `swift-import`, `swift-context` | A domain module depends on `:core:domainkit` only, and an `.adapt` package imports no other context's `.adapt` package. Compiler: the classpath. Guard: `kotlin-module`, `kotlin-import`, `kotlin-context` | `domain/` imports only `domain/` and `domain-kit/` |
| Values | A struct of private `let`s with a private `init`, no primitive beside another field (only a single-field value object wraps one), and no type alias, a private one included; raw input enters only through `static func parse`. Compiler: access control. Guard: `swift-stored-public`, `swift-primitive-field`, `swift-alias`, `swift-primitive-api`, `swift-factory`, `swift-state` | A class with a `private constructor` and private vals, no primitive beside another field (only a single-field value object wraps one), never a `data class` or `value class`, and no type alias, a private one included; raw input enters only through companion `parse`. Compiler: `explicitApi()`. Guard: `kotlin-ctor-property`, `kotlin-public-constructor`, `kotlin-data-class`, `kotlin-value-class`, `kotlin-primitive-field`, `kotlin-alias`, `kotlin-primitive-api`, `kotlin-extensible` | A class with `readonly #private` fields and a private constructor |
| Tell, don't ask | Every public method, subscript and property, whatever its parameters, answers with nothing, a `Bool`, `Self` or its `Outcome`, `accept`s a visitor, or is `id`, which returns the target's own `<Name>ID` type; a staged builder's stages and `build` aside. A static or free function (an operator included) whose body only returns an input's field (`{ entry.wakes }`) is a getter too, whatever its name. No setter and no `mutating func`. Guard: `swift-accessor`, `swift-stored-public`, `swift-mutating` | No `var`; a public `val` is a computed `Boolean`; every public method, whatever its parameters, returns `Boolean`, `Unit`, its class or its `Outcome`, or is `id()`, which returns the module's own `<Name>Id` class; a staged builder's stages and `build()` aside. A companion or top-level function whose body only returns an input's field (`= entry.wakes`) is a getter too, whatever its name. Guard: `kotlin-var`, `kotlin-accessor` | A method returns `boolean`, `void`, its class or its `Outcome`, whatever its parameters, or is `id()`; no getters |
| Building always-valid objects | `static func parse` and `new`, returning the type or its `Outcome`, and `restore`, returning an `Outcome` (`newBuilder` and `restoreBuilder`, returning the first stage, above four inputs); no factory returns an optional; only a closed set names a factory for one of its cases (`Wake.at(_:)`); no public `init`. Guard: `swift-factory` | Companion `parse` and `new`, returning the class or its `Outcome`, and `restore`, returning an `Outcome` (`newBuilder` and `restoreBuilder`, returning the first stage, above four inputs); no factory returns a nullable type; only a closed set names a factory for one of its cases (`Wake.at`, the kit's `Outcome.ok`). Guard: `kotlin-factory`, `kotlin-public-constructor` | `static parse`, `new` and `restore` |
| Visitors and the way out | `accept(_ v: inout some XVisitor)`, whose requirements are named `visit…`; the boundary conversion is an instance's `@_spi(Boundary) public var wire`, which only `*Adapt` targets import, and no public static or free declaration is named `wire`. A value's description shows none of its fields: the core settings keep reflection metadata for the debugger only, so outside the target `String(describing:)`, interpolation, `dump` and `Mirror` find none. Compiler: SPI and the core settings. Guard: `swift-spi-import`, `swift-visitor-impl`, `swift-visitor-name`, `swift-boundary`, `swift-manifest` | `accept(v: XVisitor)`, whose functions are named `visit…`; the boundary conversion is a member `@DomainBoundary public fun wire()`, an opt-in at error level that only `.adapt` grants, and no public companion or top-level function is named `wire`. With no `data class` or `value class` and no `toString` override (a getter), a value's `toString()` is `Any`'s: its class name and hash code. Compiler: the opt-in. Guard: `kotlin-optin`, `kotlin-visitor-impl`, `kotlin-visitor-name`, `kotlin-boundary`, `kotlin-data-class`, `kotlin-value-class` | `accept(v)`; `domain/boundary.ts`, imported only from the feature's `adapt/` |
| Closed sets and lifecycles | A struct whose one stored property is a private enum, with `public static let` values; the kit's `Outcome` is the one public enum; `evolve` stays internal. Guard: `swift-public-enum`, `swift-public-evolve` | A class whose one field is a private enum class or an internal sealed interface, with companion values; no public sealed type, enum class or data object; `evolve` stays internal. Guard: `kotlin-public-sealed`, `kotlin-public-evolve` | A class with interned static values |
| The functional core | No Foundation, no implicit `_Concurrency` or `_StringProcessing`; no printing, trapping, randomness (`random`, `randomElement`, `shuffled`), `Mirror` or clocks; no class, actor, stored `var`, global, `nonisolated(unsafe)`, `@unchecked` or `Unsafe…` API; `Now` comes from `PersonaDomainKitAdapt`, the only importer of its `@_spi(Clock)` initializer. Compiler: the core settings. Guard: `swift-import`, `swift-banned-call`, `swift-spi-import`, `swift-state` | No platform API: an import or full name from `java.`, `kotlinx.`, `android.`, the kit's `adapt` package and the like fails; no clock, id, randomness (`Random`, `random()`, `shuffled()`), printing, lock (`synchronized`, `lazy`) or `suspend`; no mutable collection, array, package-level property or object; `Now.read` needs `@OptIn(ClockRead::class)`, granted only in `persona.core.domainkit.adapt`. Compiler: the classpath and the opt-in. Guard: `kotlin-import`, `kotlin-banned-call`, `kotlin-optin`, `kotlin-state` | No DOM, Node or `Date`: the domain `tsconfig.json`'s `lib` and `types` |
| Domain services | No function type in the public API, and no public protocol but a `*Visitor` (the kit's `Fail` aside): no port, store or callback. Guard: `swift-callback`, `swift-extensible` | No function type in the public API (the kit's `Outcome.fold` aside), no public interface but a `*Visitor` (the kit's `Fail` aside), and no public abstract or open class. Guard: `kotlin-callback`, `kotlin-extensible` | Exported functions take domain values, never callbacks or ports |
| Failures | `Outcome<Value, <Ctx>Fail>`; no `throws` or `Error`, and no `@discardableResult`. A dropped result is an error inside the target (`-warnings-as-errors`) and a finding in the app's and the adapters' files that import a Domain target or the kit. Guard: `swift-throws`, `swift-discardable`, `swift-app-discard` | `Outcome`; `throw` only as `throw Defect(`, and no `!!`, `error()`, `require()` or `check()`; no `@IgnorableReturnValue`. A dropped result is a compile error in the Android modules, and `val _ =` before a domain call is a finding in the app's and the adapters' files that use a domain module or the kit. Compiler: `-Xreturn-value-checker`. Guard: `kotlin-throw`, `kotlin-ignorable`, `kotlin-build-flags`, `kotlin-app-discard` | `Outcome`; a dropped one fails the boundary test |
| Data objects and adapters | No `Codable`, description or raw value in a Domain target; the wire shape lives in `*Adapt`. Guard: `swift-conformance` | No `@Serializable`; records live in `:core:<ctx>`'s `.store` or `.adapt` package. Guard: `kotlin-serializable` | `domain/` imports no `lib/` wire type |
| No generics | No generic public type or function, the kit's `Outcome` aside. Guard: `swift-generic` | No type parameters on public declarations, the kit's `Outcome` aside. Guard: `kotlin-generic` | No type parameters on exported declarations |
| Tests | Black-box: `swift test --disable-testable-imports`. Guard: `swift-testable` | The domain module's tests build through `parse`, `new` and `restore` and read through visitors | Tests import only the domain's exports |

The clients have no shared kernel yet, so a core that uses another context's core fails whatever that core holds; the
first shared kernel adds to the guard how it is told apart from a context's core.

**The settings.** Every Domain target and the kit build with these settings; a Domain target depends on nothing but
the kit, and the kit on nothing. The last flag keeps reflection metadata for the debugger only, so no code outside the
target prints a value's fields: built with Swift 6.2.4, `String(describing:)` of the planted `ItemID` prints
`ItemID(item: "…")` without it and `ItemID()` with it, and `Mirror` finds no children.

```swift
let coreSettings: [SwiftSetting] = [
    .swiftLanguageMode(.v6),
    .defaultIsolation(nil),
    .enableUpcomingFeature("InternalImportsByDefault"),
    .enableUpcomingFeature("MemberImportVisibility"),
    .enableUpcomingFeature("ExistentialAny"),
    .unsafeFlags([
        "-warnings-as-errors",
        "-Xfrontend", "-disable-implicit-concurrency-module-import",
        "-Xfrontend", "-disable-implicit-string-processing-module-import",
        "-Xfrontend", "-reflection-metadata-for-debugger-only",
    ]),
]
```

A Kotlin domain module is a JVM library with explicit visibility, warnings as errors and every result must-use:

```kotlin
// The planted context's domain module: a JVM library on the kit alone.
plugins {
    id("persona.jvm.library")
}

kotlin {
    explicitApi()
    compilerOptions {
        allWarningsAsErrors.set(true)
        freeCompilerArgs.add("-Xreturn-value-checker=full")
    }
}

dependencies {
    implementation(project(":core:domainkit"))
}
```

The Android modules already compile a dropped must-use result as an error
(`android/build-logic/convention/src/main/kotlin/persona/buildlogic/ReturnValues.kt`; its warning-level list names
no module since #13128, and none may join it), so a feature that drops a domain module's answer does not compile.
`kotlin-build-flags` fails if that file loses `-Xreturn-value-checker=check` or
`-Xwarning-level=RETURN_VALUE_NOT_USED:error`, if a convention stops applying it, or if its warning-level list names a
domain module.

**Where each part runs.**

- **Kotlin, before merge.** `scripts/ci/android.sh`'s lint block runs `AndroidDomain` in the Android lane, which a
  change under `android/` selects; check-fast runs the whole suite for any change under `android/` or `apple/`.
- **Swift's text rules, before merge.** CI's Scripts tests job (`scripts/ci/python-tests.py`) runs the whole file,
  `AppleDomain`'s scan of the manifests, the sources and `scripts/ci/apple.sh` included.
- **Swift's public API, after merge.** The Apple lane needs a Mac, so it runs on `main`: `scripts/ci/apple.sh` tests
  every package `python3 -B scripts/test/test_client_domain_modules.py --swift-packages` lists with
  `--disable-testable-imports`, writes each module's symbol graph (`-emit-symbol-graph`, public symbols only, so
  `@_spi` members are left out) and runs `AppleDomain` with `PERSONA_DOMAIN_SYMBOL_GRAPHS`; after the device build it
  runs `AppleDomain` again on that build's log (`PERSONA_APP_BUILD_LOGS`) for the app's unused domain results.
- **The web, before merge**, from its first domain folder.
- **Every rule's planted cases, before merge**: `RuleTests` in the Scripts tests job.

**The guard's rules.** Every finding is one line, `<path>:<line>: RULE <id> <what>. WHY <why>. FIX <the change>. GOOD
<a compliant twin>. see docs/server/architecture.md "Domain model" ('Client modules')`, and there is no ignore marker.
The kit's documented API may need a named exception (`KIT_EXCEPTIONS` in `scripts/test/client_domain_rules.py`, with
its reason): today Swift's `Outcome` is the one public enum and generic type, Kotlin's `Outcome` the one generic type
and its `fold` the one callback and the one method that hands out what it computes, and each kit's `Fail` the one
public protocol or interface that is not a visitor. An exception the kit no longer needs fails. Comments and string
literals are blanked before any rule reads a source.

| Rule | Checks | Reads |
| --- | --- | --- |
| `swift-discovery` | every folder, manifest name or import named like a Domain or Adapt target belongs to a declared target, and a target named `*Domain`, `*Adapt` or `*DomainTests` is `Persona<Ctx>Domain`, `Persona<Ctx>Adapt` or `Persona<Ctx>DomainTests` | manifests, `apple/` |
| `swift-manifest` | a Domain target depends only on `PersonaDomainKit`, and it has the core settings | `Package.swift` |
| `swift-context` | a Domain target neither depends on nor imports another `*Domain` target, and an `*Adapt` target another context's `*Adapt` target | `Package.swift`, sources |
| `swift-testable` | `scripts/ci/apple.sh` tests the domain packages black-box and writes their symbol graphs; each such package has a `Persona<Ctx>DomainTests` target, and each Domain target its graph | manifests, `apple.sh`, graphs |
| `swift-import` | a Domain target imports only `PersonaDomainKit`, and never `@testable` | sources |
| `swift-banned-call` | no `print`, `debugPrint`, `dump`, `fatalError`, `preconditionFailure`, `.random(`, `.randomElement(`, `.shuffled(`, `.shuffle(`, `SystemRandomNumberGenerator`, `Mirror(` or clock types | sources |
| `swift-state` | no class or actor, no stored `var` outside a function body, no global, no `nonisolated(unsafe)`, `@unchecked` or `Unsafe…` API | sources |
| `swift-throws` | no `throws`, `rethrows`, `throw` or `Error` | sources |
| `swift-conformance` | no `Codable`, `Encodable`, `Decodable`, description, `RawRepresentable`, `CustomReflectable` or `CodingKey` | sources |
| `swift-public-enum` | no public enum, an enum in a `public extension` included | sources, graphs |
| `swift-mutating` | `mutating func` only as a protocol's requirement | sources |
| `swift-discardable` | no `@discardableResult` | sources |
| `swift-extensible` | no public protocol but a `*Visitor` | sources |
| `swift-visitor-name` | every requirement of a `*Visitor` protocol is a function named `visit…` | sources |
| `swift-boundary` | `@_spi(Boundary)` marks only an instance's `public var wire` (and, in the kit, an `init`); `@_spi(Clock)` only an `init` of the kit; no public static or free function or property is named `wire`, marked or not | sources |
| `swift-stored-public` | no stored public property and no public setter, `public static let` values of the declaring type aside | sources, graphs |
| `swift-primitive-field` | beside another stored property, no stored property (whatever its access) is a primitive or leaves its type unwritten, and an enum case with more than one value holds no primitive | sources |
| `swift-alias` | no type alias, whatever its access, so no primitive goes under another name | sources |
| `swift-primitive-api` | no `String`, `Character`, `Bool`, number, `Date`, `UUID`, `Data` or `URL` (or a collection of them) in the public API, but a static `parse`'s parameters, a computed `Bool` property and a `Bool` result | graphs |
| `swift-accessor` | every public method, subscript and property, whatever its parameters, and every public type method without parameters, answers with nothing, a `Bool`, `Self` or an `Outcome` of it (not optional); `id` returns a type the target declares named `<Name>ID`; a `…Step` type's method returns the next `…Step` or `…Builder`, and a `…Builder`'s `build()` an `Outcome` of a type the target declares. No public function, static, free or a member (an operator included), and no computed property, has a body that only returns a parameter's or `self`'s field (`{ entry.wakes }`), whatever its name and whatever it returns, but an instance's `id` of the target's own `<Name>ID` type and its `@_spi(Boundary)` `wire`; a `Bool` read from a member that is not a stored property is a predicate asking another value | sources, graphs |
| `swift-callback` | no function type in a public signature or property | graphs |
| `swift-generic` | no generic public type, function or associated type | graphs |
| `swift-public-evolve` | no public `evolve` or `apply` | graphs |
| `swift-factory` | no public `init`; four parameters at most; a static method that returns its type (or an `Outcome` of it, optional or not) is `parse`, `new`, `restore`, `newBuilder` or `restoreBuilder`, or, on a closed set (a struct whose one stored property is a private enum it declares), is named for a case and not `make…`, `from…`, `of…` and the like; none returns an optional; `parse` and `new` return the type or an `Outcome` of it (a `…Builder`'s `new` may return its first stage), `restore` an `Outcome` of it, and `newBuilder` and `restoreBuilder` a `…Step` or `…Builder` the target declares | sources, graphs |
| `swift-spi-import` | `@_spi(Boundary) import` only in `*Adapt` targets, `@_spi(Clock) import` only in `PersonaDomainKitAdapt` | `apple/` |
| `swift-visitor-impl` | a domain visitor is implemented only in `*Adapt` targets and domain tests | `apple/` |
| `swift-app-discard` | the app and the adapters keep every domain result: in a file that imports a Domain target or the kit, no `_ =` whose expression drops a domain call's result, and no unused-result warning on a line that calls one; a call on a type the domain does not declare (`Draft.parse(raw)`) is not one, and a warning in a file outside the repository's `apple/` is not read, while one the log places in no file counts by its name | `apple/Persona`, `apple/Shared`, `*Adapt` targets, build log |
| `kotlin-discovery` | every folder or source in a domain or adapt package belongs to an included module | `settings.gradle.kts`, `android/` |
| `kotlin-build-flags` | the module's `persona.jvm.library`, `explicitApi()`, `allWarningsAsErrors` and `-Xreturn-value-checker=full`; the Android-wide unused-result errors | build files, `android/build-logic` |
| `kotlin-module` | a domain module applies no other plugin and depends only on the kit | build files |
| `kotlin-context` | a domain module neither depends on nor imports (or names in full) another context's domain module, and an `.adapt` package imports no other context's `.adapt` package | build files, sources, `android/` |
| `kotlin-var` | no `var` | sources |
| `kotlin-state` | no `Mutable…` type, mutable collection or array (`mutableListOf`, `HashMap`, `arrayOf`, `toMutableList` and the like), package-level property but a `const val`, package-level object, or object holding a property | sources |
| `kotlin-ctor-property` | a public class's constructor properties are `private` or `internal` | sources |
| `kotlin-primitive-field` | beside another field, no primary-constructor parameter or stored body property (whatever its visibility) is a primitive or leaves its type unwritten | sources |
| `kotlin-alias` | no type alias, whatever its visibility, so no primitive goes under another name | sources |
| `kotlin-public-constructor` | a public class has no public constructor, its default one included | sources |
| `kotlin-data-class` | no `data class` | sources |
| `kotlin-value-class` | no `value class` or `inline class` | sources |
| `kotlin-public-sealed` | no public sealed type, enum class or data object | sources |
| `kotlin-extensible` | no public interface but a `*Visitor`, and no public abstract or open class | sources |
| `kotlin-visitor-name` | every member of a `*Visitor` interface is a function named `visit…` | sources |
| `kotlin-primitive-api` | primitives in the public API only as a computed `Boolean`, a `Boolean` result or companion `parse`'s parameters | sources |
| `kotlin-accessor` | a public `val` is a computed `Boolean` or a companion value of its class; every public method (an extension included), whatever its parameters, and every public function without parameters returns `Boolean`, `Unit`, its class or its `Outcome` (not nullable); `id()` returns a class the module declares named `<Name>Id`; a `…Step` class's method returns the next `…Step` or `…Builder`, and a `…Builder`'s `build()` an `Outcome` of a class the module declares. No public function, companion, top-level or a member, and no computed `Boolean`, has a body that only returns a parameter's or `this`'s field (`= entry.wakes`), whatever its name and whatever it returns, but a member `id()` of the module's own `<Name>Id` class and the `@DomainBoundary` `wire()`; a `Boolean` read from a member that is not a stored property is a predicate asking another value | sources |
| `kotlin-callback` | no function type in a public signature or property | sources |
| `kotlin-generic` | no type parameter on a public class, interface or function | sources |
| `kotlin-boundary` | `@DomainBoundary` marks only a member `fun wire()` (and, in the kit, a companion function); `@ClockRead` only a companion function of the kit; no public companion or top-level function is named `wire`, marked or not; a marked member is left to this rule as Swift's `@_spi` members are left out of the graph | sources |
| `kotlin-import` | imports, and full names under `persona.`, only from the kit (not its `adapt` package) and the module's own package; no full name from `java.`, `javax.`, `kotlinx.`, `android.`, `androidx.`, `kotlin.random` and the like | sources |
| `kotlin-banned-call` | no `Instant.now`, `System.`, `UUID.randomUUID`, `Random`, `.random()`, `.shuffled()`, `println`, `synchronized`, `lazy`, `@Volatile`, `suspend` and the like | sources |
| `kotlin-serializable` | no `@Serializable`, `@SerialName`, `Parcelable` or `Serializable` | sources |
| `kotlin-ignorable` | no `@IgnorableReturnValue` | sources |
| `kotlin-optin` | `OptIn(DomainBoundary` only in `.adapt`; `ClockRead` only in `persona.core.domainkit.adapt`; neither through a build file | `android/` |
| `kotlin-throw` | `throw` only as `throw Defect(`; no `!!`, `error()`, `require()`, `check()` or `TODO()` | sources |
| `kotlin-public-evolve` | no public `evolve` or `apply` | sources |
| `kotlin-visitor-impl` | a domain visitor is implemented only in `.adapt` and tests | `android/` |
| `kotlin-app-discard` | the app and the adapters keep every domain result: in a file that imports a domain module or the kit, or names one in full, no `val _ =` whose expression drops a domain call's result; a call on a type the domain does not declare (`Uri.parse(raw)`) is not one | `android/` outside the domain modules and tests |
| `kotlin-factory` | four parameters at most; a companion function that returns its class (or an `Outcome` of it, nullable or not) is `parse`, `new`, `restore`, `newBuilder` or `restoreBuilder`, or, on a closed set (a class whose one field, which its private constructor takes, is a private enum class or internal sealed type it declares), is named for a case and not `from…`, `make…`, `of…` and the like; none returns a nullable type; `parse` and `new` return the class or an `Outcome` of it (a `…Builder`'s `new` may return its first stage), `restore` an `Outcome` of it, and `newBuilder` and `restoreBuilder` a `…Step` or `…Builder` the module declares | sources |

**What the guard does not read.** These rules hold on the clients too, and nothing checks them yet:

- What an adapter hands out (`swift-*` and `kotlin-*` read the public API of Domain targets, domain modules and the
  kits, not of `*Adapt` targets or `.adapt` packages): the planted `ItemWire`, a public record of public primitive
  `var`s, passes.
- Collections in public signatures: `[Item]` or `List<Item>` pass anywhere, not only as `new` and `restore` inputs, and
  so does a parameter of a platform interface such as `Sequence` or `Comparable`.
- Order that is not the code's own: Swift iterates a `Dictionary` or `Set` in an order that changes from one process to
  the next, and a core may depend on it.
- A domain result dropped in a file that imports no Domain target, domain module or kit (and, in Kotlin, names none in
  full): `_ =`, `val _ =` and the build log's warnings are read only in the files that do, so code handed a domain
  value from elsewhere that drops what its call returns passes.
- A domain module dropping a result of its own (`_ =`, `val _ =` inside a Domain target or domain module).
- Kotlin domain tests that read more than the module's public API.
- A field handed out inside a larger expression: only a body that is nothing but the read (`{ entry.wakes }`,
  `= entry.wakes`, `return entry.wakes`) fails, so `= if (late) entry.wakes else entry.since` passes.
- Kotlin's `hashCode()`, and the default `toString()` that prints it in hex: a value whose `hashCode()` is its field's
  (the planted `Instant`) hands out a number made from its state, which for a small `Long` is the number itself.
- Reading a value's memory or private fields on purpose from outside, through JVM reflection or Swift's
  `withUnsafeBytes(of:)`: the guard reads the domain modules and the uses of them named above, not every caller.

**Compliant twins.** `scripts/test/fixtures/client_domain/planted` is a tree laid out like the repository: a kit, a
compliant context (`PersonaPlanted`, `:core:planted`) that breaks no rule, and a broken one (`PersonaBroken`,
`:core:broken`, and the app files beside them) that breaks each rule once; `expected.txt` lists every finding, and
`RuleTests` holds the scan to exactly that list. Its symbol graphs were written by the Swift compiler
(`python3 -B scripts/test/test_client_domain_modules.py --planted-graphs` rewrites them after a planted Swift change),
and `missed/` is a tree whose only domain modules discovery cannot read. Each example here is copied from a compliant
twin there, and `RuleTests` checks both; the web's comes from its own rules until it has a twin. A closed set on
each platform:

```swift
public struct Urgency: Hashable, Sendable {
    private enum Case: Hashable, Sendable { case routine, urgent }
    private let urgency: Case
    private init(_ urgency: Case) { self.urgency = urgency }

    public static let routine = Urgency(.routine)
    public static let urgent = Urgency(.urgent)

    /// Whether it may interrupt the owner's quiet hours.
    public var breaksQuiet: Bool { urgency == .urgent }
}
```

```kotlin
public class Urgency private constructor(private val urgency: Case) {
    private enum class Case { ROUTINE, URGENT }

    /** Whether it may interrupt the owner's quiet hours. */
    public val breaksQuiet: Boolean get() = urgency == Case.URGENT

    public companion object {
        public val routine: Urgency = Urgency(Case.ROUTINE)
        public val urgent: Urgency = Urgency(Case.URGENT)
    }
}
```

```ts
export class Urgency {
  readonly #urgency: "routine" | "urgent";
  private constructor(urgency: "routine" | "urgent") { this.#urgency = urgency; }
  static readonly routine = new Urgency("routine");
  static readonly urgent = new Urgency("urgent");
  breaksQuiet(): boolean { return this.#urgency === "urgent"; }
}
```

## Registering a domain's entries

Nearly every feature used to add a line to one of a few central lists: the route calls in the assistant's `New`,
`toolNames` and the cases of `runTool`, the loops `Service.Run` starts, `proto.Features`, `assistantwire.Routes`,
`extwire.RouteScopes`, the switch in `Node.handle` and `server/internal/prompts/assistant.go`. Those lines are where most
of the server's merge conflicts come from (#7891). A domain adds its entries from its own files instead, and every kind
of entry goes through the same design. The central lists keep the entries they have, and take no new name (below).

### One registry per Service

- **The registry**: package `seam`, under `server/internal/assistant/kernel`, holds one registry per assistant
  `Service`, with a slot for each kind of entry. Routes (installed through `Service.handle`), bus methods and the
  hub's events, the answers to tools, a module's loops, the hooks for a settled turn, a kept hello, a new connection
  and the service's stop, and snapshot parts are there; listing a tool (each placed after a named anchor tool) and the
  package-level front doors come with the steps below. `Kernel.Bus` is where any domain adds a new bus method, not only the
  Inbox.
  Package `kernel` itself hosts the built-in feature modules (`docs/architecture/core-and-modules.md`), which a build
  may leave out and the owner may switch off; the modules registered here are part of Persona Core.
- **Two ways in, one registry**:
  - A module in a subpackage is registered from `New`, where its central line was, and takes its own dependencies,
    typed port interfaces, through its own constructor. For example, `saved/module.go` builds `saved.Host` from
    the ports `saved.NewModule` was given and the `Kernel`'s services ("Validated and sealed" below).
  - A domain inside package `assistant` calls a package-level front door from an `init()` in its own file, and its
    names are values, validated where they are made: `registerRoutes(seam.NewModuleName("x"), (*Service).xRoutes)`,
    `registerTools(after, …)` or `registerLoop(seam.NewLoopName("x"), (*Service).xLoop)`. `New` adds them to the same
    registry before the modules register.
- **One of each**: there is one route table and one list of loops, and tool placement is computed once, at the end of
  `New`. Each registration value raises a defect where it is made, and `New` keeps one duplicate check across the
  tables. Route order means nothing (`TestRoutesAreTheWireOnes` sorts, and `http.ServeMux` ignores it). The tools keep
  the order `server/internal/hub/testdata/prompts/mcp_tools/assistant.index.golden` pins.
- **A seam with one catch site**: package `seam` is declared `//persona:layer application seam` and follows "Domain
  model" ("Typed seams"), and the route handlers registered through it run under the listed catch site
  `server/internal/assistant/kernel/seam/dispatch.go`.
- **When each part lands**:
  1. the registry, with `saved` (S1, #15182);
  2. the Inbox's routes, bus methods, hooks and snapshot part (S4, #15418), as the module "inbox"
     (`server/internal/assistant/inbox_module.go`);
  3. the knowledge base's bus methods, events, loops and hello and stop hooks (#22702), as the module "knowledge"
     (`server/internal/assistant/knowledge/module.go`), with the raw bus method and the event, hello and stop slots.
     Its loops take the `Loop` slot #16163 designed, `server/internal/assistant/kernel/seam/loops.go` as draft
     #16183 wrote it;
  4. `registerRoutes` and `registerLoop` in `server/internal/assistant/seam_slots.go` (#16163, #7891);
  5. `registerTools`, with or just before the Inbox's tools (S5).

  Until a slot exists, its entries go where they went before. The route calls already in `New`, and the tools and
  loops already listed, stay where they are.

How each registration is checked, and when the registry closes, is in "Validated and sealed" below.

### Validated and sealed

The registry is made from typed ports and takes names as values, so a registration mistake is a programmer error, a
defect (`server/internal/domainkit/defect`), raised at the line that made it while `New` runs; every test that builds a
`Service` runs `New`, so the first such test fails at that line. In `New`, with the ports package `assistant`
implements in `server/internal/assistant/seam_ports.go`:

```go
reg := s.newRegistry() // the typed seam the modules register through (seam_ports.go)
defer reg.Seal()       // New returns it sealed: registering later is a defect
reg.Register(saved.NewModule(func() saved.PromptStore { return s.store() }, assembly.SavedRevisions(s.store),
    func() seam.Broadcaster { return s.currentHub() }).WithOriginals(s.call))
```

A module names itself and registers through the `Kernel` it is handed (`server/internal/assistant/saved/module.go`):

```go
// Name is saved's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("saved") }
```

- **Typed ports.** `seam.NewRegistry(routes RouteTable, access Access, bodies BodyErrors, defects Defects)`:
  `RouteTable.Install` serves a route through `Service.handle`, `Access.Full` says whether a request may do
  everything, `BodyErrors.Write` answers a body that could not be read (413 or 400), and `Defects.Report` hears of a
  defect a route raised. A nil port is a defect.
- **Names are values.** `seam.NewModuleName` refuses an empty name and a character outside `[a-z0-9-]`, and
  `Registry.Register` a name another module took. `seam.NewRoute(pattern, serve)` refuses a pattern in neither
  `assistantwire.Routes` nor `assistantwire.InboxRoutes` and a nil handler, and `Kernel.Route` a pattern already
  registered. Only their constructors make a `ModuleName` or a `Route`: a zero one is a defect wherever it is used.
- **Domain entries.** `registerRoutes` and `registerLoop` reject zero names, duplicate names within each kind and nil
  functions during `init`. Before other modules register, `New` binds each route group through `routesThrough` under its
  own module name and any loops under `assistant-loops`. The registry checks for collisions across modules.
- **The Kernel.** Only `Registry.Register` makes one, for the module it registers, and any method of a zero `Kernel`
  is a defect. It offers shared services (`Route`, `Full`, `BodyError` and `Publish`) and the slots that replace
  central lines (`Bus`, `Event`, `Tool`, `Loop`, `TurnSettled`, `Connected`, `Helloed`, `Stopped` and `Snapshot` below).
  The kernel exposes no store, untyped event or domain method. A module receives typed ports through its constructor
  from `New`, without `any`, a map of dependencies or runtime assertions to recover them ("Domain model", "Typed seams").
- **Publishing to apps.** During registration, `Kernel.WithBroadcaster` binds the current hub provider to the module's
  copy of the kernel. `Kernel.Publish(ctx, assistantwire.Event)` marshals a contract struct and sends it through
  `Hub.Broadcast`. Saved uses one struct per event kind. `TestSavedEventGoldens` pins the exact JSON sent by all three
  routes, including the order of the saved search revision and type (#15222).
- **Saved storage.** Prompts use `saved.PromptStore`. Searches and stars require `saved.RevisionedSettings` for
  atomic updates. The production database must implement both. At the composition boundary, `assembly.SavedRevisions`
  checks for revision support on each lookup so a replacement store can still serve prompts alone. Each provider
  returns nil when its store is unavailable.
- **Bus methods.** `seam.NewBusMethod[P, R](name, fn)` refuses an empty name, one that is not lower-case words joined
  by dots (`inbox.repo_mutes`), a name no domain lists as a module's, and a nil `fn`; `Kernel.Bus` refuses a name
  another module registered. A domain lists its modules' methods from an init() in its own wire file,
  `func init() { addModuleMethods(…) }` (`server/internal/assistantwire/module_methods.go`; the Inbox's are in
  `server/internal/assistantwire/inbox_bus.go`, the knowledge base's in `server/internal/assistantwire/kb.go`), so a
  module cannot take a name the central dispatch answers.
  `BusHub.request` asks `Registry.Answer` after its own cases, where the Inbox's switch was, and before the extension
  manager and the devices: the params are decoded into `P` once (a field `P` lacks is ignored), a body that does not
  decode is answered `invalid_params` as the switch answered it, and the reply is encoded as the bus encodes answers.
  `P` and `R` are contract types (`typed-seam-contract` in `TestDomainTyped` checks every instantiation, inferred type
  arguments included). `seam.NewRawBusMethod[R](name, fn)`, or `NewTypedRawBusMethod` bound to a descriptor, takes
  the same names and hands `fn` the params as they came, for a module whose calls decode the way an entry of its own
  decodes them: the knowledge base's kb.* calls share `DecodeParams` with the apps' and MCP's entry, which refuses an
  unknown field, more than 1 MiB and more than one object, and `NewBusMethod`'s decoder would loosen that; `fn`
  answers what it refuses itself. archguard's `TestModuleBusMethodsAreNoCentralCase` keeps the list off the central
  dispatch: it reads the cases of `BusHub.request`, of each function in package assistant it hands the method name
  to, of the components' functions it hands the name to (the rulebooks' `Request`, the models' `ModelsRequest`), and
  of the extension manager's and the devices' `Request`, and fails on a listed name among them or on a case
  whose name is not a string literal or constant. `TestTheCentralSwitchLeavesTheKernelsBusMethods`
  (`server/internal/assistant/inbox_module_test.go`) sends each listed name through `BusHub.request` with a kernel
  that has no module.
- **Events.** `seam.NewBusEvent(name, fn)` refuses an empty name, one that is not lower-case words joined by dots
  (`kb.kick`), a name no domain lists as a module's event and a nil `fn`; `Kernel.Event` refuses a name another module
  registered. A domain lists its modules' events beside their methods, `func init() { addModuleEvents(…) }`.
  `BusHub.event` asks `Registry.Event` in its default branch, after its own cases and `FleetEvent`, where the knowledge
  base's events were taken: `fn` decodes the params as they came (a `kb.kick` from an older hub carries none), and its
  error is logged with the event's name, as one of the central cases' is. archguard's
  `TestModuleBusEventsAreNoCentralCase` reads the cases of `BusHub.event` and of each function it hands the name to,
  and fails on a listed name among them.
- **Loops.** `seam.NewLoopName(name)` refuses what `seam.NewModuleName` does; `Kernel.Loop(name, run)` refuses a
  zero name, a name another loop took (whichever module registered it) and a nil `run`. `Service.Run` calls
  `Registry.StartLoops` once, after the loops it lists and before `s.schedule().ScheduleLoop(ctx)`, and each registered loop runs on a
  goroutine of its own until Run's context ends, with no recover around it, as the listed ones have none: the knowledge
  base's `knowledge-archive` and `knowledge-history` loops.
- **Tools.** `seam.NewTool(name, fn)` refuses an empty name, one that is not lower-case words of `[a-z0-9]` joined by
  single underscores (`owner_messages`), and a nil `fn`; `Kernel.Tool` refuses a name another module registered.
  `Service.runTool` asks `Registry.RunTool` after its own cases and before the feature modules' tools, so a call has
  passed every check `Service.tool` runs first (availability, visibility, guards, the caller in the context). Only
  the answer moves: the tool's description stays in `internal/prompts`, and package `assistant` still lists the tool
  itself, since the listing front door `registerTools` (step 5 above) does not exist. The first, owner_messages
  (`server/internal/assistant/owner_agent_words.go`, #22324), is in `toolNames`, which takes no new name since (the
  archguard central list `assistant_tool_names`). A newer one is listed per conversation, in the nodes' discovery
  (`sessionMCPTools`) and the hub's `ToolsFor`, which keeps it out of the default list, and its calls from the nodes
  are let through beside the other per-conversation tools in `mcpCallWithOrigin` (all in `fleet_tools.go` but
  `ToolsFor`, in `dispatch_guard.go`): home_terminal_read (`server/internal/assistant/hometerm`, #24424). The
  component holds its state in its registration's closure, so the `Service` keeps no field for it.
- **A package's own tools** (#44874). The schedule, the computers (`devicelist/machinetools`), the models, the saved
  repositories (`repository/catalogtools`) and the views each keep one table of their tools, name and answer, in the
  order the assistant lists them. The package's module registers the table, `assembly.RegisterTools` gives it the
  questions only the root answers, and `assembly.ToolNames` puts each package's names after a named central tool, so
  the list and the reserved names come from the same table. Such a tool is added with a line of that table and its
  file in `internal/prompts/mcp`; `views/tools_drill_test.go` runs that drill and
  `TestCentralFilesNameNoModuleTool` keeps the names out of `tools.go`. A registered tool still passes every check of
  `mcpCallWithOrigin`, `tool` and the start of `runTool`, in their order (`TestModuleToolsKeepTheirCheckOrder`).
- **Settled turn.** `Kernel.TurnSettled(func(ctx, agentref.Ref))`: `turnEnded` parses the session once with
  `agentrefadapt.FromWire` and, inside its `!meeting` branch, runs the hooks after the settle delay
  (`server/internal/assistant/seam_slots.go`). Ids that name no session run no hook and are logged as they came: that
  is the hub's bad input, not a defect. No hook takes `(machine, session string)`.
- **Handshake.** `Kernel.Connected(func(ctx))`: after each handshake with the hub, once the connection counts as up,
  on a goroutine of its own (`BusHub.onHello`). `Kernel.Helloed(func(ctx))` runs earlier, once the hello is kept and
  before the connection counts as up, on a goroutine of its own: the knowledge base files there the agents' turns that
  waited for the hub's kb settings.
- **Stop.** `Kernel.Stopped(func())`: as `BusHub.Serve` returns, after the connection's last calls; the knowledge base
  lets its data directory go for good there.
- **Snapshot part.** `Kernel.Snapshot(func(ctx, *assistantwire.Snapshot))`: where `Service.snapshot` filled the
  Inbox's part, before `snap.Work`, because `fleetTakeSnapshot` reads the parts back.
- **One hook of a kind per module.** A hook has no name of its own, so its module is its key: a second hook of a
  kind from one module, or a nil one, is a defect. Hooks run in registration order; route handlers run under the
  catch site below, and bus methods and hooks run where the lines they replaced ran.
- **Route functions written before the kernel.** `routesThrough(k, routes)` runs a module's existing route functions
  with each `Service.handle` in them registering through `k`, so the Inbox's `inboxRoutes` stays as it was; a new
  module calls `Kernel.Route` itself. archguard's `TestCentralFilesNameNoInboxCode` keeps the Inbox's names out of
  `bus.go` and `handler.go`, and in `service.go` to a shrink-only list.
- **Sealed.** `New` seals the registry before it returns. `Register`, any slot (`Route`, `Bus`, `Event`, `Tool`,
  `Loop`, `TurnSettled`, `Connected`, `Helloed`, `Stopped`, `Snapshot`) or `Seal` after that is a defect; `Full` and
  `BodyError` stay open, because requests use them, and so do the `Registry` methods that run the slots (`Answer`,
  `Event`, `RunTool`, `StartLoops`, `TurnSettled`, `Connected`, `Helloed`, `Stopped`, `Snapshot`).
- **One catch site.** Each route registered through the kernel is served under `defer defect.Catch(…)` in
  `server/internal/assistant/kernel/seam/dispatch.go`: a defect raised while serving is reported (the assistant logs it
  with its stack) and answered with 500 (`internal`), so that request fails alone and the manager goes on. Any other
  panic, `http.ErrAbortHandler` included, goes on to net/http unchanged. archguard's `TestCatchOnlyAtListedSites`
  keeps `defect.Catch` to the files in `server/internal/archguard/testdata/catch_sites.txt`, and
  `TestRecoverOnlyAtListedSites` keeps every production call of `recover()` to the files in
  `server/internal/archguard/testdata/recover_sites.txt` (rules `catch-site` and `recover-site`). Each line gives its
  reason; a file that is not listed fails, and so does a line whose file no longer does what it permits.
- **Its layer.** Package `seam` carries the `rules_test.go` hook, so it exports no field or variable and takes no
  `any` ("Domain model", "Typed seams"). Its parent, package `kernel`, the feature-module host, declares no layer yet
  (it is in `server/internal/archguard/testdata/domain_layers/undeclared.txt`): `LoadedModule`'s exported fields
  (`ID`, `Feature`), `New`'s `logf func(string, ...any)` and the `modapi.Host.Logf` it implements would break
  those rules.

### Lists that stay package variables

A wire list that is a plain variable in a contract package takes a domain's entries from an `init()` in that domain's
file. The append comes after the literal, which stays first and unchanged:

- **`assistantwire.Routes`**: `func init() { Routes = append(Routes, …) }` in `assistantwire/<domain>.go`. Many domain
  files do this, among them `agents.go`, `board.go` and `urgent_call.go`. Package `assistant` reads the list after they
  have run (`server/internal/assistant/hub.go`), and `TestRoutesAreTheWireOnes` keeps it equal to what the assistant
  serves.
- **`proto.Features`**: `func init() { Features = append(Features, FeatureX) }` in `proto/features_<domain>.go`, beside
  the flag's constant. Go runs the init()s after the literal is set, file by file in name order, so the hello and
  `/health` list the literal's flags, then each domain file's. `server/internal/proto/features_test.go` holds the
  package to that one form of append, and `scripts/test/test_doc_wire.py` reads the appends too.
- **`extwire.RouteScopes`**: `addRouteScopes(…)` from an `init()` in `extwire/<domain>_scopes.go`, which panics on a key
  that is already there, on a key that is no route pattern and on an empty scope, so a bad entry stops every program
  that imports `extwire` at start-up. `extwire/inbox_scopes.go` does this for the Inbox's routes (step S6 of the Inbox
  plan), and archguard's `TestCentralListsGainNoInboxEntry` keeps them there.
  `server/internal/hub/testdata/route_scopes.txt` stays one sorted golden, the permission list a reviewer reads.

The hub's bus handlers already work this way: `handleBus("notify.request", (*Hub).busNotifyRequest)` runs from an
`init()` beside the handler, and a method registered twice panics (`server/internal/hub/bus.go`). A domain's feature
flags and methods are documented in its domain's protocol doc: `docs/protocol/protocol.md`, or a doc split from it
(`scripts/test/test_doc_wire.py` finds a flag in either).

### The node's method table

For maintainers adding a node RPC, choose the binding by the method's authority. Each connection builds one
`node.Methods` table before serving. Both the standalone and resident commands supply the local probe bindings
in `server/internal/nodecmd/machine_probe.go`. The probe methods share one provider and its cache for that connection.

- Use `node.Bind(methods, proto.MethodMachinePorts, local.Ports)` for an ordinary method. The handler takes a
  context and its own request type and returns its own reply and an error. Existing domains on `Node` use the
  `nodeRPC` adapter to bind a receiver to the same table. An empty request leaves the parameter at its zero value.
  Extra fields are ignored and invalid input returns `bad <method> params`. Methods with their own wire rules can
  take `json.RawMessage`. They receive the original buffer so `secret.run` and `model.run` can clear it in place.
- Use `BindSession` for a protected operation such as `session.side_promote`. Only the session path in
  `Node.handleMethod` supplies its `Admission`, after route epoch fencing, alias and thread resolution, identity
  checks and route selection. Use `Admission.SessionID()` for the resolved target. Ordinary dispatch cannot call
  this handler. Session methods with specialized handling remain in the switch until migrated.
- `session.start` and `session.start.work` leave `Node.handleMethod` right after the shared decode. `prepareSessionStart`
  (`server/internal/node/start_op.go`) checks the visitor and reserved sessions, takes the route lease, resolves
  aliases, identity, route and owner, and fetches the launcher's key, in that order. `startSession` then starts it.
- The name lists in `server/internal/node/node_methods.go` also drive the registration guard and switch freeze.
  `session.*`, `terminal.*`, `assistant.send`, `assistant.answer_again`, `assistant.permissions.reset` and
  `codex.answer` are protected. Neither table accepts a delivery alias or a dedicated dispatcher's namespace.
  Missing handlers, empty names, duplicate names and wrong binding kinds fail at assembly.
- A2A sends carry their original parameters into the send path. A wake builds an automatic resume from the
  allowed fields only. Both continue after the same route fence. The outer reload slot stays occupied until
  `rpc.AfterReply` runs after the write, or until the handler returns for a direct call.
- `node.browsers.list` and `node.open_url` (`open_url_v1`, bound with `nodeRPC` in
  `server/internal/node/browser_bridge.go`) support cross-machine link routing. Discovery returns browser and
  profile metadata only; open validates the URL through `server/internal/netaddr/linkurl.go` and launches an argv
  array with no shell. Cloud metadata addresses are always refused; private/loopback addresses require the caller's
  explicit consent. Node-side open requires a successful DNS answer and repeats the lookup immediately before
  launch, failing closed on resolution error, an empty answer, a changed IP set or a new metadata/private answer.
  The native OS browser still performs its own TLS resolution; because TLS SNI and the HTTP Origin cannot be
  rewritten to an IP literal, this path cannot bind the connection to the validated address. Full network-layer
  connection binding is the responsibility of the in-app remote browser (PR2).
  The hub answers `node_outdated` for a node that does not announce the capability.
- The in-app remote browser (cross-machine link routing PR2) extends the existing preview routes instead of adding
  routes: `previeworigin` validates a `url` + `allow_private_network` request with `internal/netaddr`, gates it on
  the node's `preview_url_v1` capability, audits only scheme/host/port through the machine audit store, and relays
  `preview.open` with the URL mode parameters. On the node, `node/preview/local` runs separate Persona-managed
  browser Hosts and profiles (`persona/remote-browser/strict` and `persona/remote-browser/private-allowed`, each
  0700 with parent/child symlink and owner checks, no downloads, own idle timeout and tab ceiling) behind a
  loopback policy proxy with a random per-instance Basic credential (never on the Chromium command line; answered
  over CDP only for `Proxy` auth challenges) whose dialer re-checks the resolved IP before connect, plus CDP
  navigation/popup checks; the dev-server preview path and its profile are unchanged. The web rule engine and
  governed picker add the optional `open_mode: in_app` on `open_machine` rules (decision kind `app`) gated on
  the machine list's optional `preview_url` field; URL previews require the own registered full-device credential,
  and policy or outdated-node refusals to WebSocket upgrades arrive as one structured error frame.

### Resident session execution

People sending or stopping a message should be able to reconnect without sending it twice. For maintainers
adding a runtime adapter, the unit of ordering is the resolved session. Four lifetimes matter here.

- The resident process owns the execution directory, delivery receipts and detached runner inventory.
- A logical connection holds a generation of `sessionexec.ConnectionRef`. Transport recovery keeps that
  generation. Full replacement invalidates outstanding admissions. A late release can only retire its own binding.
- A session owns its input order, route lease and segment state. `sessionexec/assistant` also tracks the
  provisional process key used before the runtime assigns a public thread ID.
- Each operation takes a place in that order with its own context. Release state locks before waiting for startup,
  probing a runtime or writing to it. Recheck the admission after waiting and before committing a side effect.
  A definite refusal allows a retry. An uncertain write retains its receipt until the echo check permits a retry.

During an update, `sessionhost/handover` writes the next generation with the applied output cursor and the last
written input sequence. If publication fails, reclaim detached runners. The old owner still stops readers that
never detached. The adapter supplies the runtime-specific snapshot and restore operations.

### Prompts

A new prompt's types and `Render` function go in a file of their own, `prompts/assistant_<topic>.go`, as
`assistant_answer_again.go` has them. Templates and goldens do not change (`docs/assistant/prompts.md`). The topics
already in `prompts/assistant.go` move out one file at a time, and only while no open PR edits them.

### Frozen central lists

A central list with a seam takes no new name. `server/internal/archguard/central_lists_test.go` checks this.

- **The names**: each frozen list has a row in `centralLists`, and its names are in
  `server/internal/archguard/testdata/central_lists/<id>.txt`. The file holds the names the list had when its freeze
  landed, then the names the PRs open that day were adding, each with its PRs.
- **The check**: a new name fails. The message gives the file and line, where the entry goes instead, and this section.
  A listed name that has left the list is a notice, and its line can go. Editing an existing entry is fine, because the
  freeze is on names, not lines. These files hold names, never counts (they are not count ratchets,
  `docs/operations/testing.md` "Count ratchets").
- **Frozen today**:
  - the labels of `Node.handleMethod` for the methods the node's method table may hold, by their source text
    (`"node.info"`, `proto.MethodMachineToolchain`), and the prefixes it routes on as `prefix "plugin.node."`;
  - the `assistantwire.Routes` literal, by each entry's source text (`"GET /api/v1/todos"`, `"GET " + StarredImportPath`);
  - the top-level declarations of `prompts/assistant.go`, a method as `Type.Method`;
  - the `proto.Features` literal, by each entry's source text (`"locale"`, `FeatureTodoSendState`);
  - the keys of the `extwire.RouteScopes` literal in `extwire/scopes.go`, by their source text (`"GET /api/v1/kb/{kind}"`);
  - direct top-level `s.X(…)` calls in the assistant's `New` in `service.go`, by method name (`s.archiveRoutes`), with new route groups going through `registerRoutes`;
  - `go` statements in `Service.Run` in `service_run.go`, including conditional starts, by callee (`s.a2aLoop`), with new loops going through `registerLoop`;
  - the `toolNames` literal in `internal/assistant/tools.go`, by each entry's source text (`"kb_search"`, the bare `source.ToolName`), the `assistant_tool_names` row (#13401): the literal takes no new name, and a new assistant tool goes to its module's `mcp_tools` (served with `modapi.Host.AddMCPTool`, or listed through the module's provider seam as `knowledgeuihost.Tools` does for the existing `kb_history_*` tools) or to an extension's `contributes.mcp_tools` (`docs/architecture/core-and-modules.md` "Slots").

  Each later seam's PR adds its own list's row. That PR shows a planted entry failing and a registered one passing.
- **Pending names**: `python3 scripts/test/name_freezes.py pending` lists the names that open PRs add, read from their
  heads. A draft whose head commit is more than 14 days old does not count. The script asks the archguard test for the
  names (`-central-list-names`), so they are in the form the freeze compares.
- **Writing the list**: on the day a row lands, `pending --write --only <the row's id>` rewrites the list's file, after
  `origin/main` is merged in; without `--only` the run also prunes every central list `main` has, and leaves out the
  domain lists (`undeclared.txt` and the baseline, "Domain model") once `main` has them. Once the list is on `main`,
  `--write` only prunes it: it keeps the listed names `main` still has, a pending one whose PR merged among them, and
  drops the names that have left and the pending ones whose PRs closed. It adds no name: one that `main` has and the
  list lacks is reported as an error, and the freeze keeps failing on it. So it is not how a later PR gets a name on a
  list.
- **The mock hub too**: `scripts/mock/mock_hub_switches.py` uses the same module for the mock hub's switch freeze
  (`docs/operations/testing.md` "Mock hub domains").

## The assistant root package

Package `assistant`, `server/internal/assistant` without its subpackages, held 1,055 source files and 1,941 test
files in December 2026: 0.41M source lines and 0.66M test lines, up from about 38,000 lines in early November, mostly
through new files. Go compiles a package's tests as one binary, so every change there, and every `go test -run` of a
single test, compiles all 1.07M lines: about a minute and 17 GiB of memory each time on a 32-core Linux machine,
half of it single-threaded, and a few Agent lanes on one machine run out of memory. The way out is components with
packages of their own (#22545); meanwhile the root package only shrinks. The namespace and ownership decision for that
shrink — `internal/assistant` as the Manager control-plane business tree, the L0 membership test, the call-closure
freezes and the rolling-upgrade gates — is recorded in
[Control-plane evolution](../architecture/control-plane-evolution.md) (#34788).

**The root implementing a component's `Host` is a transitional pattern** (#42495). The entries below describe it because
that is how packages left the root, but it is not the target: a `Host` method through which a component asks the root for
a business decision moves to the owner of that decision, and the root is left with construction, registration, start and
stop ([Control-plane evolution](../architecture/control-plane-evolution.md), "Domain-convergence guardrails").

- **The platform base** (`server/internal/assistant/platform`, #22547) is what every component reaches the assistant
  through: `platform.Base`, sixteen methods a component needs of the assistant as a whole (the store, the request's
  language and the user's time zone, the hub's hello, a device or app call, the sessions and devices, publishing an
  event, a push, the run context, logging, the web base), and `platform.Store`, the store interface the root once
  declared itself. The root's `platform_host.go` forwards each one from `*Service`, so a component's `Host` interface
  embeds `platform.Base` and declares only what it needs of the *other parts* on top of it. The root's adapter for a
  component's `Host` (`knowledgeHost` in `knowledge_wire.go`) holds the `*Service` in a field `s` and as its
  `platform.Base`, and its other methods call `h.s`. It does not embed `*Service`, which would make the compiler write
  it a wrapper for each of the Service's thousands of methods: about 13,700 symbols per adapter (#23973).
  `borrowHost` (`conversations.go`), the `spaceborrow` host for a private space's one-time read-only borrow (#29609),
  holds it in `s` too and forwards `Call` and `Lang`, which its `Host` declares rather than embedding `platform.Base`.
  The platform's testkit, `platform/platformtest`, is `MemStore` and `FakeBase` (with the calls, events, pushes and
  log lines it recorded), so a component's tests need no fake of the root package. The root keeps
  `type Store = platform.Store` in `aliases_platform.go`, whose alias list only shrinks: nothing new goes there, and a
  type a component needs is named from its own package.
- **The ports** (`server/internal/assistant/ports`, #7891) are what the assistant takes from the parts around it,
  interfaces the root once declared itself: `Hub` (the hub's bus, which `BusHub` implements), `Devices` (the manager's
  own connections to the computers, `internal/devices`) and the store's logical conversations
  (`LogicalConversationStore` and `LogicalSwitchStore`, which `internal/db` implements). The root names them through
  aliases where it declared them (`hub.go`, `devices.go`, `logical_devices.go`), so its code and its tests read as
  before; a component that needs one names it from `ports`, so no root type is in its `Host`, and an alias goes once no
  root file names it. They are not ports in the platform's sense: the platform's are what the assistant gives its
  components, and the root's `*Service` implements them.
- **The first component** is `assistant/knowledge` (#22547): the knowledge base, 27 files moved out of the root with
  the codemod `server/scripts/assistant_extract` (a `report`, `host` and `rewrite` mode over `go/types`; its doc
  comment says how to replay a move). The root builds it with `knowledge.New(host, options)` (`newKnowledge` in
  `knowledge_wire.go`, its `Host` in the root, one line per method), and it registers its routes, the hub's kb.* calls
  and events, its loops and its hello and stop hooks through the kernel as `knowledge.Module`
  (`server/internal/assistant/kernel/seam`, #22702): `New`'s `reg.Register(knowledge.NewModule(…))` is the only
  central line for those. The root's features still call the component directly, as the port it is (`Get`, `Dir`,
  `Writable`; `AgentTurn` for an agent's turn the manager saw end itself; `Wake`), and archguard's
  `TestCentralLinesNameNoKnowledgeCode` keeps it out of `bus.go` and `Service.Run`. What it still takes through its
  `Host` that the kernel could carry, and why, is in its `module.go`.
  A component's test hooks, the entry points only the root's integration tests still use, live in one `hooks.go` and
  only shrink: `TestComponentTestHooksOnlyShrink` holds their number and
  `TestComponentTestHooksAreNotCalledInProduction` keeps production code off them. The few whose names production
  code also uses for other things (`http.Request`, `Registry.Event`), entry points it called until the kernel took
  their calls over, are listed by name in archguard's `componentTestEntries` instead, and
  `TestComponentTestEntriesOnlyShrink` and `TestComponentTestEntriesAreNotCalledInProduction` hold them the same way:
  the knowledge base's `Request`, `Event`, `RPCRequest` and `End` (#22702), which go once the root's tests ask the
  kernel (`Registry.Answer`, `Event`, `Stopped`) or move into the component.
- **The models component** is `assistant/models` (#23574): the model configuration and profiles, the launchers and
  their health, fit and repair, the execution channels and declarations, key rotation and the launch catalog, moved
  with the same codemod (`server/scripts/assistant_extract/models.map` has the replay command). Its state (the model
  configuration, the launcher and purpose health books, the model picks, the execution channels) is the component's;
  the root reaches it through `s.models()` (constructed in `agents_start.go`; `kernel/assembly/models.go` supplies its
  `Host` over narrow function ports), which makes it for a `Service` a test builds as a literal too. It still registers
  its routes itself through `Host.Handle`, as they were before the move.
  The start routes joined it later (#7891): the Agent presets a computer can start
  (`GET /api/v1/assistant/worker-presets`, `server/internal/assistant/models/start_preset_routes.go`), and a
  launcher's start options (`server/internal/assistant/models/session_start_options.go`); the root's `New` registers
  both through `s.models()`. So did the Agent presets Agents read before they start one
  (`server/internal/assistant/models/agent_presets.go`): `dispatch_read`'s overview and `a2a_sessions`' computers,
  read through `MachinePresets`, and where an `a2a_send` launch's card says it goes. `dispatch.go` calls `PresetsOn`
  and `models.WritePresets` directly, `a2a_tools.go` keeps the `a2aComputer` alias the root's fixtures name, and the
  root passes `a2a_sessions` its own check of which computers Agent-to-Agent may reach.
  The root's integration tests of these clusters stay in the root while they need the root's own code or state; the
  hooks they seed and read its state through, and the two rediscovery waits the root's `TestMain` shortens, are its
  `hooks.go`. The 147 tests of those clusters that need no root production code are internal tests of the component,
  so a change to it runs them without compiling the root package; the key rotation's take their own database
  (`dbtest`) in the component's own `TestMain`. A root test that built a `Service` only to reach the component through
  `s.models()` moves there too and runs on `serviceHost` (`server/internal/assistant/models/service_host_test.go`), a
  `Host` that answers as that `Service` does and keeps the root fake hub's fields; its helpers are copies of the root's.
- **The views component** is `assistant/views` (#23800): the conversation cards (the view tools, their stored cards
  and the feed snapshot's memo, the card actions and their delivery, the inline views a reply carries), the pages
  (Dashboards: the page tool, their drawing, events, taps, alerts, Overview cards, history and refresh) and the
  timeline's highlights and importance judge, moved with the same codemod
  (`server/scripts/assistant_extract/views.map` has the replay command). Its state (the pages' events, taps and
  refreshes, the card notifications and memo, the card actions waiting for their conversation, the inline views'
  books, the importance judge's workers) is the component's; the root reaches it through `s.viewsComp()`
  (`bus.go` constructs it from `kernel/assembly/views.go`, whose Host adapter is the only one; `Service.views` is the
  managed rulebooks' copies). The pages' routines, which are the schedule's, are `assistant/pageroutine` (below). The
  root answers what the views ask of its settings, fleet, task plans and conversation history through typed function
  ports in `kernel/assembly/views.go`, so the views name none of the root's types; the surviving root helpers live
  beside their settings, fleet, plan and history work in `settings_tool.go`, `fleet_snapshot.go`, `plan_owner_step.go`
  and `logical_calls.go`. Two neighbours in the
  `cards_views` test shard are not views and stay in the root too: the approval cards' routing (`card_*.go`, who answers
  an agent's permission card through custody, ask ladders, delegation and the to-dos' supervisors) and the information
  categories (`info_*.go`, the exit and privacy policy that 29 other root source files ask; the views ask it only for a
  failure's wording, through their `Host`). With the card routing, the codemod's report gives the component's `Host` 128
  of the Service's methods instead of 53, with the root's relay messages, tasks, to-dos and A2A tasks in their
  signatures, and three methods the card files declare on the root's relay message would first have to become functions.
  The root's integration tests of the views stay in the root while they build a `Service`, reading the views' state
  through its `hooks.go`; the 19 tests that need no root code (the page events' budget, the page preview, the watch
  fixture's draws, the view replies' checks, the importance judge's payload, answers and evaluation, offline and live
  under the `eval` tag, the feed snapshot's memo) are the component's own, on a `platformtest.FakeBase`. The view
  errors a conversation's next message tells (`server/internal/assistant/views/view_errors.go`) joined the component
  later (`server/scripts/assistant_extract/viewerrors.map`): the root's `Context` reads and acks them through two
  forwarders in `context.go`, and the test of their scrubbing is the component's too.
- **The A2A hop engine** is `assistant/a2ahop` (#34788): the stateful task and send records, delivery and retry,
  wake book, in-turn routing and hop provenance moved out of the root, while the HTTP, tool and launch-resolution
  adapters stay there. The root constructs the engine in `service.go` through `kernel/assembly/a2ahop.go`, whose
  `a2ahop.Deps` adapter embeds the platform base and session lookup and delegates every other question to typed
  function ports. The launch-budget, stop-loss and content-taint capabilities remain optional assertions on that
  adapter, with compile-time checks and focused delegation tests in `kernel/assembly`. The relay book and its lock
  stay in the root beside the conversation code; their queue and hop operations are among the ports, so no lock or
  mutable relay state crosses into `kernel/assembly`. Historical type aliases, error identities, status constants,
  message projections and one-line engine forwarders remain in `a2ahop_delegators.go` for the staying adapters,
  white-box tests and the frozen task/to-do call sites.
- **The schedule component** is `assistant/schedule` (#23799): the scheduler, its tasks, routines, follow-ups and runs,
  the delayed waits that outlive a restart, a task's execution, delivery, grant and consent, quiet runs, streaks and
  failure notices, the `run_if` checks, the wake-ons and the linked to-do's assessment, 27 files moved with the same
  codemod (`server/scripts/assistant_extract/schedule.map` has the replay command): 26 of its issue's list, and
  `schedule_cas.go`, which the preparation split from `state_cas.go`. Its state (the schedule, the delayed waits'
  recovery, the routine checks' cards, the wake-ons, the quiet runs, and the two clocks and the turn poll tests set) is
  the component's; the root reaches it through `s.schedule()` (`schedule_wire.go`, with its `Host`), which makes it on
  first use like `s.models()`. Its `Host` hands it two sibling components whole, `Models()` and `Knowledge()`, so it is
  the one component that imports others (`assistant/models`, `assistant/knowledge`): it calls 30 of the models' methods
  (a task's model record, launchers and tiers) and holds the models' lock (`LockModels`) around a task's model edit, as
  it did before the move, and asks the knowledge base for its `Dir` and `Get`. What the scheduler reads of the rest of
  the root stays there behind the `Host`: the linked to-do's own reads (`schedule_todo_evidence.go`), the direction
  to-dos, the readiness and the round overlap, and a run's facts (`routine_contributions.go`, the briefing's). The
  root's one device-call path (`callDevice`) stays there too; the component only waits out a task execution's
  compatibility refusals (`WaitTaskExecution`). The briefing (`briefing.go`, `briefing_waits.go`, `later.go`,
  `today.go`), the north-star readout (`north_star.go`, now moved) and the health files (`health.go`; `health_tell.go`
  and `workouts.go`, now moved) stay in the root for moves of their own: each is a cluster of its own that reads the
  schedule or answers its `Host`, and moving it with the schedule would widen the `Host` (`schedule.map` lists them with
  the numbers); the availability metrics, which name nothing of the schedule, moved next (below). The root's integration
  tests seed and read the schedule's state through its `hooks.go`; its tests that need no root production code are
  internal tests of the component. A root test that built a `Service` only to reach the schedule moves there too and
  runs on `serviceHost` (`server/internal/assistant/schedule/service_host_test.go`), a `Host` that answers as that
  `Service` does; one whose check goes through the root's wiring stays (a task view's request memo, the root's push
  path, or a task route's model resolution, which reaches the schedule again through the models' `Host`).
- **The availability component** is `assistant/availability` (#24055): the owner's wait for an assistant
  conversation's reply, what its rounds are spent on, how long system messages wait in its queue, who answers the
  cards, and what supervision costs per accepted task, two files moved with the same codemod
  (`server/scripts/assistant_extract/availability.map` has the replay command). Its state (the conversations an input
  was noted for, the inputs, the owner's messages still without a reply and the ids of those seen sent) is the
  component's; the root reaches it through `s.availability()`, which makes it on first use like `s.schedule()`.
  `kernel/assembly` supplies its `Host` over `platform.Base`, `platform.Routes` and `platform.SessionLookup`, and
  registers the metrics route through `kernel/seam`; no root wire adapter remains. What the metrics read of the rest
  of the root stays behind narrow callbacks: the acceptance book's answered task cards, the open to-dos, the
  conversations with system messages waiting, the window's work events and the machine a conversation runs on. The
  rounds the manager saw stay in `conversations.go` (`availBook`, `availRound`), with the four methods the component
  reaches them through, because `supervise_background_test.go` seeds a round through the `Service` and reads its
  source back and #19908's lane owns that file; the same reason keeps the small `availStartedBy` and review-recording
  entries and the constants `roundEvent`, `roundOther`, `askByOwner`, `taskReviewedEvent`, plus the answered task
  cards' shim `acceptedAsk` / `availabilityAsks` (`supervise_withdraw_needs_user_test.go` reads the cards by those
  names). They can be replaced when those callers name the component directly. The root's integration tests of the metrics stay in the root
  while they build a `Service`, reading the waits through its `hooks.go`; the two tests that need no root production
  code (the availability and the supervision read over a window of work events) are the component's own. The weekly
  setup block's tier line joined it later (`server/scripts/assistant_extract/setuptier.map`): the tier below the
  background supervisor's model and the count of its settled and reopened acceptances
  (`server/internal/assistant/availability/setup_suggest_tier.go`), read through the `Models()` its `Host` already
  had. The root's `setup_suggest_tier.go` keeps the line's number (`setupTier`), which reads from the settings whether
  the background supervisor is on, and the line's two thresholds under their old names, which `setup_suggest.go`
  judges with; the tests of the tier ladder and the count are the component's.
- **The outbound text checks** are the library `assistant/outboundtext`: the @mention parsing and validation of a
  `message_send` (the wire text, the owner's editable text and the bindings between them), the sanitizing of remote
  metadata and owner notes before a card shows them, and the message size limits, moved with the same codemod
  (`server/scripts/assistant_extract/outboundtext.map` has the replay command). It uses no `Service` member, so it is a
  library: no `Host`, no wire file, no `Service` field. The root keeps `outbound_privacy.go` but for its text rule
  (`outboundtext.PrivacySignal`), because the privacy screen's setting and its model check read the store, the models
  and the log. Two one-line forwarders there, `parsedOutboundMessage` and `isUnsafeOutboundBidiRune`, let
  `self_check.go` and `supervise_drift.go`, which #19908's lane owns, compile unchanged; they go once those files can
  name the package. The `message_send` tests' cases that need no `Service` are the package's own.
- **The translation component** is `assistant/inboxtranslate` (#7891): the manager's translation of short texts, of
  a mail by reference and of a reply block by block as it is written, three files moved with the same codemod
  (`server/scripts/assistant_extract/inboxtranslate.map` has the replay command). Its state (the replies being
  translated and the translations made) is the component's, which the inbox's book holds where the cache was, so no
  new `Service` field is needed; `s.inboxtranslate()` in `inbox_hub.go` makes it on
  first use through the narrow function ports in `kernel/assembly/workflows.go`, where its `Host` adapter lives. Its
  routes register through `kernel/seam` inside the existing inbox module's registration. The inbox's side of translation stays in the root because it reads and writes
  the inbox's book under its lock: the background pass and its job checks live in `inbox_collect.go`, while the
  translation an item keeps of a mail and a mail folder's generation are read by the constructor ports in
  `inbox_hub.go`. The root's integration
  tests of translation stay in the root while they build a `Service`; the one that empties the cache and the stream
  tests that shorten a reply's two waits do it through `hooks.go`, and the busy-wait test, which needs no root
  production code, is the component's own.
- **The durable history component** is `assistant/durablehistory` (#7891): the reads the manager answers from its
  durable copy of assistant conversations instead of the node, the background stores of what readers fetched, the
  revision-driven sweep, the archived Antigravity generation's repair and the two `/api/v1/assistant/history` routes,
  `conversation_history.go` and `conversation_history_archive.go` moved with the codemod
  (`server/scripts/assistant_extract/durablehistory.map` has the replay command). Its book (the change counts, probes,
  retries, settled revisions, last looks and the stores in flight) is the component's; the root reaches it through
  `s.durableHistory()` (constructed in `logicalhistory_compat.go`; `kernel/assembly/durablehistory.go` supplies its
  `Host`), made on first use, and `New` binds its routes itself (`s.durableHistory().Routes()`). The shared read marks
  (a source read, a logical conversation's physical source, a logical-only sweep, an inline view's read) and the page
  meta's channel are `histguard`'s, so both sides set and read the same context keys and the component imports no other
  component; the page meta itself stays in the root, since files of #19908's lane read its fields. What the component
  reads of the rest stays behind its `Host` in its own words (a machine's listed sessions, the shadowed assistants, the
  logical conversation store), and `kernel/assembly/durablehistory.go` runs the history loop, since it also drives the
  logical, conversation-switch and machine-fallback sweeps. The rest of the package keeps the names it had:
  `logicalhistory_compat.go` forwards them (`historyWake`, `historyCall`, `historyPage`, `conversationHistoryStore`…),
  so no file of #19908's lane changed; of the other callers only `conversation_branches.go` did (its rewind mark goes
  through `historyChanged`), and the root's history tests, which stay in the root and set the book through `hooks.go`.
  Those forwarders are the move's debt, listed in the map's header: the ones #19908's files read go when that lane can
  name the component, the others as their callers are next edited.
- **The urgent calls' component** is `assistant/urgentcall` (#7891): the owner's urgent-call settings and their
  routes, the `urgent_call` tool and its gates, the ring through the hub's `call.ring`, what the phones report, and
  the loop that rings a missed matter once more and then pushes and reminds, `urgent_call.go`, `urgent_call_loop.go`
  and `urgent_call_tool.go` moved with the codemod (`server/scripts/assistant_extract/urgentcall.map` has the replay
  command). Its state (the loop's wake-up) is the component's, held by the `Service` in one field in its place; the
  root reaches it through `s.urgentcall()`, whose construction and narrow root ports live in
  `urgent_call_rules.go`; `kernel/assembly` supplies the `Host` over `platform.Base` and `platform.Routes` and
  registers its routes, `urgent_call` tool and background loop through `kernel/seam`. What the component asks of the
  rest stays behind the `Host` in narrow function ports (whether a text or its track is redacted, the main
  conversation a test call rings for, the call's card source, the hub's ring), so no root type is in its signatures;
  `BusHub.CallRing` lives in `bus.go` as a method of the root's hub client. The owner's "what counts as urgent" list
  in `persona_settings` stays in `urgent_call_rules.go`, because it is built from the settings tool's own types. The
  review meeting's call words the calls share (its why, its review, how long it may last) moved into the component;
  the appointments adapter uses them there. The root's integration tests stay in the root while they ring through a
  `Service`, and run the loop's due steps, start from the default settings and count the day's matters through
  `hooks.go`; the live
  judge's cases and checks (`urgentcall/testdata/judge/urgent_call.json`) and the owner-quote table, which need no
  root production code, are the component's own. No file of #19908's lane changed.
- **The agent naming component** is `assistant/agentnaming` (#7891): the background pass that names a coding Agent's
  session from its dialogue, a name asked for on a request or by the `agent_autoname` tool, that tool's receipt, the
  names of the sessions Claude's desktop app starts, and the ledger of how often each session was named, five files
  moved with the same codemod (`server/scripts/assistant_extract/agentnaming.map` has the replay command). Its state
  (the ledger, the names shown, the queued pass and the naming jobs under way) is the component's; the root reaches it
  through `s.agentNaming()`, which makes it on first use in the `Service`'s own `agentNames` field. `kernel/assembly`
  supplies its `Host` and registers the autoname route through `kernel/seam`; no root wire adapter remains. A start's
  tab naming (`agentnaming/start_tab.go`) runs as one of the component's jobs (`Go`): none starts once the assistant has
  stopped, and a test waits for it with the passes before its store closes; nothing in production waits for them. The naming settings' bounds stay
  with the settings (`profile.go` and `profile_write.go`), which hand the component its `Prefs`. The fleet's lists call
  `NameRow` directly, and `dispatch_test.go` exercises that same component entry through its `Service`. The root's
  integration tests of the naming stay in the root while they build a `Service`, seeding and reading the ledger
  through its `hooks.go`; the three tests that need no root production code (the receipt's card match and ledger
  snapshot, what a started session carries) are the component's own, on a `platformtest.FakeBase`.
- **The owner style component** is `assistant/ownerstyle` (#7891): the owner's own words as style samples for a reply
  draft (the recent messages the owner typed in a conversation, never one an Agent or the assistant sent in their name,
  with the knowledge base's communication style as a cold start) and the outbound tone adaptation's route, model call
  and guard, `owner_style_samples.go` and `outbound_tone.go` moved with the codemod
  (`server/scripts/assistant_extract/ownerstyle.map` has the replay command). The tone adaptation's model and its cap on
  adaptations in flight are the component's state, so the `Service` loses two fields for one; the root reaches it
  through `s.ownerstyle()` (`inbox_visibility.go`), which makes it on first use. `kernel/assembly` supplies its `Host`
  over `platform.Base` and `platform.Routes`, and registers the tone route through `kernel/seam`. The pure helpers the
  two files shared with the rest of the root moved down first (a message's
  target and a Lark chat's feed into `outboundvoice`, the own-device check and the answer-only error into `requestrole`,
  the raw `<at>` tag pattern into `outboundtext`), so the root's names for them are one-line forwarders. The inbox's
  side of owner style stays in the root, because it reads the inbox's book under its lock (the target an inbox item
  names, and the visibility rules the component asks for through its `Host`), and so does the entity summary's
  cold-start check, which calls the component; the memory dream's check moved to `assistant/memorydream` with the
  dreaming. The root's integration tests of the samples stay in the root while they build a `Service`, setting the tone
  model and the lookup's timeout and reading the samples' bounds and the tone's model purpose through `hooks.go`; the
  tone route's own tests, which need no root production code, are the component's.
- **The conversation topics component** is `assistant/topics` (#7891): a conversation's topic board, its organization
  by the model after settled turns, the owner's own topics and corrections, a topic's handoff proof, the board's
  routes and change events, the topics' section of `<persona-context>` and their compaction recovery entry, and the
  topic summaries of the conversation list, six files moved with the codemod
  (`server/scripts/assistant_extract/topics.map` has the replay command). Its state (the change events waiting to be
  told, the organization's jobs and backoffs, and the model a test supplies) is the component's, so the `Service`
  loses three fields for one atomic pointer; the root reaches it through `s.topics()` (`service.go`, with the typed
  ports and `Host` adapter in `kernel/assembly/topics.go`, over `platform.Base` and `platform.Routes`), which makes it
  on first use, also for a `Service` a test builds as a literal. What the topics read of the to-do clusters' and the
  direction's state stays in the root beside that
  state (`conversation_topics_todo_routes.go`, `conversation_topics_todo_worker.go`,
  `conversation_topics_todo_context.go`), and the `Host` asks it for values (a request's machine, whether a board
  outlives its conversation, a linked to-do's view, journey and whether it is open, a recovery hook's track), not for
  the settings or the to-dos themselves. The `Host`'s history reads take the component's `LogicalStore`, the root's
  logical conversation store method for method, until that interface moves to a package both can name.
  `profile.go` (Settings v2) now names the component directly for its summary, filter and error calls. The root's
  integration tests of the topics stay in the root while they build a `Service`. They set the worker book and the
  model, run the organization's steps and backoffs and read its limits through `hooks.go`; outside that file the
  component exports no function or constant only those tests use. The tests that need no root production code are
  the component's own.
- **The logical history component** is `assistant/logicalhistory` (#7891): a logical conversation's history read
  across its segments (its pages, single items and images, user-input index, user-input previews, window of items
  around a position and handoff, each checked against a switch that moved them) and the branches a rewind or an edit
  leaves (the snapshot taken before a rewind reaches the node, the versions laid over `session.items`, an archived
  item a client still asks for, the feed cards a branch hides, and the branch route), `logical_history.go` and
  `conversation_branches.go` moved with the codemod (`server/scripts/assistant_extract/logicalhistory.map` has the
  replay command; the navigation reads followed later, in their own entry below). Its book (the edit groups a send
  names for a while, and the branches kept in memory without a database) is the component's; the root reaches it
  through `s.logicalHistory()` (`logical_calls.go`), which makes it on first use in the `Service`'s own
  `branches` field, so the move adds no field. `kernel/assembly/logicalhistory.go` supplies its `Host` and
  `WritePort` adapters, and its two read routes register through `kernel/seam`. Its `Host` names no root type: the hub, the physical devices and the
  logical store come as the `assistant/ports` types, and what it reads of the settings, the task feed and the physical
  calls comes in its own words (whether a conversation is the main one, a read-only physical read, a logical rewind's
  transport, a branch's feed cards presented and the feed kept without a database read as values). The feed's
  presentation, the raw feed and `supervises` stay in #19908's files and answer behind the `Host`, so none of those
  files changed; the root keeps one-line forwarders (`visibleSegments`, `physicalHistoryCall`) for the two of them
  that read logical history, and for the topics component's adapter and a root topics test, which the move leaves as
  they are (`logicalHistoryPage`, `logicalFullItem`, `logicalPageLimit`). Those forwarders are the move's debt,
  listed in the map's header. The root's tests of the branches and of logical history stay in the root while they
  build a `Service`, taking the rewind switch, a branch's snapshot and commit and a send's edit group through
  `hooks.go`.
- **The managed rulebooks' component** is `assistant/rulebooks` (#7891): the `assistant.rulebooks` and
  `assistant.factbooks` settings, the extensions' managed calls (list, write and withdraw, with the writer checks and
  the dispatch to the factbooks component), the `rulebook_read` tool, the rendering every reader shares and the
  read-only copies a computer's node keeps, four files moved with the same codemod
  (`server/scripts/assistant_extract/rulebooks.map` has the replay command). Its state (the copies' timers, what each
  computer confirmed and the pushes waiting for a computer) is the component's; the root reaches it through
  `s.rulebooks()` (`settings_tool.go`), which makes it on first use in the `Service` field that held that state, so the
  move adds no field. `kernel/assembly/rulebooks.go` supplies its `Host` over `platform.Base` and registers its module;
  the same file adapts the tone cards' `Host` and `Chats`, while their lazy construction and proposal-card approval
  live in `settings_tool.go` and `outbound_settings_approval.go`. The `Host` asks in narrow words (the saved books,
  the owner's computer, the main conversation, whether a reader is the owner's own, a direction's project, the hub's
  entries events), so no root type is in its signatures. A leader's rulebooks in its context are the component's too
  (`LeaderSection`, moved later with `server/scripts/assistant_extract/rulebooksleader.map`): the `Host`'s
  `DirectionProject` also answers whether the direction is open, and the root's `leader_rulebooks.go`, which #19908's
  lane owns, keeps the names its callers use as forwarders that hand the section the root's own owner check
  (`ownersPersonal`) and memory keys (`normalizeMemoryLine`), so the turn's dedup keys stay the memory sections'. The
  settings tool's list reads the component through one-line forwarders under the names it had (`LoadRulebooks`, the
  four settings get/set), so it did not change. The root's integration tests stay in the root
  while they build a `Service`; its view tests reach the copies' state, and its factbooks settings test the saved
  factbooks, through `hooks.go`, and the tests that need no root production code (the rendering, the setting's check,
  an entry's scope and id, the write's strict params) are the component's own.
- **The conversation switch book** is `assistant/convswitch` (#7891): the `conversations_switch` tool and the
  `/api/v1/assistant/conversation-switches` routes, the durable batches of logical switches they plan, run, cancel,
  restore and report, and the wake that moves a queued item on once its conversation's turn ends,
  `conversations_switch.go` and the marks the automatic batches carry moved with the codemod
  (`server/scripts/assistant_extract/convswitch.map` has the replay command and the hand edits). Its book (the lock,
  the schedule and the idle `fresh_segment` rotation's cooldowns) is the component's, held by the `Service` in one
  field in its place; the root reaches it through `s.convswitch()`, whose construction and root ports live in
  `logical_switch.go`. `kernel/assembly` supplies the `Host` over `platform.Base` and `platform.Routes` and registers
  the batch and logical-switch routes together with the `conversations_switch` tool through `kernel/seam`. What the
  book asks of the rest stays behind the `Host` as values or single steps (the assistant's own machine rather than its
  settings, what a conversation runs on now, the logical switch's refusal, whether a node link is down), and it reads
  the logical switch store as `ports.LogicalSwitchStore`. The request a logical switch begins from moved down with it
  (`convswitch.LogicalSwitchRequest`); the root keeps `logicalSwitchRequest` as an alias, so the logical switch and the
  direction clear read it as before. The root's automatic batches stay in the root (the usage-limit fallback, the
  cross-machine failover, the idle `fresh_segment` rotation and an existing Lark `/agent` conversation's runtime
  change): they hold the book through its exported steps (`Lock`, `Settle`, `NoteBatch`, `Rotations`, `PlanItem`…),
  and the book runs them, held, through the `Host`'s `FallbacksLocked`. `directionMachineNow` stays a root method the
  `Host` forwards, and `direction_machine_test.go` keeps its spellings on forwarders in `testkit_conversation_test.go`
  (#19908's lane owns both files). The root's integration tests of the switches stay in the root while they switch
  through a `Service`, running a batch or an item and reading the saved state through `hooks.go`; the tests that need
  no root production code (the tool's `fresh_segment` schema, a fallback's due and pending times, the epoch a switch
  leaves) are the component's own, beside `TestNewTakesNoService` on a `platformtest.FakeBase`.
- **The chat search component** is `assistant/searchindex` (#7891): the index of every assistant conversation's
  messages in the manager's database, the sweep that keeps it current, a deleted conversation's way out of it and
  `GET /api/v1/assistant/search`, three files moved with the codemod (`server/scripts/assistant_extract/searchindex.map`
  has the replay command). Its state (the cursors, the retries, and the store and the reads a test fakes) is the
  component's, so the `Service`'s field holds one atomic pointer where it held the index; the root reaches it through
  `s.searchIndex()`, whose construction and deletion-ledger read live in `conversation_delete.go`, also for a
  `Service` a test builds as a literal. `kernel/assembly` supplies the `Host` over `platform.Base` and
  `platform.Routes` and registers the search route and sweep through `kernel/seam`. The `Host` asks for values (the
  conversations, whether one is available or deleted, the deletion ledger read once per sweep, the machine, whether
  the store is durable) and for the read side of the lock a deletion takes, not for the settings or the store's
  to-dos. The root keeps what a deletion takes along besides the index (`finishDeletedConversation` in
  `conversation_delete.go`). The command that empties the index lives in `managercli/database_commands.go`
  (`searchReindexCommand`, which reads `hub.json` through `managerhost.ReadHubConfigAt`; the emptying itself moved on
  to `assistant/owndb`). The `searchKey` in `logicalhistory_compat.go` keeps the spelling
  `supervise_owner_result.go` needs, and `searchTitleOf` in `investigation_findings.go` stays beside its only root
  caller, so the files #19908's lane owns remain unchanged. The root's integration tests of the index stay
  in the root while they build a `Service`, and take its fakes, sweeps, reads, cursors, retries and lock through
  `hooks.go`; the tests that need no root production code are the component's own.
- **The readiness component** is `assistant/readiness` (#7891): the main conversation's readiness (its machine,
  Claude Code, the login, the model and the first message as steps, and the setup or chat-only mode they add up to),
  the "Try it" probe of the turn the next message would run, the evidence of a completed reply, the coded refusal of a
  start, and the record and its two routes, `readiness.go`, `readiness_probe_target.go` and `readiness_success.go`
  moved with the codemod (`server/scripts/assistant_extract/readiness.map` has the replay command). Its state (the
  record, the probe on its way, the machines' Claude Code versions and sign-in statuses and the checks of them in
  flight) is the component's, so the `Service`'s field for it becomes one atomic pointer; the root reaches it through
  `s.readiness()`, which makes it on first use, also for a `Service` a test builds as a literal. `kernel/assembly`
  supplies its `Host` over `platform.Base` and the root's route port, and registers both routes through `kernel/seam`.
  What it asks of the rest is behind the `Host` in narrow
  words: the main chat's machine and conversation and whether one was replaced (not the settings), whether a node
  announced a capability, and the main conversation as its machine lists it. That last read stays in the root
  (`readinessMain` in `fleet_machines.go`), because it reads the fleet's machines, their inventory and the upstream
  marks. `profile.go` and `spawned.go` call `Quick` and `RememberMainSuccess` directly. The root's integration tests
  of the readiness stay in the root while they build a `Service`, and reach the
  record's key, the steps' words and waits, a launcher's lookup, a probe and its target and a reply's evidence
  through `hooks.go`; the steps' word tests and the routes' own test, which need no root production code, are the
  component's.
- **The external sources** are `assistant/externalsources` (#7891): the bindings that route a Lark chat, a mail folder
  or a GitHub repository to a to-do, a direction or a watch, with their policies and routes, the main conversation's
  `external_sources_read` and `external_sources_write` tools and the write's durable approval, and the watch rules with
  the `watch_source` tool and their routes, five files moved with the codemod
  (`server/scripts/assistant_extract/externalsources.map` has the replay command and the hand edits). The component
  holds no state, so the root makes it at each use through `s.externalSources()` (`fleet_tools.go`);
  `kernel/assembly/externalsources.go` supplies its `Host` over `platform.Base` and `platform.Request` and registers
  its source and watch route modules, and the move adds no `Service` field. The `Host` asks in narrow
  words (a direction's name and existence, the leaders and the main conversation's computer rather than the
  settings, a to-do's or a tracked item's title rather than the books, the owner's verified turns, the tools by name,
  the card's wait), so no root type is in its signatures. The root keeps the Inbox's delivery of a watch's matches
  (`inbox_external_watch.go`), the watches' change event (the hub's broadcast check reads the root's calls) and
  one-line forwarders under the old names for the dispatch guard, the task writes and the orchestration policy, which
  #19908's lane owns, and for the root's integration tests, which stay in the root while they build a `Service`; the
  tests that need no root production code are the component's own, beside `TestNewTakesNoService`.
- **The north star** is `assistant/northstar` (#7891): what the manager records for the north-star readout (a
  `notify_user` call, a start or resume of the main or a leader conversation, when recording began), the readout over
  the interactions, the work events and the scheduled runs, `GET /api/v1/assistant/north-star`, the briefing's opening
  lines and the `personad assistant north-star` command. `north_star.go` and `north_star_cli.go` moved with the codemod
  (`server/scripts/assistant_extract/northstar.map` has the replay command and the hand edits). Whether recording's
  start is saved is the component's, held by the `Service` in one field in its place; the root reaches it through
  `s.northStar()`, which makes it on first use. `kernel/assembly` supplies its `Host` over `platform.Base` and
  `platform.Routes`, and registers the readout route through `kernel/seam`. The `Host` asks for the build, the history
  timeout, the id of a session's to-do (not the to-do) and the work-event writes. The readout keeps copies of the few
  root words it reads (`shared.go`): the settings key and the
  fields of a direction, a leader's progress and the leader reports that the proactive-sync gauge reads. The zone lookup,
  whose fallback is the machine's own zone, moved down to `settings.Zone` instead, so the time-zone guard
  (`internal/tzguard`) still allows it in one file; the root's `zoneOf` forwards to it.
  The weekly readout (`north_star_weekly.go`) stays in the root, because it counts the to-do, task and supervise records
  in their own types; the command reaches it, and hub.json's database, through `northstar.CommandHost`. The hub's report
  of an app's send (`ConversationSent` in `bus.go`), which four other parts hear too, and the facts a task's run opens
  with (`routine_contributions.go`) stay in the root. The readout/store aliases and pure helpers used by self-check and
  the task/supervise callers stay beside the weekly command in `north_star_weekly.go`; `recordNotify` stays in `bus.go`
  for the push-delivery callback. The root's integration tests stay in the root while they record through a `Service`, and reach the
  records' words, the readout's reads and the command's day through `hooks.go`; the tests that need no root production
  code (the readout's rules and the briefing's lines) are the component's own, beside `TestNewTakesNoService`.
- **The kept owner messages** are `assistant/undelivered` (#7891): an owner's message the hub could not hand a
  conversation (`assistant.keep_undelivered`), saved in order, sent once the conversation can start, looked for rather
  than sent again when its first attempt's outcome is unknown, and the `/undelivered/{msg}` retry and drop routes,
  `undelivered.go` moved with the codemod (`server/scripts/assistant_extract/undelivered.map` has the replay command and
  the hand edits). The root reaches it through `s.keptMessages()` (`relay_later.go`), which makes it on first use;
  `kernel/assembly` supplies its `Host` over `platform.Base` and `platform.Routes` and registers its routes and loop
  through `kernel/seam`. The hub and the computers come through the
  `Host` as their ports (`ports.Hub` for a credential's revocation, `ports.Devices` for the held Agent messages the
  Retry and Delete routes fall through to); what the book asks of the rest stays behind it as single steps (voiding a
  human send, draining a conversation's queue, claiming and settling a supervisor's choice that waits on a kept
  message, the owner's relay-later carry, a logical conversation's input), so no root type is in its signatures. The
  book's lock stays the root's, in the `undeliveredSide` the `Service` holds in the field's place, and `New` is handed
  it: `decision_supervisor_reply.go` (#19908's lane) holds it while it looks at a kept message, through the one-line
  `keptLocked` forwarder, and the root keeps `keptMessage`, `undeliveredGiveUp` and `undeliveredLocked` the same way.
  The root's tests stay in the root while they build a `Service`, reaching the book through `hooks.go` and keeping
  their spellings on forwarders in `testkit_inbox_test.go`; the component's own tests run on a `platformtest.FakeBase`.
- **The notifications log's component** is `assistant/notifylog` (#7891): the durable log of what `notify_user` and
  the scheduled tasks' pushes told the owner (`assistant.notifications` in `persona_settings`), the scheduled runs with
  no record of their own merged into it, the owner's handled state, the hub's late word that a push reached no device,
  and its two routes. `notifications_log.go` moved by hand, along the names in
  `server/scripts/assistant_extract/notifylog.map`, whose header says why the codemod's rewrite does not fit: the log
  shares the `Service`'s `notifs` book with root code that stays. The book keeps the log's lock and records
  in `push_delivery_followup.go`), and `New` is handed both, because the delivery follow-ups there and the
  snapshot's read (`notified_snapshot.go`) take the same lock, the
  follow-ups mark records in place, and a test of #19908's lane reads the records; the log's own state (what it read,
  the acknowledged and reopened runs, the early delivery failures and the lock-free view) is the component's, so the
  `Service` gains no field. The root reaches it through `s.notifyLog()`, with its `Host` over `platform.Base` and
  `platform.Routes`, which asks in narrow words: the apps' event, the follow-up of a push nobody got, the to-do's ID,
  the main conversation and the schedule with its lock held. `recordNotification` and its entry stay the root's way to
  write a record, so their writers (`stale_todo_owner.go`, #19908's lane, among them) compile unchanged. The root's
  integration tests (the `notify_user` tool, the fleet's routine pushes, the snapshot, the delivery follow-ups) stay
  in the root and take the setting's key and a restart's forgetting through `hooks.go`; the tests that need no root
  production code are the component's own.
- **The feed component** is `assistant/feed` (#7891): a conversation feed as the manager hands it out a page at a time
  (the window a read covers, the cursor that continues it, the clear floor it stops at, and the cards from before the
  window that still ask something of the owner) and what an extension's token is shown of it (the assistant's
  conversations, whether it may read a feed, and which of the feed's items, the plans they name, their digests' rows and
  the task cards worked out from them, failing closed), `feed_scope.go` and `feed_pagination.go` moved with the codemod
  (`server/scripts/assistant_extract/feed.map` has the replay command and the hand edits). It holds no state, so the
  `Service` gains no field: the root makes it on each use through `feedOf(s)` (`interruptions.go`), a function, so the
  `Service` gains no method either; `kernel/assembly/feed.go` supplies its `Host` over `platform.Base`. The `Host` asks for values and single steps in
  its own words (the settings' machine check, the hidden and open to-dos, the to-dos an Agent session works on, the
  later asks' to-dos, the routines' conversations, the feed kept without a database, handed to the component's predicate
  under its lock), so no root type is in its signatures; a plan is read through the caller's type, which a plan card
  decodes into, so `TaskPlan` stays in `tasks.go`. What the feed route in `tasks.go` reads besides the component stays
  in the root: the 404 an extension's token gets, the clear window whose fields the route reads, and the feed as the
  apps read it (`shownFeed`), which is the tasks' presentation and logical history's archive. `tasks.go` (#19908's lane)
  and `profile.go` (Settings v2) compile unchanged through one-line forwarders under the names they call. The root's
  integration tests of the feed stay in the root while they read it through a `Service`; the component's own tests run
  on a `platformtest.FakeBase`. The cards' history (`GET /api/v1/interactions/history`: the cards that were raised and
  how each ended, and which of them an extension's token is shown, failing closed) joined it later, as
  `interaction_history.go` (`server/scripts/assistant_extract/interactionhistory.map`). The feed's `Host` kept its
  width: `ExtensionHidesInteraction` became the component's own method, and `InteractionStore` came in, the store the
  history is read from (none when the manager keeps none) with the machine as the fleet names it. The root keeps
  `serveInteractionHistory`, the name `fleet_routes.go` registers, as a forwarder; its `reversible_settings_test.go`
  reads which cards are hidden through the test hook `ExtensionHiddenCards` (`hooks.go`).
- **The fleet's live content** is `assistant/fleetlive` (#7891): the "Fleet" Live Activity's content and the island's
  numbers the manager tells the hub, Persona Link's "Needs you" summary it hands the devices, and the counts view's
  fill of the same agents and cards, worked out by one loop. `fleet_live.go` and `fleet_attention.go` moved with the
  codemod (`server/scripts/assistant_extract/fleetlive.map` has the replay command). What was told the hub last and
  the round the summary reuses are the component's; the root reaches it through `s.fleetLive()`
  (`kernel/assembly` supplies its `Host` over `platform.Base`), which makes it on first use through an atomic pointer in
  the fleet's book, so the `Service` gains no field. The hub and the devices come in as ports, and the fleet as narrow
  questions: its machines, their decorated lists, the mutes, the visible pending cards, the turns' starts and the
  to-dos' counts. The counts view's and the trays' tellers stay in the root (`counts_view.go`), as does the session
  lists' report (`fleet_snapshot.go`); `task_close_work.go` keeps using the `sessionTitle` package name, now declared
  beside the live state in `counts_view.go`, and `fleet_sessions.go` calls the component directly. The root's integration tests
  run the live content through a whole `Service` and reach it through `hooks.go`; the builds' and the summary's own
  tests and the oracle, which need no root production code, are the component's.
- **The knowledge component's second move** (#7891): the knowledge history import's layer (`knowledge_ui.go`: making
  it, its `kb_history_*` tools and the module's host) and the remote knowledge folders' tools (`knowledge_folders.go`)
  moved into `assistant/knowledge` with the codemod (`server/scripts/assistant_extract/knowledgeleft.map` has the
  replay command and the hand edits). The layer is the component's state, so the `Service` loses its `ui` field and
  the component's `Host` its `UI` method; the import's notice goes through `Host.HistoryNotice`, which the root
  answers with the push tagged as the import's card (`card_layers.go`), so the `Host` does not widen. The root's
  integration tests of both files build a whole `Service` and stay in the root; they ask the component's `HistoryTool`
  whether the layer is there, so `hooks.go` gains nothing. The component's own tests of the moved code run on the fake
  base.
- **The durable prepared approvals** are `assistant/approvaldurable` (#7891, #21461): a prepared card's durable
  descriptor, saved in `prepared_approvals` before the card shows so that the owner's answer can still be carried out
  after the manager restarts, the executors that carry an answer out by the descriptor's family, the claim before the
  one execution and the row's end after it, the restart's read and rehydration of a card that still waits, its end when
  it cannot come back, and the fail-closed reconcile of an execution a restart interrupted. `approval_durable.go` moved
  with the codemod (`server/scripts/assistant_extract/approvaldurable.map` has the replay command and the hand edits).
  The executors' book, once the `Service`'s `preparedExec` field, is the component's own; the root reaches it through
  `s.approvalDurable()` (`approvaldurable_wire.go`, with its `Host` over `platform.Base`), which makes it on first use
  in the field that took that one's place, so the `Service` gains no field. All it asks comes as narrow questions in
  values: the rows' timeout and the waiting window, whether the manager holds a card live, whether a card has a journal
  entry and that entry's end, a card's end in the history, whether the hub keeps prepared cards' settings and their
  apply and discard (so `BusHub` keeps those methods unexported), and the executors of the families whose code is the
  root's, so neither the fleet's book, the journal's entries nor `RepositoryBinding` is in its signatures. The
  pending cards are `cardbook`'s, which the flows call directly (`ResolvePort.Cards`). The families whose code is the
  root's stay there: a repository's binding, a change to one of the assistant's own settings, and the message send, whose input and
  meta records, builder and executor stay beside the outbound sender, because `outbound_messages.go` builds the same
  records for its live card and the component would export them as records with exported fields. `settings_tool.go`
  compiles unchanged through a one-line forwarder. The root's restart tests run the durable cards through a whole
  `Service` and stay in the root, unchanged; the component's own tests run on a `platformtest.FakeBase` with an
  in-memory `prepared_approvals` store.
- **The active cards** are `assistant/conversation/cardbook`: the table, its lock and everything decided under it, the
  approvals' process-local state and the escalations with them. Registering, claiming, handing over, answering,
  withdrawing, expiring, ending and restoring a card are each one operation of `cardbook.Book`, which checks, changes,
  saves and puts back within one hold of the lock. A `*cardbook.Card` names one occurrence and has no readable field; a
  newer card under the same ID is another one. Reads return copies (`View`, `Views`, `ViewsOn`, `ViewsOf`). The lock comes
  after the relay queues' and before the session list's (`fleet.mu`) or `screencard.Book`'s, and is never taken while
  either is held. A decision that needs a session's state reads it through `cardbook.Sessions` with both held. Who a card
  waits with is decided by `assistant/conversation/cardroute`, which only `cardbook` calls. No root function reaches the
  table, so `server/internal/archguard/testdata/card_access.txt` is empty (`TestCardAccessOnlyShrinks`).
  The schedule names a wait itself (`schedule.WaitKey`) from facts read at one moment
  (`schedule.CardWaits`), and asks the questions' own book for a conversation's own question
  (`schedule.OwnQuestions`): the two keep different cards and match machines differently, so they are not one count.
- **The Inbox's chat visibility boundary on tool calls** is `assistant/inboxvisibility` (#7891): which source a chat
  tool reads, the veto before an Inbox conversation's call that would read an excluded chat or one the boundary cannot
  verify, and the filter after a global search or chat list, which keeps only the rows the boundary can show.
  `inbox_visibility_tools.go` and `inbox_visibility_results.go` moved with the codemod
  (`server/scripts/assistant_extract/inboxvisibility.map` has the replay command and the hand edits). It holds no
  state, so the `Service` gains no field: the root makes it at each use through `s.inboxVisibility()`, whose `Host`
  over `platform.Base` the root answers in `inbox_visibility.go`. The `Host` asks the extension manager about a tool in
  its own words (the source it reads, whether its provider declares the boundary's preflight), so no root type is in
  its signatures. The Inbox's side of the boundary stays in `inbox_visibility.go`, because it reads and writes the
  Inbox's book under its lock and names the Inbox's item, book and write, which wait for the Inbox plan's steps S8 and
  S9: an item's exclusion with its merged members, the quarantine, the check before a model reads an item, the reply
  preview and the owner style's inbox checks. The root's integration tests of the boundary run it through a whole
  `Service` and stay in the root; the component's own tests run on a `platformtest.FakeBase`.
- **The memory dreaming** is `assistant/memorydream` (#7891): the loop that settles the runs a restart or a lost reply
  left open and runs the two passes (the preferences pass, which turns the owner's new words in the idle main
  conversation into a memory change applied on their computer, and the style pass, which turns the owner's edits of
  approved sends into style proposals and regression cases), and the review routes of the runs and the proposals.
  `memory_dream.go` and `memory_dream_style.go` moved with the codemod into the package that already held the journal,
  the preferences pass's core and the proposals' and the style's stores
  (`server/scripts/assistant_extract/memorydream.map` has the replay command and the hand edits). Its in-flight
  operation tracking is shared through the existing background-component field: `s.memoryDreams()` in `memory_rpc.go`
  makes it on first use through the function ports and `Host` adapter in `kernel/assembly/workflows.go`. Its routes
  and background loop register through `kernel/seam`. The owner's settings reach it as a `Binding`, a value with
  unexported fields that works out the computer confirmed to hold the main conversation only when a pass asks; the
  rest are narrow questions in its own words, so no root type is in its signatures. The two privacy gates stay in the
  root, each behind one `Host` method, because they read the guests', the origins', the to-dos' and the Inbox's books
  under their locks and the info tags: the origin isolation of a source (`OriginBlocked`) and the knowledge base's
  write check (`KBWriteAllowed`); both read the settings when they run and now live in `memory_entity.go`.
  `settings_tool.go` reads the effective switch through `memoryDreamingOn` in `memory_rpc.go`; the profile's settings
  view uses the same function. The root's integration tests run
  the passes through a whole `Service` and reach them through `hooks.go`; the tests that need no root production code
  are the component's, on a `platformtest.FakeBase`.
- **The memory merge report** is `assistant/memorymerge` (#7891, #9440): every ten minutes the assistant's computer is
  asked for its memory-merge runs, and a run the user has not been told about is written into `memory-merge.md` and
  told in one push. `memory_merge.go` moved with the codemod (`server/scripts/assistant_extract/memorymerge.map` has
  the replay command and the hand edits). It holds no state, so the `Service` gains no field. `kernel/assembly`
  constructs its `Host` over `platform.Base`, reads the assistant's computer, main conversation and space directory
  through narrow functions, and registers the loop through `kernel/seam`; `service_run.go` no longer names it. The
  push leaves the assembly host tagged with the shared memory-merge card source, so no root type is in the component's
  signatures. Its tests are the component's, on a `platformtest.FakeBase`; the root keeps only the test of that source's
  held push (`TestSuppressedCategoryZeroPushRecordedInNotificationsLog`), and `TestAllAssistantPushesTagCardSource`
  reads the component's files too.
- **The conversation attention** is `assistant/convattention` (#7891): the main conversation's silent-round unread
  cache (`persona_settings` `assistant.conversation_attention.v2`), the bounded scan of the conversation's tail that
  classifies a finished revision off the node's read loop (#16214), and the main row's decoration from the cached
  verdict. `conversation_attention.go` moved with the codemod (`server/scripts/assistant_extract/convattention.map`
  has the replay command). The cache is the component's; the root reaches it through `s.conversationAttention()`,
  whose construction lives beside the session-list fan-out in `fleet_sessions.go` and makes it on first use in the
  `Service`'s own `convAttention` atomic pointer. `kernel/assembly` supplies its `Host` over `platform.Base` and
  `platform.SessionLookup` through narrow function ports. The settings come in as the two values the cache reads (the
  main conversation and its route's machine). `supervise_owner_result.go` (#19908's lane) compiles unchanged through
  the scan's page bound in `fleet_sessions.go`. The fan-out of
  `conversation_fanout.go` stays in the root: it reaches the relay book's types. The root's tests that run the scan
  through the session lists stay in the root and read a revision's verdict through `hooks.go`; the cache's, the
  scan's and the row decoration's own tests, which need no root production code, are the component's.
- **The main conversation** is `assistant/conversation/mainchat` (#42495). `Selection` is a value: the main conversation
  and its machine, the former ones, the rotated predecessor and the revision, with every change to it as a method,
  the revision check included. `Chat` owns the lock, the handoff kept for the next main conversation (its own copy
  without a database) and the last execution observation, and runs the start, clear and idle-rotation flows. The lock
  is never handed out: a deletion and the inbox's hand-off keep the main conversation still through `Chat.Hold`. The
  settings keep storing the selection under the same fields and own its commit; `main_chat.go` has the one conversion
  (`setMain`, `mainSelection`), and archguard's `TestMainSelectionHasOneWriter` lists who may write those fields. The
  same file adapts the root's providers to the package's narrow ports. A rotation still commits the profile, the
  archive and the handoff in one write, the adapter's `CommitArchived`, to which the archive's owner adds its row.
  What stays in the root is not the main conversation's: the conversation start, the session lookup, the machine a
  legacy selection is confirmed on (`confirmedMainMachine`, which many readers share), the rename, and
  the transfer of to-dos, schedules and grants (`main_handover.go`), which writes the to-do table. The start op
  receipts serve every conversation's start and live in `sessionauth.Starts`.
- **What may leave a conversation** is `assistant/outboundonce` (#43445). `Gate` decides whether a hand-off, a task
  write, an Agent's start or a task plan goes at once or waits for the owner: who the caller is, whether it stays inside
  the caller's privacy boundary, what the words carry (`privacy.Decide`) and the card, asked once for the same hand-off.
  `assistant/custody/delegation` owns the one part that is custody's, whether a hand-off stays with the caller's own
  descendants or is a report by `conversation_send` up to the main conversation. Both ask for facts through ports with
  one provider each (sessions and computers, guests and outward readers, spaces, to-dos, the owner) and decide what an
  unreadable one means, which differs by entry: an unreadable guest book or space record puts a hand-off outside the
  boundary, unreadable to-dos do so for a report, a task write and an `agent_send` but not for a hand-off to one's own
  descendant. The `Service` keeps one gate (`outboundGate` in `info_use.go`), and `outboundHost` there passes each
  provider's answer on. What stays in the root is not the gate's: the to-dos' privacy and who answers for one
  (`todo_scope.go`, the work domain's until it has a package), the spaces' policies and records (`track_registry.go`,
  `conversation_space.go`), the caller's space and machine, and the category tagging (`info_use.go`). Archguard's
  `TestOutboundRulesStayWithTheirOwners` keeps the decisions out of the root by name, and the adapter without a branch.
- **The Inbox's item record** is `assistant/inbox/record` (#43790): `InboxItem` with the types it stores, how the list and
  the item's own page show it, and every decision that reads or changes that one row only. It takes no lock and does no
  storage: the ledger (below) holds the items, and the record is called under its lock. The exported
  fields are the stored ones. What only this process knows of an item stays unexported and is used through operations
  named for their meaning (`runtime.go`), because undoing a failed write copies the exported fields by reflection and
  must leave the rest alone. The root names it from there and
  keeps no alias of it. What stays in the root needs more than the row: `authorizeExternalReview` reads the caller and `keepToldOthers` uses the
  task package. Archguard's `TestInboxRecordStaysWithItsOwner` keeps the moved names out of the root, and locks,
  storage and goroutines out of the record.
- **The Inbox's ledger** is `assistant/inbox/ledger` (#43790): the items and their lock, the load, the order of the saves,
  the undo of a failed write, the filings under way, the running round, and the user's mutes and policies. It uses the
  record and the pure rules only, and names no source and no flow. It asks for the rest through small interfaces
  (`ports.go`): `Core` (store, clock, language, log), `Flows` (what the flows keep beside the items), `After` (what
  follows a stored save) and `Titles`. `inbox_module.go` assembles it. Its locks, outermost first: rounds, saves, the
  store's transaction, the items; under the items' lock nothing waits, reads or writes a store. The root asks it for named
  operations and gets copies, or live items only to name them to another operation. Three packages decide about items
  in a step of it (`Book.Step`), which is one hold: `assistant/inbox/source` turns what a mailbox, a connector or a
  conversation's batch hands over into items, `assistant/inbox/assist` applies the tiers a model answers and holds back
  what one has not seen, and `assistant/task/inboxlink` keeps which task an item belongs to and what it takes from that
  task's progress. A step asks no model, machine or store; the root does that between two steps and the second one
  checks that the item is still what was asked about. Archguard's `TestInboxLedgerStaysWithItsOwner` keeps the moved
  state out of the root, the names of sources and flows out of the ledger, and its lock inside it;
  `TestInboxStepsAreTheSources` keeps steps to those three packages, and `TestInboxItemsStayOutOfTheRootsFunctions` keeps
  the root's functions off live items: what only the root knows goes in as a value, or is asked for with one
  (`inboxlink.Subject`).
- **Guests and visitors**: `guest.go` has what the root knows of a guest, an outward reader and a visitor whatever the
  channel (the walk back to a visitor's root is `requestrole.VisitorTree`); `larkx_dm.go` is the Lark private-DM
  adapter in one block, which tells two facts of its own (`visitorGuest`, `visitorKept`). `guest.go` imports nothing of
  Lark's, which the same test checks.
- **The archived conversations** are `assistant/conversation/archive` (#43445). `Archive` owns the book, its lock, its
  loading and its settings row (`assistant.archived`), and what may not be archived. Readers get a `Snapshot`; an
  unreadable book is an error, never an empty one. `Archive.Set` archives and brings back, then runs what follows in
  order: the space's or the direction's end, the seen mark, the runtime cache, the hand-over of its open tasks, the
  shares. A flow that archives inside its own write stages an `Edit`: a direction's replacement (`StageEntry`) and the
  idle rotation (`SaveBeside`). The edit adds the archive's row to that write and takes effect once it is saved. After
  a failed save `Set` reads the book again, and the other two keep the one in memory. The settings own the commit and
  the lock that orders changes; the archive's lock is innermost and is not held while the store writes.
  `conversations.go` adapts the root's providers. Archguard's `TestConversationArchiveHasOneOwner` lists who else may
  name the row and who may stage an edit. Pins read the archive through the owner (`convpins`).
- **Delivery between conversations** is moving to `assistant/conversation/relay` (#43445), one group of operations at a
  time. The package owns how a message waits for its receiver: a queue holds each message once, what is saved in which
  order, what is put back when a save fails. The feature a message comes from decides its words, its identity and how
  long it is worth sending. What such a feature keeps beside the queue in `relayState` (the wake cap and the notes of
  `keptwatch`, the conclusions of `scheduledrun`, the failures of `deploymentwake`, the cards' wakes, supervision's
  pending signals, the conversations a conversation opened) is saved in the same write and not interpreted.
  A message enters a queue by `Enqueue` (it may join one that waits; the caller says whether a failed save gives it back
  or keeps it in memory for a later save), `Receiver.EnqueueOnce` (saved, and there once) or `EnqueueNoted` (with a note
  its feature keeps, such as the 24 hours of a deployment failure). `Outbox` is what one feature still has to say
  together with the queues its messages wait in: `Register`, `Settle`, `Restore`, `Withdraw`, `WithdrawAll`, `Replace`,
  `Revise`, `Move` and `Reassign` each change both in one save, and never take out or reword a message that is being
  sent or may have arrived. Supervision's signals go through it; which of them still hold, how two become one and which
  may be taken back is `supervisequeue`'s (`queued.go`). `Receiver.Wake` moves quiet messages into the queue at their time: with rows of their own,
  the queue is saved first and the rows are deleted after it, so a stop in between repeats a message and never loses
  one, and the wake done again finds the message queued and only deletes the rows. `Receiver.Release` moves all of them
  when the owner asks: queue, rows and wakes in one transaction. Which messages are due and how several become one is
  `keptwatch`'s (`move.go`). A queue is a `relay.Lines`: only the package can put a message in, take one out or change one,
  and everyone else reads copies; the load may mend what it just read (`Mended`). After a removal that could not be saved the head still waits, so the next look is at the
  time its attempt was given, not at once; what came of it is told once, at the first of these tries that has
  something to tell, and not after one that delivered it. The state and its lock still lie in the root; `relayReceiver` in
  `conversation_fanout.go`, `relayStock` in `state_cas.go` and `relayQueues` in `supervise_signals.go` lend them to the
  package, and move with them last. Archguard's `TestRelayStateAccess` lists every root function that touches them, by
  field and by type, so that an alias counts too, with the step that takes it away.
- **The idle fresh_segment rotation** is `assistant/autofresh` (#7891): the minute loop over the main conversation and
  the direction leaders the policy names, the fences a conversation passes before it rotates (idle long enough, no
  turn, card, queued input, compaction or switch), the probe of its active segment's compactions and items, the
  automatic `conversations_switch` batch that moves it onto a clean empty physical segment under the same logical
  conversation, what a settled batch leaves (cooldown, backoff, pruning) and the last rotation's receipt the logical
  switch's view shows. `auto_fresh_segment.go` moved with the codemod (`server/scripts/assistant_extract/autofresh.map`
  has the replay command and the hand edits). It holds no state (its cooldowns are the conversation switch book's
  `Rotations`), so the root makes it at each use through `s.autoFresh()` (`auto_fresh_segment_settings.go`), and
  `kernel/assembly` supplies its `Host` over `platform.Base` and registers its minute loop through `kernel/seam`; the
  `Service` gains no field and the component is the rotation book's `segmentrotate.Host`
  itself. Its `Host` asks in narrow words: the policy in force, the owner's roles (the main conversation, its route's
  machine and the leaders, as a value rather than the settings), a target's machine (none for an outside or ended
  direction, rather than the directions), whether the settings rotate a conversation, and a conversation's busy
  states. The policy stays in the root, read from the owner's saved settings and the manager's own config
  (`autoFreshSegmentPolicy` and `readAutoFreshSegmentConfig` in `auto_fresh_segment_settings.go`, which the settings
  files call). The root's integration tests of the policy and the
  switch stay in the root and read the persisted cooldown through `hooks.go`; the component's own tests run on a
  `platformtest.FakeBase`.
- **The independent session review** is `assistant/sessionreview` (#7891, #1808): the explicit, read-only review of one
  Agent session's change that the session's menu starts in a disposable snapshot, its acknowledged book (the
  manager's `assistant.session_reviews` setting, written with compare-and-set), its two routes, the tick that finishes,
  times out and samples the running reviews and expires the cards nobody answered, the reviewer's turn end, and the
  result card's Send and Dismiss. `agents_session_review.go` and `agents_session_review_cards.go` moved with the codemod
  (`server/scripts/assistant_extract/sessionreview.map` has the replay command and the hand edits). The book, once the
  `Service`'s own field, is the component's; the root reaches it through `s.sessionReviewComp()`
  (`sessionreview_wire.go`, with its `Host` over `platform.Base` and `platform.Routes`), which makes it on first use in
  the field that took the book's place, so the `Service` gains no field. It shares the automatic review's coordinator
  and runner, and asks the rest in its own words: the fleet's machine and its pending cards, the reviewer's start with
  the source session as its parent (the root builds the custody), whether a card refuses an answer, and the answer's
  resolution, so no root type is in its signatures. Two reads of the fleet's book stay in the root, because they hold
  the fleet's locks: the review cards already published, kept while the book cannot be read
  (`sessionReviewInteractions`), and the listing of a card among the phone's asks with its waiter
  (`startListedReviewWaiter`, behind the `Host`'s `AwaitListed`). `supervise_autoreview.go`, `supervise_signals.go`,
  `fleet_events.go`, `fleet_ix.go` and `tools.go` compile unchanged through one-line forwarders in the wire file, as
  does `service.go`'s call at a reviewer's turn end; `New` binds the component's routes itself
  (`s.sessionReviewComp().Routes()`). archguard's start-path and terminal-close checks read the component as they read
  the root. The root's integration tests run the review through a whole `Service` and reach the book's state through
  `hooks.go`; the component's own tests run on a `platformtest.FakeBase`.
- **The page routines** are `assistant/pageroutine` (#7891, #13020): a dashboard page's bound routine following its page
  (removing the page turns the routine off, restoring it turns it on again, deleting it for good deletes the routine,
  and a routine whose page is gone is deleted at start-up), the data grant a routine's run gets for its own page, the
  run's header and the checks that skip a run, and the routine's rule in the owner's words for a watch draft's preview.
  `pages_routine.go` moved with the codemod (`server/scripts/assistant_extract/pageroutine.map` has the replay command
  and the hand edits). It holds no state, so the `Service` gains no field: the root makes it at each use through
  `s.pageRoutine()` (`origins.go`), and `kernel/assembly` supplies its `Host` over `platform.Base` and
  `platform.SessionLookup`. The routines are the schedule's tasks
  and the pages are the views', so its `Host` hands over those two components, as the schedule's hands over the
  knowledge and the models; the rest are narrow questions in its own words, and the constructor reads the origin book
  and answers a session's recorded origin as values, so no root type is in its signatures. The views and the schedule
  ask it through the root's adapters of their own `Host`s, which do not widen. The origin, task and pending-start
  entries stay in `origins.go`, the start entry in `start.go`, the run-recorded entry in `schedule_wire.go`, the guard
  identity and grant entries beside their capture in `dispatch_guard.go`, and the revision invalidation in
  `mcp_tools_changes.go`; their production and test callers keep the same names. The root's integration tests
  (`pages_routine_test.go`) run the
  routines through a whole `Service` and the pages' tool and stay in the root, with the run header's prompt goldens; the
  component's own tests run on a `platformtest.FakeBase`.
- **The Core Task's record tools** are `assistant/task/records` (#7891; step 1 of the move plan on #19908): the MCP
  tools through which a conversation reads and changes a task's gates (`task_gates`), links (`task_links`), decisions
  (`task_decisions`) and external run (`task_external_run`), with their argument checks, the owner's confirmation before
  a change, and their replies. `task_tool_records.go` moved with the codemod
  (`server/scripts/assistant_extract/records.map` has the replay command and the hand edits, so an open branch of #19908
  can replay the move). It holds no state, so the root makes it at each use through `taskRecordsOf(s)`
  (`records_wire.go`, with its `Host` over `platform.Base`), and the `Service` gains neither a field nor a method. Its
  `Host` asks in narrow words: the task a tool names as its id, its title and whether it is closed rather than the
  `Todo`, a gate as its record, the task as written, and the decisions store's absence as its error. `task_tools.go`
  (#19908's lane) compiles unchanged through one-line forwarders. The rest of the Core Task's root code stays: the reads
  (`task_reads.go`) and the stages (`task_stages.go`, `task_stage_kind.go`) read and write the to-do book, the task view
  and revision books, the reports' stage book and the fleet's interactions under their locks. The root's integration
  tests of the tools stay in the root; the tools' own tests are the component's, on a `platformtest.FakeBase`.
- **The Core Task's write routes** are `assistant/task/routes`, beside its read routes (#7891; step 1 of the move plan
  on #19908): they install a task's write routes behind the kernel's setting and an extension's scope, and answer the
  quiet write, the owner's check before a task's links and prerequisites, a missing task's 404 and the link routes'
  errors. `task_writes.go` and `task_links.go` moved with the codemod (`server/scripts/assistant_extract/taskroutes.map`
  has the replay command and the hand edits, so an open branch of #19908 can replay the move). They hold no state, so
  the root makes them at each use through `taskRoutesOf(s)` (`taskroutes_wire.go`, with their `Host` over
  `platform.Base` and `platform.Routes`), and the `Service` gains neither a field nor a method. Their `Host` asks the
  to-do book in narrow words: whether an extension may see a task, an edit answered as the task written, whether a task
  is found, and the book's error when it cannot be loaded. `service.go`, `bus.go` and the to-do and task files (#19908's
  lane) compile unchanged through one-line forwarders. The root's own part of the writes and links stays in
  `taskroutes_wire.go`: the task as written from the root's `Todo`, and the root's side of `assistant/task/taskapp`'s
  `Host` (the inbox commit, the repository links), which read and write the to-do book under its locks. The root's
  integration tests of the routes stay in the root; the routes' own tests are the component's, on a
  `platformtest.FakeBase`.
- **Tell Health** is `assistant/healthtell` (#7891, #14714): the host side of the claimed Health extension's Tell
  delivery, reached through `host.health.*` (`bridge.go`). The extension keeps the sentences, their order and their
  attempts; this component chooses the ongoing chat, the day's training chat or a new Health conversation and sends at
  most once per key on the manager's send ledger (`claimed.go`, `sent_messages`). It also keeps the two chat pointers
  and the claimed tools and cards. The root reaches it through `s.healthTell()`, which makes it on first use in one
  atomic pointer field, and `kernel/assembly` supplies its `Host` over `platform.Base`: the assistant's machine, whether
  a training chat is still open in the Health space, one send and a signed-in start. The schedule's adapter asks the component for the training chat. The root's integration tests deliver
  through a whole `Service`; the component's own tests run on a `platformtest.FakeBase` and on a claimed database.
- **The development update** is the leaf package `assistant/devupdate` (#7891): the loop with which a manager that runs
  on its own follows the build its node received (a development or a published one), waits until the manager may stop
  and stages that build's manager program, which the assistant's run (`main.go`) then cuts over to.
  `development_update.go` and its test moved with the codemod (`server/scripts/assistant_extract/devupdate.map` has the
  replay command and the hand edits). It uses no `Service` member, so it has no `Host`, no wire file and no `Service`
  field: `main.go` calls `devupdate.Follow` with the root's idle check as a `func(context.Context) idleness.Report`.
- **The entity graph** is `assistant/entitylinks` (#7891): the flat peer graph of `docs/assistant/execution-pools.md`
  (the resources, the links between sessions, resources and extensions' nodes, and the parent links' cycle check, kept
  in `persona_settings` under one revision), its routes under `/api/v1/entities/`, and the links a session start asks
  for, kept all together or not at all. `entity_links.go` moved with the codemod
  (`server/scripts/assistant_extract/entitylinks.map` has the replay command and the hand edits). It holds no state, so
  the `Service` gains no field: `kernel/assembly` constructs it once during `assistant.New` on a `Host` over
  `platform.Base` and a kernel-backed route port. One query reads `entities.graph`, `entities.graph.state`
  and both row revisions. Resource visibility uses the links from that same snapshot. Every edit checks both row
  revisions in `CompareSettingsRevisions` and advances the public graph revision once in the same transaction.
  On conflict the component reloads the graph and rechecks the edit, including missing resources and parent cycles.
  The database coordinates writers across component instances. The `Host` supplies the reading extension's request,
  whether a request may write, and whether a session is hidden from the reader; `kernel/assembly` adapts those questions
  to narrow root functions. The session lists' visibility rule stays in the root behind `entityHidesSession`: an
  assistant conversation's categories, any other session's space. The component registers its six routes and the
  `entities.session_links` bus method through `kernel/seam`, so `bus.go` keeps no central case. The root's integration
  tests drive the real `Service` and `entities.session_links`.
  The `entitylinks/entitylinkstest` test kit checks the same visible resources, links and revision through the
  service and the component's routes on a `platformtest.FakeBase`. It needs no production test hook.
- **The Task Workspace board's projection** is `assistant/task/workspace` (#7891; step 2 of the move plan on #19908):
  the To-dos board's status groups with goal folding, its direction groups, sidebar tree and counts, its project groups,
  a to-do's effective direction, and the projected-view predicates they share. `todo_board_projection.go` moved with the
  codemod (`server/scripts/assistant_extract/workspace.map` has the replay command, which runs only after the two
  commits that prepared the root's side, and the hand edits). It uses no `Service` member and holds no state, so it is a
  package of functions with no `Host`: it reads a listed to-do through `workspace.Row` and `workspace.DirectionRow`,
  which the root's listed rows answer in `todo_board_rows.go` (the section from `classifyBoardSection`, the owner from
  the direction tree's `taskOwner`), and the names the rest of the root calls it by stay as one-line root functions, so
  the files of #19908's lane compile unchanged. The rest of the board's root code stays: the section of a listed to-do,
  the board's pending decisions (`todo_board_contract.go`), the to-do book's index (`todo_read_neighborhood.go`), the
  view's mapping to the root's triage, the push attention gate and the module's port (`modules_task_workspace.go`). The
  root's board tests build the root's listed rows and stay in the root; the package's own tests run on fake rows.
  Its read views joined it in the second part of step 2: a to-do's causal trace (the legacy `/trace` route) and journey
  with the adaptive visual's route, and the merge train's queue view with its route. `todo_causal_trace.go` and
  `todo_mergetrain_wiring.go` moved with the codemod (`server/scripts/assistant_extract/taskworkspace.map` has the
  replay command, which runs after the commit that prepared the root's side, and the hand edits, so an open branch of
  #19908 can replay the move). They are a `workspace.Component` on a `Host` over `platform.Base` and `platform.Routes`;
  it holds no state, so the root makes it at each use through `taskWorkspaceOf(s)` (`taskworkspace_wire.go`) and the
  `Service` gains no field. The views read a to-do as a `workspace.TraceTask` and the merge train's to-dos as
  `workspace.MergeTrainTask` rows, which the root answers for a `Todo`, and the trace route answers
  `assistantwire.TodoCausalTraceResponse`, so no root type is in the package's signatures. The root's side keeps what
  reads the to-do book or its rows: the merge train's observation times on a to-do's stage and its entries from the
  to-do's PR facts, the open to-dos with a PR and their PR exclusions, a to-do's places in the started plans' queues,
  whether it waits on the owner and its one-hop neighbours. `todos.go`, `todo_view_routes.go` and
  `modules_task_workspace_orchestration.go` compile unchanged through one-line forwarders in the wire file. The rest of
  step 2's second part stays in the root for now: the topology writes and ops hold the to-do book's write lock and edit
  `Todo` rows, the write conflicts read the plans and carry the supervise signal, the decision batches answer the asks
  through acceptance's locked paths, the reorganize has an open pull request, and the module's governance and
  orchestration ports are methods of the root's module port over all of these. The root's trace and merge train tests
  run the views through a whole `Service` and stay in the root; the package's own run on a `platformtest.FakeBase` with
  a fake `Host`.
- **The execution gates' rules** are `assistant/task/gates` (#7891; step 3 of the move plan on #19908): the rules of the
  Core Task's gates that read no to-do, which are the blockers several to-dos wait on together, the normal form of a PR
  a blocker waits for, the `blocked_by_pr` URL list, which resolution of a to-do's blockers came last, and the
  weakest-link delivery gate over a task's target repositories with the "waiting on a PR" it shows.
  `todo_blockers_engine.go` and `todo_repo_gate.go` moved with the codemod
  (`server/scripts/assistant_extract/gates.map` has the replay command and the hand edits, so an open branch of #19908
  can replay the move). It uses no `Service` member and holds no state, so it is a library with no `Host`, and the
  `Service` gains no field. `gates_wire.go` keeps the root's side: `projectRepoGate`, which reads the root's `Todo`,
  the gate states' root names, and one-line forwarders through which the files of #19908's lane and
  `todo_after_ready.go` compile unchanged. The rest of the gates stays in the root: the blockers' reconciliation and the
  PR watch (`todo_blockers_reconcile.go`, `todo_blocker_pr_watch.go`) read and write the to-do book and hand a resolved
  round to supervision, and `acceptance_loop.go` reads the PR observations through the `Service`; the start readiness
  (`todo_readiness.go`) is read through unexported fields by the root's start, placement and projection code; the gate
  routes (`todo_blockers_routes.go`) write through the to-do book's topology write. The root's integration tests stay
  in the root; the rules' own tests are the package's.
- **The supervised task's restart recovery** is `assistant/task/recovery` (#7891, #16099; step 4 of the move plan on
  #19908): the checkpoint of a linked, supervised Agent seen working, its reset when the task makes progress or
  completes, and the sweep that resumes the Agent of a task a manager or computer restart interrupted, or reports the
  task to its supervisor, over the ledger and policy of `assistant/todo/runtime`. `todo_recovery.go` moved with the
  codemod (`server/scripts/assistant_extract/taskrecovery.map` has the replay command and the hand edits, so an open
  branch of #19908 can replay the move). It holds no state, so the root makes it at each use through
  `taskRecoveryOf(s)` (`taskrecovery_wire.go`, with its `Host` over `platform.Base`), and the `Service` gains no field.
  Its `Host` asks in narrow words: the task's conversation and whether it may be recovered now rather than the `Todo`,
  the open asks as a set of task ids, the supervisor's report as the checkpoint, and a stopped Agent's resume as one
  call, so no root type is in its signatures. The supervision sweep, the task starts, the reviews and the to-do tools
  compile unchanged through one-line forwarders in the wire file. The rest of step 4 stays in the root for now: the
  delivery outbox and the PR delivery send the supervisor's signals and the relay's messages, the context handoff and
  snapshot and the continuation guards serve the continuation that waits for #26817, and the plan recovery reads the
  task plan's centre file. The root's integration tests (`todo_recovery_test.go`) run the recovery through a whole
  `Service` and stay in the root, reaching the delivery's session check through `hooks.go`; the component's own tests
  run on a `platformtest.FakeBase`.
- **The notify decision gate** is `assistant/notifygate` (#7891): the decision-rights gate that says which
  `notify_user` and `phone_notify` calls may ring the phone (an owner-subscribed scheduled or watch task, a one-time
  `owner_quote` verified against the owner's own recent words: a message they typed in the conversation, or their answer
  on one of its `ask_user` cards as the card history records it, `card_answer_quote.go`), the same gate under push grading and
  attention mode for `phone_notify`, the conversations whose scheduled tasks are internal, the gate's arguments in the
  phone's `phone_notify` schema and the answer a held `phone_notify` gives. `notify_decision_gate.go` moved with the
  codemod (`server/scripts/assistant_extract/notifygate.map` has the replay command and the hand edits). It holds no
  state, so the `Service` gains no field: the root makes it at each use through `s.notifyGate()`
  (`push_quiet.go`; `kernel/assembly/notifygate.go` supplies the `Host` over `platform.Base`). Its `Host` asks in
  its own words, so no root type is
  in its signatures: the task a conversation was opened for rather than the origin book, the main and supervisor
  conversations rather than the settings, and the one book of owner requests that rang (`quotes.go`'s `Quotes`, held by
  the root's notifications book, `push_delivery_followup.go`). A tool about to notify asks a `Reserving` gate: checking a
  request and holding it is one step, so parallel calls that quote it cannot both ring, and the caller's deferred
  `Release` gives it back unless the notice went out (`Use`).
  `card_layers.go`'s two card sources (its test parses that file by name) and `fleet_push.go`'s `reportLead` are
  handed to `New`, so none is copied. `fleet_tools.go` and `tools.go` compile unchanged through one-line forwarders
  in the wire file, and the schedule's adapter asks the component for the internal callers. The hub's low-distraction
  switch as the assistant honours it (`push_quiet.go`) and a track's push_cap (`track_attention.go`) joined the gate
  later, with the codemod (`server/scripts/assistant_extract/notifyquiet.map`): the switch's override for tests is the
  `Service`'s `pushQuiet` field, whose type `quietSwitch` is an alias of the component's `Quiet`, handed to `New`; the
  `Host` reads the registry's tracks as the component's `Track` (the root's `trackRow`, `tracks_api.go`) and a
  conversation's space, and the push levels' rules are `trackdispatch`'s. The root keeps both files' names for its
  side: `quietModeOn`, `leaderReportLevel`, `capTrackPush` and `anyTrackCapped` forward to the component, and
  `quietHoldsAsk`, `askKind`, `cappedLevel` and `cardPush` stay, so their callers (`acceptance_ask.go`,
  `todo_v2_attention_gate.go`, `fleet_push.go`, `service.go` and the rest) are unchanged. The root's integration tests
  run the gate through a whole `Service` (the tools, the schedule's live rounds, the tracks' caps, the low-distraction
  switch, the notifications log) and reach one unexported step and the switch's override through `hooks.go`; the
  component's own tests run on a `platformtest.FakeBase`.
- **The information tagging** is `assistant/infotag` (#7891): a conversation's information categories (its track's
  floor and what was tagged since, which only the user takes away), the tagging of each turn after it ends and of a
  text on its way out by the `info.tag` use, and the reads of those categories. `info_tag.go` moved with the codemod
  (`server/scripts/assistant_extract/infotag.map` has the replay command and the hand edits). It holds no state of its
  own: the kept answers with their failure book (`infotagcap`) and the turns waiting to be tagged (`infotagwait`) stay
  the `Service`'s fields, which its `Host` hands over, so the `Service` gains no field and `service.go` is not edited.
  The root makes it at each use through `infoTagOf(s)` (`info_use.go`), and `kernel/assembly` supplies its `Host` over
  `platform.Base` and `platform.SessionLookup`. The `Host` asks in its own words: the categories the manager knows with
  their version, a conversation's track, a track's floor and its focus (the registry entry's default categories and
  tag focus), the models and the two books. The root keeps its own normalization of categories (`normalCategories`,
  in `track_registry.go`, which a dozen of its files call, `start.go` and `track_kinds.go` among them) and the uses of
  what was tagged (`info_use.go`). `service.go` calls the settled-turn entry in `info_use.go`, and
  `memory_assemble_entry.go` names `infotag.CategoryStore` and `infotag.StoreTimeout` directly. The root's integration
  tests run the tagging through a whole `Service` and reach
  the turn's budget and a direct tagging through `hooks.go`; the failure text and the budget's default are the
  component's own tests, on a `platformtest.FakeBase`.
- **The next-message suggestion** is `assistant/suggestnext` (#7891): when a turn ends, the next step the agent's
  final work report offers, or for an opted-in chat an app has open, one line the small model proposes; kept per
  session until a new turn or a message takes it away, and shown on the session lists with the fill-only treatment of
  a risky suggestion. `suggest_next.go` moved with the codemod (`server/scripts/assistant_extract/suggestnext.map`
  has the replay command and the hand edits). The suggestions' book is the component's; the root reaches it through
  `s.suggestNext()`, which makes it on first use in the `Service` field that held the book, so the `Service` gains no
  field. `kernel/assembly` supplies its `Host` over `platform.Base`. Its
  `Host` asks in its own words: whether the switch is on (so `Settings` stays out of it), whether an app has the
  session open, whether the turn failed, the last turn of a list, one item whole, and the reply's final work record;
  the root's helpers behind them stay in their files, so nothing is copied. The risky words the work agents share
  reach `Decorate` as a func value from the root. `fleet_sessions.go` and `service.go` call `Suggestions`, `TurnEnded`
  and `Drop` directly. The root's integration tests run the suggestion through a whole `Service` and
  reach it through `hooks.go`; the pure tests, and those of the book on a `platformtest.FakeBase`, are the component's.
- **The supervision's routine digest policy** is `assistant/task/supervision` (#7891, #24025; the first part of step 5
  of the move plan on #19908): the policy the saved settings make, the small model's fail-open verdict on whether a
  notice can wait, the wake a to-do's P0 priority forces, and when the pending notices are due under the enabled digest.
  `supervise_digest_policy.go` moved with the codemod (`server/scripts/assistant_extract/supervision.map` has the
  replay command, which runs after the commit that prepared the root's side, and the hand edits, so an open branch of
  #19908 can replay the move). It holds no state, so the root makes it at each use through `taskSupervisionOf(s)`
  (`supervision_wire.go`, with its `Host` over `platform.Base`), and the `Service` gains no field. It reads a
  supervision signal only as a `supervision.Notice`, which the root's `digestSignal` answers for a `superviseSignal`
  (recording the policy's verdict on the signal itself), and its `Host` asks only for a to-do's title and priority and
  the small model, so no root type is in its signatures. The policy in effect stays the root's record
  (`supervisionDigestPolicy`), filled from `PolicyOf`'s values, so the component exports no record. The digest, its
  gate, the signals, the dedup and the settings compile unchanged through one-line forwarders in the wire file. The rest
  of step 5 stays in the root for now: the gate and the batch hold and release the supervise book's signals under its
  lock, the signals declare `superviseSignal` and the supervise book that the root's other supervise, task and to-do
  files use directly, the dedup and the queue reserve and requeue those signals in the relay book, the duplicate hints
  read the to-do book and the plan, and the review delivery is held by `supervise_review.go`, which waits for #24898.
  The root's integration tests run the policy through a whole `Service` and stay in the root; the component's own tests
  run on a `platformtest.FakeBase` with fake notices.
- **Smart Categories** are `assistant/todo/categories` (#7891, #21001; step 8 of the move plan on #19908, its first
  PR): the manager's catalog of to-do categories, the rules that file a to-do after each committed change, the opt-in
  model queue for a to-do no rule matched, and the owner's routes that read and save the catalog, correct a to-do's
  category and learn a rule from the correction (`docs/assistant/todos.md` "Smart Categories"). `todo_categories.go`,
  `todo_category_model.go` and `todo_category_routes.go` moved with the codemod
  (`server/scripts/assistant_extract/todocategories.map` has the replay command, which runs only after the two commits
  that taught the codemod a target under `assistant/todo`, which holds no Go package, and prepared the root's side; and
  the hand edits, so an open branch of #19908 can replay the move). The category book is the component's; the root
  reaches it through `s.todoCategories()` (`todocategories_wire.go`, with its `Host` over `platform.Base` and
  `platform.Routes`), which makes it on first use in the `Service` field that held the book, so the `Service` gains no
  field. Its `Host` asks in its own words, so no root type is in its signatures: a to-do as its rules read it
  (`categories.Todo`, whether it is a concern and its signals) rather than the root's `Todo`, the to-do book loaded, the
  models, and a change to tell the lists. The to-do's side stays in the wire file: the signals read from the to-do,
  the Inbox item it came from and its repositories, and the categories the to-do lists and details show. The files of
  #19908's lane compile unchanged through one-line forwarders in the wire file. The rest of step 8 stays in the root
  for now: the Personal To-dos port (`modules_personal_todos.go`, `modules_personal_todo_delegate.go`,
  `modules_personal_todo_handoff.go`) reads and writes the to-do book's rows under its locks, and the Reminders import
  (`todo_imports.go`) keeps its batch lock and its storeless links in `todos.go`'s book. The root's integration tests
  (`todo_categories_test.go`) run the categories through the to-do routes and the stores and reach the classifier and
  the queue through `hooks.go`; the rule precedence test and the component's own tests, on a
  `platformtest.FakeBase`, are the component's.
- **manager.json's reader** is the leaf `assistant/ownconfig` (#7891): the sections of the manager's `manager.json`
  that the hub's hello used to carry (whose assistant it is and where it runs, the Agents business's limits, the
  knowledge base, the models, the hook timeout and the project review), read and checked, and laid over the hello
  section by section. `ownconfig.go` moved with the codemod (`server/scripts/assistant_extract/ownconfig.map` has the
  replay command and the hand edits), after the project review's section, its check and its reference pattern joined
  it from `project_review.go`. It uses no `Service` member, so it has no `Host`, no wire adapter and no `Service`
  field; it declares `application` because it reads the file and imports `commandgate` and `segmentrotate`. The bound
  of `assistant.supervision_batch_minutes` stays the root's (`supervise_batch.go`) and is handed to `Read`, so it is
  not copied. Callers in `main.go`, `service.go`, `bus.go`, the other root files and tests call `ownconfig.Read` and
  `ownconfig.ReadCommandGatePolicy` directly with that bound; the former `managerjson_wire.go` aliases and forwarders
  are gone. `bus.go` and the root's tests call `Over` where they called `over`. `project_review.go`'s
  `projectReviewConfig` is an alias of `ownconfig.ProjectReviewConfig`, and it checks its references with
  `ownconfig.IsProjectReviewRef`, over the package's one pattern, which stays unexported so that no importer can swap
  it. The pure tests are the package's own; those that go through `BusHub` or the `Service` stay in the root.
- **The transcription for extensions** is `assistant/exttranscribe` (#7891): an extension granted the transcription
  scope hands its own audio, a piece at a time, to the transcription the owner chose for meetings, on the
  contribution's replay mode, and gets the sentences back (#8485, `docs/extensions/extensions.md` "Transcription for
  extensions"); with it, the job dial that a meeting's passes (through the recording module's host) and dictation use
  too. `extension_transcribe.go`, `meeting_transcribe_ext.go` and `meeting_transcribe_job.go` moved with the codemod
  (`server/scripts/assistant_extract/exttranscribe.map` has the replay command and the hand edits). `Ready`
  (`readiness.go`) says whether transcription can be used now, for a meeting and for dictation; the `Service` keeps it as
  `transcriptionReady`. The component itself holds no state:
  the jobs running now stay the `Service`'s `extTr`, which its `Host` hands over, and the `Service`'s `extTr` and
  `trans` keep their names with the component's `Jobs` and `Transcribers` types, so the `Service` gains no field. The
  root makes it at each use through `s.extTranscribe()` (`extensions.go`), and `kernel/assembly` supplies its `Host`
  over `platform.Base`. The `Host` asks in its own words: the jobs, the
  contributions, and the contribution a job dials now (the meetings' choice's reference, so `Settings` stays out of
  it). The info probe's timeout is `InfoTimeout`, which the root hands to `New`, and the strict params
  decode is a copy of `conversations_rpc.go`'s in `shared.go`. `bus.go` reaches `Request` through the
  `transcriptionRequest` entry in `extensions.go`; `recording_host.go` and the dictation socket's Host (`sockets.go`)
  dial through the component directly. archguard's bus guard reads the
  component's `Request` as one more function `BusHub.request` hands the method to. The root's integration tests run
  the jobs through a whole `Service` on a fake contribution and reach a job's times and the jobs held through
  `hooks.go`; the calls' validation and the log's label are the component's own tests, on a `platformtest.FakeBase`.
- **The workout uploads** are `assistant/workouts` (#7891): the host side of the phone's report of a finished workout.
  `POST /api/v1/assistant/health/workouts` checks who sends and how much, and hands the report to the claimed Health
  extension without the schedule's lock. The extension checks the report, asks for its one-off task through
  `host.health.workout.task` (`EnsureClaimedTask`) and keeps its receipt; for an extension before 0.1.22
  `healthhost/compat_workouts.go` makes the task and names it in the upload. Before the schedule deletes or prunes such a
  task, `KeepReceipt` records the workout in the manager's send ledger (`sent_messages`); when that write fails the
  task stays, and a recorded workout never gets a second task, whatever became of the extension's receipt. The component
  also assembles the strength report's prompt again when the task runs. It holds no state: `s.workouts()` in `health.go`
  makes it at each use through the function ports and `Host` adapter in `kernel/assembly/workflows.go`. The root's
  integration tests upload through a whole `Service` and a fake extension that asks for the task as the real one does.
- **The secret cards** are `assistant/secrets` (#7891): the password card (`secret_run`), whose commands the target
  computer's node runs with the password the user typed into it, and the 1Password store (`secret_store`), one write
  of sealed fields the user approved on a card, prepared and then committed by the Agent's CLI
  (`docs/assistant/assistant.md` "Password card"). `secret_run.go` and `secret_store.go` moved with the codemod
  (`server/scripts/assistant_extract/secrets.map` has the replay command, which runs after the commit that prepared the
  root's side, and the hand edits). Its one state is the approved writes: the `Service`'s `storeApprovals` keeps its
  name with the component's `Approvals` type, which `New` is handed, so the `Service` gains
  no field. The root makes it at each use through `s.secretCards()` (`secret_handoff.go`), and `kernel/assembly`
  supplies its `Host` over `platform.Base`. The `Host` asks in its own words: the ask on the manager's
  own secret or form card (the card's source stays tagged in the root, where `card_layers_test.go` reads it), the
  device the hub vouched for on a hand-off card's claim (the claim stays in the root), the three card waits the root's
  tests shorten, the machines, the sessions and the provider values. `secretRunCardWait` and `errSecretRunEnv` stay in
  `secret_handoff.go`; the latter is only read by `fleet_ix.go` and `fleet_routes.go`, and the session-ledger check
  lives in `fleet_sessions.go` beside the reads it combines.
  `tools.go` and `fleet_tools.go` keep the two tool entries in `secret_handoff.go`. The root's integration tests run the cards through a whole `Service`
  (the fleet rig, the hand-off rig) and reach the outcome's shape, its statuses and the store's arguments through
  `hooks.go`; the checks before the card, the card's summary, its endings and the approved writes kept across the
  component's uses are the component's own tests, on a `platformtest.FakeBase`. What `agent_start`'s answer says of a
  secret hand-off's variables once their values are read after its card (`handoff.go`: each failure's cause in words,
  the others `not_handed`, the `granted` list) joined the component later (#30248), with its tests; the root's
  `secret_handoff.go` keeps the card, the reading and the staging.
- **The built-in manager's own database** is the leaf `assistant/owndb` (#7891): where the built-in manager runs (its
  own database once its data moved there, else the hub's), the provisioning of that database (a second database in the
  hub's Postgres server or a container of its own), the one move of its data with its free-space check, the share a
  manager on the hub's database holds, and `drop-shared-tables`' drop of the stale copy (`docs/server/server.md` "The
  default manager's own database"). `owndb.go`, `drop_shared.go`'s drop and the OS-split free-space check
  (`freespace_unix.go`, `freespace_other.go`, with their build constraints) moved with the codemod
  (`server/scripts/assistant_extract/owndb.map` has the replay command and the hand edits). It uses no `Service`
  member, so it has no `Host`, no wire adapter and no `Service` field; it declares `application` because it reads the
  environment and opens databases. `main.go` calls it itself. `assistant/owndb/search_reindex.go` followed later
  (`server/scripts/assistant_extract/dbleaf.map`): where the built-in manager runs now, making nothing
  (`BuiltinDatabaseNow`), and the emptying of a manager's chat search index for `search-reindex` (`ResetChatSearch`).
  The built-in manager's database maintenance commands live in `managercli/database_commands.go`: they read `hub.json`
  through `managerhost.ReadHubConfigAt` and call the leaf directly (`dropSharedCommand`, `searchReindexCommand` and
  `builtinDatabaseURL`). `internal/manager` calls `owndb.ResetChatSearch` directly for a manager made in the app. The
  leaf's tests, the database ones included, are its own, on a fixture with the parts of the root's database kit they
  use; `managercli/database_commands_test.go` drives the commands against scratch databases it makes and drops; the
  root's `owndb_test.go` keeps that kit, which its other tests share,
  and the second database's name test, which reads `ownDatabaseName` through `hooks.go` because the legacy name it
  checks is registered for that path only.
- **The manager's deep-health report** is in the leaf `assistant/dbpools` (#7891), beside the connection pools that
  package configures: `HealthDeep` answers `assistant.health_deep` (#18578, #18792) with the pools' telemetry, the aged
  idle-in-tx transactions, the lock waits and a `SELECT 1` on the control pool. `assistant/dbpools/health_deep.go` and
  its test moved with the codemod (`server/scripts/assistant_extract/dbleaf.map`). It takes the store and the extensions
  as values and type-asserts them as before, so it has no `Host` and no `Service` field; `bus.go` calls it.
- **The calls going on now** are `assistant/livecalls` (#7891, #21320): which of the owner's devices is on a call, the
  conversation it talks in and since when (`docs/assistant/voice.md` "Calls going on now"), with the registry's routes
  (the list, the voice extension's reports and ends, another device's end), the review meeting's call the urgent calls
  register, and the sweep that tells the apps of a call no longer reported. `live_calls.go` moved with the codemod
  (`server/scripts/assistant_extract/livecalls.map` has the replay command and the hand edits). Its one state is the
  registry: the `Service`'s `calls` keeps its name, its type being the root's alias of the component's `Calls`, which
  `New` is handed, so the `Service` gains no field. The root makes it at each use through `s.liveCallsOf()`
  (`livecalls_wire.go`, with its `Host` over `platform.Base` and `platform.Routes`). Beyond those, the `Host` asks only
  for the apps' `live_calls` message, which the root's adapter builds and sends with the receiver `s`, where the hub's
  `TestBroadcastTypes` reads it; a device's name is the hub's `devices.describe`, through `AppCall`. `New` binds the
  component's routes itself (`s.liveCallsOf().Routes()`), and the urgent-call assembly port reaches it through the
  root's review-call callback in `urgent_call_rules.go`. The root's `TestLiveReviewCall` answers a review call through
  the urgent calls' state route on a whole `Service` and reads the registry through `hooks.go`; the registry and the
  routes
  are the component's own tests, on a `platformtest.FakeBase`.
- **The saved places** are `assistant/savedplaces` (#7891, #1598): the places the user names (home, the office) with
  their coordinates and reminder radius, kept in the manager's settings (`assistant.places`), the routes the app adds,
  changes and deletes them with (`/api/v1/assistant/places`), and the `list_places` and `save_place` tools
  (`docs/apple/phone-tools.md` "Saved places"). `places.go` moved with the codemod
  (`server/scripts/assistant_extract/savedplaces.map` has the replay command and the hand edits). The component takes
  only a `func() platform.Store` accessor, reads the current store on each use and keeps the lock under which one
  change at a time reads, changes and writes the places. `kernel/assembly` constructs it once while `assistant.New`
  runs, before the seam registry is sealed and before optional modules load; the component's `Register` installs the
  four routes and both `list_places` and `save_place` through `kernel/seam`, and `tools.go` answers `save_place` through
  the registry rather than a central case. The root's integration tests run the tools through its dispatch and take
  only the place limit from `hooks.go`; the routes, the lock each change holds and both registered tools are the
  component's own tests.
- **An existing Lark /agent conversation following its purpose's model** is `assistant/larkagentmodel` (#7891): before
  each new input to such a conversation it applies the Lark /agent purpose's binding when the conversation's execution
  stays the same, and otherwise queues one automatic first-turn switch onto the purpose's launcher in the conversation
  switch book, behind which the input waits. `models_lark_agent_existing.go` moved with the codemod
  (`server/scripts/assistant_extract/larkagentmodel.map` has the replay command, which runs after the commit that
  prepared the root's side, and the hand edits). It holds no state, so the root makes it at each use through
  `s.larkAgentModel()` (`logical_switch.go`), `kernel/assembly` supplies its `Host` over `platform.Base`, and the
  `Service` gains no field. Its `Host` asks in narrow words: whether a conversation is a Lark /agent one and whether
  its origin is the unified larkx channel's (two reads of the origin book under its lock, which stay in `origins.go`),
  the execution identity the node resolves for a launcher and whether it prepares a segment (rather than the logical
  switch's target), what a conversation runs on now and the agent a session row runs (`logical_switch.go`'s, not
  copied), and the models, the switch book and the logical send's model step. `start.go` calls the model steps on the
  component directly, while the inherited-model key stays as a root constant in `logical_calls.go`. The root's tests
  of it send through a whole `Service`
  (the model and conversation switch rigs), one of them queuing the switch through `hooks.go`; the component's own
  tests hold its decisions to a `platformtest.FakeBase`.
- **Logical history's navigation reads** (#7891): a logical conversation's user-input previews and its window of
  items around a position, each read across the conversation's segments (`logical_navigation.go`), moved into
  `assistant/logicalhistory` as `navigation.go` with the codemod (`server/scripts/assistant_extract/lognav.map` has
  the replay command and the hand edits). The component's `Call` already took both methods but handed them back to the
  root through its `Host`; it now answers them itself, so the `Host` loses those two methods and gains none: the reads
  ask for a missing transcript and an unwritten segment through the answers it already had (`logical_devices.go`'s,
  not copied). No wire file, `Service` field or forwarder comes with it. The former root `logical_navigation_test.go`
  now runs beside the component as `navigation_root_test.go`, with a narrow node-read Host and the real
  logical-conversation rows; the component's own test holds the requests' refusals to a `platformtest.FakeBase`.
- **The BotMux Owner Union ID** is `assistant/botmuxowner` (#7891): the id the computers' botmux sends speak for when
  botmux takes actor "owner" (Settings › Agents, `docs/integrations/engines.md` "botmux"), kept with the other Agents
  display settings: its read and save, the hub-wide read for a manager that is not the default one, `node.configure`
  on each new connection (the models' `NodeConnectCalls`, through their `Host`'s `BotmuxOwnerNodeCall`) and on each
  change to every computer online, and `GET /api/v1/agents/botmux-owner-candidates`, the suggestions merged from the
  computers' `bots.json`. `agents_botmux_owner.go` moved with the codemod
  (`server/scripts/assistant_extract/botmuxowner.map` has the replay command and the hand edits), and the root keeps
  no file for it. Its one state is the lock that serializes a change's pushes: the `Service` holds the component in
  the field that held the lock, made on first use through `s.botmuxOwner()` (`agents_display.go`, with its `Host` over
  `platform.Base` and `platform.Routes`: whether the assistant runs a fleet, whether a computer waits to be confirmed,
  and the computers' list and node calls). The adapter reads the `Service`'s devices when it is called, never when the
  component is made. The display settings' routes (`assistant/agentprefs`, through its `Host`'s `BotmuxOwner`),
  `agentRoutes` and the models' `Host` name the component themselves, with no forwarder left. The three
  `TestBotmuxOwner*` tests stay in the root, in `agents_display_test.go`: they run the display settings' `PUT` and the
  models' new-connection calls on a whole `Service`, and `scripts/ci/server.sh`'s `persona_without_lark` step runs the
  root's tests that match `Bot`; they read the suggestions' type and wait through `hooks.go`. The suggestions' merge
  and the hand-over are the component's own tests, on a `platformtest.FakeBase`.
- **The Agents display settings** are `assistant/agentprefs` (#7891; Settings › Agents): `GET` and `PUT
  /api/v1/agents/display-settings` (`assistantwire.AgentsDisplay`), the choices the Agents list is shown with (BotMux
  sessions, the herdr tab name, sorting by activity, the filter, keeping seen Unread, the grouping, the sort, the row
  style and quiet mode for Agent-introduced Unread), the quiet mode's cache (a computer's manager with no store reads
  it again from the hub after 30 seconds), and the fleet book's sub-book of the hub's pins and deleted-session notes,
  which the fleet's reads filter by. The settings' part of `agents_display.go`, `fleet_deleted.go` and `fleet_pins.go`
  moved with the codemod (`server/scripts/assistant_extract/agentprefs.map` has the replay command, which runs after
  the commit that put the settings in a file of their own, and the hand edits). Its state is the cache and the two
  sub-books: the fleet book holds the component in one field, `prefs`, made on first use through `s.agentPrefs()`, in
  place of the six fields that held them, so the `Service` gains no field. The answer's record is
  `assistantwire.AgentsDisplay`: an exported struct in the package would be a new exported-field record for
  `TestDomainLayers`. The root keeps `agents_display.go` for its side: the accessor, the `Host` adapter, one-line
  forwarders under the old names for the root files that still call them (the bus, the fleet's events, sessions,
  routes and pushes, the live view, the archives, the highlights, the session titles and names, the target resolution
  and the Lark chats and pushes), and the BotMux Owner Union ID's wire. Its `Host` is `platform.Base` and
  `platform.Routes` with three of its own: whether the assistant runs a fleet, telling the fleet's live view that
  something changed, and the BotMux owner (the component's `Owner`, which `assistant/botmuxowner` answers). The root's
  tests of the settings run them through a whole `Service` and read the settings' keys and the quiet mode's cache
  through `hooks.go`; the routes and their refusals, the keys, the BotMux switch's migration, the manager's JSON until
  a save, the cache, the pins and the deleted-session notes are the component's own tests, on a
  `platformtest.FakeBase`.
- **The question rail's read marks** are `assistant/questionreads` (#7891, #13021): `GET` and `POST
  /api/v1/sessions/{mid}/{sid}/question-reads`, which answer and add the marks of a chat's answers the owner opened
  (`docs/protocol/protocol.md` "Question reads"). The routes, their checks and the store's marks interface moved with
  the codemod (`server/scripts/assistant_extract/questionreads.map` has the replay command and the hand edits). It
  holds no state, so the `Service` gains no field. `kernel/assembly` constructs its `Host` with a kernel-backed route
  port and the fleet-machine lookup, and registers both routes through `kernel/seam`. The question cancel's error is
  `cardanswer.ErrInvalidQuestionCancel` directly at its root callers. The root's `TestQuestionReadsRoutes` runs the
  routes on a whole `Service` with the fleet's fake store, including an absorbed machine id, duplicate marks, unknown
  computers and 404 without the marks store; the validation bounds are the component's own test, on a
  `platformtest.FakeBase`.
- **The missing reply recovery** is `assistant/missingreply` (#7891): when an Assistant conversation's turn settles
  with no written answer to the owner's last message (only tool output, or a placeholder such as "No response
  requested."), it asks the conversation once to answer again (`assistant/answer_again.md`) and, when that cannot be
  done, leaves a notice in the conversation's feed; the owner's last vouched app input, kept per conversation under the
  `assistant.reply_input/` settings, lets overlapping completions, a newer input and a replacement manager agree on
  that one attempt, and lets a manager that comes up after a restart look again. `missing_reply.go` and
  `missing_reply_input.go` moved with the codemod (`server/scripts/assistant_extract/missingreply.map` has the replay
  command and the hand edits). It holds no state, so the root makes it at each use through `s.missingReply()` and the
  `Service` gains no field; `relay_drain.go`'s `ownerTurnMax`, the bound on how old an input the recheck looks at, is
  handed to `Recheck`. The root keeps `missing_reply.go` for its side: `firstReplySendID`, the ledger key of a first
  message, which the record of the owner's sends uses (`secret_handoff.go`, `start.go`); the accessor; the `Host`
  over `platform.Base` and `platform.SessionLookup` (beyond them, the settled-turn timer, the feed's once-only write,
  the card that holds a turn, the history read, the relay queue's length, a message's params, and the one claim of the
  in-memory record of the owner's sends it makes); and one-line forwarders for `spawned.go`, `start.go` and
  `fleet_sessions.go`. `card_wake.go` calls `missingreply.Stopped` itself. The root's `missing_reply_test.go` runs the
  recovery on a whole `Service` and runs one conversation's recheck through `hooks.go`; the exchange, the final reply's
  check, the durable claim and a recovery left alone while a card holds the turn or the relay queue holds a message
  are the component's own tests, on a `platformtest.FakeBase`.
- **The dictation socket** is `assistant/dictationsocket` (#7891): `GET /api/v1/assistant/dictation`
  (`assistantwire.DictationSocket`), the WebSocket an app streams its microphone over for dictation, on a live job of
  the transcription contribution dictation uses, with its frames, the frame and audio limits, the stop's wait for the
  job's last text and the two sessions at a time. `dictation_socket.go` moved with the codemod
  (`server/scripts/assistant_extract/dictationsocket.map` has the replay command and the hand edits), and the root keeps
  no file for it. Its one state is the sessions' counter: the `Service` holds the component in the field that held the
  counter, made on first use through `s.dictationSocket()` and kept, so the limit holds across requests (`sockets.go`,
  whose route table calls the component's `Serve`, with no forwarder left). Its `Host` embeds nothing: the reference of
  the contribution dictation uses (not the choice beside it), a job dialled on it, and the meetings' glossary the job
  starts with, so `Settings` stays out of it; the role is `requestrole.Full`. The root's dictation tests drive
  `ServeSocket` on a whole `Service` with the root's fake contributions and shorten the stop's wait through `hooks.go`;
  the codes, the role, the two sessions, a job's stream and the limits are the component's own tests, on a fake `Host`
  whose jobs are fake contributions' sockets.
- **The MCP wait reporter** is `assistant/mcpwaitreport` (#7891), a library beside `internal/mcpwait`: for an
  `mcp.call` that asked for wait updates (`docs/protocol/protocol.md`), a reporter per live call sends its computer
  `mcp.wait` events through the devices' `Notify`, the newest card still open over the call's remote execution, and
  the registry of the live calls lets a nested `computer.elicit` join its call's reporter. `mcp_wait.go` moved with the
  codemod (`server/scripts/assistant_extract/mcpwaitreport.map` has the replay command, which runs after the commit
  that held the registry in a type of its own, and the hand edits). The registry is `Calls`, a zero-value type the
  `Service` holds in the one field that replaced its lock and map, with no `Host`. The root keeps `mcp_wait.go` for
  its side: the type assertion on `s.physicalDevices()` for `Notify` (only the physical devices have it, and
  `TestOptionalDeviceCapabilitiesAreAskedOfThePhysicalDevices` reads the root), whose `Notify` it hands to
  `Calls.Open`; `mcpWaitContext`, `mcpWaitElicitContext` and `endMCPWait`, the `Service` methods the `mcp.call` and
  `computer.elicit` paths call; and `mcpWaitParams` and `pushMCPInteraction`, the package's `Params` and
  `PushInteraction` under the names their callers use. The root's `mcp_wait_test.go` drives the calls through a whole
  `Service` and reads the reporter through `hooks.go`; the reporter's own tests are the package's, on a fake `Notify`.
- **The side chats** are `assistant/aside` (#7891): `POST /api/v1/assistant/conversations/{id}/aside`, which opens
  a read-only side chat beside an assistant conversation (`docs/assistant/assistant.md` "Side chats"): it refuses
  before anything is noted (no question, one too long, a conversation that cannot have one, a node that does not
  announce side chats), notes the side's origin before the node copies the conversation, and sends the owner's
  question as the copy's first message, or, when the node makes no copy, starts a new conversation told the record;
  and `POST .../aside/promote`, which turns an idle side question into an ordinary conversation. `aside.go` and
  `aside_promote.go` moved with the codemod (`server/scripts/assistant_extract/aside.map` has the replay command and
  the hand edits), and the root keeps no file for them. The side chats' authority stays in the root's
  `aside_policy.go` (the source a side acts for, its tools and its supervision), and so does the origin book's write
  of a promotion (`promotedAsideOrigin`). Its one state is the tests' stand-in for the nodes' announcement: the
  `Service` holds the component in the field that held it, made on first use through `s.asides()`
  (`aside_policy.go`, with its `Host` over `platform.Base` and `platform.Routes`: the request's language, a side's
  parent, the conversation's computer read with the settings at each call, whether it is a guest's, the background
  supervisor or a meeting's room, the origin book's note and read and a promotion's write, the physical devices'
  announcement, and a conversation's start). The root keeps `DeviceAssistantAside` as a forwarder for
  `logical_calls.go`; `OriginAside` is `conversationhistory`'s, which `origins.go` forwards. The root's side chat
  tests stay in the root: they open side chats on a whole `Service`, with its origin book, its tools and its relays,
  through `hooks.go`; the routes, the refusals, a copy, a new conversation and the promotion are the component's own
  tests, on a fake `Host`.
- **The auth relay** is `assistant/authrelay` (#7891, `docs/operations/auth-relay.md`): before an authorization link
  an Agent stopped at goes on a card, the extension whose `auth_relay` contribution names it is asked to complete it
  with the account it is signed in with, once the link's source checks out (one of the user's own computers, a session
  known there, and a command of that session's last turn that printed the link as it is). `agents_auth_relay.go`
  moved with the codemod (`server/scripts/assistant_extract/authrelay.map` has the replay command and the hand edits),
  and the root keeps no file for it. It holds no state, so the root makes it at each use through `s.authRelay()` and
  the `Service` gains no field; the accessor and the `Host` adapter are in `agents_work.go`, beside the triage's texts
  and its turn rule. Its `Host` is `platform.Base` and methods for the extensions as its `Relayer` (the adapter
  makes the type assertion on the `Service`'s extensions, so no root type is in the `Host`), the manager's devices
  (nil without a fleet, when the relay asks the `Base`'s `Device`), a send to a session, a work event, and the
  triage's rule for a session still on the turn that ended (`agents_work.go`'s, not copied). `agents_work_act.go`
  calls the component's `Relay` itself, with no forwarder left. The root's `agents_auth_relay_test.go` triages a
  stopped turn on a whole `Service` and reads a member hub's computer's kind through `hooks.go`, and
  `TestOptionalDeviceCapabilitiesAreAskedOfThePhysicalDevices` reads the package too; the printed link's check, the
  link's source, what the card says and the notice are the component's own tests, on a `platformtest.FakeBase`.
- **Built-in GitLab** is `assistant/gitlabhost` (#7891, `docs/assistant/managers.md`): the code host that reads a
  task's merge request on gitlab.com and on the self-hosted instances `manager.json` names, with that instance's
  `token_file`, and the reader of `manager.json`'s repository sections, which the root's repository check uses too.
  `code_host_gitlab.go` moved with the codemod (`server/scripts/assistant_extract/gitlabhost.map` has the replay
  command, which runs after the commit that took the `Service` out of the file, and the hand edits), and the root
  keeps no file for it. It is a leaf of functions with no `Host`, no component and no `Service` field: `codeHostFor`
  (`code_host.go`) calls `gitlabhost.For` with `manager.json`'s path and a func that reads the `Service`'s test reader
  `gitlabReview` when a review runs, and `checkRepository` (`repositories.go`) calls `RepositoryChecker` with that
  path; the records `manager.json` is read into stay unexported. The root keeps `errGitLabTokenUnreadable` in
  `code_host.go`, a forwarder of `ErrTokenUnreadable` for `pr_followup.go` and `supervise_review_delivery.go`. The
  root's `code_host_gitlab_test.go` drives the review gate and the status sweep on a whole `Service`; reading the
  configuration, choosing the host, reading the token and asking for the reader at each review, and the refusals are
  the package's own tests.
- **The tool node bounds** are `assistant/toolnodewait` (#7891), a library with no `Host`: a model's tool call comes
  with no deadline, so the node calls it makes are bounded per method (an agent's transcript read, a send, an
  interrupt, a close, an archive, a rename) unless the tool's own code chose a deadline, and a call that ran out of
  its bound ends in an error that names the computer, the wait, when its node last reported and what that leaves (a
  transcript not read, or a change not known to be done), which unwraps to the call's own error.
  `tool_node_wait.go` moved with the codemod (`server/scripts/assistant_extract/toolnodewait.map` has the replay
  command, which runs after the commit that gave the bound and the error their inputs as arguments, and the hand
  edits). The root keeps `tool_node_wait.go` for the `Service`'s side: `toolNodeContext` and `nodeSilent`, which
  `service.go`'s `call` calls, hand the package the tests' own waits (the field `toolNodeWait`), the computer's name
  and the time since its node's last resource sample; `errNodeSilent` and `nodeSilentError` are the package's
  `ErrNodeSilent` and `SilentError` under the names `service.go` and `tools.go` read. `logical_authority.go` marks a
  tool call with the package's `AsToolCall` itself. The root's tests of a silent node stay in the root (they run tool
  calls on a whole `Service` through a hub whose node never answers, and read the devices' resource samples); the
  bound, the tests' waits and the error's text are the package's own tests.
- **The inline agent wait** is `assistant/agentwait` (#7891, #10224), a library with no `Host`: when `agent_send`,
  `agent_start` or `task_plan` is asked to wait for a dispatched input's reply (`wait_seconds`), `Wait` reads the
  agent's session, its recent exchanges and the pending questions through `platform.Base` until the reply to this
  exact input, a question it raised, a failed dispatch, an agent it cannot read or the deadline settles the outcome it
  appends to the receipt. The package already held the rules the loop applies (which exchange is this input's reply,
  which question it raised, when the transcript is due to be read again). `agent_wait.go` moved with the codemod
  (`server/scripts/assistant_extract/agentwait.map` has the replay command, which runs after the commit that took the
  `Service` out of it, and the hand edits), and the root keeps no file for it. The root's side is in
  `agent_send_wake.go`: `waitAgentReply` and `waitAgentReplyWithOutcome`, which `tools.go` and `tasks_plan.go` call,
  hand `Wait` the `Service` as its `platform.Base`, the poll interval `agentWaitPoll` the root's tests shorten, and
  `tools.go`'s `questionSummary` for a question's summary; `fixedWaitTarget` and the alias `agentWaitResult` keep their
  names for `tools.go` and the root's tests. The root's agent wait tests stay in the root: they dispatch and wait
  through a whole `Service` and its tools. Each way a wait ends, the calls it makes, its poll interval and when it reads
  the transcript again are the package's own tests, on a `platformtest.FakeBase`.
- **The usage-limit waits** are `assistant/limitwait` (#31033), application code with no `Host`: it completes what a
  session list says of a subscription's usage limit (`DecorateLimit`), says when the limit resets, whether the
  session waits it out or is taken up after it and when the manager continues its work, and reads the
  provider-advertised recovery time a failed scheduled run may wait for. `usage_limit.go` moved whole, its function
  bodies unchanged; the root reads the names it calls through aliases under their old names in `fleet.go`, so no
  caller changed. It cannot join `usagelimit`, which `models` imports.
- **The Integrations v2 settings compatibility** is `assistant/integrationscompat` (#31033): the value older clients
  read, the refusal of a write that turns it off or expected another value, and the expected revision an older
  channel editor leaves out. `integrations_compat.go` moved whole; `profile.go`, `profile_write.go` and
  `channels_routes.go` call the package. The routes' test `integrations_compat_test.go` stays in the root: it drives
  the profile and channel routes on a whole `Service`.
- **The attachments** are `assistant/attachments` (#7891, #2437, `docs/assistant/unified-entry.md` "Attachments"): which
  paths on the assistant's computer an agent may be handed as the user's attachments (the conversation's pictures, the
  node's uploads, or a path a message of the user's carries), the paths a text names that count too, and the hand-off:
  the same paths on the same computer, copies read with `file.chunk` and uploaded into the agent's `uploads/terminal` on
  another one, with the text naming the copies. `attachments.go` moved with the codemod
  (`server/scripts/assistant_extract/attachments.map` has the replay command and the hand edits), and the root keeps no
  file for it. It holds no state, so the root makes it at each use through `s.attachments()` and the `Service` gains no
  field; the accessor, the `Host` adapter and the forwarders are in `file_transfer.go`, the root side of the files moved
  between the user's computers. Its `Host` is `platform.Base` and methods for a computer's home and data directory (not
  the root's `fleetMachine`), whether two ids name one computer, and an upload into a node's directory. The forwarders
  (`cleanAttachments`, `checkAttachments`, `mentionedAttachments`, `handAttachments` with the root's
  `handedAttachments`, `withAttachments`, `readAttachment`, `sanitizeAttachmentName`) keep `tools.go`, the task
  cluster's files and `visual_evidence.go` unchanged. The root's `attachments_*test.go` hand attachments through a whole
  `Service`, and one of them reads the most an attachment may weigh through `hooks.go`. The path rules, the computer
  and messages the rules read, and the hand-off are the component's own tests, on a `platformtest.FakeBase`.
- **The computers' repository adapters** are `assistant/nodeadapters` (#7891), application code with no `Host`: the
  cache of the adapters each computer declares (its node's `repo.adapter.inventory`, kept for that node connection and
  30 seconds, without an adapter id the node lists twice or an invalid registration), the node adapter providers it
  lists (a computer gone offline keeps its registration only to say why its provider is off), and the routing of an
  adapter call to an online computer that declares the adapter, the operation and every host, the tool caller's
  computer first and the task's next. The part that moved went with the codemod
  (`server/scripts/assistant_extract/nodeadapters.map` has the replay command, which runs after the commit that took
  the `Service` out of it, and the hand edits). The root keeps `node_repo_adapters.go` for the `Service`'s side: the
  field type `nodeRepoInventoryCache`, an alias of the package's `Cache`, so `service.go` and the `Service`'s fields
  are unchanged; the struct `nodeRepositoryAdapters` that `repository_providers.go` and the task links hand
  `repository.Registry` by value, with its short forwarders, because `todo_repository_providers.go` sets its
  `cachedOnly` and calls its `connections` and `missingInventory`; and `withTaskRepoMachine`, whose context key
  `CallAdapter` reads, with the tool caller's computer, to hand the package. The package reads only the
  `ports.Devices` methods (the root hands it the physical devices) and asserts no capability on them;
  `TestOptionalDeviceCapabilitiesAreAskedOfThePhysicalDevices` reads the package too. The root's
  `node_repo_adapters_test.go` drives the providers listing, the preview, the save and a task's links through a whole
  `Service`, and makes an inventory expire through `hooks.go`; the duplicate ids, a connection that ended while its
  node answered, the TTL, one inventory call per connection at a time, the offline registrations and the order a call
  tries the computers in are the package's own tests, on a fake `ports.Devices`.
- **The skill import** is `assistant/skillimport` (#7891, `docs/operations/hub-update.md` "Web skill ZIP
  installation"): a skill ZIP the web app uploads (`POST /api/v1/skills/import`) or the assistant's MCP tool
  `skill_import` names is previewed, installed, cancelled, undone or looked up on the assistant's computer through
  the node's `skills.import`, in the assistant's own directory there, which the manager derives; from the tool, an
  install or an undo waits for the user's approval on a card first. `skills_import.go` and `skill_import_tool.go`
  moved with the codemod (`server/scripts/assistant_extract/skillimport.map` has the replay command and the hand
  edits). It holds no state, so the root makes it at each use through `s.skillImport()` and the `Service` gains no
  field; `s.skillImport()` constructs it through `kernel/assembly`. The route and the `skill_import` tool register
  through `kernel/seam`; the tool receives the caller machine and conversation from the tagged context. Its `Host` is
  `platform.Base` and methods for a card,
  the assistant's computer (the one the settings name, and the error when there is none), its directory there and its
  path from the home, the manager's id, and the settings' change lock (the adapter hands out the lock, so no root type
  is in the `Host`). The root's skill import tests stay in the root: they run the import through a whole `Service`,
  with its settings, its tools and its cards, and the tool's tests build its arguments and read its answer through
  `hooks.go`.
  The arguments, the node's errors and their statuses, the route's target and refusals, and the tool's card and
  errors are the component's own tests, on a `platformtest.FakeBase`.
- **Quick capture** is `assistant/captures` (#7891, #13502, `docs/assistant/health.md` "Quick capture"): taking a
  capture in and the list (`POST` and `GET /api/v1/assistant/captures`), the loop that sorts each capture into a track
  that takes captures and tags its information categories in one model call, files the ones it is sure of into that
  track's `inbox/` on the assistant's computer and pushes that it did, and the briefing's quick-capture lines.
  `captures.go` and `capture_brief.go` moved whole and `capture_sort.go`'s body with them, with the codemod
  (`server/scripts/assistant_extract/captures.map` has the replay command and the hand edits). The root keeps
  `capture_sort.go` for its side: the `Service`'s `captures` field, the loop's wake, whose type is now an alias of the
  package's `Work`, so the `Service` gains no field; `s.quickCaptures()`, which makes the component on each use from
  that wake and the `Host` adapter; and the forwarders `service.go` and `service_run.go` call. A registered track as
  the component reads it is `tracks_api.go`'s `trackRow` (the tracks API's). Its `Host` names the six methods of
  `platform.Base` it uses rather than embedding the base, embeds `platform.Routes`, and asks in its own words: the
  models, the settings' machine, the tracks (as its `Track` interface, not the root's `trackEntry`), the categories, the
  full-access check, whether a node writes into a track's `inbox/` (the root keeps the capability check) and the push
  (the root keeps its card source). The root's quick capture tests run it through a whole `Service` and reach a round
  and its limits through `hooks.go`, as the storage checks test reaches the kinds and statuses; the prompt's golden
  stays in the root, and the sorting call is the component's own test.
- **The attention mode** is `assistant/attentionmode` (#7891, #13503, `docs/server/server.md` "Attention modes"): the
  mode the user sets for a while (fragment, immersive, quiet) under the `assistant.attention` setting, its cache, its
  end by itself (stored as normal again by the system), the mode in force that the hub reads in the profile, whether
  immersive mode lets a task's question wait, and `GET` and `PUT /api/v1/assistant/attention`. `attention.go`'s body
  moved with the codemod (`server/scripts/assistant_extract/attentionmode.map` has the replay command and the hand
  edits). Its state is the `Service`'s `attention` field, whose type `attentionClock` is an alias of the component's
  `Clock`, so the `Service` gains no field: the root makes the component at each use on that field through
  `s.attentionMode()`, and every use reads one cache. The root keeps `attention.go` for its side: the alias, the
  accessor, the `Host` adapter, and one-line forwarders that keep `agent_control.go`, `profile.go`,
  the notify gate's original root shell, `service.go` and `service_run.go` unchanged; `attentionDefersQuestion`
  reads the task's origin
  and supervising conversation from the `Todo` and hands the component those two. Its `Host` embeds `platform.Routes`
  and names the store, the log, the profile's report, a conversation's space, the assistant's machine and whether a
  track is known, so `Settings` stays out of it. The root's attention tests run the routes, the profile and
  `phone_notify` on a whole `Service` and set the mode's clock, store a mode, read the stored one and run one turn of
  the loop through `hooks.go`; the validation, the focus, the cache, the routes, the end and the loop are the
  component's own tests, on a fake `Host`.
- **The machine handoff** is `assistant/machinehandoff` (#7891): `POST /api/v1/assistant/machine-handoffs`
  (`assistantwire.MachineHandoffRequest`) checks a request to move the owner's agents to another computer and saves it
  as a feed item of the main conversation, and its loop moves each agent with the owner's to-do handoff, keeping the
  item's summary up to date until every agent has moved, failed or is unconfirmed. `machine_handoff.go` moved with the
  codemod (`server/scripts/assistant_extract/machinehandoff.map` has the replay command, which runs after the commit
  that put the job's root reads behind methods of their own, and the hand edits). It holds no state, so the root makes
  it at each use through `s.machineHandoff()` and the `Service` gains no field; the loop's wake channel stays the
  `Service`'s, reached through `Host.Wake`. `kernel/assembly/machinehandoff.go` owns the typed function ports and
  `Host` adapter; `service.go` supplies the root's closures and keeps the accessor, the forwarders
  `machineHandoffRoutes` and `machineHandoffsLoop` (which keep `service.go` and `service_run.go` unchanged), and the
  alias `machineHandoffStore` for `profile.go`. What stays in the root is the to-do an agent works on
  (`machineHandoffOwnsAgent` in `agent_control.go`, which `todo_continuation.go` calls too) and the main conversation's
  reservation (`ReserveMain` in `conversation/mainchat`, the name archguard's start paths opt out). Its
  `Host` embeds nothing: it names
  the `platform.Base` methods it uses rather than the whole base, the routes, a session row, the main conversation's
  feed, and the to-do handoff's run and record. The root's machine handoff tests move agents through a whole
  `Service` and reach the component through `hooks.go`; the request's checks, the route, the job, the loop's passes
  and a handoff's outcome are the component's own tests, on a `platformtest.FakeBase`.
- **The agents switch** is `assistant/agentswitch` (#7891, #5973, #6008): `agent_switch` moves a running Claude Code
  agent to another launcher and goes on with it, sending the switch with its message (or the continuation, when its
  usage limit stopped it); `agents_switch` plans every matching agent by its state, previews or carries out the batch
  after one confirmation, points a stopped agent's next resume at the launcher, and queues the busy ones, persisted,
  for the end of their turns. `agent_switch.go`'s body and `agents_switch.go` moved with the codemod
  (`server/scripts/assistant_extract/agentswitch.map` has the replay command, which runs after the commit that put the
  set's root reads behind methods of their own, and the hand edits). Its state is the `Service`'s `switchQ` field,
  whose type `switchQueue` is an alias of the component's `Queue`, so the `Service` gains no field: the root makes the
  component at each use on that field through `s.agentSwitch()`. The root keeps the file's name, `agent_switch.go`,
  which the cross-client tracking spec cites, for its side: the alias, the accessor, the `Host` adapter, the forwarders
  `toolAgentSwitch`, `toolAgentsSwitch`, `queuedSwitchOf` and `switchQueueListed` (which keep `tools.go` and
  `service.go` unchanged), and `switchStopped`, which root files outside the switch read too. Its `Host` embeds
  nothing: it names the `platform.Base` methods it uses, the agent and computer lookups, the cards and unresolved
  approvals, the phone's confirmation, the send's parameters, what counts as stopped, the launcher's scope, the task's
  supervision, and whether the computer is connected and its node announced a switch (the root asks the physical
  devices). The root's switch tests run it through a whole `Service` and reach the queue through `hooks.go`; both
  tools' moves and refusals, the plans, the batch, and the queue's runs, drops, retries and load are the component's
  own tests, on a fake `Host`.
- **The native archive** is `assistant/nativearchive` (#7891, #88, `docs/integrations/codex.md`): an archive or
  restore the user makes in Persona is asked of the tool that owns the session too (`session.archive` /
  `session.unarchive` on its node), what the tool answered is kept per session under the `sessions.archived.native`
  setting, a pending one is tried again with a backoff when its computer's session list comes in, a refusal is asked
  again when the node lists new evidence about the session, and a restore Persona makes by itself on new activity is
  followed, unless the archive was Persona's alone. `agent_archive_native.go`'s body moved with the codemod
  (`server/scripts/assistant_extract/nativearchive.map` has the replay command and the hand edits). Its state is the
  `Service`'s `agentNative` field, whose type `agentNativeBook` is an alias of the component's `Book`, so the `Service`
  gains no field: the root makes the component at each use on that field through `s.nativeArchives()`. The root keeps
  `agent_archive_native.go` for its side: the alias, the node's methods and the states under their old names, the
  accessor, the `Host` adapter, and one-line forwarders that keep `agent_archives.go`, `agent_archive_close.go`,
  `agent_archive_idle.go`, `agent_archive_tools.go` and `service.go` unchanged. Its `Host` names the store, the log,
  the node call, the node's own listing of a session (the root reads the physical devices), the read receipt, and
  Persona's own archive records, which the adapter hands over as one loaded snapshot per session list, so no root
  type is in the `Host`. The root's native archive tests run it through a whole `Service` and reach the records' key,
  the records' read after a restart, a book read with one pending archive and one call of the worker through
  `hooks.go`; the backoff, a refusal's clearing, the answers of the tool, a wish made during a call, the wait for the
  answer and the follow of Persona's own restore are the component's own tests, on a fake `Host`.
- **The extension memory read** is `assistant/memoryread` (#7891, `docs/extensions/extensions.md` "Assistant memory"):
  what an extension granted `assistant.memory.read` reads of the assistant's memory (`assistant.memory`), the memory
  files of every space it may be shown, the main track's first, without the index, with their frontmatter read and,
  when asked, their text within the bounds `assistantwire` sets. The read moved with the codemod
  (`server/scripts/assistant_extract/memoryread.map` has the replay command, which runs after the commit that put the
  read in a file of its own, and the hand edits). It is a library: it holds no domain concept, and its effects, the
  memory call and the log, are its `Host`'s. It holds no state, so the root makes it at each use through
  `s.memoryRead()` and the `Service` gains no field. The root keeps the file's name, `memory_rpc.go`, for its side: the
  accessor, the `Host` adapter, the forwarder `extensionMemory` (which keeps `conversations_rpc.go` unchanged), and what
  stays in the root: the spaces an extension may be shown (`memorySpaces`), the codes of a failed memory call
  (`memoryCallError`) and `errMemoryMachineOffline`, which `profile.go` returns. Its `Host` embeds nothing: the spaces,
  whether the reading extension is shown a space, one memory call, the codes of its failures and the log. The root's
  extension memory tests run `assistant.memory` through a whole `Service`; the spaces read, a track's failure, the
  main track's, the frontmatter and the bounds are the component's own tests, on a fake `Host`.
- **The secret fill** is `assistant/secretfill` (#7891, #20352, `docs/extensions/secret-providers.md` "Filling a page
  in the browser"): whether a computer can take a fill of secrets into a page or an app now (the hub vouches for who
  approves hand-off cards, this manager connects the computer, and its resident node announced the fill), why a
  computer's node cannot take a secret, for a fill and for an Agent's hand-off, `machines_list`'s `secret_fill` fact,
  and the fill's approval: Always rules that cover every item in a turn the user sent themselves, else the hand-off
  card, which only an approval the hub relayed with the device it vouched for answers. The body of `secret_fill.go`
  moved with the codemod (`server/scripts/assistant_extract/secretfill.map` has the replay command and the hand edits).
  It holds no state, so the root makes it at each use through `s.secretFill()` and the `Service` gains no field. The
  root keeps the file's name, `secret_fill.go`, for its side: the accessor, the `Host` adapter and one-line forwarders
  for the exported `SecretFillReady` and `ApproveSecretFill` (the manager wires them into extmgr's `Options`) and for
  `secretNodeMissing` (`secret_handoff.go`'s). Its `Host` is `platform.Base` and methods for the nodes' word on what
  they announced (the adapter asks the physical devices, so the type assertion stays in the root, inside
  `TestOptionalDeviceCapabilitiesAreAskedOfThePhysicalDevices`' scan), whether this manager connects a computer, the
  provider extensions, whether a turn is the user's, the card, the hand-off claim and push it takes, and the two card
  waits the root's tests shorten; no root type is in it. The root's fill tests run it through a whole `Service` on the
  hand-off rig; the cases of a computer that cannot take a fill, the facts, the rules, the card, the approvals and the
  refusals are the component's own tests, on a fake `Host`.
- **The MCP tool discovery** is `assistant/mcpdiscovery` (#7891, `mcp.tools` in `docs/protocol/protocol.md`): the
  assistant's answer to a `personad mcp` tool discovery, the tools a session may list with the revision that names
  that list and its catalog digest, and, when the caller already holds the current revision, the watch that waits for
  the next change or the heartbeat before it lists again. It moved with the codemod
  (`server/scripts/assistant_extract/mcpdiscovery.map` has the replay command, which runs after the commit that put
  the discovery in a file of its own, and the hand edits). It holds no state, so the root makes it at each use and the
  `Service` gains no field. The root keeps the file's name, `mcp_tools_changes.go`, for its side: the `Host` adapter,
  the forwarders `sessionMCPToolsSince` and `mcpVisibilityDiscoveryFailure` (which keep `fleet_events.go`
  unchanged), `revisionDiscoveryKey` as an alias of the component's `RevisionKey` (which `task_leader.go` reads), and
  what stays in the root: the heartbeat and the watch-event hook the root's tests set, the discovery context and the
  extension manager's callback. Its `Host` embeds nothing: the discovery context, the visibility decision, the
  dispatch guard's sample and its part of the revision, the change cursor, the module capture, the tool language, the
  tools, the heartbeat, the watch-event hook and the user's language. The root's discovery tests run it through a
  whole `Service`; the answer and its revision, the visibility it names, failing closed, a failed or empty list and the
  watch's change, heartbeat and cancellation are the component's own tests, on a fake `Host`.
- **The space close** is `assistant/spaceclose` (#7891, #19120, `docs/protocol/protocol.md` "Close a space"):
  `POST /api/v1/machines/{mid}/spaces/close` previews what would happen to each of a space's Agents and to its herdr
  workspace with a token, confirms it by archiving and closing each Agent as "Archive and close" does and then closing
  the workspace, and undoes what the close archived. `space_close.go`'s body moved with the codemod
  (`server/scripts/assistant_extract/spaceclose.map` has the replay command and the hand edits). Its state is the
  `Service`'s `spaceCloses` field, whose type `spaceCloseBook` is an alias of the component's `Book`, so the `Service`
  gains no field: the forwarder `spaceCloseRoutes` makes the component once, on that field, and binds its route, whose
  handler keeps it. The root keeps `space_close.go` for its side: the alias, the outcomes its tests compare under their
  old names, the forwarder `spaceCloseRoutes` (which keeps `service.go` unchanged) and the `Host` adapter. Its `Host`
  embeds nothing: it names the `platform.Base` methods it uses (`Call`, `Logf`), the route, the machine's id and its
  list as the archive sees it, and the archive's rules and operations, which stay in `agent_archives.go` and
  `agent_archive_close.go`: whether an Agent is busy, the archive-and-close answered as its outcome, reason key and
  detail, a refusal's status and code, a restore, the archive's error answer, the list's publish and the archive's
  source. The list timeout and the three archive-and-close outcomes it reads are `New`'s arguments, not copies. The
  root's space close tests run the route through a whole `Service`; the tokens' expiry, the outcomes of the preview, the
  confirmation and the undo, the workspace's close and the refusals are the component's own tests, on a fake `Host`.
- **The tracks and track kinds API** is `assistant/trackapi` (#7891, #13472, `docs/assistant/health.md` "Tracks and
  kinds"): `GET` and `POST /api/v1/assistant/tracks` and `PUT /api/v1/assistant/tracks/{slug}`, the same for
  `/api/v1/assistant/track-kinds`, a space's supervisor (`PUT` and `DELETE /api/v1/assistant/spaces/{slug}/supervisor`,
  through `supervisionstore`), and a new track's rhythms, which become its scheduled tasks once, when it is created.
  `track_rhythms.go` moved whole and `tracks_api.go`'s body with it, with the codemod
  (`server/scripts/assistant_extract/trackapi.map` has the replay command and the hand edits). It holds no state, so
  the `Service` gains no field: the forwarder `trackRoutes` makes the component once and binds its routes, then the
  tracks' other routes (`SPACE.md`, the conversations, the messages). The root keeps `tracks_api.go` for its side: the
  forwarder (which keeps `service.go` unchanged); `trackTitleMax` and `trackRhythmCreatedBy` as aliases of the
  component's `TitleMax` and `RhythmCreatedBy`, and `wireTrack` as a forwarder to its `WireTrack`, under the names
  `space_context.go` and the root's tests read; `trackRow` and `kindRow`, a registered track and a kind as the
  components read them (`track_registry.go`'s `trackEntry` and `track_kinds.go`'s `kindEntry`, each field as it is, so
  quick capture's `Track` reads the same row); and the `Host` adapter. Its `Host` embeds nothing: it names the
  `platform.Base` methods it uses (`Store`, `Logf`, `Location`), the route, the tracks and the kinds (as its `Track`
  and `Kind` interfaces, not the root's types), the registry's invalidation, a new track's directory and its
  preparation, the kinds' and the categories' rules, which stay in `track_kinds.go` and the tagging, the spaces'
  writer check, the supervisors and the schedule. The registry itself stays in the root. The root's tests run the
  routes through a whole `Service`; the lists as the apps see them, every refusal, what each write stores, the
  supervisor's routes and the rhythms' scheduled tasks are the component's own tests, on a fake `Host`.
- **The task files** are `assistant/task/taskfiles` (#7891, #10511, `docs/assistant/agent-work.md` "Files a task hands
  over"; a move announced on #19908): the paths a task's Agent names in its final reply (its `file:` lines and its
  closeout's `artifact: file`), their copies from the Agent's computer to the computer of the conversation that hears
  of the task, which conversation that is, what each task handed over so far, how a notice or a supervision message
  lists them, and a turn's whole answer, read again when the node cut it. `task_files.go`'s body moved with the codemod
  (`server/scripts/assistant_extract/taskfiles.map` has the replay command and the hand edits). Its state is the to-do
  book's `taskFiles` field, whose type `taskFileBook` is an alias of the component's `Book`, so neither `todos.go` nor
  the `Service` changes: the root makes the component at each use on that field through `s.taskFiles()`. A file a task
  handed over is `assistantwire.TaskFile`, which a receipt's files carry; the root names it `taskFile`, a type over
  the wire one. The root keeps the file's name, `task_files.go`, for its side: the alias, `taskFile`, the accessor,
  `taskFilesTask` (the id, origin, supervisor and quiet switch the component reads of a to-do), the `Host` adapter, and
  one-line forwarders under the old names, which keep the to-do and supervise files that call them unchanged. Its
  `Host` embeds nothing: it names the `platform.Base` methods it uses (`Call`, `Logf`), whether a conversation reports,
  the settings' main conversation, whether two ids are one computer, a computer's home directory, the file read and
  upload, and a turn's items; no root type is in it. The root's task file tests run them through a whole `Service`; the
  paths, the book's merge, the receiver, the copies with their limits and failures, an old node's terminal paste and
  the whole answer are the component's own tests, on a fake `Host`.
- **The supervision instructions** are `assistant/task/supervisionpolicy` (#7891; item 7 of the 24-hour notice on
  #19908; `docs/assistant/assistant.md` "Role-scoped supervision instructions (#8251)"), a sibling of
  `assistant/task/supervision`: which role an assistant conversation supervises as (the main conversation, the
  background supervisor, a direction's leader, or a side conversation with an open task of its own), the policy, role,
  direct launch and tone card a send, start or warm start carries, overwriting the caller's, and which runtime sessions
  take a separate policy. `supervision_instructions.go`'s body moved with the codemod
  (`server/scripts/assistant_extract/supervisionpolicy.map` has the replay command and the hand edits). It holds no
  state, so the root makes it at each use through `supervisionPolicyOf`, and the `Service` gains no field. The root
  keeps `supervision_instructions.go` for its side: `supervisionStartup`, an alias of the component's `Startup` (the
  start's context key), the forwarders under the names the rest of the package calls (which keep `start.go`,
  `service.go`, `profile.go`, the logical calls and switches, the context and the channels' plugin unchanged), the
  settings row and the `Host` adapter. The component reads the settings through its own `Settings` interface, which
  the root answers with a row over one snapshot of its `Settings` per call, as before; `DirectionMachine` and
  `LeaderPolicy` take that snapshot back, so `directions.go` and `direction_notes.go` are not edited. Its `Host`
  embeds nothing: it names the `platform.Base` method it uses (`Session`), the settings, the supervisor registry,
  the to-do book's open supervision, the guests, a direction's machine and notes, the background supervisor's
  conversations, the recorded roles, the conversations' origins, the scheduled tasks, the Inbox twin's place, the
  node's announcement of tone cards (the assertion on the physical devices stays in the adapter) and the tone cards
  themselves. The root's tests of the policy run it through a whole `Service`; each role's choice, the params a send
  and a start carry and the tone card's view of a conversation are the component's own tests, on a fake `Host`.
  handed over, which a receipt's files carry, is the root's `taskFile`, moved under its own name and named `File`, an
  alias over an unexported struct, for the root: in the contract package `assistantwire` its `Error` field would be a
  new weak name for the wire types ratchet, and an exported struct in the package would be a new exported-field record
  for `TestDomainLayers`, which does not count an alias; the root names it `taskFile`, a type over `File`. The root
  keeps the file's name, `task_files.go`, for its side: the alias,
  `taskFile`, the accessor, `taskFilesTask` (the id, origin, supervisor and quiet switch the component reads of a
  to-do), the `Host` adapter, and one-line forwarders under the old names, which keep the to-do and supervise files that
  call them unchanged. Its `Host` embeds nothing: it names the `platform.Base` methods it uses (`Call`, `Logf`), whether
  a conversation reports, the settings' main conversation, whether two ids are one computer, a computer's home
  directory, the file read and upload, and a turn's items; no root type is in it. The root's task file tests run them
  through a whole `Service`; the paths, the book's merge, the receiver, the copies with their limits and failures, an
  old node's terminal paste and the whole answer are the component's own tests, on a fake `Host`.
- **The memory ledger's API** is `assistant/entries` (#7891, `docs/assistant/health.md` "Memory by scene"): `GET
  /api/v1/assistant/entries`, the owner's list of the ledger's entries and an extension's, which shows only what its
  trust and category grants allow (scene 6, #13548) and reads on past hidden entries so a page is neither short nor
  names one in its cursor, with the behavior events' feed on the same path; `POST
  /api/v1/assistant/entries/{id}/wrong`, the owner's wrong mark (an appended copy) and its change notice to the hub;
  the `assistant.entries.list` and `assistant.memory_deliveries.list` answers; the hub's live read grant; and the
  same-machine proof a personal read without that grant takes. `entries.go`'s body moved with the codemod
  (`server/scripts/assistant_extract/entries.map` has the replay command and the hand edits), with `extensionEntries`,
  which a preparation commit moved there from `conversations_rpc.go`. Its state is the node dial the proof uses, which
  was the `Service`'s `entriesDial` field: that field is now an atomic pointer to the component, under the same name
  (a new name would be a field the root ratchet names as gained while the root is over its field limit), so the
  `Service` gains no field, and the root makes the component at its first use through `s.entries()`. The root keeps
  the file's name, `entries.go`, for its side: the field's type, the accessor, the `Host` adapter, and `BusHub`'s
  `EntriesEvent` (which the rulebook writes' notice uses too) and `EntriesReadAccess` (an ask of the hub's extension
  registry) with their interfaces. Its `Host` embeds nothing: it names the `platform.Base` methods it uses (`Store`,
  `Logf`), the route, the owner's machine, the hub, the reading extension's context and one filter per listing,
  `ExtensionHidesEntry`, so the extension trust's rules stay in `extension_trust.go` (and `InfoUse` in `sceneuse`); no
  root type is in it. The card decisions and the `entries` tool are `assistant/entrysources` (below), which lists the
  ledger through this component. The root's ledger tests run it through a whole `Service` and answer the proof's node
  ping through the hook `SetNodeDialForTest`; the routes' answers and refusals, the paging past hidden entries, the
  proof, the wrong mark and its notice, the grant and the deliveries are the component's own tests, on a fake `Host`.
- **The kb tools** are `assistant/kbtools` (#7891): `kb_search`, `kb_list`, `kb_get` and `kb_update`, the tools on
  the assistant's own knowledge base, with their arguments, their rules and what the model reads of them.
  `tools_apps.go`'s kb part moved with the codemod (`server/scripts/assistant_extract/kbtools.map` has the replay
  command, which runs after the commit that gave that part a file of its own, and the hand edits). It holds no state,
  so the root makes it at each call and the `Service` gains no field. The root's side stays in `tools_apps.go`, so the
  root gains no source file: `toolKB`, the forwarder `tools.go` and `fleet_events.go` call, the `Host` adapter, and
  `kb_list`'s rank of an entry (`kbListRank`), whose Chinese label the i18n hardcoded baseline counts there. Its
  `Host` embeds nothing: it names the `platform.Base` methods it uses (`Lang`, `Location`), the open knowledge base,
  whether the caller writes to other people, the conversation's check of what a `kb_update` writes (`tools.go`'s
  `withKBWriteCheck`), what a meeting's minutes and a day's recap led to (`recording_todos.go`) and that rank. The
  root's kb tool tests run the tools through a whole `Service` and reach the recordings at a calendar item through
  `hooks.go`; the lists, the searches, the recordings at an item, the reads under a meeting room's scope and by a
  conversation that writes to other people, a project's review state, the write check, the links a removal locks,
  the unmerge and the project tree's answers are the component's own tests, on a fake `Host`.
- **The memory ledger's sources** are `assistant/entrysources` (#7891, `docs/assistant/health.md` "Memory by scene"):
  the owner's answers to a question card, written into the ledger as decisions scoped to the card's to-do, project and
  direction and kept fourteen days from the card's own time, with the answer's behavior event; and the `entries` tool,
  `decisions_query` (the ledger's decisions as a recall takes them, with the memory extension's entries beside the
  page) and `decision_record` (a model's decision and the user quotes it cites, which enter as inferred).
  `entries_sources.go` moved whole with the codemod (`server/scripts/assistant_extract/entrysources.map` has the
  replay command and the hand edits). It holds no state: the root makes it at each call through `s.entrySources()`,
  and the `Service` gains no field. Its root side is in `entries.go`, beside the ledger's API, so the root gains no
  file: the forwarders `ledgerCardDecisions` and `toolEntries` under the names `todo_decisions.go` and `tools.go`
  call, the tag prefixes `leader_memory.go` reads (`entryTagTodoPrefix` and `entryTagDirectionPrefix`, now the
  component's), and the `Host` adapter. Its `Host` embeds nothing: it names the `platform.Base` methods it uses
  (`Store`, `Logf`, `Session`), the owner's machine, the guests, the outward readers, one read of a card's to-do
  (`CardTodoScope`: the to-do the card names or the one active in its conversation, with its project, supervisor and
  direction), the leaders and their bound projects, the ledger's list (`entries`' `List`) and the memory recall, whose
  answers are proto entries, so the to-do book, `assembled` and `recalledMemory` stay in the root; no root type is in
  it. The root's tests of the card decisions and the tool run them through a whole `Service` and read a card's scope
  and a decision's lifetime through two hooks; the card decisions' filters, scope, tags and expiry, the tool's
  refusals, recall and memory section, and a recorded decision with its quotes and their spaces are the component's
  own tests, on a fake `Host`.
- **The automatic compaction's run** is `assistant/autocompact` (#7891, #14686, `docs/assistant/assistant.md`
  "Post-turn idle automatic compaction for the main conversation and direction leads"), a sibling of
  `assistant/maincompact`, whose policy, transcript-load evaluation and per-session book it runs for the main
  conversation and the direction leads: the notes of input and turn ends, the session lists it watches, the schedule
  after a turn settles, the compaction before a preemptible relay, the attempt, the idle check (the session row,
  queued relays, a meeting turn, a pending question or fleet interaction) and the node calls. It moved with the codemod
  (`server/scripts/assistant_extract/autocompact.map` has the replay command, which runs after the commit that gave
  the run a file of its own, and the hand edits). It holds no state of its own: the book is the `Service`'s
  `mainAutoCompact` field, so the root makes the component at each call over it through `s.autoCompact()` and the
  `Service` gains no field. The root keeps `main_auto_compact.go` for its side: the accessor, the `Host` adapter, the
  setting parsers (which the settings call), `compactRole` and the conversations `mainAutoCompactSessions` tracks on
  a machine (their `cfg.Leaders` reads are frozen in `supervision_sites.txt`), the relay check over a `relayMsg`, and
  one-line forwarders that keep `service.go` and `start.go` unchanged. Its `Host` embeds nothing: it names the
  `platform.Base` methods it uses (`Call`, `Logf`), the settings at one read (the policy, and the root's `compactRole`
  for a conversation, asked only when needed), the decorated session row, whether background work runs, the relay
  queue, a meeting turn, the pending questions and fleet interactions, the settle delay and the supervision that
  waited. The root's compaction tests run it through a whole `Service`; the role gates, the schedule, each thing that
  holds a conversation back, the compaction before a relay, the session lists and the node calls are the component's
  own tests, on a fake `Host`.
- **The extension trust's routes** are `assistant/infoaccess` (#7891, #13246): the extensions' trust and category
  grants (`GET`, `PUT` and `PATCH /api/v1/assistant/extension-trust`), which only the user's own full-access client
  lists or changes; the extensions the user marked as their own, which the profile carries, kept between writes; the
  forget of a removed extension's trust (`assistant.extension_trust_forget`); and a conversation's information
  categories (`GET` and `PUT /api/v1/assistant/conversations/{id}/categories`). A preparation commit gave those parts
  of `extension_trust.go` a file of their own, which moved with the codemod
  (`server/scripts/assistant_extract/infoaccess.map` has the replay command and the hand edits). Its only state is
  the owners cache, which stays the `Service`'s `extOwners` field, its type now an alias of the component's
  `OwnerCache`, so the root makes the component at each call over that field and the `Service` gains no field. The
  root keeps the read gate in `extension_trust.go` (what the extension reading a request or an RPC is shown, which the
  rest of the root reads) and its side of the move at the end of that file, so the root gains no source file: the
  store's and the cache's old names, the forwarders `service.go`, `bus.go` and `profile.go` call, and the `Host`
  adapter. Its `Host` embeds nothing: it names the `platform.Base` methods it uses (`Store`, `Logf`, `Publish`), the
  route, a conversation's space, a track's own categories, the categories' rule, the read gate (`ExtensionHides`) and
  the spaces' writer rule; no root type is in it. The root's trust tests run it through a whole `Service`; who may
  list or change trust, the refusals, the stale revision's conflict, the owners kept and emptied, the forget and a
  conversation's categories behind the gate are the component's own tests, on a fake `Host`.
- **The information-use rules** are `assistant/sceneuse` (#7891, `docs/assistant/health.md` "Using information by
  scene"), a library with no `Host`: the seven scenes, the six rules from the loosest to the strictest, what the rules
  know of a piece of information (`InfoUse`: its categories, whether they are all known, its track and that track's
  rules) and the assistant's own rule for each scene (`BaseUsage`), with the track's rules on top, which only ever
  make it stricter (`Tables.Usage`). `usage.go` moved with the codemod (`server/scripts/assistant_extract/sceneuse.map`
  has the replay command and the hand edits). A track's rules name their scenes and rules by wire names that stay in
  the root's `track_kinds.go`, which checks each rule against them when a kind or a track is saved: the library reads
  them from the `Tables` the root builds from those maps (`usageTables`), never from a copy. What an
  extension may read is the library's value `Grant` (`grant.go`: `OwnerGrant`, `CategoryGrant`, the zero value for
  none), which decides by itself what it covers (#42495). The root's `extensionGrant` in `extension_trust.go` only
  carries one, built from the stored trust; its `Hides` is the knowledge base's `DocGrant`, which reads the root's
  categories. A space's policy (`TrackPolicy`, `policy.go`) is the library's too: only `Tables.PolicyOf` and
  `StrictPolicy` make one, its switches are read through predicates, and the root (`track_registry.go`)
  reads the space's data and passes it in. The root's aliases for the library's types and constants, `scenes`,
  `usageTables` and the forwarders `usage` and `baseUsage` live in `track_kinds.go`, so the files that use them (among
  them `track_registry.go` and `track_settings_test.go`) keep their names. The root's usage tests stay in the root
  (they read its categories,
  spaces and `TrackPolicy`); the base table, the track rules, the grants and the tables are the library's own tests.

- **The ratchet**: `TestAssistantRootOnlyShrinks` (`server/internal/archguard/assistant_root_test.go`) counts the root
  package from its source, every file whatever its build constraints, against
  `server/internal/archguard/testdata/assistant_root.txt`. Source files, test files and `Service` fields may not rise.
  Source and test lines may not rise either, since the platform base and the knowledge component landed (#22547).
  The `Service` fields are the ones declared in `type Service struct` (an embedded type counts once); fields of the
  state structs it holds (the books) are not counted, and the line counts hold those. When a line count turned hard,
  its baseline took the merge base's count, no more. `Service` methods are printed only, and turn hard when the
  components take `Service`'s methods. `scripts/hooks/merge-pr.sh` counts the merge result
  (`scripts/ci/merge_assistant_root.py`) and refuses a PR that adds what no row admits. The base's copy of the ratchet
  counts it, never the PR's own: the root package's files and the lists, at the base and as the merge leaves them, are
  read from Git into a temporary directory that the base's `TestAssistantRootMerge` reads, in a worktree that holds
  the base's files and nothing else. No git hook runs there (with `core.hooksPath` set to `scripts/hooks`, the merge's
  hooks would be the PR's), and a root `.go` file or a list that is a symbolic link is refused (Go compiles what it
  points to; Git holds only its name). So a PR that edits the ratchet, adds an archguard `TestMain` that exits 0 or
  brings a hook does not judge its own merge; a PR that changes archguard's code is told that the base's code counted
  it. The base's code judges, so a change it cannot read waits for code that can: a key the base's copy does not know
  is skipped with a notice, but a renamed key or moved lists are refused until code that reads both has landed,
  retiring the ratchet (its test and lists gone) is refused, and a fix to an archguard that does not build at the base
  lands before a change to the root package, not with it. A failure that names nothing the PR adds (no new name, no
  list change, no count above the merge base's) is left to its own fix only when the base fails that same rule by
  itself, which the base's ratchet tells by counting the base alone, and the merge is no further over that limit than
  the base. Otherwise the PR's lists set the limit lower, as a baseline lowered on an older `main` does once `main` has
  grown since, or an allowance row removed while its name is still in the tree, and the merge is refused: drop that
  commit, rebase onto the current `main` and lower again as the last commit. A RULE line on a rule both fail that does
  not say how far over its limit it is cannot be compared, and the merge could not be checked. With `CI_BASE_SHA`,
  which check-fast's diff mode sets, the
  counts are held to the merge base's too, the message names the new files or fields, or says how many lines a line
  count gained over the merge base's count (whatever room its baseline had left: "above its limit" only when the count
  is), and the baseline may rise only by the allowances that landed (a fold). A line count has no allowance rows. A
  count that falls passes with a notice: `python3 scripts/ci/lower_baselines.py --only assistant-root` lowers the
  baseline ("Count ratchets" in `docs/operations/testing.md`); while a count is above its line it still lowers the
  others, and fails.
- **A component's `Host` only narrows**: `TestAssistantHostWidthOnlyShrinks`
  (`server/internal/archguard/assistant_host_width_test.go`, #24451) counts every `type Host interface` under
  `server/internal/assistant` with `go/parser`, every file whatever its build constraints, against
  `server/internal/archguard/testdata/assistant_host_width.txt`. A component package is only a split if the component
  asks the rest of the assistant for little, and a 149-method `Host` is the root package under another import path.
  The number is the methods the interface declares itself; the interfaces it embeds are named beside it, not folded
  in, so moving a method into a shared port is a visible act and not a way to make a number fall for free. The same
  file holds `platform.Base` and every exported interface the `platform` package declares, and an embedded interface
  no line caps fails until a line names it (`settings`, whose `Host` is four interfaces of its own). A component no
  line knows takes at most 30 methods: `knowledge` at 30 is the widest `Host` anybody would call narrow today. With
  `CI_BASE_SHA` a width is held to the merge base's too, so the room a narrowing left is not the next change's to
  spend, and the baseline may only fall;
  `python3 scripts/ci/lower_baselines.py --only assistant-host-width` lowers a line and drops one whose interface is
  gone.
- **Where new code goes**, in this order:
  1. a module, when it passes #13430's membership test (`docs/architecture/core-and-modules.md`: the owner can say "I
     never use this" and the core still works);
  2. else its component package, `server/internal/assistant/<component>`. A component owns its state and declares the
     `Host` interface it needs from the rest; the root implements it and registers the component's entries through
     `server/internal/assistant/kernel/seam` ("Registering a domain's entries"). Its `Host` embeds `platform.Base`
     (above) and its tests build on `platform/platformtest`, so it declares only what it needs of the other parts;
     `assistant/knowledge` is the worked example;
  3. else open an issue for a new component. Never the root.

  **A new feature goes into a component by default**, and one command writes one:
  `python3 scripts/gen/new_component.py <name> --doc "<one sentence>"` (#24452; `--hooks` also writes the `hooks.go`
  and the row that counts it). It writes the package doc with its layer line, the `Component` on its `Host` over
  `platform.Base`, a test on a `platformtest` fake `Host`, the root's `<name>_wire.go` and the `Service` field its
  accessor reads, and the list entries a new package needs, so the right place is the cheap one too; `--help` says
  what each flag writes, and `server/internal/archguard/testdata/component` is its output. Three things still go into
  the root: code the root's own wiring needs (a `<component>_wire.go`, the `Service` field, the registration in
  `New`), a change inside a cluster that is still in the root (its files and their tests), and the root's half of a
  component boundary (the methods a `Host` asks for, answered in the wiring file). Everything else is a component.

  A test of code that stays in the root goes into the existing test file of what it tests. Wiring a new component
  takes a root file (`<component>_wire.go`) and a `Service` field holding it; the PR that adds them moves at least as
  many root files and fields into the component, so the counts do not rise, unless an `issue-N` row reserved the room
  the day the ratchet landed.
- **Components on their way**: `assistant/ownerwords`, the owner's words (#22393): its wiring file
  `ownerwords_wire.go` and its `Service` field `ownerwords` (another package's type, such as `*ownerwords.Component`,
  so its own fields are not counted) are reserved as `issue-22393` rows, and those exact names are the room; the Task
  Kernel's application code under `assistant/task/taskapp` (the name is being confirmed in #19908).
  `assistant/knowledge` landed with the platform base (#22547).
- **Allowances**: the PRs open the day the ratchet landed keep their room.
  `server/internal/archguard/testdata/assistant_root_pending.txt` has a row `<key> <ref> <name>` for each file or
  `Service` field one adds, ref the PR's number, or `issue-N` for room an issue reserved (#22393's wiring file and
  field). A row raises its key's limit by one only while its name is in the tree. Rows come off:
  `python3 scripts/test/assistant_root_pending.py fold --write`, on `main`, moves a landed row into the baseline (the
  limit stays) and drops one whose PR closed without it. The file's `cutoff` line is the highest issue or PR number
  the day the ratchet landed. A PR numbered at most the cutoff that has no row asks for one in #7891 with its number
  and the file or field names; once granted there, the PR adds the rows itself, with its number as the ref and a link
  to the grant, and the ratchet takes a new row only for such a PR and a name the merge base lacks. A later PR gets
  none: its new code goes into a component. The one exception is a row the owner granted in an issue comment, named in
  the row's fourth column as `grant-<issue>-<comment id>` (`src_files 22626 owner_messages_wire.go grant-22545-7410414641`):
  it passes after the cutoff, for an issue, and for a file that landed before the rows caught it.
- **Landing it**: `python3 scripts/test/assistant_root_pending.py pending --write` writes the rows and the baseline;
  it refuses unless the checkout's root package is `main`'s. A root file or field that lands on `main` between that
  run and the ratchet's merge is in neither, and fails `main`: run it again on the rebased branch right before merging.

## The node root package

Package `node`, `server/internal/node` without its subpackages, keeps the connection and the coordination between
domains (#33387). Each domain owns its state in a package of its own. Moving a file out while its state stays behind
does not count, so the ratchets measure state, not only files:

- **State fields**: `TestNodeGlobalsOnlyShrinks` (`server/internal/archguard/node_globals_ratchet_test.go`) counts the
  maps, slices and locks in every struct the root declares, so wrapping a `Node` field in another root struct changes
  nothing. The same baseline, `server/internal/archguard/testdata/node_globals.txt`, holds the root's mutable package
  variables.
- **Interfaces back to the root**: `TestNodeInterfaceWidthOnlyShrinks` (`server/internal/archguard/node_interface_test.go`)
  holds each interface that a package under `server/internal/node` declares and another package could implement to its
  line in `node_interface_width.txt`. The number is the whole method set, embedded interfaces included. An interface no
  line knows takes at most 10 methods. Which ones the root implements is not decided from the syntax, so a package's own
  ports are held too.
- **Borrowed locks and untyped state**: `TestNodeInterfaceEscapesOnlyShrink` refuses a method in those interfaces that
  takes or releases a lock, has a `sync` lock in its signature or returns `any`, except the ones listed in
  `node_interface_escapes.txt`. The list only loses lines.
- **Catch-all packages**: `nodekit` and `runtimeextras` hold no domain. Their non-test files are counted in
  `node_globals.txt` and only fall.
- **Branches of a session operation**: `TestSessionOperationBranchesOnlyShrink`
  (`server/internal/archguard/session_op_branches_test.go`) counts where starting, sending to, interrupting and closing a
  session compare something with one CLI, launcher or terminal host, or call into one CLI's package. The counts are in
  `session_op_branches.txt` and only fall. A CLI joins an operation through `agentexec`'s interface for it (`Starter`,
  `Sender`, `Interrupter`, `Stopper`): the connection that runs the session holds the driver, and the node looks up the
  session's owner, not its CLI. `session.interrupt` works this way for plugins, Codex app-servers and terminals
  (`turnOwner`, `sessionexec.InterruptReply`). The check reads `handleMethod`, the functions its own code was split into
  (a start's `prepareSessionStart` and `startSession`, listed in the test) and one level of calls below an operation's
  branch; its comment says what it does not see.
- **Session records**: `sessionexec/record` owns a session's record: its fields, the stored format, loading, merging,
  saving and the rule that a restriction only tightens. Other code reads a `View`, a copy without fields, and changes a
  record through a named operation of `record.Store`; anything else does not compile
  (`TestRecordsCannotBeWrittenFromOutside`, `server/internal/archguard/record_groups_test.go`). Inside the package the
  fields form eleven groups. `TestSessionRecordGroups` lets only the file that declares a group write its fields, and
  refuses an exported name that takes or gives a whole record. Tests outside the package make and read records through
  `record/recordtest`, in the stored format.

- **Starting an agent again in its terminal**: `sessionexec/switchflow` owns the one order for a move to another
  launcher, another CLI or a permission mode no key reaches, and the books of what is under way (`switchflow.Book`,
  held by the resident process through `resident.Books`). A CLI answers only for itself, through `Source`, `Target`,
  `Relauncher` and `Restarter`; the root says where a session runs and does what its terminals are asked. When to look
  again, what may be sent twice and what a failure goes back to change there and nowhere else.

With `CI_BASE_SHA` every count is also held to the merge base. `python3 scripts/ci/lower_baselines.py --only
node-root,node-globals,node-interface-width,node-interface-escapes` lowers the baselines; nothing raises them.

**New code goes into the domain package that owns its state**, such as `secgate` for permission gates,
`agentexec/<runtime>` for one runtime, `sessionexec` for sessions or `machineops` for machine operations. When no package
owns it yet, name the owner in the issue first. Never the root, `nodekit` or `runtimeextras`.

## Key flows

### Starting a session
1. App: pick a machine → pick a folder (recent projects / browse) → pick a launcher → optional first message.
2. hub → node `session.start`: in the herdr workspace `persona` (created if missing), create a tab (cwd=folder, label=folder name),
   `pane run "<launcher> --session-id <uuid> --mcp-config ~/.persona/mcp.json --plugin-dir ~/.persona/agent-plugin/<version> --plugin-dir ~/.persona/claude-hooks --plugin-dir ~/.persona/claude-live-replies"`
   (the last one, the live replies `MessageDisplay` hook, only while the machine's Settings › Claude Code › Live replies is on; older Claude Code: `--settings ~/.persona/claude-settings.json` instead of the plugins).
3. The node waits for the agent to be ready (`agent wait`); if it is blocked (trust folder, etc.), the screen is pushed to the phone as a `screen` interaction. Once ready, the first message is sent.
4. The node starts tailing the transcript, and events are pushed through the hub to subscribed apps.

### Retrying a held Agent message

The hub forwards the owner's Retry to the devices manager, which owns the held queue and claims each send in its
database. If the last attempt may have arrived, the manager asks the node for echo evidence for that session and
message ID. The node can confirm a match from its echo record. It can authorize another attempt when the live Agent
is idle and the transcript covers the original send through a later turn end. The node rechecks with the session's
input lock held before replacing an ambiguous send receipt. With an unknown result or an older node, the manager can
still confirm delivery from a matching ID in recent turns.

### Answering questions / approving plans
1. claude calls AskUserQuestion → PreToolUse lets Claude draw its terminal dialog → the following PermissionRequest connects `personad hook` to node.sock and sends an `interaction` → the node hands it to the manager (`interaction.create`), which records it and has the hub push it to the app / watch (including a local notification).
2. The user picks on the phone → hub → manager → node → PermissionRequest outputs `updatedInput.answers` → claude continues. If the person answers in the terminal first, PostToolUse withdraws the waiting phone card instead.
3. The card waits whether or not an app is online. The hook leaves the question to the terminal (the TUI shows it as usual, and it can be answered at the computer too) on timeout (30 minutes by default),
   when the node has no connection to its manager, or when a resident node's manager has been away longer than the 10-minute hold (`docs/protocol/protocol.md` "When the manager is away (resident nodes)").

### Phone data tools
claude calls the MCP tool `phone_calendar_events` → `personad mcp` → node.sock → node → manager (`app.call` `phone` / `phone.call`) → hub → a connected iPhone that offers the tool (WS) → the app queries with EventKit → returns the same way.
When no iPhone is connected, the hub wakes the newest iOS registration that offers the tool with a silent push (only when push is set up; a device at most once per 30 seconds) and waits up to 20 seconds for it to connect
(`docs/apple/phone-tools.md` "iOS limitations"). If none does, it returns the error "The user's iPhone is not connected and did not wake up in the background: ask them to open the Persona app, then retry."

### Runtime list origin projection

`internal/sessionorigin` classifies the runtime DTO's pane/host metadata using the host registry, matching the clients' desktop-first origin rule (`docs/protocol/protocol.md`, "Pane/host origins"). The hub's existing list adapter adds this scalar to bounded rows and passes it to `internal/sessionlist`; the generic index only stores and matches it. State, preferences and Agents membership remain with their existing owners.

### Runtime list catalog

`catalog=1` on the paged runtime list (`docs/protocol/protocol.md`, "Projects and spaces"; `server/internal/hub/sessions_read.go`) names the filtered list's projects and spaces, and says each space's folder, read off the space's kept rows as its name is. The index counts the rows by machine and project and by machine and group (`sessionlist.PlaceCounts`, a scan at request time); the hub's adapter turns each directory into a project. What repository a directory holds is not on the row: the adapter asks the directory's computer (`git.status` with `identity_only`), remembers the answer in memory for 30 minutes, and falls back to the folder's name. `place` and `space` are the matching filters, sets of machine and project (or group) pairs.

Why not a field on the row: `proto.Session` has no word left in its size class and `sessionlist.Item` none in a 150-row batch (`docs/lessons/server.md`, "A field that pushes a row past its size class"), and a repository's remote is a fact about a directory, the same for every row in it. Asked per directory when a client opens the view, it costs nothing on a list update, a push or a page, works with the nodes already deployed, and is lost with nothing else when the hub restarts.

### Database transaction & pool boundary rules (#18578)

Every database caller in the hub and managers follows four structural rules enforced by `server/internal/archguard` (`db_tx_boundary_test.go`), `server/internal/db/guardedpool.go`, and `MaxConns=1` tests:

- **R1 (No I/O or same-pool re-entry under a held handle)**: Never run node/hub/bus RPCs, HTTP requests, model calls, human approval waits, or same-pool queries while holding a `pgx.Tx`, an explicit `*pgxpool.Conn`, or an open `pgx.Rows`. Session-level advisory locks (`LockKeyRotation`, `LockManagerMove`) dial a dedicated non-pooled connection.
- **R2 (No transaction callbacks without `pgx.Tx`)**: `server/internal/db` and store adapters must never export `With*` wrappers that hold a transaction without passing `pgx.Tx` to their callback; pure in-memory commit-boundary callbacks invoked inside a transaction must never accept `context.Context` or call back into the pool.
- **R3 (Compile-time I/O boundary & durable leases)**: Logical conversation RPCs enter `logicalPhysical` exclusively via `PhysicalCtx` (`server/internal/assistant/physical_ctx.go`) and coordinate via short-transaction `conversation_execution_leases` / `manager_background_leases` rather than held row locks.
- **R4 (Bounded waits, pool isolation, and O(1) read loops)**: Managers isolate `:fg`, `:bg`, `:ctl`, and `:ext` pools with per-pool `statement_timeout`, `idle_in_transaction_session_timeout` / `lock_timeout` (kill switch `PERSONA_DB_SESSION_TIMEOUTS=off`) and bounded acquire waits (`PERSONA_DB_GUARD=off`). Node event handling runs on a per-machine ordered asynchronous queue (`PERSONA_DEVICES_ASYNC_EVENT_QUEUE=0` kill switch) with a `state.load` flush barrier so `Peer.Serve` stays O(1). Session and usage events have separate byte shares and health readings one latest-wins slot. A full lane first gives up events of closed connections, display telemetry and session lists the node can send again; only then does the reader wait, for at most three seconds, after which the connection is made again. `/api/v1/health` remains pure in-memory 200 for the self-update watchdog; readiness and deep diagnostics live on `/api/v1/ready` and `/api/v1/health/deep`.

`statement_timeout` defaults to 30s on `:fg` and `:ext`, 5m on `:bg`, 10s on `:ctl`, and 2m on a single primary pool. `PERSONA_DB_STATEMENT_TIMEOUT` changes every role and `PERSONA_DB_STATEMENT_TIMEOUT_FG`, `_BG`, `_CTL`, or `_EXT` overrides one; values are milliseconds or Go duration strings, and `0` or `off` disables the bound. An explicit `statement_timeout` in `database_url` wins over defaults and environment values; `WithStatementTimeout` is the explicit code override. Migration transactions, manager data-move `COPY` transactions (`CopyTables`), and key-rotation `ResealSecrets`/`SealingKeySettled` transactions use `SET LOCAL statement_timeout = '0'`, so intentionally long operations are not cut off by the pool default while pooled connections keep their default timeout once each transaction ends. These bounds are a backstop, not a substitute for ending transactions before I/O.

**Extensions never take a request's connection (#38846).** Extension storage, retention and archive reads in `server/internal/db/extension_storage.go` pin `db.PoolExtension` (`:ext`, 4 connections, `PERSONA_MANAGER_DB_EXTENSION_CONNS`), and `server/internal/extmgr/extensions.go` marks every callback of an extension program with it, so a busy extension can only make other extensions wait. A database without that pool uses `:bg`, then its primary pool. Storage reads and scope checks are one lock-free statement: the installation, its grants, the bound run and the document come from one snapshot, and the connection goes back before the document is decoded. Writes hold their own installation's rows and take the shared budget lock only for the quota check and commit. Every storage transaction sets `lock_timeout` to 2s, below the 5s request deadline.

**A message never waits long for its live context (#38846).** A computer asks for `assistant.context` before every message and gives up after 8s. `Service.Context` runs on `:fg` and makes many reads, some of which wait on a lock or a connection whatever the request's deadline says, so the whole answer has one budget: `logicalhistory.Component.AnswerNode` runs it, the caller's checks included, on its own goroutine through `server/internal/assistant/logicalhistory/contextbudget`. A message waits 2.5s when the conversation's last answer (at most 5 minutes old, same computer, same conversation, and only once the late read passed its authority checks) can stand in, 4s when none can. It then goes with that text at the current time, or with no context: never with part of one, which the node would read as sections that are gone. The late read goes on for up to 10s and serves the next message; until it ends, further messages do not wait. The log names each step's time for a context that was late or took over 1.5s. Keep new reads on this path short all the same: connector snapshots stop after 3s, in a read a message waits at most 1.5s for while it has a snapshot; scene memory stops after 350ms; standing and project memory come from the cached batch; project context is read from local files; nothing opens extension storage.

Deep health exposes each pool's maximum, total, acquired, idle and waiting connections. `db_lock_waiting` counts this process's backends currently waiting for a Postgres lock, with bounded per-backend rows; `db_lock_not_available_total` counts SQLSTATE `55P03` from both `lock_timeout` and `NOWAIT`. They are telemetry only: they add no alert, restart, or other private operational policy.
