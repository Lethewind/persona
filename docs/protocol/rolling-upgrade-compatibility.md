# Bidirectional rolling-upgrade compatibility checklist (the previous tracker's #6223)

> Checklist for the implementation and its isolated local verification. The historical rename used baseline `39a706a338` and commit `5969be6293`. The mixed-version probe now uses the supported node baseline `v0.10.1`. Acceptance covers the server, scripts, web and Android protocols/logic; the native system-upgrade boundary is verified separately by the previous tracker's #6152 and the previous tracker's #6192. This checklist does not authorize deployment, uploads, or resuming a release loop.

## Client protocol 2 (#30273)

The [Hub policy](../../server/internal/proto/features_protocol.go) advertises `Protocol = 1` and requires
`MinClientProtocol = 2`. [App admission](../../server/internal/upgrade/hub_checks.go) rejects a client
that declares protocol 1 or omits either `client_protocol` or `min_hub_protocol`. For these clients,
[the Hub](../../server/internal/hub/http.go) returns `409 app_too_old` on ordinary HTTP requests subject to admission.
On the app WebSocket it sends a rejection hello and error, then closes with a policy violation.
Recovery routes and Link connections have separate admission rules.

Protocol 2 meets the floor. It removed the dependency on the legacy `todos_v2`, `integrations_v2` and
`settings_v2` fields and introduced admission handling and confirmation before a disconnecting Hub upgrade.

The current clients declare `client_protocol = 3` and `min_hub_protocol = 1`. Check the declarations in
[Web](../../web/src/lib/early-contract.ts),
[Android](../../android/core/contracts/src/main/kotlin/persona/core/contracts/api/HubNotice.kt),
[HarmonyOS](../../harmony/entry/src/main/ets/core/HubCompat.ts) and
[iOS / Apple](../../apple/Packages/PersonaClientInfo/Sources/PersonaClientInfo/RequestClientMetadata.swift) (the Electron desktop client loads Web).

The [recommended bridge](../../server/internal/upgrade/candidate.go) remains `v0.20.0`. That stable release
carries protocol 2 on all five clients. The [release policy](../../server/internal/upgrade/release_policy.go)
forbids raising a client minimum in the same release as a higher database read or write minimum or a stricter
cutover requirement.

## Retirement checks

For maintainers preparing a compatibility change, the [retirement ledger](../../server/internal/upgrade/testdata/retirements.json)
records the exact providers, consumer selectors and required evidence. Run these checks from `server/`
with `origin/main` fetched. CI can supply the base commit through `CI_BASE_SHA`.

```sh
go test -count=1 -v ./internal/upgrade -run '^TestRetirementInventory$'
UPGRADE_AUDIT_MIN_CLIENT=2 go test -count=1 -v ./internal/upgrade -run '^TestRetirementInventory$'
go test -count=1 ./internal/upgrade -run '^TestRetirementGuards$'
```

The second command explicitly sets the [read-only forecast](../../server/internal/upgrade/retirement_test.go)
to 2, which matches the current minimum. A protocol 2 forecast requires a verified stable bridge, five-client coverage and evidence for historical versions
and external consumers. The two `expected_*` write checks also depend on their respective flag retirements.
Keep the six `todos_v2_*` preferences, channel revision checks, saved Labs values and rollback decoding
under `keep`. A provider can specify a Go type, field and exact count to distinguish a response from storage.

Protocol 2 makes no promise about the mixed `/api/v1/todos` collection or `tasks_kernel`. Migrate callers
and establish the protocol guarantee separately. Check GET and POST independently. Replace the old
`/push/ln-mode` calls before removing the aliases. The retired model-led bundle routes and the
`assistant.model_led_bundle` key were removed in `v0.28.0`: the only clients that still called them were
`v0.12.0`–`v0.15.0`, which declare client protocol 1 and are rejected by the protocol-2 floor, and no MCP, CLI,
script or extension caller used them. The stored `model_led` to `guided` conversion stays in the ledger's
permanent `keep` targets because `v0.12.0`–`v0.15.0` can jump directly to the latest release; the
`assistant.model-led-storage` item remains as the record of that migration but is not a removal target. The
monotonicity guard requires every item ID from the merge base to remain, so it cannot be moved into `keep` or
marked `removed`; the conversion selectors are also copied into `keep` to pin them.

For each new item, use a stable ID and `deprecated` state. Scan by method and route, exact JSON key,
symbol, nested JSON configuration path or literal. Check reported locations, including shipped generated
code and shared path constants whose verb is unknown. Review dynamically constructed routes, runtime
configuration, deployed clients, third-party integrations, private scripts and remote tools manually.
For each required check, record an `evidence` entry with the matching `check` and an HTTPS `url` to the
reviewed result. Reviewers verify the evidence itself. An empty scan alone cannot establish readiness.

A provider can additionally declare `fallback_consumers`: selectors for the literal call points old clients
keep using as a legacy-Hub fallback, each with `min_supported_hub_protocol` and an explicit `files` list of
the reviewed repository files that contain that fallback call point. A fallback hit is subtracted from the
blocking consumers only while the compiled Hub protocol lies inside the declared window
(`min_supported_hub_protocol <= protocol`), and only when the same selector (`match` and `value`) matches at
the same location inside one of the declared files; the inventory prints the protected locations separately.
The scope is exact, not tree-wide: a new occurrence of the same route, key or symbol in an undeclared file
still blocks removal, as does a different consumer selector matching the same line or file (including a
different `config-key` in the same file). A declared `files` entry that does not exist or no longer matches
the selector fails the ledger, so a typo cannot silently narrow the exemption. A window whose floor is ahead
of the current protocol protects nothing. This is only a precise exemption for a reviewed fallback path, never
a blanket `consumers` waiver.

Once all conditions hold and no consumers remain, remove only the named providers in a reviewed change.
Set `state` to `removed`, record the release in `removed_in` and keep the selectors to block reintroduction.
The guard compares with the merge base and follows Git file renames under the same ID. When a file
stays and a target moves out, update that target in `keep` or in the same item's `providers`. Put the
complete old target in `moved_from` on the new entry. Each move must pair one distinct merge-base
target with one distinct destination. The old file must still exist with zero matches. The new site
must have the same exact count (one by default). Moves of `route`, `config-key` and `json-key` targets
preserve both `match` and `value`, and a `json-key` also keeps its Go field name even if the enclosing
type changes. For rewritten code, identify each replacement with its own precise selector.
Once merged, the destination is the protected target for subsequent comparisons. Keep runtime preflight
rules separate from this source audit.

### Node shim classes and the N-1 exit condition (#33387)

Wave 6 separates node-root compatibility shells into two classes. **B-class** shells are zero-conflict pure
aliases or forwarders to an extracted leaf package; once every internal and test call site binds the leaf, they
are deleted in the same refactor (W6-5 removed the generated Cursor alias surface, the AGY account forwarders
and the Orca close forwarders). A file that instead performs a structural type conversion or resolves node-only
context stays in the root even though it imports the leaf (`portscan_shim.go`, `claudepeer.go`).

**A-class** shells preserve an actual N-1 runtime or on-disk contract and are not refactor targets. The `v1`
record import and the hub/manager legacy deployment path (`devices/deploy_legacy.go`, the node-update legacy
drain and busy-refusal flow) remain until BOTH hold: the fleet's oldest supported node is past the version that
needs the legacy path (the V1 → V2 `session_host_v1` acceptance completes) AND the retirement ledger
(`server/internal/upgrade/testdata/retirements.json`) records the provider with passing evidence and no
consumers. Only then is the A-class provider removed in a reviewed change, with its ledger entry set to `removed`;
a Wave 6 cleanup must not delete or weaken it to shrink the root package.

The `assistant.todos-v2-boolean`, `assistant.integrations-v2-boolean`, `assistant.settings-v2-boolean`,
`assistant.expected-todos-v2` and `assistant.expected-integrations-v2` shells are removed in `v0.21.0`
together with the protocol-2 client floor. The L3 `Settings` fields, the six `todos_v2_*` attention
preferences and the Node `assistant.prepare` `settings_v2` signal for nodes that have not advertised the
settings-skill default are retained and recorded in `keep`. The mixed `/api/v1/todos` collection and
`tasks_kernel` keep their own retirement tracks.

## Persona chat totals (#26180)

The main-space assistant response may include `sidebar.unarchived_chat_count`; `assistant_settings` broadcasts carry
that same manager-scoped object after chat inventory changes. The object is optional, but its integer count is not:
zero means no matching chats, not an older manager. Old managers omit the object. The existing settings event crosses
old hubs unchanged; older clients ignore the optional payload and retain their normal settings refresh. New clients
apply a count-only settings event without reloading. The web falls back to its existing unarchived conversation list
only for a missing/null object or count, never for zero. Native clients must omit the number when absent. A sidebar push received during an assistant
read wins over that older response. Keep this compatibility path while older managers remain supported.

## Negotiation rules (shared by every side)

- A new hub reports `persona_contracts_v1` in the authenticated `hello.features` and in the protected health endpoint's capabilities; an app may report the same capability in the WebSocket URL's `features` or in `client_hello.features`.
- Every stable hub since v0.1.0 understands the Persona request headers and sends the Persona session source and wake reason. The 37 stable tags through v0.28.0 also send the old wake key in that same push. Apple has read the Persona source since v0.1.0 (`apple/Shared/Models.swift`, coding key and decoder).
- **All four clients use the released Persona contracts.** HarmonyOS (#47043), Web (#47572, #47617), Android (#47562, #47595) and Apple (#48409) use the current headers, session field and extension endpoints. Browser sign-in storage, saved choices, historical tags, deep links and push key material have separate lifetimes.
- Protocol 2 is the app minimum. Web and CLI skip the native build comparison. Recovery routes have their own admission rules. Extension credentials, links and peers bypass app admission, so check their actual formats separately. The supported node range starts at v0.10.1. Both protocol minima stay unchanged.
- Ignore an old header on its own. If both names arrive, reject conflicting claims before authentication or replay and strip the old spelling before forwarding. For the optional traffic source, discard a conflicting hint. A missing capability still matters for link, look and context projection and for persisted Live Activity registration.
- Signatures, TLS pins, authentication, permissions, manager ownership and operation deduplication are not relaxed for compatibility. A side-effecting request must not be retried under the other name after a failure. Conflicting old/new idempotency headers must be rejected; the operation must not run twice.
- Push encryption envelopes carry no domain-version marker: the derivation context keeps the pre-rename bytes, and new decryptors also accept the new contexts produced during the short rename window; user keys are not rebuilt. The push-to-start attribute type is chosen separately, by the persisted `devices.features`; it must not rely on the current socket's hello alone.
- Compatibility literals live in each platform's compatibility files; non-compatibility code and public collaborative text use only Persona. The old names below are protocol data, not product copy.

## Server, hub, node and manager

| Identifier | Old name / bytes | New name / bytes | New server accepts older clients | New clients accept old servers |
| --- | --- | --- | --- | --- |
| Capability | none | `persona_contracts_v1` | Keep announcing it to older readers. Current headers, session source, wake reason and tool names require no negotiation. | Old clients can still use the announcement. New nodes use one built-in MCP namespace from startup. |
| admin CSRF / cookie | `X-Jarvis-CSRF`, `jarvis_admin`, `persona_admin_tls` | `X-Persona-CSRF`, `__Host-persona_admin` (TLS) / `persona_admin` (HTTP) | Require the Persona CSRF header for protected writes. Write the canonical cookie only, read legacy names only when canonical is absent, fail closed on duplicate same-name cookies, clear canonical + legacy on sign-out | Web sends only `X-Persona-CSRF`, which every stable hub release reads; existing signed-in cookies keep working across upgrade without relaxing origin/session checks |
| HTTP client and idempotency headers | `X-Jarvis-Client`, `X-Jarvis-Op-Id` | `X-Persona-Client`, `X-Persona-Op-Id` | Use only current values. Reject conflicts before receipt lookup or execution. | Web, Apple, Android and HarmonyOS send only current names. Older equal pairs work. |
| HTTP surface hint | `X-Jarvis-Source` | `X-Persona-Source` | Attribute traffic only from an unambiguous current hint. | The HarmonyOS bridge uses the current header. |
| Hub mesh forwarding headers | `X-Jarvis-Peer-*` | `X-Persona-Peer-*` | Read and forward only current Ttl, Source, Node, From, Tunnel, Client, Local and Auth headers. Keep peer authentication, hop limits and source checks. | v0.1.0 already uses the current names for its four mesh headers. Later fields use the same prefix. |
| mesh node Upgrade | `jarvis-node` | `persona-node` | Accept both | Use the legacy Upgrade when unnegotiated |
| Session creation source | `started_by_jarvis` | `started_by_persona` | Read and write the current boolean, including explicit `false`. A missing or null field leaves an existing row unchanged. | All four clients read the current key. Nodes, bundled integrations and the memory extension also understand it. |
| Extension routes and UI | `/api/v1/plugins`, `plugin_ui` | `/api/v1/extensions`, `extension_ui` | The [public route commitment](../extensions/extensions.md) lasts at least through 2027-05-05. | All four apps use the current extension API without retrying a failed request on the old route. |
| node runtime WS subprotocol | `jarvis-runtime.v1` | `persona-runtime.v1` | Accept both | Offer both and accept either |
| MCP namespace / tools | `jarvis`, `plugin_jarvis`, `mcp__jarvis__*`, `jarvis_settings` | `persona`, `plugin_persona`, `mcp__persona__*`, `persona_settings` | Send current tool names. Keep old names readable for history, older managers and running processes. | New launches and resumes register and grant only the current namespace. See MCP namespace / tools below. |
| Voice delegation | `ask_jarvis` | `ask_persona` | Keep the current name on outbound calls and cards. | Voice declares the current tool. Historical names remain recognizable. |
| context/file XML | `jarvis-context`, `jarvis-file` | `persona-context`, `persona-file` | Parse both forms without replacing any user content | Old default when unnegotiated; dual-read |
| launcher source | `jarvis` | `persona` | The managed launcher's typed DTO dual-reads the source enum; do not touch the unrelated `herdr_focus.source` | The managed launcher emits the stable legacy enum; new readers normalize exactly |
| Reply deduplication seed | `jarvis:reply:<kind>:<clientId>` | Was changed to `persona:reply:…` | Restore the legacy seed so retries hit the same receipt | Both ends compute the same UUID and do not send twice |
| Codex thread UUID seed | `jarvis/codex/thread/v1\x00` | Was changed to `persona/codex/thread/v1\x00` | Restore the original bytes | The same thread always maps to the same session; caches/permissions do not split |
| builtin look ID | `jarvis`, `jarvis-{circuit,pixel,facet,blob}` | `persona-visor`, `persona-{circuit,pixel,facet,blob}` | Exact dual-read for built-in IDs only; keep legacy persisted values and normalize on load; retired IDs stay reserved and must not be taken by extensions | The look-retirement rendering policy merged later still holds: do not restore the old renderer; display falls back to Mochi; original selections/timestamps are not discarded |
| look manifest fallback | `jarvis`, `jarvis-circuit` | `persona-visor`, `persona-circuit` | The SDK accepts both legacy enums in a validation projection detached from the original object; since those drawings are retired, the projection maps them to the current Mochi fallback | Do not modify package bytes, digests, signatures or any names; the canonical schema still allows only current looks, and compatibility must not re-enable retired enums |
| Push wake field | `jarvis_wake` | `persona_wake` | Emit only the current reason in one background push. | Apple reads `persona_wake`, present in every stable hub release. |
| Push hub group routing | `jarvis_group` | `persona_group` | Neither key is produced by the server. The group is identified by the key that opens the sealed push. | Apple writes both keys locally and reads the current one first. Keep routing each push once. |
| Push private-key Keychain service | `jarvis.push` | `persona.push` | The hub keeps the registered public key; do not trigger re-registration or generate a replacement key | The previous tracker's #6152 copies the original private key and protection attributes and verifies them by reading back; the new app must still decrypt ciphertext from old hubs |
| Watch recording envelope | `jarvisRecording` | `personaRecording` | Watch/iPhone dual-read, including metadata and userInfo the system already queued; the hub API is unchanged | The previous tracker's #6192 sends the old default or both keys in one payload, deduplicating by UUID/index |
| Watch recording receipt | `jarvisRecordingReceipt` | `personaRecordingReceipt` | Dual-read receipts the system already queued and acknowledge transfers already queued | The previous tracker's #6192 verifies both Watch/iPhone version combinations so recordings are not stuck pending forever |
| HPKE info | `jarvis push v1` | `persona push v1` | Send the legacy bytes | Decryption accepts both byte sets |
| relay grant AAD | `jarvis relay grant v1` | `persona relay grant v1` | Legacy grant bytes remain decryptable | Do not change existing grant keys |
| Live Activity attributes | `JarvisActivityAttributes` | `PersonaActivityAttributes` | Choose by the persisted device feature; when absent use the old type and do not change the push token | Apple's registration must match its actual nominal type; do not persist the capability when the canonical registration type is not declared |
| Deep links / pairing | `jarvis://{pair,link,peer,connector,session}` | `persona://…` | Accept both; token/pin unchanged | QR/install handoff without negotiation keeps links older clients can read |
| Sent assistant web short links | `/j/<conversation>`, `tab=jarvis` | `/persona/<conversation>`, `tab=persona` | The web keeps route aliases; old paths need no regenerated links | All clients dual-read; the previous tracker's #6192 owns the native URL reader on Apple |
| Daemon default HTTP path | `/jarvis/runtime` | `/persona/runtime` | The new daemon serves both; the node does not change the endpoint in its config | The new node sends both WS subprotocols; the endpoint stays as configured |
| pi persistent host/authorization records | `jarvis-host`, `jarvis-allow` | `persona-host`, `persona-allow` | Dual-read the exact types; do not rewrite third-party transcript bodies | Write in a form old readers can read; keep the tool authorization scope; do not treat loss of an old record as a new grant |
| pi in-process takeover slot | `__jarvisPi`, `__jarvisPiHost`, `__jarvisPiAskUser` | `__personaPi`, `__personaPiHost`, `__personaPiAskUser` | Reload takes over the same old host and stops the original instance | Old and new modules use the same slot; no second host is started |
| pi reload command/config | `/jarvis-reload`, `jarvis.json`, `JARVIS_PI_HOST` | `/persona-reload`, `persona.json`, `PERSONA_PI_HOST` | Command aliases, a defined config precedence, explicit empty variable wins | Old config keeps working; permissions are not widened |
| mDNS service | `_jarvis-hub._tcp` | `_persona-hub._tcp` | Advertise both sets under the same hub identity | Browse both sets and deduplicate by hub id |
| Product name in conversation-forwarding envelopes | `是 Jarvis 的另一段对话…` | `是 Persona 的另一段对话…` | Source recognition (`prompts.ParseRelaySource`) accepts both product names; the sentence leaves only two slots open, the product name and the sending tool's name (the tool name is one token, #22266); everything else matches verbatim, and the three checks (the title, the hop count, and the first and last conversation ids being the same) are not relaxed | No change needed: old envelopes are already written into each conversation's transcript and are only read, never rewritten <!-- i18n-ignore --> |
| Certificate SAN DNS name | `*.jarvis.invalid` | `*.persona.invalid` | Do not replace existing certificates and pins | Accept old certificate identities |
| runtime package names | `jarvis-{dsh,pi,paseo}-runtime` | `persona-…` | Accept the old ID for the same package contents | Use the old ID when querying an old node |

The baseline `/api/v1/…` entry points, ordinary WebSocket `type` values and node/manager RPC methods are not renamed wholesale because of the product-name switch; new business capabilities still follow their own negotiation rules. The protocol version was not raised by this compatibility layer. Native identities such as registered Bundle IDs and system controls/Intents are recorded by the previous tracker's #6152 and the previous tracker's #6192; this checklist does not substitute server tests for their system-upgrade evidence.

### First-party native control kernel (`persona_native`, PR1 + PR2)

The first-party `Persona Input` control protocol is additive. The node protocol stays `Version = 2`, `MinVersion = 1`; the control contract is negotiated only through optional capabilities and optional status fields. The legacy pixel-scroll records (type 200) and the Phone Screen AX socket keep their existing bytes and Bundle ID/TCC identity; the new kernel uses a separate `--control` connection on the same private 0600 socket plus one-time token model.

| Identifier | Old node | New node / hub behavior |
| --- | --- | --- |
| `persona_control_v1` | absent | Build-level capability announced by nodes that include the control kernel (same static negotiation style as `computer_inspect_v1`). The hub does not select `persona_native` from the cap alone: it additionally requires the latest `computer.status` to report `persona_control.available = true`. On macOS `available` reflects static node composition/assembly plus the presence of the Persona Input helper bundle (PR2); actual helper readiness is enforced per call (response correlation, `ok` refusal, transport failure and epoch reconnect). A missing assembly leaves `available` false; `auto` keeps `cua`/`lcu`, while an explicitly pinned `persona_native` fails closed. |
| `persona_control_tree_v1` | absent | Available helper serves the trimmed AX semantic tree with stable refs, content `tree_revision` and added/removed/changed diffs. The hub routes `computer_state` to this tree; under `auto` it falls back to `computer.inspect` / legacy multi-hop reads on `unknown method` or a missing cap, while explicit `persona_native` fails closed. |
| `persona_hid_arbiter_v1` | absent | Node enforces the single-writer lease, human-input preemption and safe key/button release when the helper is ready. Without the cap (or availability), the hub keeps external-driver backends and does not assume the 50 ms guarantee. |
| `persona_batch_v1` | absent | PR2: the node validates and executes the typed bounded `proto.ControlBatch` DSL (`find`/`act`/`wait`/`assert`/`recover`, step/timeout caps, bound `approval_revision`/`lease_epoch`/`tree_revision`) and returns a deterministic per-step `ControlBatchReceipt`. Old nodes omit the cap and answer `unknown method`; `auto` keeps legacy paths and explicit `persona_native` fails closed. |
| `computer.persona_control` status (`proto.Computer.persona_control`) | field omitted | Carries arbiter epochs/revision, `available`, cached hello-reported `accessibility` (`granted`/`missing`) and `diff_supported` (false in PR1 because Persona Input returns no frames). PR2 attaches it to `computer.status` results so `auto` can prefer the native kernel when available and status stays consistent across backends. Old clients ignore the optional field. |
| `computer.call` backend `persona_native` | `unknown method` / old tool set | `persona_native` serves `tree` and `batch`; legacy `run_steps`/`run_script` stay on `cua`/`lcu`. Explicit `persona_native` is fail-closed: an unavailable helper, missing capability or unsupported tool returns an actionable error and never silently retries `cua`. `auto` prefers `persona_native` only for served tools when capable/available and falls back gracefully to `lcu`/`cua`; an announcing node that still answers `unknown method` under `auto` falls through to legacy reads. `open_lease` also carries optional `min_epoch`, ignored by older helpers, so a restarted helper realigns its epoch counter to the node's monotonic epoch. |
| `computer.call` `batch` (`proto.PersonaControlRequest.batch` / `PersonaControlResult.batch`) | field ignored | PR2 additive typed DSL request/receipt fields. Both Go and Swift (`ControlProtocol.swift`) declare explicit snake_case `CodingKeys`; unknown fields stay ignored by older peers. |

The control request/result fields (`proto.PersonaControlRequest`, `PersonaControlResult`) are all optional additions inside the existing `computer.call` JSON envelope; no existing field is renamed or removed. The helper result echoes the envelope `id` and `type=result`, so a node correlates every reply. Protected-app checks and the per-App approval gate remain hub-authoritative and are re-enforced on the node; approved secrets continue through the existing one-time fill ticket (with app/ref/count validation) and are never placed in model JSON or trace state.

### Local launchers (#4406)

A managed launcher with `local: true` is the computer's own CLI: no gateway, no key (`docs/integrations/launchers.md` "This computer's CLI").

- **Old node, new manager.** A node that does not announce `local_launchers_v1` would ignore `local` and start the entry as a gateway launcher with no gateway, so the manager never sends it one and refuses its uses there with `node_outdated`. Nor is the computer's shell launcher of the same name run in its place.
- **New node, old manager.** An old manager sends no `local`; nothing changes.
- **Old clients.** They send neither `local` nor `program` when they edit a launcher, so both are kept.
- **Going back to an older manager.** It does not know `local` and would treat the record as a gateway launcher. Delete local registrations first.

### Unified integrations and channel settings

[#22476](https://github.com/nwverse/persona/issues/22476) graduates Server and Web and retires the four legacy Web
settings pages. [#18024](https://github.com/nwverse/persona/issues/18024) tracks native assistant scoping, draft revision
checks, and projection parity on its own schedule. Domain endpoints serve both milestones.

| Field | Mixed-version behavior |
| --- | --- |
| `integrations_v2`, `expected_integrations_v2` | A GA manager returns `true` in the assistant profile and successful settings receipts, including `labs_seen`. It preserves the stored Labs preference for downgrade. The released Android switch can still send `false`. The manager rejects the entire request with `409 integrations_v2_graduated`, which the app handles as a save failure. A write of `true` expecting `false` returns `409 configuration_conflict`. A pre-GA manager still applies its saved Labs choice. A cold unreadable profile returns 503 and new plugin messages get `try_again` before a receipt is stored. |
| `thread_mode`, `thread_idle_hours` | A GA manager applies the saved values. Partial writes from older clients preserve omitted fields. With no mode saved, thread-capable channels accept their opaque `thread` or complete topic coordinates. Split modes also accept opaque keys from older plugins when only those keys are available. During mixed-version rollout, the channel's actual owner must confirm that the two routing fields take effect before Web offers editing. |
| `private_policy`, `group_policy`, `group_overrides` | Additive routing fields. A new hub projects the pair from `thread_mode` on GET so new Web clients render both selectors, while the stored legacy fields and revision hash stay unchanged until an explicit policy write. An old hub ignores unknown fields; its PUT keeps `thread_mode` and omits the new keys from GET. A policy write also stores the closest legacy `thread_mode` projection so old managers and clients keep routing. An explicit `thread_mode` write clears the policy fields. Overrides never apply to direct chats; unknown future policy values are rejected by the new hub and ignored by old clients. |
| Channel `revision`, configuration `expected_revision` | Send the revision from the original draft when the selected assistant returns one. With the field omitted, channel writes use a snapshot captured before body decoding and extension writes use the revision of the selected record. Each save rechecks under its write lock. Changes made before the snapshot can be overwritten by a stale draft. A change after the snapshot returns `409 settings_moved`. Extension conflicts include `current` for editable records, and legacy writes preserve entry lists. |
| Topic bindings in `channels` | The manager stores topic identity, aliases and generation in `thread_topics`. The same write projects aliases with a `SessionID` into `threads` for older managers. A pre-topic manager's write can drop identities, generations and unbound aliases. On roll-forward, settled bindings can be imported from `threads` with fresh identities. Queued receipts tied to missing identities fail without rerouting on recovery. Drain pending deliveries before rolling back to a manager that writes legacy-only bindings. |
| `target_override` | Optional detail metadata. Clients can display `topics`, `groups_and_topics`, or `threads` as the precedence hint. Older clients can still edit the default target and follow `settings_url` to `settings/plugins/<id>` or `settings/connectors/feishu-bot`. |
| `configuration.*.section` | A manifest property can group a field under `connection`, `channel`, `inbox`, or `advanced`. Omitted or empty keeps the existing form valid. Older clients ignore the returned form hint. Extensions declaring the hint need a matching minimum hub version in `engines.persona` for install-time validation. |
| `integrations_projection_v1` | A connected assistant names it in `manager.hello`. A hub that serves the projection publishes `integrations_projection_v1: true` on that assistant's entry in `GET /api/v1/managers`. With the field absent, use the existing settings reads for the same assistant. Older clients keep their existing read and write routes. |
| `capabilities_catalog_v1` | An updated hub exposes this on the selected assistant's manager roster entry when its live capability list includes it. Use the catalog and detail at `/api/v1/assistant/capabilities` with full access. If the roster flag is absent for an online assistant, use its existing Integrations and Modules reads. A refusal or outage stays with that assistant. Scoped guest probes keep their original response. |
| Projection `credentials_read_only` and `subscription_alert` | Older clients can ignore both optional fields. The existing `edit: settings` value keeps bot controls available for file-managed credentials. With an older assistant, use its reported `edit` and use the returned availability for the catalog status. |
| Admin extension assistant selector | An absent `X-Persona-Manager` header and `manager` query parameter keep the existing default-assistant behavior. Valid selectors use the existing manager roster and header precedence. The hub rejects an invalid or unknown selected assistant before forwarding. |

### Settings approval presentation

Settings approval interactions may include a display-only `tool_input.settings_diff` object (version `1`).
It has localized labels and ordered groups with candidate rows, before/after fields, or a plain note. Its presence does
not alter the interaction or the answer. Older clients keep using `summary` and the existing tool input. Clients that
understand the projection fall back if it is missing, malformed, or has an unknown version. Sensitive settings keep
their existing redacted representation without a structured diff.

### Settings v2 graduation

A GA Manager returns `settings_v2: true` in every assistant profile and successful `PUT` or `PATCH` receipt from
`/api/v1/assistant`, including `labs_seen` receipts. Older Web, iOS, and HarmonyOS clients can use the same field
to choose the Settings layout. Current Web, iOS, Android, and HarmonyOS clients open their Settings home without
waiting for the profile.
[#27231](https://github.com/nwverse/persona/issues/27231)

| Operation | Mixed-version behavior |
| --- | --- |
| Write `settings_v2: true`, `null`, or omit the field | Explicit `true` still requires the owning Manager and a full role. The Manager ignores the compatibility value and applies any other settings in the patch. A patch with no other settings returns the profile without a save or settings refresh. |
| Write `settings_v2: false` | The Manager checks type, target, and role as before. An authorized patch with explicit `false` is rejected in full with HTTP 409 and `code: "settings_v2_graduated"` in the standard API error body. |
| Send `"settings_v2"` in `labs_seen` | Older clients can send it alongside other Labs IDs. The Manager accepts it as an ordinary receipt ID. |
| Roll back the Manager binary | The old binary reads its original saved Labs preference. A GA Manager keeps the stored false, unset, and true states for rollback. |
| Prepare a Node | The Manager omits `settings_v2` from `assistant.prepare` only when the Node advertises `assistant_settings_skill_default` in `node.info`. Otherwise it sends `settings_v2: true`. Nodes with this capability select the built-in `persona-settings` skill when the field is omitted, `null` or `true`. Explicit `false` disables only the built-in for that workspace. |

This optional capability describes the default, not proof of installation. User and extension skills still take
precedence, and the second runtime gets a link only when the managed copy is present. Without the capability, a
Manager cannot assume the Node selects the built-in on omission. The Node protocol floor is unchanged.

### Custom Web page authorization (#31301)

| Pair | Behavior |
| --- | --- |
| New Hub and older manager | The Hub omits `assistantwire.Hello.web_bundle_review_selection`. Older managers see no reviewer selection support. The Hub no longer routes review requests or accepts completion messages. |
| Older Hub and new manager | The manager ignores the old selection bit and exposes no review handler. Upgrade the Hub before enabling pages without receipts. |
| Older manager and new node | Node protocol 2 retires `web_bundle_review_models` and the review RPC. An old call gets an unknown-method error. Both protocol minimums remain 1 and the required capabilities are unchanged. |
| New manager and older node | The manager ignores the old capability and never requests a review. Historical review session IDs remain reserved. |

The Hub reads and writes database generations 1 and 2. Ordinary opens keep generation 1 compatible with the
previous Hub: the database supplies an empty object for the old required page contents, and new writes omit that
column. Only the [controlled upgrade](../operations/hub-update.md#stopped-database-backup-and-recovery) from 1 to 2
removes review storage. It runs the consent backfill first if needed, preserves grants and revocations, and records
the new generation in the same transaction. To return to a generation-1-only Hub, restore its paired backup rather
than switching binaries against the contracted database. The Manager generation and page snapshot wire format do not change.

### Single-session existence probes

`session_exists_v1` is additive and does not raise the node protocol floor. A node announcing it answers
`sessions.exists {session_id}` from its latest complete visible inventory, without synchronously rebuilding that
inventory. The answer uses the same primary-ID and alias matching as `sessions.list`. An inventory that has not been
built or is more than five seconds old returns an error rather than claiming absence.

| Pair or state | Behavior |
| --- | --- |
| New manager and capable node | The archived-worker and vanished-segment live checks use `sessions.exists` with an eight-second single-probe cap; the caller's earlier deadline or cancellation still wins. A valid `exists:false` confirms absence; `exists:true` keeps the worker live. |
| New manager and older node | No capability means the manager uses the original full `sessions.list` probe. An explicit `unknown method`, `unknown_method` or `method_not_found` despite an announcement uses the same fallback within the original probe budget. |
| Older manager and new node | The older manager never calls the additive method and keeps its original full-list behavior. |
| Stale inventory, other RPC error, timeout, cancellation, offline/reconnect grace, or malformed answer | The manager remains fail-closed and does not declare the session missing. It does not retry through another method, except for the explicit unsupported-method cases above. |

The hub's display cache alone never proves absence. The owner-result transaction's final recheck remains in-memory
with no RPC or database read, and existing turn-closure and result-delivery proofs are unchanged.

### Transcript search for a line's sender (#22324)

`sessions.senders` is an additive node method and announces no capability: the manager's `owner_messages` asks each
computer about the lines that arrived in its Agents' sessions and that nothing it read already gives a sender, and
the node answers from the sending tool calls in the transcripts on its disk (its row in `docs/protocol/protocol.md` "hub ↔ node RPC").

| Pair or state | Behavior |
| --- | --- |
| New manager and new node | A line the node finds a sender for is an Agent's (`agent`); one it does not, on a disk searched through, stays the owner's (`owner_typed`). |
| New manager and older node | The node answers `unknown method`: that computer's lines with no sender are `unverified`, never counted as the owner's; the lines other evidence settles keep their source. |
| Older manager and new node | The method is never called. |
| Timeout, a search stopped at its deadline, another error | As an older node for that computer's lines, and the computer is named under `incomplete`. |
| A line under six runes asked with `delivered` (#28730), and a node before it | The node ignores the field and counts every call in the short lookback carrying the words: a short line may be taken for an Agent's, never the other way round. A node before it does not look its own short lines up either, so the manager judges them `unverified` and keeps none until that node is updated. |

### Antigravity automatic compaction quota (#19409)

A new node asks for `agy_idle_quotas` in `state.load`. Only a manager supporting revision-checked writes returns
the object with the machine's current revision and account scopes. Only then may the node call
`state.agy_idle_quotas`. A stale revision returns the current state and denies the attempted reservation. An older
node never asks for the field. With an older manager the node keeps cooldowns and recovery pacing in memory for
that connection, so a restart loses those limits until both sides are upgraded.

### Sessions started by Persona

A manager sends the boolean `persona_started_sessions_only` in `node.configure` only to nodes that announce the
capability of the same name. When true, the node filters `sessions.list`, `sessions.changed`, and `sessions.history`
to sessions started by Persona. The full configuration resets an omitted value to false. Partial updates retain
the current value. An older node continues to list all discovered sessions until upgraded.
Session state carries optional `external_resume` and `launch_transcript` provenance. When the filter is enabled,
`state.load` also returns `older_persona_starts`, a list of session and transcript IDs outside the full session-state
window. Enabling the option on a connected node includes that list in the partial `node.configure` update.
`GET` and `PUT /api/v1/machines/{mid}/persona-session-filter` return `{on, source}` (`"machine"` when set on that
computer, `"default"` when inherited). When the filter is on and the hub has fresh node accounting, the GET also
returns optional `hidden_count` and `total_count` (the node's `persona_filter` accounting from `sessions.list`:
`total` is the full inventory and `hidden` the rows the filter hides). The fields are pointer/omitempty: an explicit
`0` means the node reported zero hidden sessions, while an absent field means the count is unknown (an older node
that omits `persona_filter`, a node that has not listed since reconnect, or an offline computer); clients render the
chip without a number in that case. Older hubs do not send these fields at all, and older nodes do not send
`persona_filter`. They are a devices manager's routes (`devicewire.Routes`): the hub relays them
by `{mid}` to that computer's manager (404 when the computer does not exist, 503 `assistant_offline` while its manager
is away). `PUT` accepts `{on}` from a full-credential device, saves that computer's choice in manager settings
(`agents.persona_started_sessions_only/<machine id>`), applies `node.configure` immediately to that computer's node
alone, refreshes the hidden-count accounting with a fresh `sessions.list`, and broadcasts `persona_session_filter`
carrying `machine_id` once for the switch and again after the counts refresh so an open Work chip refetches the
count. Precedence for each computer is its own setting,
then the legacy manager-wide default (`agents.persona_started_sessions_only`), then its config file default
(`machines[].persona_started_sessions_only`), so existing computers keep their prior behavior on upgrade until
changed. No node binary change is required because `node.configure` is already per node.
Legacy `GET` and `PUT /api/v1/machines/persona-session-filter` (`{on, configured}`) remain available for older
clients: they are relayed to the manager the request names (else the default one) and read or update the inherited
default for computers without a per-computer setting, pushing updates only to those computers and broadcasting
`persona_session_filter` without `machine_id`. Newer web clients fall back to the legacy route when the per-computer
route answers 404 or 405 (keeping the hub-wide explanation), and hide the control when both routes are absent. Hubs
built between #18350 and #18480 answered the legacy routes themselves and sent the choice to the managers as
`persona_session_filter_mode` in the hello and `devices.config`; no released hub did, and a current manager ignores
that field.

### Agent tab naming (#15387)

| Pair | What happens |
| --- | --- |
| New hub and manager | An unnamed start gets a local placeholder immediately. `agents.tab_name_started` carries the returned session and expected tab identity, and the late model name uses the node's guarded rename. |
| New hub, older manager | `agents.start_params` keeps the older synchronous model naming behavior. The older manager does not understand the completion event, so the new guarded late rename requires a manager upgrade too. |
| Older hub, new manager | Start parameters carry the local placeholder without a model wait. An older hub does not emit the completion event for a synchronous start and retains its legacy asynchronous post-start behavior; upgrade the hub for the guarded completion path. |

### On-demand assistant skills

| Pair | What happens |
| --- | --- |
| New manager, older node | `assistant.prepare.claude_md` retains the complete work and rich-view procedures. The older node ignores `work_guide_md` and `views_guide_md`, so it never refers to a built-in skill its binary does not carry. |
| Older manager, new node | An absent `views_guide_md` keeps the manager's complete rich-view procedure. Existing `work_guide_md` behavior is unchanged. |
| New manager and node | The node syncs both native skill roots before writing instructions. It selects compact rich-view guidance only when both managed `persona-views` copies are ready; if work guidance was requested, its readiness is checked independently. |
| Local same-name skill | A newly introduced built-in does not adopt or replace an existing `persona-views` directory. The node retains the complete instructions because that local directory is not a verified managed copy. The managed directory's marker and a separate ownership file must be hard links to the same inode, so copying and editing the directory revokes ownership. If a later per-send sync finds a user replacement, the node restores its saved complete instructions and stays on them until a new prepare verifies the managed guide. |
| Node downgrade before the next prepare | The shared legacy inventory does not list `persona-views`. An older node therefore does not remove it as an unknown managed built-in, and a process resumed with compact instructions can still read the on-demand skill. A cached same-name extension disables compact selection because an older node may copy it over the managed guide; if that happens, the next runtime sync restores the saved complete instructions. The next prepare from an older manager also restores the complete inline procedure. |

A working supervisor started with the legacy complete policy keeps that exact policy across a manager upgrade until an idle send. Main, background and side conversations without a direction record persist their selected role in `assistant.supervision_roles`; existing `direction.RoleInEffect` records remain authoritative. A new main or background conversation records its compact role only after the node accepts the start and returns the conversation id. Other role changes share the send's outcome settlement: a refused idle send restores the previous baseline, and a policy-only lookup cannot create one. Leader membership transitions inherit only a previously recorded role, before the new membership becomes visible; a pre-upgrade process without that evidence keeps the complete policy. A missing or unreadable baseline always fails closed rather than changing a working process's fingerprint.

A manager downgrade while a role-filtered supervisor is working is a deliberate compatibility limit, not a seamless policy switch. The older manager presents the legacy complete fingerprint, so the node keeps the running process and its policy unchanged and refuses that send as busy; existing supervision delivery retry waits for idle, while a direct follow-up can receive the busy response. Once idle, the older manager's complete policy can be accepted normally. The node's supervision-policy fingerprint and busy guard are not relaxed for this downgrade case.

### Extension data kept on computers (#50017)

`plugin.node.sync` gains the optional `retained`, and the `plugin.node.identity` reply the optional `owned_slots`. Neither announces a capability or raises a protocol floor. The manager binds every installation on nodes with `plugin.node.identity` (v0.10.1 on), where it bound only renamed ones before.

| Pair | What happens |
| --- | --- |
| New manager and new node | Slots uninstalled with their data kept are in `installed` and in `retained`: packages go, `data` stays. |
| New manager, older node | `data` stays because the slot is in `installed`. The node keeps the packages of a bound slot until it is updated. It does not say which slots have files, so an unbound slot is used by name, as before: if the computer missed both a removal and a new installation, that installation can read the removed files. |
| Older manager, new node | An older manager lists only installed extensions, so its sync still deletes the data of an uninstalled one. Upgrade the manager to keep it. |
| Installation made by an older manager | It has no `node_data_since`. Unbound files are taken as its own. Files bound to another installation stay, and the program is not started on them. |
| Reinstall made by an older manager while the computer was away, then another by the new one | The data is counted from the older manager's reinstall, so files bound to an installation before that are emptied. |

### Assistant command-gate rules and invalidation (#18457)

`assistant.gate_rules` is an optional manager-to-extension call. It adds no manifest or gate-file field and does not raise the node protocol floor. An older extension's `unknown_method` or `no_contribution` answer leaves its static gate unchanged. A new manager still sends the merged static and dynamic rules through the existing `assistant.lark` response, so an older node can consume them on its normal lazy refresh.

| Pair or state | Behavior |
| --- | --- |
| New manager, older assistant or node | The optional `assistant.lark.invalidate` call answers `unknown method`; the peer keeps its existing minute-based pull. |
| New manager and node after a gate-related extension change | The manager applies the runtime change first, then asks the assistant to invalidate every connected node's cache. The node discards old allow rules immediately and pulls again. |
| Explicit invalidation or transport replacement, refresh unavailable | The node keeps only command-recognition metadata with deny rules and refuses gated calls until a same-generation pull succeeds. A resident connection hands only this deny-only snapshot to its replacement. |
| Ordinary one-minute TTL refresh unavailable, without explicit invalidation | The node keeps the last good configuration, preserving the existing offline behavior. |
| Manager or extension downgrade | An older manager does not request dynamic rules and serves the static gate only. Static rules therefore remain the independent conservative fallback. |

### MCP namespace / tools

The node registers the built-in handler as `persona` at cold start and on resume for Claude, Codex and guests.
The shared Agent configuration and individual tool grants use the same namespace before and after a reconnect.
A change in the hub feature list no longer invalidates a warm process on naming grounds. Write policy, tool
visibility and other launch restrictions still apply.

The node reads the connection-local
`mcp_wait_v1` flag afresh for every local `mcp.call`, so the next call follows a hub upgrade or rollback while the
assistant keeps running. A call that started without the feature is not registered retroactively, and one already
registered keeps its own lifecycle through its final response.

Resumed assistant sessions also register only `persona`, including idle recycling and scheduled-task
resumes. Claude Code 2.1.322 was driven through a real two-turn check: the first turn called
`mcp__jarvis__todo_decisions`; resuming that transcript with only `persona` configured completed the next request without
a provider or transcript error. Historical recognition remains independent of registration, so readers and read-only
worker supervision accept both `mcp__persona__report_to_supervisor` and its legacy name. Generated assistant instructions
tell the model to translate old `mcp__jarvis__X` references in stored routines to `mcp__persona__X`.

The Antigravity companion registers only `persona` whatever the hub: `agy` names the tools after its own label for the
server and `personad mcp` sends the hub bare tool names, so a second namespace would only count every tool twice against
`agy`'s tool budget (#7333).

Only `persona_settings` is listed in the assistant's tool schemas. `jarvis_settings` remains accepted by the call path
and normalized to `persona_settings`, so an old direct call still runs without publishing a second identical schema.

A Claude Code Agent start and a herdr resume refresh only the shared `mcp.json` at the same path. The Paseo
bridge reads that file too. Both allow lists name only `mcp__persona__<AgentOwnTools>`. The in-node and standalone
doctor compare against that same file. A repair replaces stale registrations and preserves a current file when
repairing other settings. No connection snapshot is read or written for this purpose.

**Older processes.** Previously generated configurations can still launch a process with `PERSONA_MCP_ALIAS=1`.
That process advertises only `persona_tools_search` and `persona_tool_call`. Keep the restricted catalog and
the normal underlying call checks for those launches. Current nodes never set this marker.

**Folded meta-call approval equivalence.** When tool folding is active, an Agent's Claude Code sees the two
meta-tools (they are deliberately absent from `--allowedTools`, so every meta call reaches the PermissionRequest
hook). The node hook (`node/hooks.go`) unpacks the `persona_tool_call` / `persona_call` envelope with the shared
pure mapping `compat.FoldInnerCall` / `FoldCanonicalName` and builds the card from the real inner tool name and
arguments: the card title resolves through the hub's normal Persona-tool title catalog and the risk/decision
classification sees the original action. The same canonical mapping is applied at the other display/tracking
sites named in the design — tool-view correlation (`node/tool_views.go`), runtime permission interactions
(`node/runtimes_events.go`) and the Codex live-tool reader (`node/agentexec/codex/codexlivetools`) — with safe fallback for
empty names or non-object arguments.

For an Agent session, choosing "Always" on such a card records only `foldGrants[sessionID][innerName]` in the
node's process-memory table (`node/nodekit/fold_grants.go`): a later meta-call wrapping the same original name is allowed
by the hook without another card, while a different inner name still gets its own card. The hook never emits an
`addRules` rule for `persona_tool_call` (or `persona_call`), so "Always" cannot widen into a wildcard over every
folded tool; a malformed envelope grants nothing and also writes no meta rule. The table is memory-only, bounded
and concurrency-safe, is cleared with the session clear/retire path and by stale eviction, and never touches disk
or Claude's settings. Assistant sessions keep their existing path — the assistant's `--allowedTools mcp__persona`
already allows the whole Persona server and hub-remembered `AlwaysKeys` govern revocation — and do not use the
node grant table. Hub-side visibility, guest/space/aside/inbox gates, approval cards and per-tool usage continue to
run under the unpacked original name, so the security boundary is unchanged.

Registration and historical recognition are separate: transcript readers, task completion and supervision folding
continue accepting `mcp__persona__*` and `mcp__jarvis__*` forever. Extension namespaces and their permission rules are
unchanged. Guest allow lists remain restricted to their configured tools; namespace selection grants no extra tools.

### Rewinds stored with the session (#40310)

The session-state row gains `pending_rewind_anchor`, `pending_rewind_cut_uuid`, `pending_rewind_reset`, `pending_rewind_cut`, `rewind_cuts`
and `rewind_held`, kept in the session's existing settings value: no table changes. A manager that stores them answers `state.load` with
`keeps_rewinds: true`.

| Mix | What happens |
|---|---|
| New node, older manager | The manager drops the fields, so a restarted node would show the rewound turns again and lose the messages that wait to go in again. The node therefore does not offer `rewind_any_point`, refuses the preview, takes only the owner's own messages as a target and does not stop a running turn. A pending rewind to one's own message is still forgotten when the node restarts before the next message, as before. |
| Older node, new manager | The manager stores the fields the node sends. An older node that knows none of them leaves them out, which clears them: it cannot apply them, and a stale rewind must not come back later. |
| Older node (from before `report_cut`), new manager | Its answer names only the point it cut at, or nothing. The branch begins at that point, or at the one asked for, and may miss the last lines of a turn that was stopped. |
| Manager upgraded while the node stays connected | The node asks for `state.load` on the new connection and offers `rewind_any_point` from then on; what it still holds in memory is stored with its next `state.put`. |

### Agent third-party MCP exposure rollout (#29958)

The Agent MCP exposure policy is node-local: it adds no session-start field, node capability or hub feature, so an old hub with a new Node and a new hub with an old Node keep their existing RPC contract. A new Node enforces the configured policy only on native Claude Code terminal starts. An old Node ignores the policy file and continues inheriting user/project MCP registrations; a new Node talking to an old hub still protects a newly started session because the decision needs no hub data.

The session-state row gains optional `mcp_policy`. A new manager stores it as opaque node state and returns it on `state.load`; an old Node ignores the unknown field. An older manager's typed state record does not know the field and therefore drops it: after a Node restart against that older manager the row is treated as legacy `inherit` until the manager is upgraded, while resumes within the same Node process retain the in-memory policy. A row without the field means `inherit` on resume, preserving sessions started before the upgrade. A new session records its resolved policy before its first launch and keeps it through resume, launcher switch and herdr restore. Removing the policy file never widens an existing session: its recorded allowlist remains until a new Agent is started. Other runtimes are currently unchanged, as recorded in [the Claude integration support matrix](../integrations/claude-integration.md#third-party-mcp-exposure-for-agents-29958).

### Conditional automatic stop

`session.stop_if_idle` is additive; the node protocol version and minimum remain 1. It takes
`{session_id, retire:true, stop_cause}` and returns `{stopped}`. Only an automatic stop cause is accepted.
The node refreshes runtime state and checks cancellation and pending/recent input before each Ctrl+C while holding
the session's typing lock. Incoming input is recorded before waiting for that lock. Input recorded between keys
prevents the second interrupt.

Managers use cancellation-enabled `device.retire` and `devices.retire_call` across the existing bus, only for this
method. Ordinary `device.call`, `devices.call` and explicit user stops keep their completion semantics.
An old hub, manager or node refuses the new method without stopping anything. There is no unconditional
`session.stop` fallback; the Agent stays available until a compatible path can retire it safely.

### MCP progress wait kinds

`mcp_wait_v1` is additive and does not raise the node protocol floor. Only an MCP process that has a progress token
sends `wait_updates:true`; only a node whose authenticated hub currently announces the feature generates a `call_id`
and forwards the opt-in for that call. An old MCP process sends neither field, and an old node or hub returns one final
local-socket line as before. An old manager ignores the optional fields and publishes no updates, so a new MCP process
keeps `Still waiting`. An actually old MCP binary retains its historical lowercase `still waiting`. A new node never
sends an interim line to a client that did not opt in.

### Preserved original chat images (`original_path`)

`proto.Image.OriginalPath` (`original_path`, omitted when empty) and `<attached_images>` metadata lines of the form
`original[<index>]:<path>` are purely additive and keep the node protocol version and minimum at 1. All existing clients
(Web, iOS, Android, Watch) strip `<attached_images>...</attached_images>` from visible message prose and only render
lines starting with `/` or `~` as attached photo thumbnails, so `original[<index>]:<path>` lines never appear as stray
text or duplicate thumbnails on older clients. Share projections (`assistantshare`, `transcript/share_user_input.go`)
and echo matchers strip `<attached_images>` blocks, so local original paths never leak into public shares or break
optimistic echo settlement.

| Mix | What happens |
|---|---|
| New Web, older hub or node | Older hubs without `upload_attachment` cause Web to skip background original uploads and send only the model-sized inline image. If an older node receives `original_path`, its JSON decoder ignores the unknown field and delivers the inline image as before. |
| New node, older client (iOS / Android / Watch / older Web) | Older clients ignore unknown `Item.image.original_path` and strip `original[<index>]:<path>` inside `<attached_images>` without rendering a second thumbnail; they keep viewing and downloading the inline/transcript image normally. When bare model paths and `original[<index>]:` lines coexist (e.g. Codex `local_image` or outside Claude sends), the node merges bare paths first inside a single `<attached_images>` block so iOS and Android's first-block scanner continues seeing every bare photo path. |
| New Web, older transcript / deleted original / offline machine / restricted file | Old messages have no `original_path` and use the transcript image directly. If a preserved original file was deleted, the source computer is offline, or URL signing / download fails (403/404/503), `ImageViewer` and `AttachedPhotos` fall back to the compressed transcript image once without retry loops for viewing, Copy, Download, and Open in New Tab. |
| Hub `image_limits.max_side` raised from 1600 to 2000 | Clients that read `hello.image_limits` adopt 2000 px automatically (within Claude's 2000 px cap for >20 images); older clients keep 1600 px and remain fully compatible. |


Live updates use the existing `devices.notify` event `mcp.wait {call_id, kind}` and local interim lines
`{"wait_kind":kind}`. Managers that accept hub-mediated approval relays declare `mcp_wait_v1` in `manager.hello`; the hub
checks the current connection before each such relay. The optional UUID `call_id` on `computer.call` and `computer.elicit`
correlates a nested LCU interaction without another connection. A target node advertises the same capability in
`node.info` to promise that it preserves the id through that pair. The manager sends the id only to such a target. Its
in-memory registry binds that id to the originating machine and live wait state, so a nested card joins the same reporter
without any machine-routing field. Unknown, malformed, oversized or completed ids get no reporter and never fail the
underlying tool call. Old upstream peers omit or ignore the id and publish no nested update. For an old target on an
otherwise new path, the manager instead publishes `unknown` while that target owns the delegated `computer.call`, then
restores the preceding live state; a silent target must not leave the terminal saying `Waiting for the computer` while
an uncorrelated approval is open. A native permission with both session and always scopes reports `approval` even when
its four choices use question-card presentation; a genuine enum question reports `answer`.

No peer is required to understand a new event: absent updates mean `unknown`, and every receiver normalizes an
unrecognized enum to `unknown`. The four terminal messages are a presentation mapping only;
`unknown | approval | answer | computer` is the entire wire state. Nothing is persisted, and removing the pending call
before its final socket write prevents late updates after the answer. The peer-combination table and terminal messages
are in [protocol.md](protocol.md) ("MCP tools (`personad mcp`)").

### Task workspace sources

The read-only `task.workspace.capabilities` probe adds optional `empty_repositories` and `local_git` fields.
The base `task_workspace_v1` capability and the node protocol floor stay the same.
For cross-computer replacement the Manager requests `check_idle: true` on `task.workspace.inspect`
and requires `idle_checked: true` in the reply. An older source Node ignores the optional request
field, so it cannot authorize replacement until it is updated. Ordinary inspection is compatible.

| Pair or state | Behavior |
| --- | --- |
| New manager and capable node | New isolated task dispatches use node naming and preparation. A local Git source is frozen to its actual commit. A folder-only workspace uses the empty-container capability. |
| New manager and older node | Ordinary dispatch keeps its engine checkout path when the probe omits local support or is unknown. A transport error remains a failure of that attempt. A bound-remote backend plan keeps using the original capability. |
| Older manager and new node | The manager still sends the original preparation and launch fields or calls the engine's checkout methods. A legacy checkout keeps its existing path and ownership rules. |
| Node rolled back after a workspace operation was saved | A retry keeps the saved operation and computer. If the peer cannot read the selected source, the operation can continue after the node is updated. The manager does not replay the start through the engine. |
| Older client and new manager | Optional `system_defaults` and `branch_sources` can be ignored. The naming-plan digest and fields for existing remote plans are unchanged. |

### Why an idle task is idle (#24266)

Core Task summaries (`GET /api/v1/tasks`, and the detail's task, which embeds the summary) add an optional
`idle: {reason, since?}` on an idle task: `not_started`, `queued`, `start_failed`, `finished`, `stopped` or
`computer_offline` (`schema/wire/task-core.schema.json`, `CoreTaskIdle`). The to-dos' `orphaned.since` now comes from
stored facts (the gone Agents' last recorded activity, a queue's start) and is left out when none says; before, it was
when the manager first saw the orphan, reset by a restart.

| Pair | Behavior |
| --- | --- |
| New manager, new client | The Tasks list, detail and workspace rail name the reason ("Nobody is working on this", "Didn't start", "Queued", "Follow-up", "Computer offline"); a task nobody has started keeps the plain idle label. |
| New manager, older client | `idle` is an unknown optional key and is ignored: the client shows the phase alone (idle, "Open"), as before. A reason this build does not know decodes to its unknown and shows the phase alone. `orphaned.since` is optional on every client (web ignores it; iOS and Android decode it as optional). |
| Older manager, new client | No `idle` arrives: the phase alone, as before. |
| Manager restart | `idle.since` and `orphaned.since` are read from stored facts, so a restart does not move them; what nothing stored says stays absent. |

### Waiting tasks' cards beside the task list (#39368)

`GET /api/v1/tasks?cards=waiting` adds `cards` to the answer ([todos.md](../assistant/todos.md), "Core Task read API").
No capability names it: a reader looks at what came.

| Pair | Behavior |
| --- | --- |
| New hub and manager, new web | The waiting rows are drawn from the cards; no detail is read to fill in the list. |
| Older hub or manager, new web | The unknown parameter is ignored and no card comes: the web reads the details of up to 30 waiting tasks, as before. In a merged list only the older manager's tasks are read so. |
| New hub and manager, older web, iPhone or Android | They do not ask, and the answer is the one they had. |

### Why a working task works and what a needs-you task asks (#38669)

Core Task summaries add two optional objects beside `idle`: `working: {reason, since?}` on a working task (`starting`,
`running`, `background`, `reviewing`) and `needs: {kind, since?}` on a needs_you task (the kind of its most urgent ask)
(`schema/wire/task-core.schema.json`, `CoreTaskWorking`, `CoreTaskNeeds`). No phase value is added: a task whose
Agent is starting is still `working`.

| Pair | Behavior |
| --- | --- |
| New manager, new client | The Tasks page can say "Starting the Agent", "Checking the result" or "Approve its plan" instead of the phase alone. |
| New manager, older client | `working` and `needs` are unknown optional keys and are ignored: the phase alone, as before. A reason or kind this build does not know decodes to its unknown and shows the phase alone. |
| Older manager, new client | Neither arrives: the phase alone, as before. |
| Older hub, new manager | The hub's merged list (`internal/hub/federation`) decodes each manager's rows into its own type, so it drops `working` and `needs` until it is updated: the phase alone, as before. |
| A new ask kind in the To-dos view | The manager leaves `needs` out until `CoreTaskNeedsKind` lists the kind; a test holds the two lists equal. |

### Who a task's plan names before an Agent works on it (#38647, #42252)

`GET /api/v1/tasks/{id}` adds an optional `planned_run: {machine_id, runtime, model?, preset?, effort?}` to the task
(`schema/wire/task-core.schema.json`, `TaskPlannedRun`): the launch the manager resolved when it made the plan. Only the
detail has it. The list would need one more read of the plans, and neither page that says it draws it from a list.

| Pair | Behavior |
| --- | --- |
| New manager, new client | A task nobody has started says who will do it: the resolved preset/role, engine, model and reasoning effort when chosen or configured, and the computer. |
| New manager, older client | `planned_run`, `preset` and `effort` are unknown optional keys and are ignored. |
| Older manager, new client | Absent fields are omitted cleanly: older managers without `planned_run` show only why the task has not started, and managers without `preset`/`effort` show the engine, model and computer alone. The web side panel still reads a plan it has loaded. |
| An extension's token | It is not sent. |

### When the owner last looked and whose subtask a task is (#39005)

Core Task summaries add two optional scalars (`schema/wire/task-core.schema.json`, `TaskSummary`): `seen_at`, with the
meaning and format it already has on `TaskWritten` and on the task detail, and `part_of`, the parent task's id on a
subtask. The task detail embeds the summary, so it gains `part_of` too. No capability is named for them.

| Pair | Behavior |
| --- | --- |
| New manager, new client | The client can tell a finished task nobody opened from one already looked at, and can place a subtask under its parent. |
| New manager, older client | A client that does not know the keys ignores them, as before. A web build from before #38519 reads its rows from the to-do list and does not change. One with #38519 copies the whole summary onto the row, where its existing code reads both keys: once the manager sends them, subtasks gather under their parent and a task already looked at is no longer marked new. |
| Older manager, new client | Neither arrives. The client keeps the fallback it had: a missing `seen_at` does not prove that nobody looked, and a missing `part_of` does not prove that the task has no parent. |
| Older hub, new manager | The hub's merged list decodes each manager's rows into its own type, so it drops both until it is updated: the fallback, as before. A read of one manager's list passes them through. |
| An extension's token | `part_of` is left out when the parent is not among the tasks that token is shown, so the row reads like one with no parent. |

### Searching the Tasks list (#24893)

`GET /api/v1/tasks` takes `q`: each manager keeps the tasks whose title or notes contain the words before it pages,
with `counts` still whole, and binds its `next_cursor` to them. A manager that does names `tasks_search_v1` in
`manager.hello`; its roster entry carries `tasks_search_v1: true`, and the hello lists the feature while every
connected manager does. Clients decide from the roster entries of the managers they read, not the hello.

| Pair | Behavior |
| --- | --- |
| New hub, new managers, new client | The client sends `q`; every page of the read and the counts come from the managers' search. |
| New hub, a manager without it | Its roster entry has no `tasks_search_v1` and the hello drops the feature. The client searches only the rows it has loaded and says so. A `q` sent anyway (a manager that connected after the client read the roster) never reaches it: the hub answers `409 task_search_unavailable` when any manager the read would ask does not search, and the client falls back to the rows it has loaded, as without the feature. |
| Older hub, new managers | The older hub's roster has no `tasks_search_v1`, so clients do not send `q`. (It may still list `tasks_search_v1` in the hello, forwarded from the default manager.) |
| Older client | Sends no `q` and reads the list as before. |
| A cursor from another search | `400 invalid_task_cursor`: the client reads the first page again. |

### Assistant conversations on the CLI only (#9799)

Every assistant conversation on Claude Code (the main chat, side chats, scheduled tasks, guests and meeting rooms) runs
on its CLI (`claude -p` with stream-json). A hub or node before #9799 could also run the main chat on the Agent SDK,
chosen by a `runtime` in the main chat's model binding. Each pair keeps working:

| Where | What it gets |
| --- | --- |
| A stored binding | A `model_config` or model-profile binding an older hub saved with `runtime` (`"agentsdk"` or `"cli"`) reads as the CLI, without an error. The key is ignored on read and is gone after the next save. |
| An older client saving model config | `runtime` in a `PUT` / `PATCH` body, with any value (`null` included) and on any purpose, is accepted and ignored: the save succeeds and stores no runtime. |
| A client reading model config | The `assistant` purpose has no `runtimes`, no purpose lists `runtime` in `fields`, and a launcher picker's `default` has no `runtime`. Clients show the runtime picker only when `runtimes` is present, so it is hidden; their picker stays for an older hub. |
| New hub, older node | The manager never sends `runtime` on `assistant.send` / `assistant.warm` and drops one a caller left in the params. The older node gets no runtime and a fingerprint without one, and runs the CLI. A guest conversation it already runs on the Agent SDK stays there until the node is updated: a guest's messages carry no fingerprint, so that node keeps the runtime its state recorded. |
| Older hub, new node | The node ignores the `runtime: "agentsdk"` an older hub sends and starts the CLI. |
| A conversation that ran on the Agent SDK | The node continues it on the CLI with `--resume <id>` in the profile (config directory) its state recorded: the same conversation id, no history lost. One the SDK started on the plain `claude` launcher keeps running the claude executable, as the SDK did, not the launcher's alias or shell function; the first entrypoint on its transcript (`sdk-ts`) tells it apart, as the hub never kept a runtime. |
| Session rows | `runtime` and `runtime_fallback` are no longer produced, and the hub drops them from an older node's report. Clients read their absence as the CLI. |
| The runtime package | The Agent SDK runtime package (`persona-agent-sdk-runtime`, under its older `jarvis-` name too) is no longer carried. An older node that looks for it finds none and runs the CLI, its existing fallback. Copies already unpacked under a node's `runtime-packages/` are unused and not cleaned up. |

### Inbox AI-twin permission mode (#13245)

The AI twin's own saved mode is authorization metadata, not a caller's model choice. The manager sends it as
`inbox_permission_mode` on `assistant.send`, `session.send` and `assistant.model`, separately from the ordinary
`permission_mode`. The dedicated field needs no version negotiation and does not raise the protocol floor:

| Pair | What happens |
| --- | --- |
| New manager, new node | The node applies the AI twin's own supported mode to new chats and stopped-process resumes. Plan, unknown values and an unsupported resolved mode stay in `default`; a live process keeps its current mode. |
| New manager, older node | The older node ignores the dedicated field and retains its previous `default` clamp. The setting takes effect after the node is updated. |
| Older manager, new node | The dedicated field is absent, so the node stays in `default` even if the older manager supplied an ordinary caller `permission_mode`. That caller value never elevates Inbox. |
| Rollback after an explicit bypass | A live process keeps the mode it started with. If an older manager or node drives its next stopped-process resume without the dedicated field, that resume returns to `default`. |

Origin attestation, the Inbox MCP/tool gate and Lark outbound policy are unchanged in every combination.

### Ordinary assistant permission defaults on resume (#13653)

The manager sends its current default as `default_permission_mode` and marks a deliberate generic choice with
`permission_mode_explicit` on `assistant.send`, `session.send` and `assistant.model`. The node persists that explicit
provenance as `app_mode_explicit` in the existing `node_model` JSON. Neither field changes the model fingerprint, the
public client API or the Inbox/guest policy.

| Pair or state | What happens |
| --- | --- |
| New manager, new node | A new or stopped Claude Code process uses the explicit conversation mode first, then the current manager default, then legacy state/transcript evidence. A live process keeps its current mode. |
| New manager, older node | The older node ignores both fields and retains its legacy resume behavior until updated. Initial starts still receive the ordinary `permission_mode`. |
| Older manager, new node | Both fields are absent, so the node retains the legacy `AppMode` / in-memory / transcript precedence and built-in `bypassPermissions` fallback. |
| Non-Claude launcher | The manager omits the resume default and the node keeps legacy `AppMode` / in-memory / transcript precedence, even when the declared mode list contains that default. An explicit generic `permission_mode` follows its existing path. |
| Legacy Claude state without `app_mode_explicit` | Its `AppMode` is treated as inherited when a current manager supplies a default. An explicit choice made after the upgrade persists with the marker and wins thereafter. |

### Unified four-tier permission configuration (`permission_tier`, #41305 / #41534)

`permission_tier` (`default` | `acceptEdits` | `auto` | `bypassPermissions`) and `permission_tier_explicit` (`bool`, omitted when false) are additive fields on `GET`/`PUT`/`PATCH /api/v1/assistant` (with `permission_tier` also projected on `GET /api/v1/model-config` once configured), backed by the single policy authority in `server/internal/assistant/dispatchcap/tier_policy.go` and `persona_settings` key `assistant.permission_tier`. All existing fields (`default_permission_mode`, `orchestration_policy`, `confirm_autonomous`, `auto_approve_reversible_settings`, `park_watch_auto_approve`, `cursor_default_permission_mode`, `agent.new`, per-purpose and per-role `permission_mode`) remain accepted and projected for backward compatibility.

| Pair or state | What happens |
| --- | --- |
| New manager, new Web | Settings → Permissions renders the single four-tier permission selector (with owner confirmation modal for Full access) and hides duplicate purpose/role/reversible switches; unconfigured fresh installs allow explicitly saving any tier (including `default`) so Agent and Cursor defaults immediately align; the Assistant page's legacy default-permissions row also opens the confirmation step before a new Full access default; Settings → Automation links legacy `#orchestration-policy` and `#park-watch-auto-approve` rows to Permissions; Cursor launcher detail reflects the global tier (`acceptEdits` supported natively, `auto` falls back safely to `default`). |
| New manager, older client (Web, iOS, Android, HarmonyOS) | Older clients ignore `permission_tier` and keep reading/writing `default_permission_mode`, `orchestration_policy`, `auto_approve_reversible_settings`, `park_watch_auto_approve`, and `cursor_default_permission_mode`. Legacy values (`plan`, `guided`, `model_led`) normalize safely to `default` without silent escalation; `acceptEdits` maps 1:1 to `acceptEdits`; a legacy downgrade to `guided` keeps `permission_tier` and persisted fields in sync; once an explicit `permission_tier` is saved, escalating to `bypassPermissions` requires `confirm_autonomous: true`. With no explicit tier and non-autonomous orchestration, a legacy write that newly changes `default_permission_mode` to `bypassPermissions` likewise requires `confirm_autonomous: true`; an already stored bypass value (including legacy archives) and re-saving the same value stay accepted without confirmation, and this mode-only write leaves `orchestration_policy` and the auto-approval switches untouched. |
| Older manager, new Web | `permission_tier` is absent on responses, so the new Web falls back cleanly to its existing legacy controls without breaking older managers. |
| New manager, older node | Nodes still receive standard `permission_mode`, `default_permission_mode`, `inbox_permission_mode`, and `node.configure` (`cursor_default_permission_mode`), mapped deterministically via `dispatchcap.MapTierForAgent`. No node protocol floor change is required. |
| Manager rollback | Writing `permission_tier` (or transitioning an active explicit tier through a legacy write) keeps `default_permission_mode`, `orchestration_policy`, `auto_approve_reversible_settings`, and `park_watch_auto_approve` persisted in sync, so rolling back to an older manager preserves the owner's chosen posture. |

### Node connection lanes (#10660)

A manager and a node built since #10660 frame their connection on four lanes (protocol.md "Lanes"); any older end
keeps JSON lines, byte for byte. The switch is asked for on the connection itself, so what sits between the two ends
does not take part:

| Pair | What happens |
| --- | --- |
| New manager, new node | `node.info` announces `node_lanes_v1`; the manager sends `rpc.lanes`, the node answers and frames its output after the answer, the manager frames its own after one marker line. Logged as `lanes=on` on the "connected" line. |
| New manager, older node | No `node_lanes_v1` (and a node from before the handshake never counts as having it): the manager never asks. Lines, as before. |
| Older manager, new node | The manager never sends `rpc.lanes`; the node announces a capability the manager ignores and writes lines as before. |
| A node that announces lanes and refuses | It answers `rpc.lanes` with an error (`lanes_refused`, or `unknown method`); the manager logs "staying with lines" and goes on with lines. |
| An older relay in between | `node --stdio` relaying to a resident node, Persona Link and its hub relay (`spliceWS`), tailcat, ssh and a member hub copy bytes without reading them; frames pass through all of them, older versions included. A `node --stdio` that serves the connection itself is the node: its own version decides. |
| A manager that stopped waiting | The node's answer switches the manager's input whenever it is read, and its output follows: an answer after the handshake's wait ran out still frames both directions. |
| Lines in flight during the switch | Each side switches its output under its writer's lock right after its announcing line, and its input right after the other side's: nothing written before is read as frames, nothing after as lines (`TestLanesUpgradeWithTrafficInFlight`). |

Nothing is stored: every new connection negotiates again, so a node or manager rolled back mid-session simply connects
with lines next time.

### Resuming node connections (#10663)

A framed connection between a manager and a resident node built since #10663 survives its transport ending for a
while (protocol.md "Resuming"); anything older drops it as before. Resuming is asked for with `rpc.lanes` and happens
on a new transport, through the same relays:

| Pair | What happens |
| --- | --- |
| New manager, new resident node | `node.info` announces `node_resume_v1`; the manager adds `"resume":1` to `rpc.lanes` and the node's answer grants it with a token. Logged as `lanes=on resume=on`. A dropped transport is taken back with `rpc.resume` on a new one. |
| New manager, a node without a resident node (`node --stdio` serving the connection itself) | It ends with its transport, so it does not announce `node_resume_v1`: the manager does not ask, and a drop reconnects as before. |
| New manager, older node | No `node_resume_v1`: lanes as in #10660, a drop reconnects. |
| Older manager, new resident node | The manager's `rpc.lanes` does not ask for resuming, so the node grants none and keeps nothing; a new transport's first line is the manager's handshake, which replaces the connection as before. The node reads that first line before serving, which an older manager writes at once too. |
| A token the node does not have | A node restarted (a new process), or a token already used: `rpc.resume` is answered `resume_refused`, the transport closed, and the manager connects anew. A token asked with again because the answer was lost is still taken until the new transport carries a byte. |
| A drop past the window, or while the node restarts | The manager closes its peer and connects anew after its 30 s; the node's kept connection ends at its own window's end (60 s), or when a new connection replaces it. |
| An older relay in between | Relays copy bytes; the resume goes over a new transport through them like any connection. |

Nothing is stored: tokens live in each process's memory, so a restarted manager or node connects anew.

### Conversation pins and resident sidebar groups (#31269, #32533, unified in #44826 and #45539)

The hub removes client-supplied `X-Persona-Conversation-Pins` and sets it to `1` on full-device profile
requests when it routes the pin operations (`POST`/`PUT`/`DELETE /api/v1/assistant/conversations/{id}/pin` and
legacy `POST /api/v1/assistant/directions/{id}/end-and-pin`). Both capabilities use this same trusted signal. A
manager with a revision-aware store advertises `conversation_pins_supported` and `conversation_pins_orthogonal`
together.

- Without route support, clients disable pin writes (or fall back to legacy leader routes where supported). Cached pins and another manager's profile grant no access.
- With route support alone (older intermediate managers), clients keep Directions, Pinned and Recent separate.
- With both flags on a current (#44826, #45539) manager, `POST`/`PUT …/pin` atomically syncs `pinned_conversations`
  (cap 100) and `assistant.leaders` (shared resident cap 200 across Pinned, custom sidebar tag groups, and outside
  directions) and strips sidebar group tags from `assistant.conversation_tags` (preserving ordinary filter tags);
  `DELETE …/pin` removes both without handing open tasks back to main (active tasks stay under live side supervision).
  Likewise, moving a pinned chat into a sidebar tag group (`PUT …/conversations/{id}/group`, `POST …/conversation-groups/apply`,
  or `PUT …/conversation-groups`) atomically removes its pin while keeping it continuously in `assistant.leaders`.
  Current clients expose instant **Pin** / **Unpin** and direct **Pinned ↔ custom group ↔ Recent** moves without an
  unpin-first hold, and retire manual direction-filing UI.
- **New client against an older hub with `conversation_groups_conditional: true` (before #45539)**: an older hub's
  `PUT …/conversations/{id}/group` updates tags without atomically removing the conversation from `pinned_conversations`.
  When confirming a Pinned → custom group move, current clients check pin removal in the refreshed profile: Web re-reads
  once and falls back to an explicit `DELETE …/pin` (surfacing an unconfirmed error and rolling back the preview if the
  fallback fails); Android performs one bounded authoritative re-read before converging cleanly on the confirmed group
  write without false failure.
- Older clients continue to interoperate during rolling upgrades: legacy `/directions/{id}/make`, `/start`, `/end`,
  and `/end-and-pin` routes and read-only `direction_sessions` read paths remain live on the manager. Older clients
  still list leads in Directions, omit duplicates from Pinned, and can call `end-and-pin` (including on an already
  pinned lead, still handing open tasks back to main).
- On rollback, never retry a failed conversion as `end` with a body flag or as separate end and pin calls.
- Because #44826 raised `convpins.Limit` from 50 to 100 and #45539 raised `leadersMost` (`convpins.ResidentLimit`) to
  200 while keeping `convpins.Limit = 100`, rolling back to an older manager with more than 50 pins or more than 100
  leaders preserves the existing lists while blocking additional promotions/pins until the count falls below the older
  manager's limit.

The first upgrade appends active lead chats that are not already in an effective sidebar group without importing
client-local IDs. Preserving writers carry the migration marker through unrelated edits. A manager that enforces mutual
exclusion can still remove a lead's pin on a profile write during rollback. Re-upgrade respects the saved marker and
never reapplies defaults to those directions. Archive and deletion records continue to hide inactive references.

### Direction session filings (#11463, #11490; UI retired in #44826)

Client UI for manual direction filing (`Move to direction…`, 3-state `Direction…` dialogs/sheets) was retired in
#44826, while the server retains the `assistant.direction_sessions` read paths (`GET /api/v1/assistant/directions/{id}`
and `GET /api/v1/assistant/directions/tree` additive `sessions`) and write route for rolling-upgrade compatibility
with older clients and existing filed data. Since #11463 the assistant manager's filing book (settings `assistant.direction_sessions`) keeps three fields per entry
that a manager from before does not know: `parent` (a Codex sub-agent session's parent, for placement rule 1),
`was` (the entry the write replaced, for its Undo) and `removed_at` (an entry taken out, kept seven days for its
Undo). Every manager answers the filing route and keeps its own book: the hub relays a write to the manager the request
names, else to the default one (`server/internal/hub/assistant_link.go`), so a rollback of any manager meets them in
the book that manager keeps:

| Case | What happens |
| --- | --- |
| A new manager reads a book an older one wrote | Its entries have none of the three fields: the Undo of their last write is only `null` (taking the entry out), and a sub-agent session its computer no longer lists is placed by its filing, as before. Nothing is lost. |
| An older manager (rolled back) reads a book a new one wrote | It reads an entry taken out (`removed_at`) as a filing: the session shows filed in that direction again and counts toward its 50. It ignores `was` and `parent`. |
| That older manager writes the book once | It saves every entry without `removed_at`, `was` and `parent`. Rolled forward again, the entries taken out before are filings for good (the owner takes them out again), no write before the rollback can be undone exactly, and a not-listed sub-agent session is placed by its filing until it is listed again. |
| Answers of an older manager | The write's `previous` is the opener of a chat a leader opened, or `""`, never `null`; a `null` direction is taken as `""` (on its own); every write, `null` and `""` included, needs the session listed on its computer (404 `session_not_found` otherwise), and an Undo into an ended or full direction is refused (409 `direction_ended`, `direction_full`); a session whose computer could not be read is `offline`, one whose computer has given no list `not_listed`, and the read has no `sessions_unavailable`. Both versions name `direction_sessions`, so clients reach the same routes and get the older values. |

What an operator can do: rolling forward again before the older manager's first write to the book loses nothing, as
it reads the extra fields without saving. After such a write, a copy of the setting that holds the book
(`assistant.direction_sessions`), taken before the rollback, is the only way to get the entries taken out and the
`was` of each entry back. A manager from before #11515 also leaves the sessions placed under directions out of the
profile's `keep`: a quiet one leaves its computer's list again and its automatic archive goes on, while the book stays
as it was. Rolling forward lists again the ones that only dropped out of a computer's list; one the older manager's
automatic archive took stays archived until the owner restores it, as nothing restores an archive by itself.

### Resumes a computer has nothing of, and an extension's resumes (#10941)

Since #10941 a node refuses a Claude Code resume of an id it has no transcript, start or record of with
`resume_unknown`, before any tab opens, and a node that announces `resume_outside_health` also checks an extension's
resume of a chat its computer does not list (protocol.md `session.start`). The hub, the devices manager, the assistant
manager and the node may each be older:

| Pair | What happens |
| --- | --- |
| New hub, new node | An extension's resume of an unlisted chat goes on marked `resume_outside_health`; the node resumes it only outside the health space, and its `resume_unknown` reaches the extension as the hub's own 404. The owner's resumes are never marked. |
| New hub, older node | The node does not announce `resume_outside_health`, so the hub resumes for an extension only a chat the computer lists outside the space (404 otherwise; 503 `sessions_not_listed`, retryable, before the hub has had a list of that computer since it started, and while it has no word of the node at all, as after a devices manager restarted without its saved state). The owner's resumes behave as that node always did, including a start under an id it has nothing of. |
| New devices manager, node older than the hub last heard | A marked start toward a node that does not announce the check is refused `node_outdated` (409) and nothing starts. |
| Older devices manager, new hub and node | The manager passes a start's params on as they came, so the node gets the mark. |
| Older hub, new node | The hub never marks a resume and lets an extension resume any id its computer is asked for, as before #10941. The node still refuses an id it has nothing of, so no conversation starts under the id of another; a transcript it has is resumed, health space included. |
| New node, older hub: the owner's wording | `resume_unknown` comes with the node's own words, in Chinese: an older hub has no wording of that code in the reader's language. A hub since #10941 words it in en, zh-Hans and ja (`rpc-errors.resume_unknown`). |
| New node, older assistant manager: launcher health | A hub since #10941 does not report a `resume_unknown` refusal to the manager (`StartEnded`). An older hub does, and a manager from before #10941 counts it against the launcher: the launcher shows as failing on that computer until its next check passes (`docs/server/launcher-health.md`). It takes a Resume of an id the computer has nothing of, which the apps offer only for chats a computer listed; updating the hub and its managers before the nodes avoids it. |
| New node, an Agent an older node started through an engine runtime (Paseo, Cindy) | A node since #10941 keeps its record of every Agent it starts through an engine runtime, the folder the check reads, marked with the engine that started it (`engine_runtime`). An older node kept one only for a start with a creation identity (an owner's start from an app), unmarked, so an extension's Agent it started has none the check takes: once its engine no longer lists it, the extension's resume answers 404 and only the owner resumes it. |
| New node, older devices manager: the record's `engine_runtime` | The manager stores a node's records as its own type, which has no `engine_runtime` before #10941, so it drops the mark. Until the node restarts nothing changes (the node keeps its records in memory); after a restart its Agents' records come back unmarked, and an extension's resume of one its engine no longer lists answers 404: only the owner resumes it. The mark is written only when an Agent starts, so updating the manager later does not bring it back for those Agents. Update the devices manager with the hub, before the nodes. |
| Any node: a terminal chat's record | A terminal record alone no longer lets an extension resume a chat its computer does not list (its transcript gone, or a first start that failed): every resume writes the record anew with the folder it names. Nothing is stored for it; the owner's resumes are unchanged. |

The records are the node's own (the hub keeps its copy, as for any start), of the same shape an older node already
writes for a start with a creation identity, plus `engine_runtime` in the model settings the hub keeps with each one
(no table changes), so rolling the node back leaves them to be read as those, the mark ignored. Nothing else is
stored: rolling either side back or forward changes only what the next resume does.

### Outside reporting directions (#8236)

The manager migration `20261120081453_outside_directions.sql` adds only `assistant_outside_directions`; existing
settings, directions, conversations and to-do ownership are not rewritten. A new manager on an older database therefore
starts with no outside bindings until one is created. The table is separate because an older settings writer does not
know the outside marker and would otherwise discard it.

An older manager or hub has neither new write route nor `leaders.write`; those calls keep its previous 404 / 403
behavior. A new CLI talking to an older node receives its legacy `unknown kind` answer and exits unavailable without
retrying. `leaders.read` keeps its existing routes and events. On rollback, an older manager does not read the outside
binding table or emit `external` / Agent-target metadata, and its legacy direction code may treat the stored opaque id
as a conversation id; outside directions are therefore not a supported rollback interface. Existing
conversation-backed directions keep their old behavior. Rolling forward again rejoins bindings that remain in the
table to the surviving direction records; an owner or older manager removing a direction from `assistant.leaders`
still ends its current membership as before.

### Launcher default models (#4663)

A launcher with no explicit model has an empty `model` on the wire; display text is never a model ID. Older nodes and
shell helpers could send the Chinese placeholder `默认` instead. Every client treats that legacy value exactly like an <!-- i18n-ignore -->
empty model: the launcher's own default applies, its existing localized Default presentation is used, and no placeholder
is sent as a model pick. Explicit model IDs are unchanged in both directions.

### The main chat picker's held launcher list (#35317)

After an ordinary `launchers.list` read times out, the hub asks the node again with `cache_only:true` for its last
completed list, bounded to a tenth of the sync timeout. A node from before `cache_only` ignores the flag and runs a
normal read, so the hub waits out that bound and falls back to its stored snapshot as before; the own-service window
keeps its own share either way. Newer nodes answer with no shell wait. No client sees a field change.

### Managed channel bindings (#18185)

A managed channel no longer binds runtimes: it declares `endpoints` (`{protocol, base_url?, api?}`) and a
`model_policy`, and every managed runtime that speaks one of its protocols runs on it. Older clients and channels
stored before may still carry `bindings` (`proto.LegacyChannelBinding`) and bare protocol names in `endpoints`: the hub
reads each binding's alias as the name of its runtime or direct API, its Base URL as its protocol's endpoint address,
and a bare name as `{protocol}`, and never writes `bindings` again. Older computers and `personad launch <alias>` keep
seeing one managed launcher per runtime and direct API (the channel's `aliases`, read-only), named as before.

### Channel runtime settings and alias views

A channel save takes `runtime_settings` (docs/assistant/execution-spec.md "Runtime settings"), and every launcher view
carries `channel` for a channel's alias.

| Combination | Behavior |
| --- | --- |
| Older client, new hub | It sends no `runtime_settings`: every stored setting stays, including the tuning of launchers folded in before. Its `bindings` keep the settings of their slots, as they kept a folded launcher's. It ignores `channel`, `runtime_settings` and `removed_models` in what it reads. A model list it saves without a model the owner removed keeps that model removed. |
| New client, older hub | `GET /launchers` has no `channel`, so the Web shows an alias as before and the hub's refusal of its edit (`err_alias_read_only`) still offers the way to the channel. The channel view lists no `runtime_settings`, so the editor shows no Claude Code section; the Models section works, and a refresh may bring back a model the owner removed. |
| New hub rolled back to an older one | The older hub reads alias names without the fields it does not know (the subagent model and its force, the tier models, max context, the `[1m]` opt-out), so its aliases start without them, and its first channel change writes the catalog back without them or `discovery_removed`; a refresh there brings removed models back. The default model, effort, small model, compact window and arguments stay. Set the others again after rolling forward, or roll back to a channel ledger point saved before the rollback. |

### Extension event scopes (#19435)

`agent.needs_you` and `agent.finished` now need `agents.attention` or `agents.read`, and `inbox.changed` needs
`inbox.read` (`extension.EventScopes`, docs/extensions/extensions.md "Events that gained a scope").

| Combination | Behavior |
| --- | --- |
| New extension declaring `agents.attention`, older hub/manager | The older hub never sees the scope: it relays extension routes and `extensions.emit` without reading permissions, and tokens carry it as an inert name. An older manager's closed scope vocabulary refuses a package naming it, and after a manager rollback an extension installed with it shows the manifest problem until rolled forward, as with every scope added before. A package that must install on older managers too declares `agents.read`, which every manager knows and which covers both events. An older manager tells every subscriber regardless of scopes. |
| Older extension (no scope declared), new manager | Installed or updated by a manager without this change: the next start that loads every row records an implied grant of the topics it subscribed to for that install and version (setting `extension_event_scope_grants`, audit `event_scope_implied`), so it keeps hearing them until the owner revokes them. Installed or updated by this manager: told nothing until it declares a scope; the manifest check warns, and an update ends an implied grant the version before held (audit `event_scope_implied_ended`). |
| New manager rolled back to an older one, then forward | The older manager ignores the setting and tells every subscriber as before. Rolled forward again, revisions the new manager already checked or wrote keep their grants and revocations; one the older manager installed or updated meanwhile was never checked, so it is checked then and granted what it subscribed to without a scope (except a topic revoked from that install). |
| Older client, new hub | The implied grant is one more permission line (`key: implied_events`) in the extension's detail, drawn like the others; revoking it is the new `DELETE /api/v1/extensions/{id}/-/implied-events`, which no client calls yet; the line's text points to switching the events contribution off, which every client already offers and which stops delivery. |

### The spec as the execution identity

A pick, a tier candidate, a switch request and a logical segment keep the spec (runtime, channel, canonical model,
effort); the launcher is the alias that runs it. Older clients that send only `launcher` are read once as the spec it
stands for. A send, a warm and a segment preparation carry `exec` (`proto.ExecTurn`) beside `launcher`, `model` and
`effort`, which the hub sets to the alias and the upstream's values: an older computer ignores `exec` and runs exactly
what it ran before. The catalog's `combinations` (one verdict per alias) became `verdicts` (one per runtime × channel
pair), and `CombinationVerdict.launcher` and `LastGoodSpec.launcher` are gone; the Web that reads them ships with the
hub, and the apps never read them. Segments written before carry an empty `runtime` and `channel` and are read through
their launcher.

### Read-only execution aliases during rollout

`POST /api/v1/sessions` now accepts `runtime` and `channel`: the Hub relays them to the manager, which validates
them and supplies the legacy launcher and `exec` for the node. An older client still submits only a launcher.

The Web no longer reads `ExecutionCatalog.aliases` or a channel's read-only `aliases` to choose an execution spec.
The Hub retains these two output projections during the rolling-upgrade window: the shipped Android
`ExecutionRules.aliasSpec` and `aliasFor` still read the catalog projection, and older clients and
`personad launch <alias>` need the managed channel aliases described above. They are not writable configuration or
a second routing authority. Remove the projections after those clients migrate and one compatibility version has
elapsed; the alias state alone provides no evidence that the window has elapsed. Apple does not declare `ExecutionCatalog`.

An unlisted literal `default` in an execution spec is read as an empty model, so the target launcher/runtime chooses
its own default. A channel explicitly listing that model ID keeps its declared meaning at validation. Codex launch
arguments discard placeholder `--model default`, including legacy launcher arguments; display labels never become
model routing IDs.

### New omp sessions in herdr and Orca (#11964)

Both old and new nodes can return an empty model list for `omp`. New clients request the launcher models for the
selected host. They offer typed model IDs for native `omp` only when that response includes
`"supports_start_model": true`. An older node can start `omp` with its own default. Older clients ignore the
optional field. A registered runtime called `omp` still supplies its own list of supported models.

### Orca refusals in the reader's language (#17057)

A node since #17057 adds a code and data to the refusals and errors on its Orca paths (the codes and reasons are in
`docs/integrations/engines.md`, "Refusals in the reader's language"), and a hub since then words them in each request's
language. The node's own words are unchanged: what was Chinese is the catalog's zh-Hans text, what was English
(`unsupported: <engine> cannot do this`, `tab <id> is not running`, Orca's Codex launch settings) stays English.

| Pair | What happens |
| --- | --- |
| New hub, new node | The summary is in the request's language; the engine's or Orca's own words are the detail. |
| New hub, older node | Codes the older node already sent (`orca_not_registered`, `runtime_session`, `codex_launch_preferences` without a reason…) are worded by their code; a refusal without the new data reason keeps its words. |
| Older hub, new node | The node's words reach the client as before. Errors that had no code (a tab, pane or terminal the engine would not open, close or split; a tab name; Run Agent Here's checks; `unsupported`) now carry one, so an older hub answers them 409 with the node's words instead of 502 with its generic summary. |
| Older clients | Fields are additive. iOS's rename alert, which looks for an English `unsupported` or `is not running` in the message, shows the hub's sentence after "Couldn't rename:" instead; the web's worktree dialog also reads the code (`unsupported`, reason `engine_unsupported`). |

### Reply translation block by block (#20453)

`POST /api/v1/translate/message` keeps its body and answer; `stream`, `id`, `after` and `cancel` are new optional
fields of the same route (docs/protocol/protocol.md, the `stream` row). The hub forwards the route as before: nothing
changes in it, and polling needs no new route, capability or event.

| Pair | What happens |
| --- | --- |
| New client, new manager | `stream: true` answers the layout and an id; the client polls for the events. |
| New client, older manager | The older manager ignores `stream` and answers `{text}` as before; the client shows that as one translation of the whole reply (no blocks, so bilingual display shows it under the whole reply). |
| Older client, new manager | Without `stream` the route answers `{text}` exactly as before. |
| Any hub | Unchanged: the route was already forwarded to the manager, and each poll is an ordinary request. |

### A Today card row's time (`at` on `done`, `pending_review`, `waiting`, #25119)

An optional time on each task row of the Today card's body, the key `failed` rows already have. No route, column or
capability.

| Pair | What happens |
| --- | --- |
| New manager, older client | The client ignores `at` and shows the rows as before. |
| New client, older manager | No `at`: the client shows the row without a time. |
| New client, card made before the change | The day's card is kept as made: its rows have no `at` until the next day's card. |

### A recorded answer's delivery (`delivered: "pending"`, `delivery_ref`, `todo.answer_delivery`, #25289)

A manager records an owner's answer before its Agent has it (#24952). One whose send is in doubt is answered `200`
`delivered: "pending"` with a `delivery_ref`; one the Agent's computer refused, typing nothing, is the refusal with
`recorded: true`. The hub keeps a pending answer's op id `unknown` and settles it when the manager tells it how the
delivery went (`todo.answer_delivery`, offered by the hub's hello as `todo_answer_delivery`). No route or column.

| Pair | What happens |
| --- | --- |
| New hub, older manager (before #24952) | Answers are not recorded first: no `pending`, as before. |
| New hub, #24952's manager | Its `pending` answers have no `delivery_ref`: `unknown` until the op id is asked again; a refusal says `pending` and stays `unknown` instead of `failed`. |
| Older hub, new manager | The hub reads a `200` `pending` as delivered, as with #24952's manager; its hello has no `todo_answer_delivery`, so the manager tells it nothing. |
| New hub, new manager | Pending is `unknown`, then `delivered` or `failed` once settled; a refusal is `failed`, the answer kept. A settlement the hub missed while the manager was away is told again when it connects (answers settled in the last day). |
| Older app | It reads `todo_send_state` as before; `unknown` then a later final state for the same op id. |

Since #25490 the refused round also stays among the owner's asks, its ask (`todo.ask`, the view's `asks`) saying
`delivery: "blocked"` and the recorded answer as `chosen`, until it is answered again. Both fields are additive.

| Pair | What happens |
| --- | --- |
| New manager, older client | The round shows as an ordinary open ask: the same answer sends the recorded one again; any other answer is refused 409 `answer_recorded`, whose message names the recorded answer (#25534), and Don't handle hands that answer to the supervisor. |
| New client, older manager | No refused round is listed: once refused it leaves the asks, as before. |

### An activity's summary and the Agent's own words (`activity_summary`, `activity_original`, #24549)

Two optional session fields the manager works out from the node's `activity` line, with words the hub already has in
each language; `activity` itself is unchanged. No route, capability or node change.

| Pair | What happens |
| --- | --- |
| New manager, older client | The client ignores both fields and shows `activity` as before. |
| New client, older manager | No summary: the client shows "Step n/m" from `plan`, or `activity` without a plan, as it decides. |
| New manager, older or newer node | A line the manager does not know (another node version's wording) gets no summary and no original; `activity` passes as before. |

Since #24758 the node also sends `activity_original` itself: the words its line quotes, the first line up to 400
characters, where the 40-character line clips them. The manager keeps those words when the line quotes some.

| Pair | What happens |
| --- | --- |
| New node, older manager | The manager sets `activity_original` from the line as before, over the node's: the words stay clipped. |
| Older node, new manager | No words from the node: the manager takes the line's, clipped, as before. |
| New node, hub older than #24549 | The hub's session type has no `activity_original` and drops it on the way to the manager: the line's words, clipped. |
| New node, new manager | The opened row gets the whole words; a line that quotes none, or one the manager does not know, still gets no original. |

### A pending card's class and actions (`card`, #24104)

`card` (`PendingCard`: `card_class` and the ordered `actions`) is a new optional field on an Agent's card (written by
the card's own JSON, so a newer hub adds it to a card an older node sent), on a to-do's `ask`, and in the reply-draft and
write-back feed bodies; a write-back's suggestion also gains the action `later` in `suggestion.actions`. No route,
column or capability.

| Pair | What happens |
| --- | --- |
| Any client, new hub and managers | No client reads `card` yet: each draws its secondary actions by its own rules, as before. The web client reads `suggestion.actions` only for `edit`, and the iPhone client does not read it, so `later` there changes nothing. |
| A client that reads `card`, older hub or manager | No `card`, or a card made before it (a stored reply draft): the client keeps its own rules. A `card_class` or action key it does not know is treated as absent. |

### `ask_user` visual evidence

`context_view` is an additive, optional JSON object on the manager's `ask_user` input and on the `Interaction` it creates. A new manager accepts a complete, read-only View of up to 32 KiB with a required plain-text fallback of up to 2,000 characters. UI v15 adds static `graph` to the display subset, including edge `label` and `tone` and graph `steps`. Static table `sortable` and `cell_styles` are allowed. The manager still rejects every action, model, and `$expr`. The byte limit applies to tool input. Persistence and transport may reformat the JSON. Questions, their options, and their answers retain their existing wire format. The field adds no route or database column.

| Pair | What happens |
| --- | --- |
| Older client, new manager | The client ignores `context_view` and shows the ordinary question and options. The question should carry the facts needed to answer. The new server disables one-tap answers, and fallback text is available in Lark question cards and expired to-do notes. |
| Older hub, new manager | The hub omits `context_view_push` from the manager handshake. While the same question is pending and unexpired, the manager uses the hub's existing reply reminder with no one-tap decision options. This also applies on reconnect. The hub applies its usual reply-reminder priority. A tap opens the conversation, where the ordinary question keeps its options. |
| New client, older manager or stored legacy question | The field is absent, so the ordinary question and existing answer flow apply. Models should use the parameter only when the current tool catalog lists it. |
| Any node or runtime, new manager | The manager discards a node-supplied attachment. A new node also strips it from runtime-originated interactions. |

See [Decision questions and their evidence](../assistant/assistant-views.md#decision-questions-and-their-evidence) for the display subset and the boundary between `ask_user` and chat cards.

### `ask_user` question bodies

`questions[].body` and `questions[].body_format` are optional fields on the tool input and interaction. They use
the existing saved interaction payload. The original `question` remains the answer-map key and the short
headline on notifications and expired to-dos.

| Pair | What happens |
| --- | --- |
| Older client, new manager | The client ignores the additive fields and keeps the ordinary headline and options. A new hub removes one-tap options from the notification. Channel cards and expired to-do notes can show a bounded plain-text excerpt. |
| Older hub, new manager | A hub that decodes and re-encodes question cards may omit the new fields. Without `question_body_push`, a push for the same still-pending, unexpired question becomes the existing conversation reply reminder with no quick-answer options. This also applies after reconnect and when the hub advertises only `context_view_push`. |
| New client, older manager or legacy question | With the fields absent, the existing question display and answer flow apply. Callers use the new fields when advertised by the current tool catalog. |
| Older and newer nodes or runtimes, new manager | Only the manager's `ask_user` accepts previews. New nodes and the manager discard them at runtime and node ingress. |

### Question option previews

`questions[].options[].preview` is an optional field on question interactions (protocol.md, "Option previews"). It
needs no feature flag: it is additive and every pair below keeps the existing answer flow, which keys answers by the
question text and the option label.

| Pair | What happens |
| --- | --- |
| Older client, new hub | The client ignores the field and shows the options with their labels and descriptions, as before. |
| New client, older node or hub | The field is absent and the options show as before. A node before it drops the preview it reads from Claude Code's hook or T3 Code; a hub or manager before it drops the field when it re-encodes the card. |
| Older hub, new manager | Notifications from the older hub may still offer one-tap answers for a question whose options carry previews. |

### UI v15 negotiation

The View schema adds `visible` on sections and components, `label` and `tone` on graph edges, graph `steps`, and
table `sortable` and `cell_styles`. Existing table rows remain arrays of strings. The UI version still comes from the
client's `context.ui_version`, with version 1 assumed if omitted.

| Pair | What happens |
| --- | --- |
| Client advertising 15, v15 hub | Extension views can carry the new fields after validation. |
| Client advertising up to 14, v15 hub | The hub removes the new fields during extension fitting. Earlier fallbacks still apply, such as graph rows for clients below 10. |
| Client advertising 15, hub up to 14 | The hub negotiates to its own supported version. The client can read the previous View shape with all v15 fields absent. |
| Native stream protocol 1 | The stream input keeps its narrower vocabulary. It rejects section or component `visible`, graph `steps`, and table `sortable` and `cell_styles`. Fitting strips accepted graph edge annotations and converts the graph to rows regardless of the client's UI version. |

An earlier manager may reject a decision attachment with new fields or a graph. Use ordinary question text and options
as the portable source of the decision. See [UI v15 visibility, graphs, and tables](../assistant/assistant-views.md#ui-v15-visibility-graphs-and-tables).

### UI v17 charts (#30085)

The View schema adds optional chart fields: `reference_lines`, `reference_bands` and `right_unit` on a chart, `kind` and
`axis` on a series, and `missing` on a point. A point's `value` stays a required number; a missing point carries 0,
and the hub fills that 0 in when a producer leaves the value out. The UI version still comes from the client's
`context.ui_version`, with version 1 assumed if omitted.

| Pair | What happens |
| --- | --- |
| Client advertising 17, v17 hub | Extension views carry the new chart fields after validation. |
| Client advertising up to 16, v17 hub | Extension fitting removes the new fields. It leaves out, in every series, the labels where any series has a missing point, and turns a chart with no label left into a text item. A chart with mixed series kinds or a right-axis series becomes one chart per (axis, kind) group: left before right, each axis in the order of its first series, the right charts in `right_unit`, keys suffixed `#1`, `#2`. Earlier fallbacks still apply, such as an area drawn as a line below 6. |
| Client advertising 17, hub up to 16 | The hub negotiates to its own supported version. Its schema refuses a view that carries the new fields, so producers write them only for a v17 hub. |
| Native stream protocol 1 | The stream input keeps its narrower chart vocabulary and rejects the new fields. Fitting applies the older-client chart fallback regardless of the client's UI version. |

### A live card pinned to the top of its conversation (#23000)

`pin` is a new optional field of the live-card envelope (`AssistantView`, `schema/extension/view.schema.json`), a closed
set with one value, `top`. It comes wherever the envelope does: the feed's `views` snapshot, a `view` feed item's
`body.view` and the `assistant_view` event. The manager sets it only on the progress conversation's card, and a newer
pinned card takes it from the one before in the same write (the old card's next version carries no pin).

| Pair | What happens |
| --- | --- |
| New client, new manager | The web (#25535) and the iPhone (#25581) draw the pinned card as the capsule row's Summary entry and one line in the transcript that opens it. |
| New client, older manager | No card carries `pin`; every card stays where it was shown. |
| Older client, new manager | The older client ignores the field and draws the card in the transcript, where it was shown, as before. |
| Any client that does not draw the bar | The card stays in the transcript: that is the fallback, not an error. A `pin` value a client does not know is no pin. |

`counts` is a new optional field of the card itself (`View.counts`, a list of at most four `ViewCount`s: `label`,
`count`, a named `color`), on the card's root only: what the pinned card shows folded, in the hub's words. It travels
inside the stored card, so it needs no column, route or capability; `wire.StripAssistantFields` takes it out of an
extension's View with the card's other fields.

| Pair | What happens |
| --- | --- |
| New client, new manager | The transcript's summary line shows the counts after the card's title. |
| New client, older manager | No card carries `counts`: the summary line shows the card's title alone. |
| Older client, new manager | The older client ignores the field (unknown fields decode as absent) and draws the card as before. |

`needs_look` (#23246) is a new optional field of the card itself (`View.needs_look`, on the card's root only): the
hub's answer to whether the card still needs the owner's look. It travels inside the stored card like `counts`. An app
tells the hub the owner opened the card with the card action `opened` on the existing actions route; no new route,
column or capability.

| Pair | What happens |
| --- | --- |
| New client, new manager | The client shows the card as new while `needs_look` is true and sends `opened` when the owner opens it; every device follows the hub's answer. |
| New client, older manager | No card carries `needs_look`, and an older manager answers `opened` with `400` (not an action the card offers): the client shows nothing as new and ignores that answer. |
| Older client, new manager | The older client ignores the field and never sends `opened`: the card stays marked for the other devices until one of them opens it or nothing is left on it. |

`entry_count` (#25535) is a new optional field of the card itself (`View.entry_count`, on the card's root only): the one
number a client that folds the card into an entry shows on it, counted by the hub (the progress card's replies nobody
answered plus its lines still to sort). It travels inside the stored card like `counts`; no new route, column or
capability.

| Pair | What happens |
| --- | --- |
| New client, new manager | The main chat's Summary entry shows the hub's number. |
| New client, older manager | No card carries `entry_count`: the entry shows no number, only its mark (and "new" from `needs_look` where the manager has it). |
| Older client, new manager | The older client ignores the field and keeps drawing the card as it did (pinned, with its counts). |

### A reply's language (#21695)

`text_lang` is a new optional field of assistant text items. The node reads it off the reply on every path that hands
items to the hub (pages, full items, windows, live pushes, a runtime's batches), and the hub forwards it to the apps;
the hub's program does not link the language reader (depguard). Nothing else changes.

| Pair | What happens |
| --- | --- |
| New node, new client | A reply already in the client's interface language has no Translate button, only Translate in its menus. |
| Older node, new client | No `text_lang`: the button shows under every finished reply, as before. Items cached from it are the same. |
| Any node, older client | The field is ignored: the button shows as before. |
| Any hub | Forwards the field as it comes; a hub from before it moved to the node set it itself. |

### The node's report of Agent session lines (#22405)

`agents.owner_lines` is a new node → manager request; the devices never pass it on to the hub, and refuse it while
the manager does not answer it (docs/protocol/protocol.md, its row). The node sends it only while its manager names
`owner_lines_v1` in `node.configure`'s new `manager_features`; a manager names it in a partial `node.configure` of
its own, and only to a node that announces the `owner_lines_v1` capability. No manager names it yet: the manager's
side is the next step of #22393.

| Pair | What happens |
| --- | --- |
| New node, manager that takes the lines | The node reads its Agents' transcripts and reports their user lines; unsent ones wait in `~/.persona/owner-lines.json`. |
| New node, manager that does not take them, or an older manager | No `owner_lines_v1`: the node reads and sends nothing, and writes no file. A full `node.configure` without the field turns it off; what it had queued waits for a manager that takes the lines again (at most 2,000 lines, 7 days). |
| Older node, manager that takes the lines | The node announces no `owner_lines_v1`, so it is sent no partial `node.configure` (one it would read as an update of nothing, and reset its Claude directories with) and sends nothing. |
| Any hub | Unchanged: the request never reaches it, and `manager_features` is the manager's own field of `node.configure`. |
| New node, manager from before the `program` mark (#29255) | A program's `claude -p` prompt carries a mark the manager does not know, which it reads as `unverified`: the line is not kept, as the newer manager does not keep it. |
| Older node, manager that knows `program` | No line carries the mark: a program's prompt is judged as before, and may be kept as `owner_typed`. |
| New node, manager from before `reply` (#29254) | The manager ignores the field: the line is kept as before, without the reply. |
| Older node, manager that keeps `reply` | No line carries one: the column stays empty and the triage shows the line as before. |

### Titles of new sessions in Claude's desktop app (#13728)

The node seeds a new desktop session under its folder's name, and the manager names it from `session.start_ended`'s
optional `started` (`docs/integrations/claude-integration.md`, "New sessions in the desktop app"). A start the manager
sends itself is named from its own `session.start` answer, whatever the hub's version.

| Pair | What happens |
| --- | --- |
| New node, hub and manager | The folder name shows until the model's name arrives, then the automatic name. |
| Older node, new hub and manager | The older node still seeds the first message as the title; the manager names the session the same way and the automatic name stands over that title. |
| New node, older hub or older manager | An older hub sends no `started`, and an older manager ignores it: an app's start keeps the folder name until **Auto Rename** or a rename. With an older manager, so does a start it sends. |

### A computer's home terminal space (`pane_home_space`, #24420)

`panes.home` is a new node method (`func init(){ nodeRPC(...) }`, so an older node answers it as an unknown method), and
`pane_home_space` is both a node capability and a hub feature. `POST /api/v1/machines/{mid}/panes` gains the optional
`home` and `reuse`; the listing gains the optional `workspaces[].role` and `abilities.home_space`, and a session the
optional `space_role`. The home space is the classic herdr workspace labelled `Persona ~/`, which herdr never gives on
its own; herdr's own `~` workspace stays an ordinary one on every version (docs/integrations/terminal.md "Home space").

| Pair | What happens |
| --- | --- |
| New client, new hub, new node | The client offers the home terminal on a computer whose listing says `home_space`; `{home: true, reuse}` opens or reuses a shell in the workspace marked `role: "home"`. |
| New client, new hub, older node | The listing has no `role` and no `home_space`, so the client does not offer it there; a request that asks anyway is answered 409 `node_outdated` by the hub (the node never hears it). A node from before the handshake counts as lacking the capability (devices `nodeHas`, hub `hasCapability`); a node the hub has not heard from yet counts as able, and its "unknown method" answer is turned into the same 409. Its sessions carry no `space_role`, and it renames any workspace it is asked to. |
| New client, older hub | No `pane_home_space` feature: the client must not ask, and gates every home request on the feature. An older hub ignores `home`: without `cwd` it answers 400 `workspace_id is required`, but with `cwd` it opens an ordinary shell (`panes.new`) in the first workspace, or a new one for the folder, not in the home space. A newer node's `role` and `home_space` still pass through the older hub's raw listing and mean nothing without the feature. An older hub or manager decodes sessions without `space_role` and drops it, so a client reads a session without it as in an ordinary space. A newer node's `home_space_rename` refusal reaches the client in the node's words, without the older hub's translation. |
| Older client, new hub or node | The fields are optional and additive: an older client's terminal browser draws the home space as one more workspace (labelled `Persona ~/`), shows its sessions in a space of that name, ignores `space_role` and never sends `home`. A newer node leaves the home space out of its workspace catalog (`workspaces.list`), so no client's workspace tree, board or task picker lists it, and refuses to rename it (409 `home_space_rename`); herdr's own `~` workspace keeps its row and its renames on every version. |
| Any manager | The route and the listing are the hub's relays, and the capability rides in `node.info` as every other one. Only a session's `space_role` needs a manager that knows it: an older one drops it (above). |

### Pages pinned to a phone's tab bar (`tabs`, #24479)

`tabs` is a new top-level field of the navigation record (`GET` / `PUT /api/v1/navigation`, protocol.md "Navigation"):
the page keys pinned to a phone's tab bar, in order, one list for all the user's devices. The default manager names
`navigation_tabs` in its `manager.hello` capabilities and the hub lists it in `hello.features`. No new route, column or
setting key: it is stored in the existing `navigation` record.

| Pair | What happens |
| --- | --- |
| New iPhone, new hub and manager | Pins are saved with `PUT {"tabs": […]}` on their own and every device of the user follows the `navigation` push. |
| New iPhone, older manager (no `navigation_tabs`) | The iPhone keeps its pins on the device and says so where they are arranged. It never sends `tabs` then: an older manager answers a `PUT` of only `tabs` with 400 and drops `tabs` from a `PUT` with another field. Once the feature is there, the iPhone sends its pins once if the record has none. |
| Older iPhone, web, Android or HarmonyOS client, new manager | They never read or send `tabs`. Their `PUT`s carry only the fields they change (`start`, `pages`, `overview`), so they cannot clear the pins. |
| Any client, manager rolled back | The older manager reads the record without `tabs` and drops it at the next write; a newer iPhone falls back to its own copy, as with an older manager. |

## Node compatibility boundaries (#33387)

These boundaries serve operators who upgrade or restore a computer independently of its hub.
Keep the fixtures while any supported upgrade, rollback or restore still has the consumer in the middle column.

| Edge | Current consumer and behavior | Exit condition |
| --- | --- | --- |
| [Session import](../../server/internal/node/session_state_compat.go) | Restored pre-Postgres computers read `sessions.json` and send ordinary `state.put` events. A failed write keeps the source for retry. A completed upload archives it as `.migrated`. Corrupt input goes to `.corrupt`. | Retire when every supported restore source has hub-backed session state or a separate importer. Never delete old files during startup. |
| [Built-in RPC names](../../server/internal/node/builtin_compat.go) | Hubs predating `builtin_programs` use `computer.*`, `browser.*` and five `connector.*` calls. The last group keeps its method name and the installed package's live lease takes priority. | Retire direct names when all supported hub versions use `plugin.node.call`, including after rollback. Keep connector names inside its payload. |
| [MCP registration](../../server/internal/node/generated.go) | All supported hubs recognize the current namespace. Older processes and stored transcripts may still name the alias. | Keep historical readers and the restricted alias process until existing registrations can no longer launch it. |
| [Route translation](../../server/internal/node/route_compat.go) | Older managers and single-route writers omit `route_epoch`. Supplied epochs are fenced against the canonical session. External runtimes receive their own session ID without manager lease fields. | Require the epoch only when every supported writer, including single-route calls, supplies it. Keep runtime translation until the runtime contract itself changes. |
| [Closed task cleanup](../../server/internal/node/taskworkspace/local/worktree_reclaim.go) | Older managers send `worktree.reclaim` for a registered checkout on its exact task branch. The managed workspace deletion guard still applies. | Remove when all supported managers and outstanding cleanup requests use workspace receipts. |

Regression coverage includes `TestLegacyStateRetryAndWireRoundTrip`, `TestBuiltinProgramsAnswerLikeTheirOldNames`,
`TestConfigureHubFeaturesNarrowsSharedMCPConfig`, `TestRouteEpochCompatibilityAcrossVersions` and
`TestNodeRouteEpochFencingOnResumeWakeAndAlias` in the node package.

## Start-defaults field convergence (#11719)

The rule fields of `GET`/`PUT /api/v1/assistant/start-defaults` and of the nested `start_defaults` in `PUT /api/v1/assistant` converge on new names in #11719. This is extension-facing JSON, and the same structure is persisted in the Postgres settings, so dual-read must cover both live requests and already-stored policies.

| Identifier | Old name | New name | New hub / manager behavior |
| --- | --- | --- | --- |
| Rule match | `when` | `applies_when` | Dual-read on decode (stored policies included); dual-write the same value on encode; both keys present with different values is a 400, with equal values the current name is read (presence, never an OR). An explicit `null` is present on the wire, so `null` beside a real value is a disagreement, not an absent field. |
| Candidate list | `then.presets` | `then.candidates` | Same as above; each row gains `priority` (omitted is 0, so a list with no priorities behaves byte-for-byte like the old ordered list). |
| Read-only preview | none | `POST /api/v1/assistant/start-defaults/preview` | Reuses the `assistant.start_defaults` scope, no new scope. An older hub has no such route, so an extension call gets 404/403 and must not be rewritten to another endpoint and retried. |

- **The two write paths fail differently on an old hub/manager, and a writer must know which it is talking to.** On the dedicated `PUT /api/v1/assistant/start-defaults` route, `DisallowUnknownFields` makes an old hub answer 400 to `applies_when` / `candidates`. On the older nested `start_defaults` of `PUT /api/v1/assistant`, the handler decoded with a plain `json.Decoder`, so an old manager **silently ignores** the new fields instead of failing: it can return 200 while storing an empty match and no candidates, which turns a worker-scoped rule into an all-task rule. There is no capability bit to read, so the safe order is to `GET /api/v1/assistant/start-defaults` first and check whether the answer carries `applies_when` / `candidates` (present means a new peer), then write only the field names that peer understands. Never "try both names" within one write as a fallback.
- Reads answer both field names, so an old reader that GETs and then PUTs back does not wipe the policy to empty rules. An old reader does not know `priority`: it drops the field when re-encoding, so a prioritized policy does **not** round-trip through an old reader unchanged — every priority comes back as 0 and equal-weight selection order applies.
- Semantics are not loosened: `assistant.start_defaults` is still granted by name only, an extension's policy still must expire within an hour, unknown fields are still a 400 on the strict route, and the preview writes no state. Aliases are never silently merged; a genuine value conflict must be resolved by the writer.
- Candidate selection reads one `models.CandidateSource` interface (`assistant/models/start_candidates.go`); a future dynamic candidates source implements it and changes none of the fields or compatibility rules in this section.

## Configuration, directories, services and upgrade channels

| Identifier | Old name | New name | New implementation reads the old installation | Coexistence / fallback with the old implementation |
| --- | --- | --- | --- | --- |
| Environment variables | `JARVIS_*` | `PERSONA_*` | The new value wins (an explicit empty value wins too); otherwise the old value | Send an alias carrying the same value to old child processes |
| Runtime directory | `~/.jarvis` | `~/.persona` | Keep the existing real directory and symlinks; do not split state | A new install with no old directory creates a compatibility entry point and does not move user data |
| Build configuration | `~/.config/jarvis/config.json` | `~/.config/persona/config.json` | Explicit configuration takes precedence; the old file is the fallback | Do not re-pair or create new credentials |
| Executables | `jarvisd`, `jarvis-link`, `jarvisd-wechat` | `personad`, `persona-link`, `personad-wechat` | Aliases for the old entry points | Old paths still launch the new binary |
| systemd / launchd | `jarvisd{,-node}`, `jarvis-link`, `com.jarvis.{hub,node,manager.*}` | `personad{,-node}`, `persona-link`, `com.persona.…` | Prefer the installed service to avoid a double start | Reinstalling with the old installer after a fresh install is outside the rolling-upgrade authorization and is recorded as a separate boundary |
| Postgres container / volume / role / database | `jarvis-postgres`, `jarvis-pgdata`, `jarvis` | `persona-postgres`, `persona-pgdata`, `persona` | Keep using the configured URL and the existing container/volume; do not initialize a second set of state | Do not rewrite existing URLs; old roles still connect to the same database |
| Binary download artifacts | `jarvisd-<os>-<arch>.gz`, `jarvis-link-…`, `jarvisd-wechat-…` | `personad-…`, `persona-link-…`, `personad-wechat-…` | Accept the manifest's old artifact names and keep digest verification | A name fallback is allowed only on a GET 404; a digest failure must not downgrade |
| APK | `jarvis.apk` | `persona.apk` | Download path/file-name aliases | The registered Android package does not change with the display name |

## Web and Android local-state boundaries

| Identifier | Old name | New name | New implementation reads old state | Write / security constraints |
| --- | --- | --- | --- | --- |
| Web sign-in | `jarvis.token`, `jarvis.tokenId` | `persona.token`, `persona.tokenId` | An existing canonical value (including an empty string) wins; an old token's ID is migrated only together with that same old token | Write both sets; sign-out clears both sets; do not pair an old ID with a new token |
| Web appearance and filters | `jarvis.theme`, `jarvis.agents.prefs`, `jarvis.agentGrouping`, `jarvis.agentFilter`, `jarvis.files.view` | The corresponding exact `persona.…` keys | Read only the registered keys; do not scan arbitrary storage by prefix | The synchronous appearance bootstrap reads the old theme before the first frame and does not touch credentials; changes are dual-written |
| Web new-conversation draft | `draft:jarvis-new` | `draft:persona-new` | The Composer actually reads the old key; canonical presence takes precedence | Dual-write; keep the other conversation draft keys |
| Android pane split preferences | `jarvis-panes`, `split.jarvis` | `persona-panes`, `split.persona` | When the canonical preference/value exists it wins; otherwise read the old one; ordinary pane keys are unchanged | Save under the current key; do not wipe the old AppData |
| Android queued confirmations | `jarvis.phone.confirm` | `persona.phone.confirm` | The receiver dual-reads the action; the existing data scheme is not restricted further | Keep the live callback and lock-screen authorization restrictions; do not auto-approve |
| Android update cache | `jarvis-update-*.apk` | `persona-update-*.apk` | Treat both kinds as update packages | Cleanup keeps them (they count as non-clearable AppData); do not change the package/signature identity |

## Side-session fold (`sessions_side_fold`, #7944)

The manager folds a Claude desktop app's side sessions under their parent (`folded_as: "side"`, `folded_side`, the
`children` sides keys; `docs/protocol/protocol.md` "Session hierarchy") and names `sessions_side_fold` in its bus
hello; the hub lists the feature only while every manager that carries Agents names it.

| Pair | What it sees |
| --- | --- |
| New hub and managers, new client | Sides fold into their parent's chat; lists and counts show the parent once. |
| A manager without the capability beside a new one | The hub does not list the feature; new clients keep sides as rows. The new manager's rows still carry the fold, so a `roots=1` page leaves its sides out of the rows, as it does any folded row. |
| Old manager, new hub | No fold and no feature: clients keep today's behaviour. |
| New hub and managers, an older web bundle | Until it reloads it folds by `folded_under` alone: a side is drawn as a child card in its parent's chat and left out of the rows; its parent shows the side's working or needs-you state, not its unseen result (`sides_unread`). |
| New hub and managers, an older Android app | The same: it folds rows by `folded_under`, so a side is one of its parent's child sessions until the app is updated. |
| New hub and managers, an older iOS app | From #8010 on it folds rows by `folded_under` too, so a side is one of its parent's child sessions until the app is updated; an app from before #8010 folds by its own child fields, which a side lacks (no `parent_session_id`), and the side stays a plain row of its own. |

### Screen Link close confirmation (#10006)

Screen Link `close_ack` is message type 14 with the same channel and 64-bit final offset as the `close` it confirms. It is
additive and needs no feature negotiation: a new phone sends it after every `close`, including a repeated close for an
already ended channel, and an old node skips the unknown type. A final-data `ack` is not a close confirmation, because
it can cross with a close the phone has not processed. A new node accepts `close_ack` only for the outstanding close's
channel and exact final offset; duplicate, stale and unknown-channel confirmations are ignored.

| Pair | Behavior |
| --- | --- |
| New node, new phone | An unconfirmed close is offered again on a different surviving route. Confirmation stops another copy; a late valid confirmation also cancels a copy not sent yet. |
| New node, old phone | No `close_ack` arrives. A route change can offer the close again, which the old phone already accepts idempotently. An unconfirmed video close stays recoverable while it has a route; with no route it finishes as before. |
| Old node, new phone | The old node skips type 14. The phone's data, reset and close behavior is otherwise unchanged. |
| Old node, old phone | Unchanged. |

RFB keeps its existing completion rule in every combination: the local close finishes the channel and session at the
next watchdog tick without waiting for `close_ack`.

## Counts view (`counts_view`, #15893)

A manager that names the capability `counts_view` tells the hub its counts view (`counts.view`); the hub relays it to
clients that ask for the feature as `counts` messages, lists the feature always, and says `counts_view: true` on the
roster entry of each online manager that tells one ([counts.md](counts.md) "The hub's relay"). A client draws a
surface from views only while no manager in its scope is absent, and keeps a manager's last view across `view: null`,
going offline and a hub restart (D10 and D13 of `docs/plans/plan-derived-counts.md`).

| Pair | What it sees |
| --- | --- |
| Old app, new hub | It never asks for the feature, so it gets no `counts` message, and it ignores the roster's unknown `counts_view`. Its numbers are its own, as before |
| New app, old hub | The hello lists no `counts_view`: every surface draws the app's fallback, today's rule |
| New app and hub, a manager without the capability | Its roster entry is online without `counts_view`: the surfaces whose scope holds it draw the fallback |
| New manager, old hub | The hub drops `counts.view`, an event it does not know |
| Manager restarts or is redeployed | `view: null`, then a view with a new epoch; meanwhile the app draws its last view as it was, and no rule changes |
| Hub restarts or switches versions | The new hub has no view until each manager connects again and tells its last one; an app keeps the views it has, and one with none draws the fallback until then |
| Manager or hub rolled back | The hello lists no `counts_view`, or the reconnected manager's entry has no `counts_view: true`: the fallback from that message on |
| Several paired hubs | Each hub on its own; the app adds them up |

## Node update draining (`node_update_drain_v1`, #16517)

`node_update_drain_v1` is additive and keeps the node protocol floor unchanged. A resident node that announces it emits `node.update.draining` (`{id, target}`) and includes `update_draining` in `node.info` while draining active work after `node.update.commit`, then includes `{id, target}` in `node.restarting` at handover. Both the manager's two-minute confirmation timer and the local rollback watchdog's deadline start at handover instead of on the commit reply.

| Pair | Behavior |
| --- | --- |
| New manager and capable node | After `node.update.commit`, the manager enters `deploy_phase: "draining"` and waits until `node.restarting` (or a sustained disconnect) before starting the two-minute confirmation timer. A hub restart while draining resumes tracking from `node.info.update_draining` instead of misclassifying the old-version draining node as `rolled_back`. A late reconnect that confirms the target version clears any persisted `failed` deploy record in Postgres. |
| New manager and older node | The node omits `node_update_drain_v1`, `node.update.draining`, and `node.info.update_draining`. The manager keeps the legacy post-commit `confirming` flow and two-minute timeout; late reconnects that confirm the target version still clear persisted `failed` records. |
| Older manager and new node | The older manager ignores `node.update.draining`, `node.info.update_draining`, and the extra fields on `node.restarting`, keeping its existing confirmation flow. Locally, the new node still protects its drain from premature watchdog rollback and arms a fresh post-`exec` deadline at handover. |
| New node with older backup watchdog (disk drift) | Because the watchdog process is launched from the backup binary on disk, `BeginDrain` both marks `draining: true` in the marker and slides `deadline` forward while the draining resident is alive, so even an older backup binary that ignores `draining` never rolls back a live draining resident. Adopted external binaries (#15708) refresh only their adoption deadline and never create a backup or watchdog. |
| Older client and new hub | `deploy_phase: "draining"` is an optional string alongside `deploying: true`; clients that do not know `"draining"` keep treating the machine as actively deploying until completion. |

## Which turn runs a third-party message (`session.turn`, `duplicate`, #34444)

Two additive node fields feed the manager's external-data taint (`server/internal/assistant/autonomy/taint`), with no
capability, protocol version, table or migration. A node event `session.turn` (`nodeproto.EventSessionTurn`) says which
message a conversation's turn runs, from a runtime that says so (headless Claude Code's `command_lifecycle`):
`{session_id, client_msg_id?, once_id?, process, turn, joined?}` when turn `turn` of the process `process` opens with an
input, or takes one in (`joined`), and `{session_id, process, turn, ended: true}` when it ends. The node numbers each
process's turns in the order the process prints its lines, so an end that arrives late, or comes from another process
of the same conversation, ends no newer turn's mark; an end that numbers no turn ends none. `{session_id,
client_msg_id?, once_id?, held: true}` says a message the node held behind a turn for a compaction, or sent after a
compaction ran, goes in now. `{session_id, client_msg_id?, once_id?, queued: true}` says a runtime took a message sent
to it (`session.send`, from any runtime and any sender: an app's message too) as queued behind its running turn. For
an app's message the node answered `queued`, as a node too old to report it would not, the hub tells the machine's
manager (the one `session.user_spoke` goes to) in a hub → assistant event of its own, `session.input_queued
{machine_id, session_id, client_msg_id?, once_id?, text?}` (`text` only for a message with neither id), never through
`devices.notify`, which goes on to the node; the manager takes it as that node's `session.turn`. The
`assistant.send` answer to a repeat under a `once_id` (made per conversation: the same id sent to another conversation
is a new message), which replays its first send's receipt, carries `duplicate: true`. Where the node does not report
which message each turn runs, the manager keeps a place in the line for each input with no third-party content: sent
while a turn is seen running, when it is sent; sent while none is, when the node answers it `queued: true`
(`assistant.send`, `session.send_once`, whose answer the hub passes on as the node gave it) or reports it queued,
where its send stood (an input it knows no send of ahead of the line's first mark). That answer or report comes over
another connection than the session list, so it may come after turn starts took the marks of messages sent after the
input: the last mark they took comes back to the head of the line, from the turn that runs still or from one that
ended. Until it comes, and for good where it never does, a third-party message's own turn can run without its mark.
Only an answer saying the input was not queued takes a place out before a turn start takes it. A repeat's answer
(`duplicate`, or the hub's `sent_before` for an id it sent already) is about its first send, which may still wait: the
place stays unless it says that one was not queued. A held input's place goes to the head of the line when the node
says it goes in. The same text sent again with no id is another input, and the answers to its sends come in the order
they went. A place marks
nothing: it carries no content taint. The queue a session row shows
(`Session.Queued`) only keeps a mark: a turn end while it shows an input queued (within two hours) gives the mark back,
and a shorter queue ends only the places behind the line's last mark, never one ahead of a mark.

| Pair | Behavior |
| --- | --- |
| New node, new manager | A third-party message's mark goes to the turn the node says runs it, not to the turn at the head of the line, and ends with that turn's reported end; a held message's mark goes to the turn after the node writes it; an input the node reports queued keeps a place ahead of a third-party message sent after it; a repeat answered as a duplicate taints one turn at most. |
| New node, older manager | The older manager ignores `session.turn` (its node-event switch has no case for it) and `duplicate` (an unknown answer field), and moves marks by the session list as before. |
| Older node, new manager | No `session.turn` comes from the node and no answer says `duplicate`; the places of inputs sent while a turn is seen running, the `queued` answers the manager's own sends get, the hub's reports of the app's messages answered `queued` and the shown queue still keep a third-party message's mark for its own turn. An input no answer says is queued, sent while no turn is seen running, gets no place. |
| New node, older hub | The node's own `queued` reports place the app's messages it names by id; one with no id gets no place (an older hub sends no `session.input_queued`). |
| Older node, older hub, new manager | No word of an app's message or a once-only send answered `queued` reaches the manager (an older hub sends no `session.input_queued` and answers `session.send_once` with `{}`): such an input, sent while no turn is seen running, gets no place, as before. |
| New hub, older manager | The older manager ignores `session.input_queued` (its hub-event switch has no case for it) and reads no `queued` from a `session.send_once` answer, as before. |
| Node runtime that does not report its turns (Codex, interactive Claude Code, runtimes on the runtime socket, terminal panes) | Sends only `queued` and `held` reports (a Claude Code pane's send its transcript shows queued, an Antigravity CLI pane's its screen shows queued); its conversations' marks move by the session list, the places and the shown queue. A runtime that queues input without saying so (a Codex in a terminal pane with no app-server route) leaves an input sent while no turn is seen running without a place. |

## Withdrawn messages (`withdrawn`, #24231)

A message Claude Code took back before answering it (`docs/protocol/protocol.md` "Withdrawn messages") changes three
things, all additive: an item field (`withdrawn`), a field in the node's echo record of the send (`withdrawn`, a time)
and a history token suffix (`.w<hash>`). No state value, no table, no column, no migration: the send's row in
`sent_messages` keeps `state = 'delivered'` (the message did go into the terminal; Claude took it back), and the
withdrawal is in the row's `echo` record, which every hub already stores as JSON and hands back to a node that starts
again (`session.echoes`). A new value of `state` was rejected: an older hub's send path takes any state it does not
know for an unclaimed send (`hub/send.go`, `default:`) and would type a retry of the same `client_msg_id` into the
terminal again after a rollback.

| Pair | Behavior |
| --- | --- |
| New node, new hub, new clients | The node marks the items and the echo record; clients stop drawing the message, and the sending device gets the words back once. A retry of the id is answered as delivered and never typed again. |
| New node, older hub | The older hub relays items as they are (the field is part of the item) and stores the echo record with its `withdrawn` field (`RecordEcho` stores the JSON whole). Its send path sees `delivered`: a retry is answered as delivered, never typed again. |
| Older node (or rollback of the node), any hub | No item is marked; clients draw the message as sent and the session settles as before this change. An echo record from a newer node, handed back by the hub, decodes with the field ignored (Go's JSON decoding drops unknown fields). |
| Rollback of the hub after withdrawn sends | Rows keep `state = 'delivered'`, which every hub version reads; the `echo` JSON with `withdrawn` is stored, read and handed back unchanged. Nothing to undo. Pinned by `db.TestWithdrawnEchoKeepsTheSendDelivered` (the row stays delivered with the withdrawal in its echo, Postgres) and `hub.TestSendRetryIsNotTypedTwice` (a delivered row is never typed again). |
| New hub, older clients (web, iPhone, Android) | The item field and the token suffix are ignored by older clients: they draw the message as sent (the behaviour before this change), and a token they do not recognise makes them read the chat again, as for any token change. |
| New clients, older node | Nothing is ever withdrawn; nothing changes. |

## Connector starting state (#18455)

`ConnectorState` adds the additive `"starting"` value for connectors that are initializing or preparing their runtime environment before they are ready to handle requests. No protocol version floor changes.

| Pair | Behavior |
| --- | --- |
| New hub and new client | Hub reports `status: "starting"` during startup preparation and polls every 3s (instead of 30s) until ready; clients show a calm neutral starting indicator and progress text without error alerts or fix steps, and poll until ready. |
| New hub and older client | Older clients map unknown `status: "starting"` to a neutral unknown/gray state rather than red `"error"`, and render cleanly without crashing. |
| Older hub and new client | Older hubs continue emitting `capabilities: []` (`undescribed`) or existing states during startup; new clients keep existing 1s `undescribed` polling and state handling unchanged. |
| New extension returning `starting` and older hub | JSON decoding in `proc` succeeds without crashing; older `extmgr`/`subscriptionsui` map unrecognized status values to channel/integration/built-in error states (and older `conformance` rejects `"starting"`), matching pre-fix behavior. |
| Older extension and new hub | An older extension still using `state: "error"` continues working unchanged; the new hub itself initializes unstarted `proc.Conn` instances and `host.StateStarting` / `host.StateStopped` linked hosts as `connector.StateStarting`. |

### Session route leases and epoch fencing (#12604)

Both the node (`nodeproto.Announced`) and the devices manager (`NodeInfoQuery.ManagerFeatures`) negotiate `session_route_leases_v1` alongside `session_routes_v1`, and negotiate `session_route_fencing_v1` (with `NodeInfoQuery.RouteEpochPrefix`) for process-scoped epoch fencing.

| Pair | Behavior |
| --- | --- |
| New manager and new node (`session_route_leases_v1` + `session_route_fencing_v1`) | The node reports `routes` on multi-route rows, sets `external_turn: true` on Codex app-server threads whose active (`Working` or `Blocked`) turn started outside Persona, records the manager's `route_epoch_prefix` on `node.info`, honors `route: {kind, id}` and `route_epoch` on session writes (including resumed `session.start`, `session.a2a.wake`, and aliased session IDs; `server/internal/node/route_dispatch.go`), strips both before forwarding to external runtimes, and refuses stale epochs before dispatch with `stale_route` and `delivered: "none"`. The manager maintains soft per-session write leases (`server/internal/devices/route_leases.go`) and per-session message/control/lifecycle write lanes (`server/internal/devices/session_lanes.go`), keeps multi-instance Codex sessions writable through the leased instance, pushes `session.route_fence` when a lease epoch changes or closes, annotates `route_lease` on multi-route rows and `node.doctor`, and re-routes a `stale_route` (`delivered: "none"`) write at most once inside the lane (never retrying unclear outcomes). Single-route sessions carry neither `routes` nor `route_lease` and send neither `route` nor `route_epoch`. |
| New manager and Step-2 node (`session_route_leases_v1` only) | The node omits `session_route_fencing_v1`; the manager still negotiates leases and attaches `route: {kind, id}`, omits/strips `route_epoch` so it never leaks to older nodes or external runtimes, sends no `session.route_fence` notifications, and performs no epoch re-route. |
| New manager and older node (neither capability) | The node omits `session_route_leases_v1` and `session_route_fencing_v1`; the manager leaves multi-instance read-only reasons intact, attaches no `route_lease`, and strips/omits `route` and `route_epoch` on session writes so the older node keeps its local rules. |
| Older manager and new node | The older manager sends no `route_epoch_prefix`, no `route_epoch`, and (if pre-Step-2) no `route`; the node skips epoch fencing when `route_epoch` is absent and keeps Step-2 or local routing rules (including refusing unrouted ambiguous multi-instance Codex writes as view-only). |

### A notification's first try (#42030)

The devices manager (`NodeInfoQuery.ManagerFeatures`) announces `notify_first_try_v1`: it takes a `notify` with `spool_id` and `spool_live: true` without asking its database, and remembers the id.

| Pair | Behavior |
| --- | --- |
| New manager and new node | The first try carries both fields. When its answer is lost, the replay on the next connection is dropped as a repeat. |
| New manager and older node | The node sends a first try without an id and reports a lost connection to the command, as before. |
| Older manager and new node | The node sends the very first try without an id, as before, so the manager does not ask its database about it, and every later one with the id, as a replay. If the hub took the first one and its answer was lost, or the manager answered it with an error all the same, the phone can show it twice. |

### Session list patches (#18637)

Both the node (`nodeproto.Announced`) and the devices manager (`NodeInfoQuery.ManagerFeatures`) announce `session_list_patch_v1`. The devices manager rebuilds a node's `sessions.patch` into the node's `sessions.changed`.

| Pair | Behavior |
| --- | --- |
| New manager and new node | When the manager holds the node's last list, the node writes `sessions.patch {base, rows, order?}` (the rows that changed and the ids' order when it changed, `server/internal/node/sessions_sent.go`), else the whole `sessions.changed`. The manager rebuilds the whole list from the raw rows it kept (`server/internal/devices/session_list_patch.go`); a patch that does not apply goes nowhere and the manager sends `sessions.resync` once, after which the node writes its whole list. |
| New manager and older node | The node does not read `manager_features` for patches and writes whole lists as before; the manager takes them as before and keeps their rows unused. |
| Older manager and new node | The manager does not announce `session_list_patch_v1`, so the node writes whole `sessions.changed` lists, byte for byte as before, and never `sessions.patch`. |

On the independent manager-to-hub hop (#24003), the hub's `manager.hello` answer advertises `sessions_patch: true`. A capable manager sends a whole `fleet.sessions` for each machine after the handshake, then uses `fleet.sessions_patch` for changes against that list. `fleet.sessions_resync` restarts that machine's stream with a whole list. An older hub omits the flag, and an older manager ignores it. Either pair uses whole `fleet.sessions`. `todos_told: true` in the same answer says that the hub reads which to-dos extensions may be told of: to a hub without it the manager sends the lists and patches it sent before, and with an older manager no to-do is named to an extension. The hub takes the rebuilt list through its whole-list path for every client and keeps `fleet.archived` separate.

A positive `sessions_page_bytes` in the hub's answer enables resumable `fleet.sessions_page` calls for oversized
whole lists (#13466). Older managers ignore it. With an older hub the manager keeps the original event and its
sender size guard. Reconnecting managers offer the revision again before sending any bytes, so a restart with
no staged prefix starts at zero. Page support changes neither patch limits nor the separate archived list.

### The owner's close while an Agent still runs (#25811)

Done or Pass pressed in an app closes the task at once; the manager no longer asks through a permission card in the
main chat. The success reply carries an optional `still_running` (`TodoStillRunning`) on `PATCH /todos|tasks/{id}` and
`POST /todos/{id}/accept`. No new route or capability.

| Pair | What happens |
| --- | --- |
| New client, new manager | The task closes at once; the client says what its Agent still runs, with View and Undo. |
| New client, older manager | The manager still raises its permission card in the main chat and waits up to 45 s; no reply carries `still_running`, so the client says nothing more than it did. |
| Older client, new manager | The task closes at once; the older client ignores `still_running` and shows its usual "Done". |
| Asks answer, any versions (#26342) | No reachable manager state emitted `still_running` on `POST /todos/{id}/asks/{ask}/answer`; #26342 removes the member from `TodoAskAnswered`. An older manager never sent it there either, so every client and manager pairing behaves as before; PATCH and `/accept` keep `still_running`. |

## Outbound sender selection and `outbound_send`

`sender_options`, `default_sender`, and `selected_sender` on `Interaction` / `Resolution`, the connector capability `outbound_send` (`connector.outbound.prepare` / `connector.outbound.send`), and the optional `reply_to`, `reply_in_thread`, `source_account`, and `canonical_target` outbound protocol fields (plus server-internal `dispatch_target` binding) are additive and do not raise any protocol version floor.

| Pair | Behavior |
| --- | --- |
| New hub/manager and older client | Older clients ignore `sender_options` and `default_sender`, and resolve Allow without `selected_sender`. The manager defaults empty `selected_sender` to `default_sender` (matching the owner's configured channel identity): if that configured default is enabled it sends through it; if the default is disabled or empty (for example a bot not in a group), the manager never auto-promotes from `bot` to `user` or to another connector's personal option and rejects the resolve with HTTP 400 while keeping the card pending. |
| New client and older hub/manager | Older cards omit `sender_options` and `default_sender`; new clients hide any sender picker and omit `selected_sender` on resolution. |
| New hub and older extension without `outbound_send` | The hub calls `outbound.prepare` only on connectors that declare `outbound_send`; older extensions are skipped without error and keep existing `inbox` / `actions` behavior. |
| New hub and older `outbound_send` extension (without `canonical_target` / reply fields) | Older extensions ignore optional `reply_to`, `reply_in_thread`, and `source_account` fields and omit `canonical_target`; the hub skips phase-2 re-probing and preserves single-phase prepare behavior. Cross-channel `canonical_target` resolution and thread-reply enforcement take effect once the extension is upgraded. |
| New extension declaring `outbound_send` (with `canonical_target`) and older hub | Hubs built since `#1680` drop an unknown extension capability once with a log while keeping other capabilities running; older hubs that already support `outbound_send` ignore the optional `canonical_target` field and keep single-phase prepare behavior. Extensions depending on `outbound_send` should pin `engines.persona` to a build that includes it. |
| New hub and older manager | An older manager does not invoke `inbox.outbound_prepare` / `inbox.outbound_send` and continues using its existing single-connector outbound send path. |

## External quiet bookkeeping messages (`quiet_external_messages`, #22439)

`POST /api/v1/assistant/conversations/{id}/quiet-messages`, the `conversations.quiet_write` scope, `personad quiet-send` (`conversation.quiet_send` over `node.sock`), and `RelayLaterItem.External` are strictly additive. Entries reuse the existing `relayState.Later` queue (`Tool = "external_quiet_note"`) and require no schema migration or client change.

| Pair | Behavior |
| --- | --- |
| New hub and older manager | The hub omits `quiet_external_messages` from its hello features until the default manager announces it. Calls to `POST /api/v1/assistant/conversations/{id}/quiet-messages` answer 404; `personad quiet-send` receives an unknown-method / unavailable reply (exit 4) and never falls back to a waking send. |
| New CLI and older node | An older node does not recognize `conversation.quiet_send` and replies `{"error":"unknown kind"}`; `personad quiet-send` maps it to `unavailable` (exit 4). |
| Older manager reading `relayState.Later` saved by a new manager | Existing `relayMsg` fields (`from`, `from_title`, `tool`, `text`, `once_id`, `queued_at`, `at`) decode cleanly; the older manager still drains queued notes on the next turn without losing them, and older web/iOS/Android clients display them in the existing composer queue strip unchanged. |

## Dedicated relay-later tables (`assistant_relay_later`, `assistant_relay_later_sends`, #22979)

Quiet relay queues (`Later`) and carry reservations (`LaterSends`) move out of the monolithic `settings` row (`assistant.relay`) into two additive manager tables (`assistant_relay_later` and `assistant_relay_later_sends`). It required no client or wire change.

| Pair | Behavior |
| --- | --- |
| New manager, database last used by v0.10.1 or newer | Quiet messages are read from the two tables. What the setting itself still has under `later` or `later_sends` is not read, and is gone after the next save of the setting. |
| New manager, database last used by a build from before the tables | The import of quiet messages from the setting is gone. No numbered release from before v0.10.1 had quiet messages; a development or preview build could have them only in the setting, for 7 days at most. Start any release from v0.10.1 on once before this one to keep them. |
| Older manager from v0.10.1 on, reading a database after upgrade | It uses the same two tables. Their columns are unchanged. `legacy_key`, by which the import knew what it had written, is only not filled any more. |

## Conversation tray (`assistant_tray`, #25810)

The manager sorts each conversation's tray (the entries above the composer, their rows, groups and numbers) and sends
it two ways: `tray` in `GET /api/v1/assistant/conversations/{id}/feed`, and the client message `assistant_tray` when it
changes ([protocol.md](protocol.md), "Conversation tray"). The hub only lets the message through (`managerMessageTypes`)
and lists the feature `assistant_tray` always. No route, column or stored field is added.

| Pair | What happens |
| --- | --- |
| New client, new hub and manager | The client draws its tray's rows, groups and numbers from `tray` and each newer `assistant_tray` (the highest `rev` of an epoch; a new epoch replaces it). |
| New client, older hub or manager (no `tray` in the feed answer) | The client sorts the tray itself as before, a frozen fallback, and draws In progress with no number; it still opens (#25810 D5, as the Summary entry does without `entry_count`). Needs you keeps the client's own number. |
| New client, the manager has not read its to-dos yet since it started | No `tray` yet: as with an older manager, until the first `assistant_tray` arrives. |
| Older client, new manager | The older client ignores `tray` and `assistant_tray` and sorts and counts as before. |
| Older hub, new manager | The hub drops `assistant_tray`, a type it does not list; feed answers still carry `tray`, so a new client draws the tray when it opens the conversation and the fallback rule never mixes two numbers in one entry. |

Clients adopt the tray entry by entry (#25810 phases 2 to 4); the fallback goes once a floor release is stable, on
`docs/protocol/counts.md`'s step 13 conditions.

## Follow-ups that wait for a reply (`wake_on`)

`schedule_followup`'s optional `wake_on`, the task's stored `wake_on` and the `inbox.thread_page` app call are additive
([assistant.md](../assistant/assistant.md) "Waiting for a reply").

| Pair | Behavior |
| --- | --- |
| New manager and an extension manager without `inbox.thread_page` | It answers an unknown method: `schedule_followup` refuses `wake_on` and says to schedule without it. A follow-up already waiting keeps its time and runs at it. |
| Older manager reading a task list a newer one saved | The unknown `wake_on` is ignored and dropped when that manager saves the list: the follow-up runs at its time, without waiting for a reply. |
| Older clients | They ignore `wake_on` on a task, and their edits keep it: no app route sets or clears it. |

## Feature channels (`feature_channels`)

The manager names `feature_channels` once it stores a feature channel and answers its fields on `GET` and `PUT
/api/v1/assistant` ([feature channels](../architecture/feature-channels.md#api)). The hub lists the feature only for the
default manager.

- New client, older manager: no capability, so the client shows no channel and Labs works on the stored choices as
  before. An older manager ignores `feature_channel` and `feature_overrides`, so a client sends them only with the
  capability.
- Older client, new manager: the Labs fields still carry the stored choice, so on `beta` or `dev` an older client shows
  a feature nobody chose as off while the manager runs it. The view's per-feature booleans carry the effective value.
- A manager from before `cost` sends no `cost` in `features`; clients read it as `none` and mark nothing.
- An older manager that writes the settings back keeps `feature_channel`, `feature_seen_stage` and
  `feature_kept_previous`, as it keeps every field it does not know. It does not apply `feature_kept_previous`, so a
  manager downgraded past it decides those features by their channel until it is upgraded again.

## Collaboration roles (`model_roles`)

The manager announces `model_roles` after it registers `GET /api/v1/model-roles` and the role edit routes. The hub advertises the feature only for the default manager. Clients keep the existing model settings and saved profiles when that manager has no roles route. Existing tier fields and candidate aliases remain readable. `display_name` and `prompt` are optional tier fields. A new manager receiving an older profile edit that omits them keeps their stored values. The standalone catalog lives in the additive `model_tiers` setting. Its absence derives defaults from existing model purposes. The shared `assistant.supervise` override retains its existing binding and revision fields, so older managers still read that binding.

The capability advertises support. The selected Assistant's separate `collaboration_roles` Labs setting enables
the trial (absent or false is off). An older client can omit it in partial settings updates. Disabling the trial
leaves persisted roles and the supervision purpose binding in place. Existing profile tiers remain available.

## Apple handoff

Native protocol compatibility is tracked by the previous tracker's #6192; local state and system identity are tracked by the previous tracker's #6152. Apple's implementation should follow the capabilities and byte conventions above; this checklist does not claim on their behalf that Keychain, Intents, preferences, Shortcuts, legacy controls, Live Activities or in-flight Watch data have been verified.

## Handoff for a to-do continuation (#26447)

With the Collaboration roles trial on, new to-do handoffs may include source and target models and roles, `budget`, and omitted-range markers on the existing `source_ranges`. When off, cross-machine and cross-engine continuation use the original bounded text summary. The manager stores the new metadata in an additive column. An old record keeps its original summary and delivery receipt. Older clients ignore the metadata and can still read the saved summary.

A new manager sends the structured handoff inline with the start and an optional `compact_handoff_id`. Older nodes use that same inline summary. A node can import it as a history item into a prepared replacement thread when the runtime supports native import. A method-not-found response keeps the inline block. An ambiguous outcome stops the start for reconciliation using its existing delivery operation, with no inline resend.

The owner handoff POST also accepts optional `rerun: true` with a role. Its artifact uses `strategy: "rerun_original_request"` and `summary` holds the verified opening request. Reruns use the ordinary fresh start on both old and new nodes. Older managers reject the extra request field, and clients surface that response rather than resending as a continuation.

## Extension look bundles (#49279)

`assistantwire.Hello.look_bundles` is an additive Hub capability flag. When present and `true`, `extmgr` replaces
inline `extwire.Report.looks` file maps with lightweight `extwire.Report.look_refs` descriptors (metadata, SHA-256
content digest, and `tiered` marker). The Hub fetches a look's validated files on demand via `extwire.HubLookBundle`
(`look.bundle`), verifies the returned digest, and caches the opened persona package in memory keyed by digest.

| Pair | Behavior |
| --- | --- |
| New Hub and new manager | Hub advertises `Hello.look_bundles: true`. Manager sends `Report.look_refs` without inline files; Hub pulls bundles on demand over `look.bundle`, caches by digest, and persists lightweight `look_refs` in `hub.extensions_report`. |
| New Hub and older manager | Older manager sends legacy inline `Report.looks` with `files`. Hub continues serving those looks in memory and strips `looks[].files` before writing `hub.extensions_report` to Postgres settings so large binary blobs are not persisted. |
| Older Hub and new manager | Older Hub omits `Hello.look_bundles`. Manager keeps sending legacy inline `Report.looks` with `files` so the older Hub keeps serving extension looks without losing avatars. |

### Slim manager snapshots and incremental archived session patches (#49395)

Two additive Hub `manager.hello` capability flags reduce redundant bus traffic without raising protocol minimums:

| Capability | New Manager + New Hub | New Manager + Old Hub | Old Manager + New Hub |
| --- | --- | --- | --- |
| `slim_snapshot` | Hub advertises `Hello.slim_snapshot: true`. Manager trims `manager.snapshot` down to the fields `keepSnapshot` reads (`sessions.{machine_id,session_id,opened_by}`, `profile`, `todos.links`, `tasks_kernel`, `partial`, envelope fields) and deduplicates identical canonical payloads via SHA-256 while still forcing delivery on `Resync`. | Flag absent: Manager sends full `manager.snapshot` payloads unchanged. | Old Manager sends full `manager.snapshot` payloads; Hub reads the same subset and ignores extra fields as before. |
| `archived_patch` | Hub advertises `Hello.archived_patch: true`. Manager sends one complete `fleet.archived` baseline per machine on connect, `ResetArchived()`, or recovery from an incomplete snapshot, then sends compact `fleet.archived_patch` upserts/removals. On any epoch or base mismatch, Hub emits `fleet.archived_resync` and Manager forgets that machine's archived baseline and resends a full `fleet.archived`. | Flag absent: Manager sends full `fleet.archived` snapshots as before and never emits `fleet.archived_patch`. | Old Manager sends full `fleet.archived` snapshots; Hub accepts them identically and resets any prior patch baseline. |

## Wire corpus

`TestWireCorpusReplay` (`server/internal/compatprobe/wire_replay_test.go`) runs with the server's ordinary Go tests,
without a database, network or a build of an older release. The corpus is one message of each wire type that crosses
versions (conversation items, machines, the node handshake, questions and their answers, the manager's hello, the
requests the hub relays to a manager), with every field filled, as the previous release writes it. It is recorded from
that release's own code into `server/internal/compatprobe/testdata/wire-corpus-<tag>.json`. Session rows are left
out, because they carry a pre-rename key that only registered compatibility carriers may hold; proto's compatibility
tests check them. The test checks both directions:

- Today's code reads each recorded message without an error and writes back every field the release sent, under the
  same key and with the same value. A zero value may be omitted. Nothing is renamed, retyped or refused, and a hub that
  passes a message on keeps the information an older peer needs.
- Where today's code writes a field that the release reads, it uses the same JSON type.
- The corpus also records the release's node handshake terms: its protocol versions, the capabilities its manager
  requires and those its node announces. Today's manager must drive the release's node, and the release's manager must
  drive today's node. Their protocol ranges overlap, and each node announces what the other side's manager requires.
  At the same protocol version, today's node still announces every capability the release's node announced.

A field removed on purpose is listed in the test's `retiredWireFields`, with the row in this document that covers it.
Record releases with the commands in `server/internal/compatprobe/wire_corpus_test.go`. Keep the `v0.9.1` regression
corpus alongside `v0.16.0`. A type added to the corpus is recorded with the next release.

The `v0.16.0` app entries come from the tagged Web `client_hello` in `web/src/lib/store.ts` and a Hub built from the
same tag. Use disposable device and instance IDs, send the frame over an authenticated socket, and capture the Hub's
hello before any replay. Remove installation IDs, addresses, mesh details and event cursors. With English selected,
set `manual` to true through `PUT /api/v1/read-settings`, then request `POST /api/v1/hub/update` with no available
candidate (409). Pass these four JSON values as `app.client_hello`, `app.hello`, `app.read_settings` and
`app.update_conflict` in the object named by `PERSONA_WIRE_APP_IN`. Never include headers or credentials.

## Reproducible verification

```sh
# Provide the private Postgres admin connection explicitly; the script only creates/drops randomly named fixture databases.
python3 -I scripts/test/test_rolling_compatibility.py --workspace <private-workspace> --real-nodes
# New web and Android clients use a real old hub; extra Gradle arguments are configured only through the environment.
python3 -I scripts/test/test_rolling_compatibility.py --workspace <private-workspace> --clients --android --case old
```

The script requires `PERSONA_COMPAT_DATABASE_URL`; `--old-bin` / `--new-bin` can reuse already-built binaries. Real nodes use the cached public Debian image and do not mount the host HOME, sockets or PID namespace, and the image is not pulled. Android's `PERSONA_COMPAT_GRADLE_ARGS` takes local build arguments; each case clears test results before running, so Gradle does not treat the probes for different private endpoints as up-to-date. Diagnostics and credentials are written only to the 0700 private workspace, and a timeout produces an explicit failure result.

For the detailed commands, synthetic screenshots, initial failures and fixes, final results and unverified items, see the [local acceptance record](../archive/operations/rolling-upgrade-compatibility-verification.md).

## Verification and boundaries

The historical rename acceptance covered eight combinations of real hubs/managers with fixture or real nodes; against a real old hub with old and new managers, the new web and Android clients each completed a real send, a same-ID retry that executed only once, and the `done` receipt; the server had 91 packages and 9,179 passing test events (including subtests), zero failures, and 53 optional/platform/helper skips; the web had 5,025 passes and one optional live skip, and its build passed; Android had 2,501 passes across 10 modules, zero failures and eight optional live skips (one is this compatibility probe and seven are native-extension showcase scenarios newly added on main), and APK repackaging passed. The optional live probes were then run separately in an explicit private environment; default skips are not counted as executed tests.

The final light and dark web screenshots were inspected and contain only synthetic fixture data. The SDK, runtime integration, configuration/install/release artifacts and the exact-identifier/privacy/doc-path guards passed; details of the initial failures and their fixes remain in the acceptance record. CI is disabled and was not run, so it must not be written as passed. There was no production verification or deployment; there was no Android real-device/emulator in-place upgrade or visual acceptance, and native system identity, Watch in-flight transfers and Xcode 26.0 verification are not claimed as complete here.

## Remote URL browser (`preview_url_v1`)

The in-app remote browser (cross-machine link routing PR2) is additive: node protocol stays `Version = 2`, `MinVersion = 1`, and the required capability set is unchanged. A node built from this code announces the optional `preview_url_v1` capability in `node.info`; older hubs ignore it, and the hub exposes it to clients as the optional `preview_url` field on a machine in the machine list.

| Combination | Behaviour |
| --- | --- |
| New hub + old node | The machine's `preview_url` is absent/false. Link routing shows the update hint and degrades to the native `node.open_url` path; `GET …/preview/connect?url=…` answers 409 `node_outdated` before calling the node; the port/path preview path is unchanged. |
| Old hub + new node | The hub never sends `url` or `allow_private_network` on `preview.open`, and the node keeps serving port/path previews exactly as before. |
| `preview.open` url mode | Only sent after the hub sees `preview_url_v1`. Fields `url` and `allow_private_network` are mutually exclusive with `port`/`path`; a node that does not support them is never called. An unaware client sending only `port`/`path` sees no change. |
| Link routing rule `open_mode` | `LinkRoutingRuleKind` stays the closed enum `open_machine`, `open_local`, `ask`. The in-app browser is the additive optional closed enum `open_mode` (`browser`, `in_app`, omitted means `browser`) on an `open_machine` rule with a `target_machine_id`; the new hub rejects it on any other action or without a target. Older hubs decode rules without rejecting unknown fields: they accept the PUT and store the rule as `open_machine` without `open_mode`, so older hubs and older clients open the link in the target computer's browser instead of degrading to a local open. Stored rules without `open_mode` behave as `browser` on new clients. |
| URL preview credential and refusals | URL previews require the own registered full-device credential; older hubs only checked `roleFull` and may accept pairing or master credentials. Policy and `node_outdated` refusals to a WebSocket upgrade arrive as one structured error frame; older hubs returned an unreadable HTTP status before upgrade. Older nodes without `preview_url_v1` are never called and get `node_outdated`. |
| Hub preview URL audit | Audit rows carry only the scheme, host and optional port of the URL; no query, fragment or userinfo. Older hubs do not write these rows. |
| Desktop port tunnel (link routing PR3) | No hub/node wire or schema change: the Desktop bridge adds the optional `portTunnel` capability and reuses the existing `GET …/ports/{port}/connect` WebSocket, `port.dial` stream and short-lived signed URL (`POST /api/v1/auth/url-sign`). Additive optional `reused` on an opened result and optional `closeIfUnused` keep older shells compatible: an older shell omits them, and the web leaves a failed-launch listener to idle reclamation instead of risking another tab's shared connection. Reusing an existing listener refreshes the port-open grant and ownership; deterministic invalidations (ownership, credential, Hub address or pin changes, HTTP 401/403/404) close it and fall back to the remote preview, while transient timeout, network, 429 or 5xx refresh errors preserve the live listener and return the failure to that open call. A Desktop shell without `portTunnel` (or pure Web) simply falls back to the PR2 in-app remote browser preview for `open_mode: in_app` rules; only plain HTTP loopback URLs with an explicit port are tunneled, while non-loopback explicit-port URLs and HTTPS loopback targets fall back to the in-app remote preview. On a window with a configured Hub TLS pin, the tunnel fails closed with `unavailable` before any request or credential (Node's network stack bypasses Electron's pin) and falls back to the Electron-pinned remote preview. The Hub's existing port allowance, full-device ownership checks, stream cap and signed-URL revocation still govern every tunneled connection; an older Hub that cannot sign the connect URL causes the Desktop shell to fall back to the remote preview instead of exposing a listener. |
