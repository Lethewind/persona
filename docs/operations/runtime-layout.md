# Persona runtime layout

This reference is for operators recovering a Hub after a Web Development upgrade and contributors who add runtime
files. The runtime home defaults to `~/.persona/` and can be set with `PERSONA_HOME`. A Hub, a local Manager, a
resident Node, and Persona Link can share that home. An independently installed Manager or Node can use its own
home. Nodes can optionally set `PERSONA_WORK_DIR` or configure `<state>/work-dir.json` (mode `0600`, marking the
chosen folder with `.persona-work-root`, mode `0600`; takes effect on the next node restart) to relocate only the
large managed subtrees (`scratch/`, `task-workspaces/`, and `repos/`) to a separate real directory while keeping
credentials, configuration, and lightweight state under the runtime home. `PERSONA_WORK_DIR` takes precedence over
`work-dir.json`. Existing non-empty `task-workspaces/` or `repos/` directories stay in place until an operator
stops the node and moves them manually. See the [runtime and configuration settings](config.md) and the
[runtime home resolver](../../server/internal/identity/paths.go).

To move one assistant's preferences, open work and knowledge to another Hub, use a
[profile export](profile-export.md) instead of copying the runtime home or an upgrade backup.

A path is **Hub-version-coupled** when a Hub or Manager upgrade can change how it is written, move it, or make an
older program unable to use it. The upgrade backup retains files useful for recovery of that version. It archives
the declared files and directory trees under the Hub runtime home and honors configured sources. Undeclared
top-level paths are excluded by default. The tables use the versioned `RUNTIME_PATH_SPECS` registry in the
[Web Development helper](../../server/internal/update/webdev.py). Patterns are relative to their stated root.
An asterisk matches within one component. The Manager-specific workspace patterns match the Hub's six-digit
hexadecimal Manager IDs.

## Runtime files included in the upgrade backup

Paths below are relative to the Hub runtime home. Included directories are collected recursively with the
exclusions below. The table covers current paths, legacy migration inputs, and compatibility links that an
older version can still use.

| Path | Owner or source | Hub-version-coupled | Upgrade backup | Purpose |
| --- | --- | --- | --- | --- |
| `web/` | [Hub](../../server/internal/hub/web.go) | Yes | Yes | Active Web override for the installed Hub. A web deploy also keeps recent distinct prior builds' hashed assets in it, listed by `.assets-own` and `assets/.assets-keep` ([web-swap.sh](../../scripts/deploy/web-swap.sh)). |
| `hub.json` | [Hub](../../server/internal/hub/config.go) | Yes | Yes | Hub configuration and credentials used by database and settings migrations. |
| `secret.key` | [Hub](../../server/internal/hub/secretkey.go) | Yes | Yes | Encryption key for secrets in the Hub database dump. |
| `secret.key.prev` | [Manager key rotation](../../server/internal/assistant/models/keyrotate.go) | Yes | Yes | Fallback keys still needed to open secrets during rotation. |
| `secret.key.next-*` | [Manager key rotation](../../server/internal/assistant/models/keyrotate.go) | Yes | Yes | Staged key material needed to recover an unfinished key rotation. |
| `tls/` | [Hub](../../server/internal/hub/tlscert.go) | Yes | Yes | Hub TLS identity and trust material used by paired clients. |
| `docker/db-password` | [Container installer](../../deploy/docker/personad.sh) | Yes | Yes | Password for the managed Postgres cluster, kept with its Hub configuration. |
| `hub.machines_kept/` | [Hub and legacy restore tooling](../../server/internal/operations/backup/files.go) | Yes | Yes | Retained machine ownership files on older installs. Current ownership is in Postgres. |
| `apns.json` | [Hub push delivery](../../server/internal/hub/push/push.go) | Yes | Yes | Hub configuration for direct Apple push delivery. |
| `apns_key.p8` | [Hub push delivery](../../server/internal/hub/push/push.go) | Yes | Yes | Conventional signing key file for the Hub's direct Apple pushes. |
| `tailcat-hub.json` | [Manager migration](../../server/internal/managerconf/files.go) | Yes | Yes | Hub-side tunnel identity that older builds or the Manager file migration may still read. |
| `handles.key` | [Manager migration](../../server/internal/managerconf/files.go) | Yes | Yes | Legacy knowledge-base identity key that can be copied into the built-in Manager. |
| `devices.json` | [Hub migration](../../server/internal/hub/legacy.go) | Yes | Yes | Device registrations that a Hub may still import into Postgres. |
| `phone_tools.json` | [Hub migration](../../server/internal/hub/legacy.go) | Yes | Yes | Phone tool declarations that a Hub may still import into Postgres. |
| `mail_accounts.json` | [Manager mail store](../../server/internal/extmgr/mailhost/store.go) | Yes | Yes | Legacy mail credentials that a Manager may still import into Postgres. |
| `managers/` | [Manager](../../server/internal/managerconf/managerconf.go) | Yes | Yes | Local Manager configurations, ownership, upgrade state, and keys paired with their database dumps. |
| `assistant/` | [Manager and Node](../../server/internal/identity/paths.go) | Yes | Yes | The built-in Assistant's instructions, skills, and workspace state prepared by the Manager. |
| `assistant-m-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]/` | [Manager and Node](../../server/internal/identity/paths.go) | Yes | Yes | Assistant workspace for another Manager on this computer. |
| `tracks/` | [Manager and Node](../../server/internal/node/assistant/space.go) | Yes | Yes | Assistant track instructions, history, and files referenced by the Manager. |
| `tracks-m-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]/` | [Manager and Node](../../server/internal/node/assistant/space.go) | Yes | Yes | Track workspaces for another Manager on this computer. |
| `assistant-settings.json` | [Node Assistant integration](../../server/internal/node/generated.go) | Yes | Yes | Assistant hooks and settings that the installed tooling loads. |
| `assistant-hooks/` | [Node Assistant integration](../../server/internal/node/generated.go) | Yes | Yes | Assistant hook plugin used with the saved Assistant configuration. |
| `mcp.json` | [Node Assistant integration](../../server/internal/node/generated.go) | Yes | Yes | MCP launch configuration for Assistant tools and the local runtime. |
| `personas/` | [Hub](../../server/internal/hub/persona.go) | Yes | Yes | Custom Persona appearance packages and assets used by the Hub. |
| `profiles/` | [Node Assistant launchers](../../server/internal/node/assistant_user_setup.go) | Yes | Yes | Assistant launcher profiles, stored settings, and session data used by Manager-selected launches. |
| `extensions/` | [Extension Manager](../../server/internal/extension/registry.go) | Yes | Yes | Installed extensions, their data, and market configuration used by the Manager. |
| `plugins/` | [Extension Manager](../../server/internal/extmgr/extension_compat.go) | Yes | Yes | Former extension location. The Manager may migrate it or keep a compatibility link here. |
| `skills/` | [Assistant skills](../../server/internal/assistantskills/embed.go) | Yes | Yes | User skills loaded into Assistant workspaces and referenced by their links. |
| `plugin-skills/` | [Assistant skills](../../server/internal/assistantskills/plugins.go) | Yes | Yes | Deployed extension skills used by the Assistant at this version. |
| `data/` | [Manager knowledge base](../../server/internal/managerconf/files.go) | Yes | Yes | The default knowledge base, including history, attachments and committed source event receipts referenced by the Manager. |
| `uploads/` | [Node upload service](../../server/internal/node/machineops/local/upload_service.go) | Yes | Yes | Persisted conversation and task files referenced by Hub or Manager state. |

## Exclusions within collected trees

The rules for runtime subpaths are anchored to the runtime home. The knowledge-base rules are relative to each
default or configured knowledge root. Files with similar names elsewhere in user content remain eligible. For
example, a note named `meeting.log` stays in the archive. Socket and FIFO entries are omitted by type.

| Path | Owner or source | Hub-version-coupled | Upgrade backup | Purpose |
| --- | --- | --- | --- | --- |
| `extensions/cache/` | [Extension Manager](../../server/internal/extmgr/extension_market.go) | No | No | Downloaded extension packages can be fetched again. |
| `extensions/run/` | [Extension Manager](../../server/internal/extmgr/extension_sandbox.go) | No | No | Extension sockets and work directories are recreated on launch. |
| `extensions/machine-tools/` | [Extension Manager](../../server/internal/extension/toolinstall.go) | No | No | Links to host-installed tools used by extensions are recreated on launch. |
| `plugins/cache/` | [Extension Manager](../../server/internal/extmgr/extension_market.go) | No | No | Download cache at the former extension location. |
| `plugins/run/` | [Extension Manager](../../server/internal/extmgr/extension_sandbox.go) | No | No | Transient process directories at the former extension location. |
| `plugins/machine-tools/` | [Extension Manager](../../server/internal/extension/toolinstall.go) | No | No | Links to host-installed tools at the former extension location. |
| `health-assets/catalog/` | [Assistant manager](../../server/internal/assistant/main.go) | No | No | Legacy downloaded public exercise demonstrations survive in place. |
| `managers/*/health-assets/catalog/` | [Assistant manager](../../server/internal/assistant/main.go) | No | No | Legacy downloaded public exercise demonstrations for a local Manager survive in place. |
| `managers/*/cache/` | [Manager image and media services](../../server/internal/assistant/main.go) | No | No | Derived images and other rebuildable Manager caches. |
| `managers/*/manager.log*` | [Manager service](../../server/internal/manager/service.go) | No | No | Local Manager service logs are operational diagnostics. |
| `managers/*/bin/` | [Manager resident Node service](../../server/internal/manager/node_service.go) | No | No | Programs under a local Manager's directory: node/ holds its resident Node's own copy, and the Manager's own is beside it where it is updated on its own. |
| `managers/*/node-attach.*` | [Resident Node](../../server/internal/node/attach.go) | No | No | Attach socket, locks, and log files of a local Manager's resident Node. |
| `managers/*/*.sock` | [Node and local runtimes](../../server/internal/nodeclient/nodeclient.go) | No | No | Local sockets of a local Manager's resident Node. |
| `managers/*/run/` | [Resident Node](../../server/internal/node/attach.go) | No | No | Live process coordination of a local Manager's resident Node. Includes the sealed handover fallback `handover/unsaved-*` and the reader installation marker `handover/installing`. Restoring either from backup could replay a stale generation. |
| `managers/*/node-spool.jsonl*` | [Node delivery](../../server/internal/node/hooks/spool.go) | No | No | Delivery queue of a local Manager's resident Node, replayed by that Node. |
| `managers/*/owner-lines.json*` | [Node line report](../../server/internal/node/resident/ownerlines/report.go) | No | No | Queue of Agent session lines a local Manager's Node has for it, and its transcript read positions; replayed by that Node. |
| `managers/*/report-outbox/` | [Worker report transport](../../server/internal/nodeclient/report_queue.go) | No | No | Worker reports a local Manager's Node has not delivered yet; never restored over newer reports. |
| `managers/*/start-requests/` | [Node Agent starts](../../server/internal/node/startreceipt/store.go) | No | No | Agent start reservations and receipts of a local Manager's Node. |
| `managers/*/finished-terminal-tails/` | [Node terminal reclaim](../../server/internal/node/finished_close.go) | No | No | Terminal tails a local Manager's Node saved before reclaiming finished Agent panes. |
| `managers/*/manager.json.tmp-*` | [Manager configuration](../../server/internal/managerconf/object.go) | No | No | An unfinished atomic write of the Manager configuration. |
| `managers/*/.lock` | [Manager configuration](../../server/internal/managerconf/lockdir_windows.go) | No | No | The Manager configuration lock file on Windows. |
| `managers/*/.manager-update.lock` | [Manager updater](../../server/internal/managerupdate/transaction.go) | No | No | Process lock used by the Manager updater. |
| `managers/*/.manager-updates/` | [Manager updater](../../server/internal/managerupdate/transaction.go) | Yes | No | Independent Manager update transactions and their retained preimages. |
| `managers/*/controlled-upgrade/` | [Controlled upgrades](../../server/internal/upgrade/install_state.go) | Yes | No | A standalone Manager's install journal, compatibility diagnostic, and stopped database snapshots with restore manifests. |
| `managers/*/update/development-manager/run.lock` | [Manager supervisor](../../server/internal/managerupdate/development.go) | No | No | Supervisor process lock for the Manager's development worker. |
| `managers/*/update/development-manager/retry.json` | [Manager supervisor](../../server/internal/managerupdate/development.go) | No | No | Temporary retry deadline for the candidate digest, shared by the serving Manager and its supervisor. |
| `managers/*/update/development-manager/worker-*` | [Manager supervisor](../../server/internal/managerupdate/development.go) | No | No | Per-process Manager worker coordination and staging. |
| `managers/*/extensions/cache/` | [Extension Manager](../../server/internal/extmgr/extension_market.go) | No | No | Download cache for a local Manager's extensions. |
| `managers/*/extensions/run/` | [Extension Manager](../../server/internal/extmgr/extension_sandbox.go) | No | No | Local Manager's transient extension process directories. |
| `managers/*/extensions/machine-tools/` | [Extension Manager](../../server/internal/extension/toolinstall.go) | No | No | Links to host-installed tools for a local Manager's extensions. |
| `managers/*/plugins/cache/` | [Extension Manager](../../server/internal/extmgr/extension_market.go) | No | No | Download cache at the local Manager's former extension location. |
| `managers/*/plugins/run/` | [Extension Manager](../../server/internal/extmgr/extension_sandbox.go) | No | No | Runtime files at the local Manager's former extension location. |
| `managers/*/plugins/machine-tools/` | [Extension Manager](../../server/internal/extension/toolinstall.go) | No | No | Links to host-installed tools at the local Manager's former extension location. |
| `uploads/terminal/` | [Node upload service](../../server/internal/node/machineops/local/upload_sweep.go) | No | No | Short-lived terminal paste files are removed by the Node's upload sweep. |
| `docker/*` | [Container installer](../../deploy/docker/personad.sh) | Yes | No | Container setup and upgrade artifacts. Only the declared database password is archived here. |

### Within each knowledge base

| Path | Owner or source | Hub-version-coupled | Upgrade backup | Purpose |
| --- | --- | --- | --- | --- |
| `.search/` | [Knowledge search](../../server/internal/kb/search_index.go) | No | No | Full-text index can be rebuilt from the knowledge files. |
| `.lock` | [Manager knowledge base](../../server/internal/assistant/knowledge/kb_lock_unix.go) | No | No | Process lock for the active knowledge-base writer. |
| `.heavy-disk.lock` | [Knowledge heavy-disk lock](../../server/internal/kb/heavydisk/heavydisk.go) | No | No | Cooperative `flock(2)` lock that heavy knowledge-base disk work shares with host tools such as a backup; never truncated, renamed or removed (`PERSONA_HEAVY_DISK_LOCK` overrides the path). |
| `recordings/*/attachments/audio/` | [Manager meeting transcription](../../server/internal/recordingwire/rules.go) | No | No | Intermediate Hub-transcribed audio is deleted after minutes are written. |
| `outbound_compose.jsonl*` | [Manager outbound composer](../../server/internal/assistant/outboundcomposeadapt/telemetry.go) | No | No | Bounded rotating anonymous telemetry log (`outbound_compose.jsonl` and `.1`, up to 20 MiB each) is transient operational diagnostics. |
| `outbound_doc_writes.jsonl*` | [Manager outbound doc write ledger](../../server/internal/assistant/outboundcomposeadapt/doc_ledger.go) | No | No | Bounded rotating anonymous local doc write ledger (`outbound_doc_writes.jsonl` and `.1`, up to 10 MiB each) is transient operational diagnostics for zero-RPC staleness checks. |

The registered knowledge root (`data/` or the configured `kb_dir`) includes `.source-event-receipts/` in its
version-coupled backup. These Manager-owned commit receipts are needed to reconcile the Postgres event stream after
recovery, so the nested directory is covered by the existing knowledge-root inclusion.

## Runtime paths excluded by default

These paths have their own lifecycle, can be rebuilt, or hold staging or past recovery points. The Node handles
workspaces, mirrors, and runtime packages on the computer that owns them. Operators may encounter reserved or
older deployment paths such as `releases/`, `deps/`, and `hub.json.bak-*` on existing installs.

| Path | Owner or source | Hub-version-coupled | Upgrade backup | Purpose |
| --- | --- | --- | --- | --- |
| `shells/` | Operator and [Hub](../../server/internal/hub/web_shells.go) | No | No | Operator-installed Web Shell bundles. A browser with the `persona_web_shell=local/<id>` cookie reads `shells/<id>/index.html` and its assets. |
| `task-workspaces/` | [Node task execution](../../server/internal/node/taskworkspace/local/task_workspace.go) | No | No | Node-managed worktrees, private Git objects, and task execution state survive a Hub upgrade in place. |
| `task-workspaces/stores/` | [Node work stores](../../server/internal/node/taskworkspace/local/managedworkspace/store.go) | No | No | Node-managed bare Git repositories hold the objects and branches shared by each repository's task worktrees. |
| `artifacts/` | [Hub web publishing](../../server/internal/hub/artifacts/artifacts_store.go) | No | No | Content-addressed static site blobs for published web pages survive Hub upgrades in place. |
| `start-requests/` | [Node Agent starts](../../server/internal/node/startreceipt/store.go) | No | No | Durable Agent start reservations and recent receipts owned by the Node. Hub upgrades and rollbacks leave these in place. |
| `finished-terminal-tails/` | [Node terminal reclaim](../../server/internal/node/finished_close.go) | No | No | Node-local terminal tails saved before reclaiming finished Agent panes. |
| `start-evidence/` | [Node start diagnostics](../../server/internal/node/startevidence_bundle.go) | No | No | Capped local bundles (start script, pane capture, record) kept after a failed Agent start for diagnosis; safe to delete. |
| `repos/` | [Node Git mirrors](../../server/internal/node/taskworkspace/local/repo_mirror.go) | No | No | Git mirrors and the repository locks shared with Node work stores. |
| `runtime-packages/` | Node Agent bridges ([opencode](../../server/internal/node/opencodebridge.go), [Kiro](../../server/internal/node/kirobridge.go)) | No | No | Agent bridge packages installed and managed by the Node. |
| `agy-profiles/` | [Node Antigravity profiles](../../server/internal/node/agy_profiles.go) | No | No | Local profile metadata and per-profile HOME directories. Native OAuth credentials reside in these private homes and stay on the device across Hub upgrades. |
| `agy-usage/` | [Node Antigravity quota reads](../../server/internal/node/agentexec/agy/usagedir/usagedir.go) | No | No | One usage-only `~/.gemini` per Antigravity data directory: links to its sign-in and settings, rebuilt before every quota read, and closed whole as a secret folder. |
| `cache/` | [Hub, Manager, and Node](../../server/internal/identity/paths.go) | No | No | Derived images, media, downloads, package caches, and Hub What's New highlights can be fetched or rebuilt. |
| `logs/` | [Local services](../../server/internal/node/machineops/probe/storage.go) | No | No | Local service diagnostics have their own lifecycle. |
| `.heavy-disk-pressure.json*` | [Manager host pressure sampler](../../server/internal/extension/hostpressure/snapshot.go) | No | No | The live host pressure snapshot (`tier`, `reasons`, `retry_after_ms`, `sampled_at`, `sampled_at_unix`), replaced atomically about once a second while the built-in Manager runs, and its temporary files. Host jobs read it without credentials; an old timestamp means no signal ([extensions.md](../extensions/extensions.md#host-pressure-hostpressure)). `PERSONA_HEAVY_DISK_PRESSURE` moves it (an absolute path) or switches it off (`off`). |
| `run/` | [Hub edge and local services](../../server/internal/hub/hub_edge.go) | No | No | Runtime sockets and live process coordination, including the atomic runner-root record, its temporary staging files and the transient `slot-active`, `slot-offer`, per-publication `slot-offer-*` proofs and `slot-release` process identities. The record preserves a private runner directory across restarts; it is not portable backup state. |
| `update/` | [Hub updater](../../server/internal/update/install.go) | Yes | No | Hub updater staging, journals, earlier development snapshots, and the disposable `update/preflight-cache/` candidate preflight cache. This exclusion also covers the [Web development helper](../../server/internal/update/webdev.py)'s disposable `update/development/repo-cache.git/` and `update/development/repo-cache.lock`. None is needed for rollback. |
| `controlled-upgrade/` | [Controlled upgrades](../../server/internal/upgrade/install_state.go) | Yes | No | The installation's live commit fence and private recovery checklist. These survive rollback in place. |
| `controlled-upgrade/backups/` | [Controlled upgrades](../../server/internal/upgrade/cutover.go) | Yes | No | Three private cutover snapshots with selected database dumps, matching executables, configuration, keys, and the local restore manifest. They survive rollback in place. |
| `backups/` | [Backup and recovery tooling](../../server/internal/operations/recovery/recovery.go) | No | No | Previous backups and database exports have their own retention. |
| `releases/` | [Release tooling](../../scripts/operations/operation_lock.py) | Yes | No | Retained release artifacts and release locks have their own lifecycle. |
| `web.prev/` | [Hub updater](../../server/internal/update/webdev.py) | Yes | No | Previous Web override. Only an active Web target or an explicitly configured source here is collected. |
| `web.old/` | [Deployment script](../../scripts/deploy/deploy.sh) | Yes | No | Previous Web bundle left by the deploy script. |
| `web.new/` | [Deployment script](../../scripts/deploy/deploy.sh) | Yes | No | Incoming Web bundle used as deployment staging. |
| `bin/` | [Installer and updater](../../server/internal/hub/setupservice/setup_service.go) | Yes | No | Installation directory. Selected programs and matching platform packages have dedicated snapshot artifacts. |
| `apps/` | [Client release distribution](../../server/internal/hub/androidapp.go) | No | No | Client release downloads and caches have their own release versions. |
| `deps/` | Installer or operator | No | No | Installed or staged tool dependencies can be provisioned again. |
| `*.log` | [Local services](../../server/internal/node/machineops/probe/storage.go) | No | No | Top-level service logs are operational diagnostics. |
| `*.log.*` | [Local services](../../server/internal/node/machineops/probe/storage.go) | No | No | Rotated copies of top-level service logs. |
| `*.sock` | [Node and local runtimes](../../server/internal/nodeclient/nodeclient.go) | No | No | Top-level Unix sockets and their filesystem placeholders. |
| `runtime.pipe` | [Windows Node](../../server/internal/node/runtimeendpoint_windows.go), read by the Runtime SDK | No | No | User-only discovery record for the running node's random pipe; recreated on startup, not restored during rollback. |
| `runtime.pipe.tmp-*` | [Windows Node](../../server/internal/node/runtimeendpoint_windows.go) | No | No | Empty or user-only temporary records for atomic endpoint publication. |
| `*.lock` | [Local services](../../server/cmd/persona-link/nodeswitch.go) | No | No | Top-level process locks belong to the running installation. |
| `*.run` | [Local services](../../server/internal/link/local.go) | No | No | Top-level running-service markers are local process state. |
| `node-attach.*` | [Resident Node](../../server/internal/node/attach.go) | No | No | Resident Node's attach socket, locks, and log files. |
| `link.*` | [Local services](../../server/internal/link/local.go) | No | No | Persona Link's separate pairing, routing, status, log, and lock files. |
| `link-service.*` | [Persona Link](../../server/cmd/persona-link/supervise_windows.go) | No | No | Persona Link Windows supervisor log and lock files. |
| `link-tls/` | [Persona Link](../../server/internal/link/tlsid.go) | No | No | Persona Link's passive connection identity is owned by that installation. |
| `persona-link-task.xml` | [Persona Link](../../server/cmd/persona-link/winservice.go) | No | No | Persona Link's Windows service registration. |
| `migration-backup/` | [Persona Link migration](../../apple/PersonaLink/App/Sources/PersonaLink/LegacyMigration.swift) | No | No | Local backups of legacy macOS LaunchAgents and helper binaries created during SMAppService migration. |
| `node-switch.*` | [Persona Link Node switch](../../server/cmd/persona-link/nodeswitch.go) | No | No | Local Node service switch lock and retained service preimage. |
| `machine-uid` | [Node](../../server/internal/node/machineops/local/identity.go) | No | No | Stable machine identity that belongs to the Node. |
| `node-signing.json` | [Node signing](../../server/internal/update/macsign.go) | No | No | Local Node signing preferences belong to that computer. |
| `cwd-todos.json` | [To-do CLI](../../server/internal/todocli/bindings.go) | No | No | Local directory bindings (0600). Hub and Manager upgrades leave them in place. |
| `report-outbox/` | [Worker report transport](../../server/internal/nodeclient/report_queue.go) | No | No | Node-local worker reports, including accepted read-only reports, retry after reconnect. Permanently refused files stay in the private `dead-letter/` subdirectory and are excluded from replay. |
| `node-spool.jsonl*` | [Node delivery](../../server/internal/node/hooks/spool.go) | No | No | Resident Node delivery queue is replayed by that Node. |
| `owner-lines.json*` | [Node line report](../../server/internal/node/resident/ownerlines/report.go) | No | No | Node queue of Agent session lines for its Manager and its transcript read positions; replayed by that Node. |
| `hub-capabilities.json` | [Older node MCP configuration](../../server/internal/node/generated.go) | No | No | Older nodes cached the naming capability here. Current nodes leave the file untouched and always generate the Persona registration. |
| `node-plugins/` | [Node extension host](../../server/internal/node/localext/program/host.go) | No | No | Node-side extension programs and local data belong to the computer. |
| `health/` | [Manager and Node](../../server/internal/identity/paths.go) | No | No | Private health workspace on the Node is outside Hub upgrade recovery. |
| `health-m-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]/` | [Manager and Node](../../server/internal/identity/paths.go) | No | No | Another Manager's private health workspace on the Node. |
| `usage/` | [Node usage](../../server/internal/node/agentexec/usagequota/orchestrator/windows.go) and local collectors | No | No | The Node keeps its usage cache in `usage/windows.json`. Collectors can publish [local usage snapshots](../server/usage-windows.md#local-usage-snapshots) in `usage/sources/`. These files belong to the computer and stay in place during Hub upgrades and rollbacks. |
| `assistant-bin/` | [Node Assistant launcher](../../server/internal/node/clicall.go) | No | No | Generated Node launcher shims for the Assistant. |
| `assistant-bins/` | [Node Assistant launcher](../../server/internal/node/clicall.go) | No | No | Generated per-launcher variants of Assistant shims. |
| `launcher-settings/` | [Node launchers](../../server/internal/node/launcher_settings.go) | No | No | Merged launcher settings are regenerated on launch by the Node. |
| `model-settings.key` | [Node launchers](../../server/internal/node/launcher_settings.go) | No | No | Node-local signing key for generated launcher settings. |
| `agent-plugin/` | [Node Agent integration](../../server/internal/node/agentplugin.go) | No | No | Generated Agent skill and hook package belongs to the Node: versioned plugin directories built from the built-in skills and the extension skills for Agents kept in `agent-plugin/extension-skills` (a round's files wait in `agent-plugin/extension-skills.incoming` until it finishes), which the manager sends again when the computer connects. |
| `agent-rules.md` | [Node Agent dispatch](../../server/internal/node/agent_dispatch_guard.go) | No | No | Optional instructions for Agent dispatch are configured on the Node. |
| `agent-mcp-policy.json` | [Node Agent MCP exposure](../../server/internal/node/mcpcatalog/agent_policy.go) | No | No | Optional node-local launcher and workspace rules for third-party MCP exposure on new Agent sessions. It is read on the Node and stays there during Hub upgrades and rollbacks. |
| `mcp-allow-*.json` | [Node Agent MCP exposure](../../server/internal/node/mcpcatalog/claude_exposure.go) | No | No | Generated `0600` configs with only the explicitly allowed third-party MCP definitions. They are content-addressed, may contain copied server environment values, and are rebuilt from the CLI registrations; they are never included in a backup payload. |
| `agent-sandbox.on` | [Node Agent sandbox](../../server/internal/node/agentsandbox.go) | No | No | Local Agent sandbox opt-in belongs to the computer. |
| `agent-sandbox-status.json` | [Node Agent sandbox](../../server/internal/node/agentsandbox.go) | No | No | Node-local Agent sandbox status for running sessions. |
| `agent-dirs-blocked.json` | [Node Agent visibility](../../server/internal/node/agentdirs.go) | No | No | Local policy for which Agent directories the Node exposes. |
| `fold-grants.json` | [Node folded tool grants](../../server/internal/node/nodekit/fold_grants.go) | No | No | Node-local per-session grant cache (`0600`) for non-sensitive folded MCP tool calls; expires after 7 days, never copied across devices, and safe to delete. |
| `herdr-sessions-blocked.json` | [Node terminal integration](../../server/internal/node/herdrsessions.go) | No | No | Local policy for which terminal sessions the Node exposes. |
| `net-expose.json` | [Node tunnels between computers](../../server/internal/node/netdiag/net_expose.go) | No | No | Local policy for which loopback ports the user's other computers may reach through a tunnel. |
| `claude-code-plugin/` | [Persona Link Claude integration](../../server/internal/node/claudeplugin.go) | No | No | Persona Link's local Claude Code marketplace and installation. |
| `claude-plugin.*` | [Persona Link Claude integration](../../server/internal/node/claudeplugin.go) | No | No | Persona Link's local plugin settings and install lock. |
| `claude-hooks/` | [Node Assistant integration](../../server/internal/node/generated.go) | No | No | Node-generated Claude Code hooks for Agents. |
| `claude-settings.json` | [Node Assistant integration](../../server/internal/node/generated.go) | No | No | Node-generated Claude Code fallback settings for Agents. |
| `claude-live-replies/` | [Node Claude integration](../../server/internal/node/hooksplugin.go) | No | No | Generated integration for displaying live replies in Agent terminals. |
| `op-guard/` | [Node 1Password CLI guard](../../server/internal/node/secgate/op_guard.go) | No | No | Node-generated 1Password CLI guard for Agent sessions and the owner's per-machine choice the hub sends again. |
| `codex-app-history/` | [Node Codex integration](../../server/internal/node/codex_apphistory_shim.go) | No | No | Node-local projection of Codex App transcripts. |
| `codex-start-*/` | [Node Codex launcher](../../server/internal/node/codex_start.go) | No | No | Node-local launch handoff for a pending Codex start. |
| `ccd-session-presets.json` | [Node Claude Desktop integration](../../server/internal/node/agentexec/claude/desktop/claude_desktop_envs.go) | No | No | Optional Node-local Claude Desktop launch presets. |
| `desktop-seen.json` | [Node Claude Desktop integration](../../server/internal/node/agentexec/claude/desktop/seen.go) | No | No | Node-local read state for desktop Agent sessions. |
| `sessions.json` | [Node session ledger](../../server/internal/node/node.go) | No | No | Old Node session ledger migrated by the Node. |
| `sessions.json.migrated` | [Node session ledger](../../server/internal/node/node.go) | No | No | Retained preimage of the old Node session ledger. |
| `task-instructions/` | [Node task execution](../../server/internal/node/task_instructions.go) | No | No | Node-local instructions materialized for an Agent task. |
| `scratch/` | [Node workspaces](../../server/internal/node/taskworkspace/local/managed_workspace.go) | No | No | Node-managed scratch workspaces have their own lifecycle. |
| `space-work/` | [Node Space task workspaces](../../server/internal/node/workspace_space.go) | No | No | Node-managed Space task execution directories, sibling to `tracks/`, with their own ownership receipts and lifecycle. |
| `worktrees/` | [Node and terminal engines](../../server/internal/node/machineops/probe/storage.go) | No | No | Git worktrees stored under the runtime by a terminal or Node setup. |
| `guest-meeting/` | [Node meeting guests](../../server/internal/node/assistant/guest/prepare.go) | No | No | Node-local work directories for short-lived meeting guests. |
| `memory-merge/` | [Node memory merge](../../server/internal/node/assistant/memory/merge.go) | No | No | Node-local recovery files from Assistant memory merge runs. |
| `memory-dream/` | [Node memory organization](../../server/internal/node/localext/dream_change.go) | No | No | Node-local receipts and recovery copies for Assistant memory organization. |
| `agy-proxy` | [Node Antigravity bridge](../../server/internal/node/agybridge.go) | No | No | Node-local Antigravity bridge endpoint information. |
| `agy-hooks.off` | [Node Antigravity hooks](../../server/internal/node/agyhooks.go) | No | No | Local preference to leave Antigravity hooks uninstalled. |
| `cursor-hooks.off` | [Node Cursor CLI hooks](../../server/internal/node/agentexec/cursor/cursorhooks.go) | No | No | Local preference to leave Cursor CLI hooks uninstalled. |
| `cursor-usage.off` | Operator and [Node Cursor CLI usage probe](../../server/internal/node/agentexec/cursor/usage_probe.go) | No | No | Local preference to skip Cursor CLI quota probes. |
| `traex/` | [Node TraeX runtime](../../server/internal/node/traex_shim.go) | No | No | Files owned by the Node's local TraeX runtime. |
| `attachments/mail/` | [Node mail tools](../../server/internal/node/mailattachment.go) | No | No | Mail attachments downloaded on the Node can be fetched again. |
| `browser-downloads/` | [Node browser tool](../../server/internal/modules/computer-use/nodebrowser/browser.go) | No | No | Files downloaded by the browser tool live on the Node. |
| `lark-read/` | [Manager Lark integration](../../server/internal/modules/lark/read.go) | No | No | Files exported locally for Lark reads can be fetched again. |
| `iphone/` | [Node phone bridge](../../server/internal/modules/phone-extra/iphone/manager.go) | No | No | Phone bridge pairings are owned by the computer running the bridge. |
| `phone-screen.json` | [Node phone tool](../../server/internal/modules/screen-share/nodescreen/phonescreen.go) | No | No | Node-local phone screen settings belong to that computer. |
| `daemons.json` | [Node runtime host](../../server/internal/node/daemons.go) | No | No | Node-side runtime daemon configuration has its own lifecycle. |
| `t3code-waiting.json` | [Node T3 Code bridge](../../server/internal/node/agentexec/t3code/t3codebridge_waiting.go) | No | No | Which T3 Code thread each started waiting session goes on in belongs to that computer's bridge. |
| `managed-agents.json` | [Managed Agents runtime](../../integrations/managed-agents/lib/config.js) | No | No | The Managed Agents runtime reads its own configuration on the Node. |
| `kiro-runtime/` | [Kiro CLI runtime](../../integrations/kiro/lib/identity.js) | No | No | The Kiro companion's Persona-to-Kiro session ID map belongs to that computer, beside Kiro's own session store. |
| `tailcat.json` | [Node tunnel](../../server/internal/tunnel/tunnel.go) | No | No | Node-side tunnel identity belongs to its computer. |
| `relay.json` | [Push relay](../../server/internal/relay/relay.go) | No | No | Configuration for the separately run push relay. |
| `relay.secret` | [Push relay](../../server/internal/relay/relay.go) | No | No | Push-relay secret belongs to the separately run relay. |
| `relay-tunnel.token` | [Push relay operator](../../docs/operations/push-relay.md) | No | No | Operator-provisioned credential for the separate relay tunnel. |
| `meeting-tapes/` | [Developer replay fixtures](../../docs/operations/developing-persona.md) | No | No | Local meeting recordings for developer replay have their own lifecycle. |
| `hub.json.bak-*` | Operator or older Hub | Yes | No | Past Hub configuration copies are preserved independently. |
| `hub.json.tmp-*` | [Hub](../../server/internal/hub/config.go) | No | No | An unfinished atomic write of the Hub configuration. |
| `hub.json.new` | [Container installer](../../deploy/docker/entrypoint.sh) | No | No | Container installer staging for the first Hub configuration. |
| `hub.json.machines-kept-*` | [Hub machine ownership](../../server/internal/hub/machines_kept.go) | Yes | No | Past roster edits already have their own preimages. |
| `devices.json.migrated` | [Hub migration](../../server/internal/hub/legacy.go) | Yes | No | Preimage of device registrations already imported into Postgres. |
| `phone_tools.json.migrated` | [Hub migration](../../server/internal/hub/legacy.go) | Yes | No | Preimage of phone tools already imported into Postgres. |
| `mail_accounts.json.migrated` | [Manager mail store](../../server/internal/extmgr/mailhost/store.go) | Yes | No | Preimage of mail credentials already imported into Postgres. |
| `.persona-backup-previous-*/` | [Whole-install restore](../../server/internal/operations/backup/files.go) | Yes | No | Preimages left by a separate whole-install restore. |
| `.persona-backup-stage-*/` | [Whole-install backup](../../server/internal/operations/backup/operator.go) | No | No | Private staging trees for the separate whole-install backup. |
| `.persona-backup-publish-*` | [Whole-install backup](../../server/internal/operations/backup/bundle.go) | No | No | Temporary tar file for publishing a whole-install backup. |
| `.node-packages.*/` | [Deployment script](../../scripts/deploy/deploy.sh) | Yes | No | Deployment staging for publishing platform Node packages. |
| `deployed-commits.txt` | [Deployment script](../../scripts/deploy/deploy.sh) | No | No | Historical deployment log is separate from the installed program identity. |

### Runner socket directories

The standard `run/runners/` directory is used while the longest socket name fits. Otherwise `run/runner-root` records the selected private mirror, or a random 0700 `/tmp/pr-*` directory on Unix when no mirror fits. Readers reuse the record across environment changes only after checking the directory type, owner, permissions and socket length. Windows checks the owner and protected DACL and keeps the readable length error when no mirror fits.

The `run/` directory lock serializes selection across processes; `.runner-root.tmp-*` staging files are published by atomic rename. Windows uses `run/.lock` for the lock. These files are covered by the excluded `run/` registry entry. A missing or invalid directory is replaced on the next resolution. System temporary-directory cleanup can remove a live runner's names, preventing adoption; the next start then uses a new directory rather than recovering that runner.

## Configured sources and other snapshot artifacts

| Source or artifact | Owner | Hub-version-coupled | Upgrade backup | Scope |
| --- | --- | --- | --- | --- |
| Manager `kb_dir` | Local Manager | Yes | Yes | The configured directory, including an external directory, with the same exclusions as `data/`. |
| `extra_roots` | Operator | Per root | When configured | Explicit file scope. A root inside the runtime contributes only that selected tree. The runtime policy still applies if a configured root contains the runtime home. |
| `database-*.dump` | Hub and local Managers | Yes | Yes | Custom-format dumps of effective Postgres databases, plus configured `extra_databases`. Data in the Postgres volume is captured through the database dump. |
| `program-*.gz` and `node-*.gz` | Hub updater | Yes | Yes | Installed Hub and Manager programs and matching platform Node packages. The updater saves these separately from the file archive. |
| `files.tar.gz` | Hub updater | Yes | Yes | Selected runtime and operator-configured files, with a mapping from archive roots to original paths in `manifest.json`. |

A `web/` link into `web.prev/` brings in only the active target subtree. An explicitly configured source within
`web.prev/` can also be collected. The stored link must point to a file or directory in the same archive root.
The selected snapshot store is always pruned, even under a collected directory. The updater refuses a store
that would swallow the runtime home, a knowledge root, or a configured extra root.

Each new manifest records `backup_policy_version` and the declared path patterns in `backup_scope`. The artifact
inventory and checksums describe what the snapshot actually captured. The current helper also verifies, lists,
and prepares snapshots created before these fields were added. Use the updated helper for offline recovery of a
new-policy snapshot. The older helper requires the earlier manifest schema.

See [Web Development updates](hub-update.md#web-development-updates) for writer coordination, retention, and
offline recovery. The [separate whole-install backup](../server/server.md#whole-install-backup-personad-backup) has its own
bundle format and selection rules.

## Adding a New Runtime Path

Every PR that introduces a file or directory under `~/.persona/` must:

1. Identify the writer and the reader. Decide whether a Hub or Manager version can change its meaning, format, or location.
2. Decide whether upgrade rollback needs the path. Preserve version-coupled data needed for recovery. Exclude
   independently managed state, rebuildable output, process files, and earlier archives.
3. Register the exact path or a bounded pattern in `RUNTIME_PATH_SPECS` in
   `server/internal/update/webdev.py`, including its stable purpose key. Add the matching row to this page.
   Undeclared paths are excluded by default. Review nested exclusions when adding a subtree.
4. Version a change to the backup scope and add a collection or exclusion case to the upgrade-backup tests.
   Keep existing snapshots recoverable without applying the new file selection policy to them.
5. Classify the purpose key in `CLASSIFICATION` in `scripts/operations/persona_backup.py`: kept by the scheduled
   backup, or skipped with a reason ([hub-backup.md](hub-backup.md)). Its test fails until you do.
