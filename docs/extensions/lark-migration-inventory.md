# Lark migration inventory

This is the review checklist for maintainers moving Feishu / Lark under [#31852](https://github.com/nwverse/persona/issues/31852).
A-L01 records the current implementation. It starts no service and grants no permission. Keep one Lark product identity
and one active implementation for each operation below. A step names the PR accountable for the state or protocol.

## How to transfer ownership

- In Wave 3A, capture old inputs and outputs, extract the specified logic, switch its existing caller and remove the duplicate.
  Two callers may share a pure function. Only the current runtime may poll, refresh, advance a cursor, send or settle.
- In Wave 3B, fence new work, drain the old owner and confirm it stopped before enabling its successor for that key.
  Resume from the saved binding, checkpoint, message ID or receipt. Apply the same rule on rollback. Reconcile an uncertain
  send before retrying. Disabling the module withdraws routes and workers while retaining data.
- File ownership below names the first responsible change in a mixed file. Entry ownership names the behavior behind
  a call, even when a shared facade delegates to it. The host keeps its access checks and retains custody of storage and secrets.
  The single-owner rules are acceptance criteria for migration. The test checks source coverage and registration
  multiplicity. Runtime exclusion still needs cutover and recovery tests.

## File owners

Paths are relative to `server/internal/modules/lark`. The prefixes `all/` and `extmgr/` refer to
`server/internal/modules/all` and `server/internal/extmgr`. The prefix `extensions/lark/` refers to
`server/extensions/lark`. Each production file occurs once in this table or under
[Files around the module](#files-around-the-module).

| Step | State domain | Files | Responsibility and handoff |
| --- | --- | --- | --- |
| A-L02 | Command classification | larkgate/gate.go | Adapt the classifier to the node port. Keep shortcut policy and access decisions on the host. |
| A-L02 | Command classification | extensions/lark/larkgate/gate.go, extensions/lark/larkgate/family.go, extensions/lark/larkgate/rules.go, extensions/lark/larkgate/outbound.go | Classify routes, risk, actor hints, families and outbound actions. Render confirmation cards. |
| A-L03 | CLI execution | larkcli/runner.go, larkcli/cliwire.go, larkcli/status_cache.go, larkcli/image.go, larkcli/chat_exchange.go | Bind the executable, arguments and resolved profile on the host. Adapt the result to the host contract. |
| A-L03 | CLI execution | extensions/lark/larkcli/runner.go, extensions/lark/larkcli/proc_unix.go, extensions/lark/larkcli/proc_windows.go | Bound each host-selected invocation and clean up its process group on timeout or cancellation. |
| A-L03 | CLI execution | extensions/lark/larkcli/cliwire.go, extensions/lark/larkcli/chat_probe.go, extensions/lark/larkcli/status_cache.go, extensions/lark/larkcli/image.go | Decode output, classify chat/invite/delete/lookup responses, isolate cached reads by profile and remove private downloads on every outcome. |
| A-L03 | CLI execution | extensions/lark/larkcli/wake.go | Hold new lark-cli starts through the quiet window after a detected sleep and move a running command's deadline past the sleep. |
| A-L04 | Identity and login | larkauth/larkauth.go, larkauth/configure.go, larkauth/device.go, larkauth/token.go, larkcli/auth.go, larkcli/scopes.go | Adapt the existing grant holder, bot client, token provider and CLI contract to the shared protocol. |
| A-L04 | Identity and login | extensions/lark/larkauth/internal/wire/oauth.go, extensions/lark/larkauth/internal/wire/cli.go | Share protocol values and closed enums with the current owner. |
| A-L04 | Identity and login | extensions/lark/larkauth/larkauth.go, extensions/lark/larkauth/configure.go, extensions/lark/larkauth/device.go, extensions/lark/larkauth/token.go, extensions/lark/larkauth/app.go, extensions/lark/larkauth/error.go, extensions/lark/larkauth/persist.go, extensions/lark/larkauth/cli.go | Build OAuth requests, interpret redirects and device polls, exchange and refresh once per call, protect rotated refresh persistence, format redacted error codes, and decode CLI identity and expiry. |
| A-L04 | Identity and login | extensions/lark/tokens.go | Hold the app secret and trade tokens when the host asks. Keep access tokens only, by account. Never start a refresh or keep a refresh token. |
| A-L04 | Identity and login | extensions/lark/larktest/larktest.go | Run the extension for the tests of its callers. |
| A-L04 | Identity and login | extmgr/larkcli_profile.go | Profile choice, recovery and connector replacement. Extract identity logic only. The manager cancels pending login and preserves enabled and feed settings. |
| A-L05 | Connector formats | connector/larkcli/applink.go, connector/larkcli/clizone.go, connector/larkcli/threads.go, connector/larkcli/options.go | Supply the CLI zone and adapt messages and settings. Reads, visibility and option writes stay with the active connector. |
| A-L05 | Connector formats | larkcli/outbound_card.go | Pass the approved identity and message to the encoder. The runner sends once. |
| A-L05 | Connector formats | extensions/lark/formats/applink.go, extensions/lark/formats/clizone.go, extensions/lark/formats/threads.go, extensions/lark/formats/options.go, extensions/lark/formats/outbound_card.go, extensions/lark/formats/card_extract.go, extensions/lark/formats/merge_forward.go, extensions/lark/formats/context_messages.go | Preserve source links, wall times, conversation keys, options, outbound bytes, card text and merge-forward trees. |
| A-L05 | Connector formats | extensions/lark/formats/topic_anchors.go | Manage bounded topic anchor fallbacks, unusable-anchor error classification, bounded time-map pruning and idempotency keys. |
| A-L05 | Connector formats | extensions/lark/formats/audit_redact.go | Parse Feishu content-audit sensitive categories and redact display text in interactive card copies before retry. |
| A-L06 | Bot codecs | feishubot/frame.go, feishubot/botcard.go, feishubot/cardkit.go, feishubot/image.go | Adapt the bot codecs. The client still validates images, authenticates, writes and retries. |
| A-L06 | Bot codecs | extensions/lark/botcodec/frame.go, extensions/lark/botcodec/botcard.go, extensions/lark/botcodec/cardkit.go, extensions/lark/botcodec/image.go, extensions/lark/botcodec/quota_pause.go, extensions/lark/botcodec/retry_wait.go, extensions/lark/botcodec/internal/wire/types.go | Encode and decode frames, format card references and writes with stable sequence keys, build image forms, gate monthly quota backoff and write pacing, and parse retry waits and wire fields. |
| A-L07 | Sync algorithms | extensions/lark/syncread/limiter.go, extensions/lark/syncread/linked_queue.go, extensions/lark/syncread/markdown.go, extensions/lark/syncread/urls.go, extensions/lark/syncread/names_progress.go | Adapt sync inputs and keep waits, fetching, run control and persisted cursors with the active binding. |
| A-L07 | Sync algorithms | extensions/lark/syncalgo/internal/wire/links.go, extensions/lark/syncalgo/internal/wire/names.go | Define the queue, candidate and progress formats shared with the active run. |
| A-L07 | Sync algorithms | extensions/lark/syncalgo/limiter.go, extensions/lark/syncalgo/linked_queue.go, extensions/lark/syncalgo/markdown.go, extensions/lark/syncalgo/urls.go, extensions/lark/syncalgo/names_progress.go, extensions/lark/syncalgo/scopes.go | Calculate quotas, order and compact links, render documents, identify links and messages, encode progress, and name the scopes each tier needs. |
| B-L01 | Inbox visibility | connector/larkcli/larkcli.go, connector/larkcli/inbox.go, connector/larkcli/inbox_addressed.go, connector/larkcli/inbox_replay.go | One active source per account. Preserve seen IDs, topics, sender checks and self-echo suppression. Explicit replay leaves live progress intact. |
| B-L01 | Inbox visibility | connector/larkcli/reply_visibility.go, connector/larkcli/recall.go, connector/larkcli/images.go, connector/larkcli/release.go | Apply managed exclusions to reads, recheck media and recall identity, deduplicate trusted release cards. |
| B-L01 | Inbox visibility | connector/larkcli/inbox_oncall.go | Extract structured oncall signals from bot cards, gate them on explicit trusted senders and chats, and emit prefill candidates for untrusted cards. |
| B-L01 | Inbox visibility | extmgr/lark_avatar_pages.go, extmgr/lark_avatars.go, extmgr/lark_image.go | One account-scoped gateway projection for avatars and fallback image reads. Never mix accounts or shadow the connector's tool. |
| B-L02 | Addressed delivery | connector/larkcli/outbound.go, connector/larkcli/outbound_mentions.go | Preserve the approved identity, target, mentions, rendered preview, send key and settlement. |
| B-L02 | Addressed delivery | connector/larkcli/doc_comments.go, connector/larkcli/owner_promise.go, connector/larkcli/park_reply.go, connector/larkcli/topic_followup.go, extmgr/lark_reply.go | Keep document watches, comment revisions, selected-group promises and bounded reply and topic observations tied to their source. |
| B-L03 | Incremental sync | extensions/lark/syncread/syncread.go, extensions/lark/syncread/types.go, extensions/lark/syncread/im.go, extensions/lark/syncread/client.go, extensions/lark/syncread/run.go, extensions/lark/internal/wire/types.go, extensions/lark/internal/wire/run.go, extensions/lark/internal/wire/state.go, extensions/lark/internal/wire/account.go, extensions/lark/internal/wire/saved.go, extensions/lark/internal/wire/values.go | The one reader of a binding, for the built-in sync and the extension. It returns what is new and never writes. |
| B-L03 | Incremental sync | extensions/lark/syncrun/syncrun.go, extensions/lark/syncrun/payload.go, extensions/lark/syncrun/names.go, extensions/lark/syncrun/links.go, extensions/lark/syncrun/log.go, extensions/lark/syncrun/plan.go | One run of a binding, for the built-in sync and the extension: read, repair names and links, commit once, then the health it leaves and when the next is due. Storage and tokens are the caller's. |
| B-L03 | Incremental sync | extensions/lark/syncjob/syncjob.go | The extension's scheduler, its connector for the knowledge base and the push of documents. It reads only accounts the host set up. |
| B-L03 | Incremental sync | extensions/lark/syncstore/syncstoretest/syncstoretest.go | The host's record storage in memory, for tests. |
| B-L03 | Incremental sync | larksync/service_switch.go | Hand the sync over and take it back: refuse, copy, compare, save the owner, and watch beside the extension. Delete it with the built-in. |
| B-L03 | Incremental sync | db/lark_sync_switch.go | Read and replace the tables whole, in the transaction that changes the owner. |
| B-L03 | Incremental sync | extensions/lark/syncstore/syncstore.go, extensions/lark/syncstore/accounts.go, extensions/lark/syncstore/copy.go | The extension's cursors, index, outbox, accounts and run states in the host's structured records. A run is stored whole or not at all, whatever its size. |
| B-L03 | Incremental sync | larksync/reader.go, larksync/service_run.go | Give a run the hub's tables, token and error kinds. One run per account and bot binding across manual, scheduled and IM work. Preserve refresh lock, health and schedule. |
| B-L03 | Incremental sync | extensions/lark/syncread/syncreadtest/syncreadtest.go | The made-up platform the tests of both sides read from. |
| B-L04 | Content and search | extensions/lark/syncread/sites.go | Use SiteConfig from extension settings or the built-in environment to restrict reads to each binding's document hosts. |
| B-L04 | Content and search | extensions/lark/syncread/drive.go, extensions/lark/syncread/content.go, extensions/lark/syncread/search_docs.go, extensions/lark/syncread/search_messages.go, extensions/lark/syncread/members.go | Drive, Wiki, document, minutes and message search windows, linked content and member names follow the binding's current scope. |
| B-L04 | Content and search | extmgr/lark_docs.go | Preserve the read-only document route, selected CLI profile, links and response projection. |
| B-L05 | Sync bindings | larksync/service.go, larksync/service_store.go, larksync/service_auth.go, larksync/service_connector.go, larksync/service_register.go, larksync/service_routes.go, extmgr/larksync_host.go | One service per manager owns settings, registration, sealed pending grants, routes, index and archive publication. Drain before reusing checkpoints. Start nothing while the extension has the sync. |
| B-L06 | Bot transport | feishubot/api.go, feishubot/conn.go, feishubot/configure.go, feishubot/register.go, feishubot/user_access.go, feishubot/document_comment.go, feishubot/group_messages.go | One current connection per chat bot. Preserve app identity, grant source, event checks, multipart assembly and callback acknowledgements. |
| B-L06 | Bot transport | extmgr/lark_events.go | Publish committed sync metadata once through the subscribed and permitted event path. This file does not consume bot frames. |
| B-L06 | Bot transport | extensions/lark/bot/connection.go, extensions/lark/bot/events.go, extensions/lark/bot/policy.go, extensions/lark/bot/service.go | Candidate extension long connection, event and identity verification, and host receive handoff. It has no program entry until the bot owner handoff. |
| B-L06 | Bot transport | extensions/lark/bot/send.go, extensions/lark/bot/receipts.go, extensions/lark/bot/media.go, extensions/lark/bot/buttons.go, extensions/lark/bot/messages.go | Candidate extension send/edit, per-segment send receipts, media upload, button rendering and local toasts; still unregistered until the owner handoff. |
| B-L07 | Interaction receipts | ask_cards.go, asks.go, card_actions.go, answer.go, message.go, text_answer.go | Claim a message or interaction once, keep old card IDs answerable, reconcile reconnects and reject stale presses. |
| B-L07 | Interaction receipts | read.go, read_held.go, screen_card.go, second_opinion_card.go | Preserve private review of held group answers, screen rendering and one in-flight review per target. |
| B-L08 | Meeting sessions | meetingbot/service.go, meetingbot/session.go, meetingbot/voice.go, meetingbot/captions_ask.go, meetingbot/owner_identity.go, extmgr/larkmeeting_host.go | Reserve a single session per invite and meeting. Check consent, resume the existing capture, stop audio on exit and keep one voice session and caption responder. |
| B-L08 | Meeting sessions | meetingbot/meeting_join.go, feishubot/meeting_join.go, meetingbot/meeting_provider.go | Join only the meeting the owner picked. Share the invite path's session reservation, retain one wait per meeting number and resume with the same recording ID. Serve the meetings layer as its Feishu provider through the same joins and waits. |
| B-L09 | Meeting records | meetingbot/artifacts.go, meetingbot/doc.go, meetingbot/id.go, meetingbot/time_align.go, meetingbot/audio_ext.go | Keep deterministic recording IDs, aligned audio and captions, and deduplicated material references. The live session alone opens the feed. |
| B-L09 | Meeting records | meetingbot/card.go, feishubot/meeting_material.go, larksync/meeting_grant.go | Update one live-to-final card per recording and suppress the generic minutes push. Scope material access and share the primary binding's refresh lock. |
| B-L10 | Thread bindings | route.go, thread.go, thread_open.go, thread_posts.go, elsewhere.go | Preserve chat, topic, source message, session and task bindings. Route each topic line through its existing delivery key. |
| B-L10 | Thread bindings | handoff.go, guest.go, guest_cot.go | Keep one reply authority per handoff or guest turn. Preserve owner decisions, tool scopes and timeouts. |
| B-L11 | Workbench projections | board.go, layer_board.go, workbench.go, workbench_pin.go, companions.go | One board refresh and pinned workbench per layer. Use the host's task and supervision projections. Stop workbench updates when disabled. |
| B-L11 | Workbench projections | agent_digest.go, task_digest.go, agent_block_coalesce.go, nudge.go, nudge_permission.go | Coalesce agent and task notices by session or task, edit repeated blocks in place and retain nudge keys. |
| B-L12a | Chat dispatch | layer.go, chat.go, chat_state.go, commands.go, menu.go, models.go, model_cmd.go, forward_note.go, stop.go | One chat book and ordered input queue per layer. Preserve pairing, current target, menu claims, forwarded notes and stop ownership. Ask Assistant for the selected conversation’s catalog and switch result. Keep first-turn choices out of stored targets. |
| B-L12b | Turn streaming | core.go, progress.go, stream.go, turn.go, answer_images.go, cot.go, cot_worker.go, timings.go, feishubot/cot.go | One writer per run and agent message. Keep the selected worker or synchronous cursor through fold, recall, restart and final answer. Drain workers before replacement. |
| B-L12c | Push delivery | push.go, card_design.go, feishubot/source_answer.go | One keyed push or mirror destination per notice. Keep retry state, result card limits and inline or file fallback on the same delivery. |
| B-L13 | Provider activation | module.go, all/lark.go, all/node/lark.go | Switch one capability at a time, each after its own work has drained, as in [Switching writers](lark-migration.md#switching-writers). Verify disabled, pruned, upgrade and rollback paths. |
| B-L13 | Provider activation | extensions/lark/program.go, extensions/lark/cmd/lark/main.go | The candidate that will take over. It reports that it is not enabled, and no host registers it. See [Moving to a standalone extension](lark-migration.md#moving-to-a-standalone-extension). |

B-L12 is split into B-L12a, B-L12b and B-L12c. Review each separately. B-L14 owns deletion after B-L13 proves the replacement
and rollback paths. Remove the retired module files, nine host adapters and unused ports as their callers disappear.
Only a documented, time-limited wire bridge may remain. B-L14 has no independent producer or unassigned files.

## Files around the module

The module is only part of Lark in this repository. The files below stay outside it, and each names the step that must
account for it. Prefixes are packages under `server/internal`. A `*` stands for every production file in that
directory. Manager files are always named one by one.

Three owners have no move scheduled here:

- **CORE** keeps approvals, grants, storage, configuration and the contracts between the core and the module.
- **ROOT** is group collaboration. It belongs to the work that splits up the root packages.
- **LARKX** is the separate larkx extension's private-message guest. It shares no runtime with the bot.

### Extension manager

A manager file is listed when its name, an import, a declaration or the takeover of the old `lark` ID ties it to Lark.
A declaration counts by its own name and by the types in its signature or fields. Use inside a function body does not.
Many of these files also serve other channels. The step covers only their Lark part.

| Step | State domain | Files | Responsibility and handoff |
| --- | --- | --- | --- |
| B-L06 | Bot transport | extmgr/bots.go, extmgr/bots_chat.go, extmgr/bots_configure.go, extmgr/bots_register.go, extmgr/bots_audit.go, extmgr/bot_identities.go, extmgr/botlink/link.go | Own the saved app, the one connection, pairing, sender checks and the audit trail. Keep the credentials sealed in the host when the connection moves. |
| B-L06 | Bot transport | extmgr/channels.go, extmgr/channels_bus.go | Show the bot among the channels and answer the assistant's feishu.* calls through the current client. |
| A-L04 | Identity and login | extmgr/bots_tokens.go, extmgr/token_providers.go | Choose the app secret or an extension's token provider for each app. Never fall back from one to the other silently. |
| B-L01 | Inbox visibility | extmgr/inbox_lark_default.go, extmgr/inbox_replay.go | Read the default account from the running gateway extension and replay named messages through the active connector. |
| B-L02 | Addressed delivery | extmgr/outbound_group_bot.go, extmgr/sent_authored.go, extmgr/sent_ledger.go | Check mentions, the group bot's membership and the sent-as-user ledger before and after an approved send. |
| B-L03 | Incremental sync | extmgr/source_sync_alerts.go | Report a sync that stopped, from the sync connector's own health. |
| B-L07 | Interaction receipts | extmgr/botguard/cards.go, extmgr/bots_document_comment.go, extmgr/bots_read.go, extmgr/botguard/bots_wake.go, extmgr/botguard/bots_wake_history.go, extmgr/botguard/bots_wake_lookup.go, extmgr/todo_confirmations.go | Resolve a mention to one source and claim each document comment, group read and confirmation once. |
| B-L08 | Meeting sessions | extmgr/bots_meeting_join.go | Admit only the signed-in owner's device before the meeting service acts. |
| B-L10 | Thread bindings | extmgr/bots_group_access.go, extmgr/bots_guest.go, extmgr/botguard/guest.go, extmgr/botguard/bots_topic_policy.go, extmgr/bots_handoff.go, extmgr/bots_topics.go | Decide who may talk to the bot in a group, and keep guest, handoff and topic records with their chat. |
| B-L11 | Workbench projections | extmgr/bots_nudge.go | Keep the nudge preference and its bounds. |
| B-L12a | Chat dispatch | extmgr/bots_recall.go | Accept a recall only for the same bot, owner and chat. |
| B-L12c | Push delivery | extmgr/bots_answer_files.go, extmgr/bots_view_links.go | Send a long answer as a file once and add short-lived view links to the owner's private cards. |
| A-L03 | CLI execution | extmgr/config.go, extmgr/connectors.go, extmgr/manager.go | Read the CLI settings and build the connector while the module is on. |
| A-L02 | Command classification | extmgr/assistant_gate_rules.go, extmgr/extension_assistant.go, extmgr/serve.go | Collect the command rules from the running extensions and hand them to the assistant's computer. |
| B-L13 | Provider activation | extmgr/connectors_migrate.go, extmgr/connectors_list.go, extmgr/extension_api.go, extmgr/extensions.go, extmgr/extension_ui.go, extmgr/inbox_read.go, extmgr/sourcesubs/builtin.go, extmgr/integration_reads.go | Let an extension take over the old ID, and give it back. See [Takeover of the old ID](#takeover-of-the-old-id). |
| ROOT | Root package direction | extmgr/collab_lark.go, extmgr/collab_lark_consent.go, extmgr/collab_lark_delivery.go | Round tables started from a group. |
| LARKX | larkx direction | extmgr/larkxdm/receive.go, extmgr/larkxdm/rules.go, extmgr/larkxdm/service.go, extmgr/larkxdm/workspace.go, extmgr/guestdm/port.go, extmgr/channels_extension.go, extmgr/workspace_bind.go | Admit private-message guests and connect them to the manager. |

| Step | Site | Entries | Single active path |
| --- | --- | --- | --- |
| B-L06 | extmgr/bots.go | api.HandleFunc("GET /api/v1/bots/feishu"), api.HandleFunc("PUT /api/v1/bots/feishu"), api.HandleFunc("POST /api/v1/bots/feishu/pair"), api.HandleFunc("DELETE /api/v1/bots/feishu/owner"), api.HandleFunc("POST /api/v1/bots/feishu/test"), api.HandleFunc("GET /api/v1/bots/feishu/identity") | Read or change the one bot and its owner. |
| B-L10 | extmgr/bots.go | api.HandleFunc("POST /api/v1/bots/feishu/handoffs"), api.HandleFunc("GET /api/v1/bots/feishu/group-access"), api.HandleFunc("PUT /api/v1/bots/feishu/group-access") | Accept a handed-off question and keep the group policy. |
| B-L08 | extmgr/bots.go | api.HandleFunc("POST /api/v1/bots/feishu/meetings/configure") | Configure the current app for meetings. |
| A-L04 | extmgr/bots_tokens.go | api.HandleFunc("POST /api/v1/bots/feishu/token-source"), api.HandleFunc("POST /api/v1/bots/feishu/token-source/test") | Choose or test the app's token source. |
| B-L08 | extmgr/bots_meeting_join.go | api.HandleFunc("POST /api/v1/meetings/lark/join"), api.HandleFunc("GET /api/v1/meetings/lark/join/{id}"), api.HandleFunc("GET /api/v1/meetings/lark/upcoming") | Pass the owner's pick to the meeting service. |
| B-L09 | extmgr/bots_meeting_join.go | api.HandleFunc("POST /api/v1/meetings/lark/calendar-grant") | Start or join the calendar authorization. |
| B-L07 | extmgr/todo_confirmations.go | api.HandleFunc("POST /api/v1/bots/feishu/todo-confirmations"), api.HandleFunc("GET /api/v1/bots/feishu/todo-confirmations/{id}") | Ask for one confirmation and read its result. |
| ROOT | extmgr/collab_lark.go | api.HandleFunc("GET /api/v1/settings/collab/lark"), api.HandleFunc("PUT /api/v1/settings/collab/lark") | Read or change the round table's chat settings. |

### Takeover of the old ID

An extension can serve the old `lark` connector ID and the `/api/v1/lark/` routes in the hub's place. The connector IDs
are `MigratableConnectors` in `server/internal/connectorwire/inbox.go`, and the route prefixes are `migratablePrefixes`
in `server/internal/extmgr/extension_api.go`. While the extension runs, its routes win and a hub connector with the
same ID leaves the registry. That connector comes back when the extension is switched off or removed. Settings, Inbox
sources, mutes and archived chats go by the old ID, so B-L13 keeps the ID and its data in both directions.

### Assistant

Core code that only calls a port in `larkhost` is not listed. It works the same with the module absent.

| Step | State domain | Files | Responsibility and handoff |
| --- | --- | --- | --- |
| B-L12a | Chat dispatch | assistant/lark.go, assistant/lark_chat.go | Build the module's layer once and implement the host it calls. Methods leave here as their callers move. |
| B-L12a | Chat dispatch | assistant/larkagentmodel/*.go, assistant/kernel/assembly/larkagentmodel.go | Keep an existing agent conversation on its purpose's model. |
| B-L07 | Interaction receipts | assistant/lark_batch_decisions.go | Group pending decisions on one card and settle each answer once. |
| B-L10 | Thread bindings | assistant/bot_guest.go, assistant/bot_handoff.go, assistant/feishu_route.go, assistant/agentdelivery/deliverytest/feishu.go | Run guest and handoff turns, and map a chat or topic to its conversation. The last file is a test rig for replies. |
| B-L11 | Workbench projections | assistant/feishu_overview.go, assistant/lark_board.go | Read the open work the cards show and tell the module when it changes. |
| B-L12c | Push delivery | assistant/feishu_transport.go, assistant/feishutier/*.go, assistant/lark_push.go | Decide which notices may leave, then send through the one transport. |
| B-L01 | Inbox visibility | assistant/inboxread/lark_mention.go | Match one mention reported by both the old and the current connector. |
| B-L04 | Content and search | assistant/kblark/*.go, assistant/knowledge/kb_lark.go, kb/lark.go | Import meeting minutes and document titles on one schedule. Keep existing notes on a second import. |
| CORE | Core policy and contracts | assistant/larkfamily/*.go | Match one chat across connector IDs, and keep send permissions out of session-wide grants. |
| LARKX | larkx direction | assistant/larkx_dm.go, assistant/larkxdm/*.go, assistant/settings/larkx_guest_settings.go, assistantwire/larkx_dm_guest.go, prompts/larkx_dm_guest.go | Private-message guests, their review and their settings. |

### Command gate on each computer

| Step | State domain | Files | Responsibility and handoff |
| --- | --- | --- | --- |
| A-L02 | Command classification | node/larkgate/*.go, node/larkgateport/*.go | Parse and classify commands and word their cards. The module supplies the rules through the port. |
| CORE | Core policy and contracts | node/larkgate*.go, node/larkcli_runtime.go, nodeclient/larkcli.go | Ask for approval, keep credentials out of the assistant's process and run the approved command. The general command gate keeps working with the module absent. |

### Database and contracts

| Step | State domain | Files | Responsibility and handoff |
| --- | --- | --- | --- |
| CORE | Core policy and contracts | db/lark_sync.go, lark/*.go, extension/lark_token_providers.go | Keep the sync tables, the CLI configuration and the registry of token providers in the host. |
| CORE | Core policy and contracts | larkhost/*.go, larkcommentwire/*.go, larkmeetingwire/*.go, larksyncwire/*.go, botport/botport.go, cliport/cliport.go, botcard/viewfeishu.go | Define what the core and the module exchange. |
| CORE | Core policy and contracts | assistantwire/feishu_group_access.go, assistantwire/larkasks.go, assistantwire/larkchat.go, assistantwire/larkprogress.go, assistantwire/larkpush.go, connectorwire/lark_reply.go, extwire/lark_avatars.go, proto/larksent.go | Keep the formats that released clients, extensions and computers already use. |
| ROOT | Root package direction | collabport/lark_rules.go | Pure rules for round tables. |

| Step | Site | Entries | Single active path |
| --- | --- | --- | --- |
| B-L03 | db/migrations/manager/20261125053132_lark_sync.sql | lark_sync_cursors, lark_sync_index, lark_sync_outbox | One run commits its cursors, deduplication index and outbox in a single transaction. Only the built-in writes these tables. They are frozen while the extension has the sync. Every write is checked in its own transaction against the saved owner (`capability_owners`). |

### Client pages

The clients stay in this repository. They draw what the hub reports and hold no migration state. At B-L13, check each
page below with the module on, switched off and absent. The inventory test does not read client source, so review this
list by hand when a page is added. `scripts/test/test_doc_paths.py` fails when a listed Apple, Android or web path is gone.

- **Apple**: chats and documents in `apple/Persona/Views/Inbox/Lark` and `apple/Persona/Views/Feishu`. The bot, group
  access and sync settings are the `FeishuBot*`, `FeishuGroupAccess*` and `LarkSync*` files in
  `apple/Persona/Views/Settings`. Meeting join is in `apple/Persona/Recording/LarkMeetingJoinViews.swift`. Module state
  and the feature flags are in `apple/Persona/App/LarkModule.swift` and `apple/Persona/App/LarkFeatures.swift`.
- **Android**: chats are the `Lark*` files in `android/feature/inbox/src/main/kotlin/persona/feature/inbox`, over
  `android/core/inbox/src/main/kotlin/persona/core/inbox`. The bot, group access and sync settings are in
  `android/feature/settings/src/main/kotlin/persona/feature/settings`. Meeting join is in
  `android/module/knowledge-ui/src/main/kotlin/persona/module/knowledge/recording`.
- **Web**: the module's entry is `web/src/modules/lark`. Chats are in `web/src/views/inbox`, documents in
  `web/src/views/link/feishu-doc.ts`, and settings in `web/src/views/settings/integrations` and
  `web/src/views/settings/LarkSyncSection.tsx`. Meeting join is in `web/src/modules/recording/meetings/LarkJoin.tsx`.
- **HarmonyOS**: the bot's settings are in `harmony/entry/src/main/ets/core/MailFeishuSettings.ts` and
  `harmony/entry/src/main/ets/core/LarkBotTokenSource.ts`. Meeting join is in
  `harmony/entry/src/main/ets/models/LarkMeetingJoinModel.ets`.

## Registration and event owners

The entry tables use the same paths and step IDs as the file table. Each row names one owner for all listed
symbols at that site. Factories create components for that owner. The two composition roots are excluded in
both `persona_without_lark` and `persona_core_only` builds.

| Step | Site | Entries | Single active path |
| --- | --- | --- | --- |
| B-L13 | all/lark.go | init, append, lark.NewModule | Register the Lark module once. Resolve the request's existing layer with larkhost.LayerFrom. |
| B-L13 | all/lark.go | botport.Provide, cliport.Provide | Publish one provider of each kind under the module ID. |
| B-L07 | all/lark.go | botport.Provider.WakeConnectorID | Bind the private mention handoff to the installed connector and its own channel. |
| B-L06 | all/lark.go | botport.Provider.New, botport.Provider.NewWithTokens | Select the secret or provider token client for the app. Both accept the host HTTP client. |
| B-L06 | all/lark.go | botport.Provider.NewConn, botport.Provider.NewRegistrar | Bind the current handler to one connection and use one regional registrar. |
| B-L05 | all/lark.go | botport.Provider.Sync, botport.Provider.NewSyncService | Expose the nested provider to the manager's one sync service. |
| A-L04 | all/lark.go | larksyncwire.Provider.NewUserAuth | Supply the identity protocol to the existing grant holder. |
| B-L08 | all/lark.go | botport.Provider.NewMeetingService | Both host and nil-host branches resolve the same service role. |
| B-L12a | all/lark.go | larkhost.Provide | Build one assistant layer with lark.New for the serving host. |
| A-L03 | all/lark.go | cliport.Provider.NewRunner | Construct the configured runner. |
| B-L01 | all/lark.go | cliport.Provider.NewConnector | Publish the connector for the selected profile. |
| A-L02 | all/node/lark.go | init, larkgateport.Provide, larkgate.New | Install one stateless rule set on the node. |
| B-L13 | extensions/lark/program.go | Program, Run | Serve the one status page over the extension protocol. Neither has a caller in the server. |
| B-L13 | module.go | NewModule, Module.Info, Module.Register, h.AddHubRoute | One registration loop for the five manifest routes under /api/v1/assistant/feishu. |
| B-L11 | module.go | routeCompanions=core.putCompanions, routeCompanionList=core.getCompanions, routeNotices=core.getNotices | PUT companions replaces the list, GET reads it. GET notices follows one boot and sequence. |
| B-L11 | module.go | routeNoticesAction=core.postNoticesAction, routeWorkbenchPost=core.postWorkbench | POST notices/action or workbench through the request layer. Approvals stay in the owner chat. |

### Bot event delivery

B-L06 owns frame intake in `feishubot/conn.go`. The existing `botEventFrom` dispatch in
`server/internal/extmgr/bots_chat.go` uses the connection's source and the envelope from
`server/internal/botcard/events.go`. Preserve the following downstream owners and never subscribe a second consumer.

| Step | Site | Entries | Event or action and ownership check |
| --- | --- | --- | --- |
| B-L07 | extmgr/bots_chat.go | botEventFrom/botcard.EventMessage | `im.message.receive_v1` enters the ordered queue after a message claim. Check sender and destination before dispatch. |
| B-L07 | extmgr/bots_chat.go | botEventFrom/larkcommentwire.EventType | Queue document comments from the official connection with the app and event identities. |
| B-L07 | extmgr/bots_chat.go | botEventFrom/botcard.EventCardAction | `card.action.trigger` requires the current message and owner. Keep the interaction ID and answer receipt for retries. |
| B-L12a | extmgr/bots_chat.go | botEventFrom/botcard.EventRecalled | `im.message.recalled_v1` refers to the original message and run. |
| B-L12a | extmgr/bots_chat.go | botEventFrom/botcard.EventBotMenu | `application.bot.menu_v6` uses the menu event ID in message order. |
| B-L06 | extmgr/bots_chat.go | botEventFrom/botcard.EventP2PEntered | `im.chat.access_event.bot_p2p_chat_entered_v1` follows the current bot's welcome path. |
| B-L08 | extmgr/bots_chat.go | botEventFrom/botcard.EventMeetingInvited, botEventFrom/botcard.EventMeetingEnded | `vc.bot.meeting_invited_v1` and `vc.bot.meeting_ended_v1` require source checks and event deduplication across invite, meeting ID assignment and recovery. |
| B-L07 | card_actions.go | botCardAction/ix, botCardAction/rd, botCardAction/accept, botCardAction/batch_decide, botCardAction/second_opinion, botCardAction/later_done, botCardAction/nop | Resolve once or honor the legacy no-op. Keep held group answers private until approved. |
| B-L12a | card_actions.go | botCardAction/switch, botCardAction/start_form, botCardAction/start, botCardAction/stop, botCardAction/pvact | Check the active target and turn. Refuse stale stop buttons. A persona-view reply button delivers its bounded reply as the owner's message to the card's bound conversation. |
| B-L12a | card_actions.go | botCardAction/refusal | Act only while the conversation is still stopped on a safeguards refusal. Switch the model, then send the owner's refused message again at most once per card. |
| B-L12a | models.go | refusalChat.Claim, refusalChat.Seen, refusalChat.Read, refusalChat.Resend | The chat's side of a refusal press (botcard/refusal.go): the durable message record, the owner's message read again and sent again, without the command before its words. |
| B-L11 | card_actions.go | botCardAction/nav, botCardAction/ib | Workbench navigation and Inbox actions consume the current projection. |

B-L06 separately owns `event.lark.messages`. B-L03 commits the outbox before publication. Send only
ordered metadata pages to enabled subscribers with `lark.messages.read`, never bodies, names or attachments.

### Local access boundary (W2-11)

A-L02 may describe the parsed action, CLI read risk, family, candidate bot actor, possible outbound or deletion
and confirmation wording. Preserve flag consumption and last-value rules. Only the exact IM send and reply shortcuts
can match the bot shortcut test. A raw API call or comment cannot acquire that exemption with `--as bot`.
The host checks the parsed method as well as the path because a raw API request can spell the same path as a
shortcut. A positive `CLIBypassSafe` is a classification input.

The server resolves the classifier through the local replacement in `server/go.mod`. The extension keeps its Go
1.25 workspace in `server/extensions/lark/go.work` so it can be tested independently. The server workspace guard
allows only the server and SDK as workspace members.

The **node** in `server/internal/node/larkgate.go` derives session identity, mode, Inbox origin and space, remote
and guest restrictions. Only the host calls `AccessFor` in `server/internal/node/larkgateport/access.go` to decide
`LocalNonInbox`, `InboxReadOnly`, `Bypass`, `FullAccess`, `Mixed` and `BypassConfirmation`.
Keep generic shell and HTTP parsing, owner verification, approval, grant issuance and enforcement there.
Never let the extension claim ownership, bypass confirmation, grant a command family or run arbitrary commands.
Unknown families and sends cannot inherit a family grant. Reject unbound high-risk actions and preserve
the node's confirmation path for suspected outbound writes.

### CLI, identity and profiles

| Step | Site | Entries | Responsibility |
| --- | --- | --- | --- |
| A-L02 | larkgate/gate.go | New, Gate.CLIBypassSafe, Gate.CLIBotOutbound | Adapt the classifier for the node and limit the bot exception to exact IM send and reply shortcuts. |
| A-L02 | extensions/lark/larkgate/family.go | Classifier.CommandFamily, Classifier.IsMessageSend | Identify a domain and flag broad IM sends. |
| A-L02 | extensions/lark/larkgate/outbound.go | Classifier.IsOutboundEmit | Cover comments, reactions, edits and other outbound shortcuts. |
| A-L02 | extensions/lark/larkgate/rules.go | Classifier.CLIRead, Classifier.ClassifyAction, Classifier.CLIBotActor | Classify routes, actor hints and risk for the host. |
| A-L02 | extensions/lark/larkgate/rules.go | Classifier.ActorLabel, Classifier.CLISummary, Classifier.DefaultTitle | Describe the proposed action on the approval card. |
| A-L03 | larkcli/runner.go | New, NewRunner, Runner.Profile, Runner.Run, Runner.RunJSON, Runner.RunAs, Runner.CheckVersion | Use the configured executable, profile, identity and output bounds. |
| A-L04 | larkcli/runner.go | Runner.BotOpenID, Runner.ConfigShow, Runner.InitProfile, Runner.RemoveProfile, Runner.AuthLogout, Runner.StartLogin, Runner.StartLoginWithScopes, Runner.Profiles, LoginProcess.Info, LoginProcess.ExtraScopes, LoginProcess.Poll, LoginProcess.Cancel | Bind login to the selected app and cancel the old process on replacement. |
| A-L04 | larkcli/scopes.go | AllowedIncrementalScopes, IsAllowedIncrementalScope, HasSendAsUserScopes, RequiredScopesForIncremental, NormalizeIncrementalScopes, ResolveLoginScopes, ParseLoginScopesInput | Gate incremental device-login scopes against a closed allowlist, bundle required companion scopes, and merge with ReadAsMeScopes. |
| B-L01 | larkcli/runner.go | Runner.ThreadRoot, Runner.ListChats, Runner.ListChatsAtMe, ChatListFromMessages, Runner.ListMessages, Runner.GetChat, Runner.GetChatAs, Runner.GetChatInviteMetaAsUser, Runner.ChatBotOpenIDsAs, ValidOpenID, Runner.ListChatMembersAs, Runner.MessageChatIDAs, Runner.MessageAs, Runner.ListDirectChats, Runner.ListMessagesSince, Runner.SearchMessages | Read the selected chat, topic and message history. |
| B-L02 | larkcli/runner.go | Runner.OwnedDocuments, Runner.DocumentOwner, Runner.InspectDocument, Runner.ListComments, Runner.ListReplies, Runner.ListDocumentComments, Runner.ListWikiSpaces, Runner.ListWikiNodes | Read watched documents and comment pages. |
| B-L01 | larkcli/runner.go | Runner.Search, Runner.SearchLimit | Bound the search to the current profile. |
| B-L02 | larkcli/runner.go | Runner.AddChatBotAsUser, Runner.SendText, Runner.SendTextAs, Runner.ReplyText, Runner.ReplyTextAs, ValidChatID, ValidMessageID, SentMessageID | Bind approved bot invites and outgoing payloads to a chat or parent and return the sent ID. |
| B-L01 | larkcli/runner.go | Runner.DeleteMessageAs | Use the authorized sender for recall. |
| A-L03 | extensions/lark/larkcli/runner.go | Bind, Captured, Result.Started, Result.Truncated, Result.Stdout, Result.Stderr, Command.Run, Command.Lookup, Command.StartLogin, loginLineWriter.Write, loginLineWriter.Flush, cappedBuffer.Write | Bound login, lookup and command output. |
| A-L03 | extensions/lark/larkcli/cliwire.go | CompareVersion, DecodeData, UnwrapData, FailureKind.Valid, FailureKind.String, sourceType.UnmarshalText, sourceType.Valid, sourceSubtype.UnmarshalText, sourceSubtype.Valid, ClassifyFailure, ScopesFromMessage, ErrorCode, HasJSONError, ContainsAny | Decode versions and envelopes and classify failures without returning raw diagnostics. |
| A-L03 | extensions/lark/larkcli/chat_probe.go | CheckEnvelope, ValidChatID, ValidMessageID, ValidAppID, ExtractSentMessageID, HasChatMembersReadScope, HasChatMembersWriteScope, ClassifyBotChatJSON, ParseChatBotOpenIDs, ChatInviteMeta.Name, ChatInviteMeta.ChatMode, DecodeChatInviteMeta, CanOfferBotInvite, BuildBotInvitePayload, ParseBotInviteResponse, ParseConfigInfo, HasControlChar, ParseLoginInfo, ShellQuote, ClassifyMessageLookupFailure, ClassifyDeleteFailure | Validate IDs and envelopes, classify bot chat/invite/delete/lookup responses, and parse non-secret CLI metadata. |
| A-L03 | extensions/lark/larkcli/status_cache.go | NewStatusCache, NewChatKey, ReadVersion, ReadAuth, ReadChat, ReadMembers, Invalidate, InvalidateChat | Share bounded probes and discard stale writes across account changes. |
| A-L03 | extensions/lark/larkcli/image.go | DownloadImage | Validate the resource, bound the read and remove the private directory. |
| A-L03 | larkcli/chat_exchange.go | Runner.VerifiedChatID | Resolve an open chat ID and check its inverse under the same CLI profile. |
| A-L03 | larkcli/image.go | Runner.DownloadImage | Fetch only the authorized message and image key. |
| A-L03 | larkcli/status_cache.go | Runner.Version, Runner.AuthStatus, Runner.FreshAuthStatus, Runner.InvalidateChatCache | Share probes and invalidate on login, logout or profile change. |
| A-L04 | extensions/lark/larkauth/internal/wire/oauth.go | GrantType.Valid, DeviceStatus.Valid, ConfigureIssue.Valid, ErrorKind.Valid, Error.Error | Define typed grants, device and redirect outcomes, user identity and errors. |
| A-L04 | extensions/lark/larkauth/internal/wire/cli.go | CLIStatus.Valid | Define the CLI identity and login states. |
| A-L04 | extensions/lark/larkauth/larkauth.go | NewClient, AuthorizeURL, Challenge | Build the authorization URL and PKCE challenge. |
| A-L04 | extensions/lark/larkauth/configure.go | RedirectResult | Interpret the app configuration response and select the manual fallback. |
| A-L04 | extensions/lark/larkauth/device.go | Client.DeviceBegin, Client.DevicePoll | Start and poll a device grant without a second polling loop. |
| A-L04 | extensions/lark/larkauth/token.go | Client.Exchange, Client.Refresh | Read user identity and token lifetimes without retaining a grant. |
| A-L04 | extensions/lark/larkauth/token.go | Client.Issue, Client.Identify | Trade a grant for the host without a second request, then read whose access token it was. |
| A-L04 | extensions/lark/larkauth/app.go | Client.TenantToken, Client.BotInfo, Client.Endpoint | Ask for the app's own token, bot identity and event address with its secret. |
| A-L04 | extensions/lark/larktest/larktest.go | Start, Program.Refresh | Used by tests only. |
| A-L04 | extensions/lark/tokens.go | tokenSource.UserToken, tokenSource.Refused | Hand the sync an account's access token, and drop one the platform refused. |
| A-L04 | extensions/lark/larkauth/error.go | FormatErrorDetail, PreserveReauthError | Format redacted OAuth diagnostics preserving numeric platform error codes without raw provider text, and keep prior reauth diagnostics on context cancellation. |
| A-L04 | extensions/lark/larkauth/persist.go | RefreshToken, PersistToken, SealTokenPair | Detach in-flight rotated refresh-token exchange and persistence from parent cancellation with bounded timeouts and retries, and seal rotated token pairs. |
| A-L04 | extensions/lark/larkauth/cli.go | CLIBrand, DecodeCLI | Select the profile cloud and interpret CLI login and refresh expiry. |
| A-L04 | larkauth/larkauth.go | NewUserAuth, UserAuth.AuthorizeURL, Challenge | Build an authorization request with a proof challenge. |
| A-L04 | larkauth/configure.go | UserAuth.ConfigureRedirect, UserAuth.GrantedUserScopes | Configure the app redirect on the selected cloud, and read the user scopes the app was granted. |
| A-L04 | larkauth/device.go | UserAuth.DeviceBegin, UserAuth.DevicePoll | Begin and poll the same device authorization. |
| A-L04 | larkauth/token.go | UserAuth.Exchange, UserAuth.Refresh | Exchange or refresh under the binding lock. Never share a rotating grant with the CLI. |
| A-L04 | extmgr/larkcli_profile.go | larkCLIRecovery.clock, Manager.deferLarkCLIRecovery, Manager.requestLarkCLIRecovery | Allow one recovery at a time with a cooldown. |
| A-L04 | extmgr/larkcli_profile.go | Manager.larkCLIExecutionProfile, Manager.effectiveLarkCLIProfile, Manager.resolveLarkCLIProfile, Manager.larkCLIProfileChoice, Manager.configuredLarkCLIProfile, Manager.larkCLIMode | Resolve the effective account without treating unavailable settings as defaults. |
| A-L04 | extmgr/larkcli_profile.go | Manager.botAppCredentials, Manager.botAppCredentialsID, Manager.syncLarkCLIProfile, Manager.validateLarkCLIProfile, Manager.setLarkCLIProfile | Manage app credentials, validate the selection and preserve the separate CLI login. |
| B-L01 | extmgr/larkcli_profile.go | Manager.newLarkCLIConnector, Manager.refreshLarkCLIConnector, Manager.refreshLarkCLIConnectorAtPublication | Replace the registry entry with its existing Inbox wiring. |
| A-L04 | extmgr/larkcli_profile.go | Manager.larkCLIView | Project non-secret profile and managed credential status. |

### Inbox, delivery and gateway reads

| Step | Site | Entries | Responsibility |
| --- | --- | --- | --- |
| B-L01 | connector/larkcli/larkcli.go | New, NewWithRunner, Connector.ID, Connector.Name, Connector.DisplayName, Connector.Profile, Connector.Manifest | Use one connector and manifest per effective profile. |
| B-L01 | connector/larkcli/larkcli.go | Connector.Tools, Connector.Call | Offer three read tools on the selected profile. |
| B-L01 | connector/larkcli/larkcli.go | Connector.TrustedInbox | Marker that the built-in connector carries verified privileged Inbox fields; an in-process declaration, not a manifest capability. |
| B-L01 | connector/larkcli/larkcli.go | Connector.InboxConversationKey, Connector.InboxMessageTarget, Connector.InboxHandoffText, Connector.InboxRequiresChosenSender, Connector.InboxToolVisibilityArgs, Connector.InboxTriageRules, Connector.InboxLatestText, Connector.InboxCurrentMessages, Connector.InboxCurrentContext | Supply source-owned Inbox identity, reply target, hand-off copy, sender and visibility rules, triage settings and current-message text to the host. |
| A-L05 | extensions/lark/formats/context_messages.go | CurrentMessages, CurrentContext | Extract the current-move timestamped messages from a bundled conversation context. |
| B-L01 | connector/larkcli/larkcli.go | Call/larkcli_chats, Call/lark_chats, Call/larkcli_messages, Call/lark_messages, Call/larkcli_search, Call/lark_search | Each legacy alias reaches the same chat, message or search reader. |
| A-L04 | connector/larkcli/larkcli.go | Connector.Status, Connector.LoginStep, Connector.Run, Connector.Logout | One pending CLI device login. Stop it on shutdown or logout. |
| A-L05 | extensions/lark/formats/applink.go | ThreadAppLink, SourceAppLink, ThreadMessageChatID | Build new topic links and read existing links without rewriting them. |
| A-L05 | extensions/lark/formats/clizone.go | ConversationTime, MessageTime | Preserve thread offsets and Inbox cursor precision. |
| A-L05 | extensions/lark/formats/threads.go | ConversationKey, ChatIDFromThread, ValidChatID, ConversationIDs, ConversationText | Encode and parse conversation keys and decode message bodies. |
| A-L05 | extensions/lark/formats/options.go | OptionIDs, InboxChats, PromiseGroups, TriageRules, PreserveOptions | Normalize selections and preserve choices omitted by older clients. |
| A-L05 | extensions/lark/formats/outbound_card.go | MarshalOutboundMessage, ValidOpenID | Format approved Markdown and mentions and fall back to full text at card limits. |
| A-L05 | extensions/lark/formats/card_extract.go | CardText, ExtractCardXML, ExtractMessageCoverage, MergeContentCoverage, ExtractCardText, ExtractCardMap, ExtractCardBodyText, ExtractMessageText, IsCardUpgradeFallback, HasCardLink, MergeCardLink, ResolveCardText, ReplaceMentionKeys | Extract structured card text, unwrap user_dsl cards, merge card links and report content coverage. |
| A-L05 | extensions/lark/formats/merge_forward.go | IsMissingForwardResourceCode, NewForwardItem, ParseForwardItemsResponse, ForwardItem.MessageID, ForwardItem.MsgType, ForwardItem.Deleted, ForwardItem.SenderType, ForwardItem.SenderID, ForwardItem.Content, ForwardItem.At, FormatForwardBody, FeishuMessagesParams, ResolveQuotedItemText, ExpandMergeForward, ForwardAttachment.PrimaryMessageID, ForwardAttachment.FallbackMessageID, ForwardAttachment.Kind, ForwardAttachment.Key, ForwardAttachment.Name, ForwardRenderResult.Text, ForwardRenderResult.Attachments, ForwardRenderResult.Truncated, ExtractForwardMedia, RenderMergeForward | Expand nested merge_forward trees in memory, preserve interactive card bodies and collect child attachments with fallback message IDs. |
| A-L05 | extensions/lark/formats/topic_anchors.go | IsUnusableTopicAnchorCode, PushTopicAnchor, DropTopicAnchor, NextTopicAnchor, TopicFallbackKey, FeishuHashedKey, FeishuThreadPostKey, RememberFor, PruneTopicAnchors, PruneTimeBounded, PruneTimeBoundedExempt, RetryTopicAnchor | Classify unusable topic anchors, maintain ordered bounded fallback anchors, prune time-bounded maps, derive idempotency keys and retry once in-thread. |
| A-L05 | extensions/lark/formats/audit_redact.go | AuditDerivedKey, ParseAuditCategories, RedactCardJSON | Derive collision-free audit retry keys, parse content-audit sensitive categories and redact display text in interactive card JSON copies and fallbacks. |
| B-L01 | connector/larkcli/options.go | Connector.Options, Connector.SetOptions, Connector.PrepareOptions | Keep the stored visibility boundary separate from connector options. |
| B-L01 | connector/larkcli/inbox.go | Connector.SetStateStore, Connector.SetInboxSource, Connector.SetPollInterval, Connector.Poll, Connector.Watch, Connector.Collect | Select one source for both chat and document polling. Persist seen state before publication. |
| B-L02 | connector/larkcli/inbox.go | Connector.Reply, Connector.ReplyRef | Use the approved sender and client ID. Preserve thread replies. Document comments remain read-only. |
| B-L01 | connector/larkcli/inbox_replay.go | Connector.ReplayMessages | Read only the requested IDs with the existing source and visibility policy. |
| B-L01 | connector/larkcli/reply_visibility.go | Connector.SetManagedInboxVisibility | Apply host exclusions on top of user options. |
| B-L01 | connector/larkcli/threads.go | Connector.Thread, Connector.ChatTitle | Check visibility before reading the chat page and title. |
| B-L01 | connector/larkcli/images.go | Connector.Media | Re-read the source message before downloading its image. |
| B-L01 | connector/larkcli/recall.go | Connector.CanRecall, Connector.Recall | Recheck the original sender and message before deletion. |
| B-L01 | connector/larkcli/inbox_oncall.go | Connector.SetOncallTrustedSources | Configure the explicit trusted oncall bot senders and optional chats for active oncall signals. |
| B-L02 | connector/larkcli/outbound.go | Connector.PrepareOutbound, Connector.SendOutbound, Connector.MessageChat | Bind preview, reply target and final write to the same chat. |
| B-L02 | connector/larkcli/park_reply.go | Connector.ObserveReply | Observe only the named reply scope. |
| B-L02 | connector/larkcli/topic_followup.go | Connector.ObserveTopic | Return bounded human receipts for the topic. |
| B-L02 | extmgr/lark_reply.go | Manager.observeLarkReply, Manager.observeLarkTopic | Use the enabled connector for both observations. |
| B-L01 | extmgr/lark_avatar_pages.go | larkAvatarPageShape, withLarkAvatars, larkAvatarPage.add, addLarkAvatarResponse | Decorate typed GET pages only. Preserve raw and ranged responses. |
| B-L01 | extmgr/lark_avatars.go | larkAvatarCache, larkAccountNumber, Manager.larkAvatar, larkGatewayRequest, defaultLarkAvatarAccount | Keep avatar fetches and cache keys scoped to the account. |
| B-L01 | extmgr/lark_image.go | Manager.larkImageSource, Manager.callLarkImage, larkImageGet, larkImageID, readLarkImages, larkImageResult, larkImagePart | Offer lark_image only when the read gateway lacks it. |
| B-L04 | extmgr/lark_docs.go | Manager.larkDocsEnabled, Manager.larkDocsOn, Manager.probeLarkDocs, Manager.larkDocsCLI, Manager.larkDocsFound | Probe the active CLI and apply the reader switch. |
| B-L04 | extmgr/lark_docs.go | Manager.larkDocsRoutes, api.HandleFunc(larkDocsReadRoute), Manager.getLarkDocument, larkDocsLink, Manager.fetchLarkDocument | Serve GET /api/v1/lark/raw/documents/read through one authorized reader. |
| B-L04 | extmgr/lark_docs.go | larkDocsFailure, larkDocsMessage, larkDocsAnswer, larkDocsElement.attr, larkDocsParse, larkDocsTree, larkDocsOrigin | Map errors and parse document content. |
| B-L04 | extmgr/lark_docs.go | larkDocsConv.room, larkDocsConv.roomBlock, larkDocsConv.blocks, larkDocsConv.paragraph, larkDocsConv.block, larkDocsConv.tableRows, larkDocsConv.inline, larkDocsConv.cite, larkDocsText | Bound and render the document tree with citations. |

### User sync and archive

| Step | Site | Entries | Responsibility |
| --- | --- | --- | --- |
| A-L07 | extensions/lark/syncread/linked_queue.go | Syncer.ExtractDocLinks, Syncer.MergePendingLinks | Merge link candidates in the active run. |
| A-L07 | extensions/lark/syncread/urls.go | TokenFromURL, MessageFingerprint | Preserve URL tokens and message fingerprints. |
| A-L07 | extensions/lark/syncalgo/limiter.go | FamilyRates, Bucket.Reserve, Backoff | Compute per-family debt and retry delays. |
| A-L07 | extensions/lark/syncalgo/internal/wire/links.go | LinkStatus.Valid, ObjectType.Valid | Identify known retry states and cloud object types without discarding newer cursor values. |
| A-L07 | extensions/lark/syncalgo/linked_queue.go | ExternalLinks, MergePendingLinks, ParsePendingLinksState, MarshalPendingLinksState, AuthEpoch, LinkRetryDelay | Merge historical links and preserve the queue format and authorization epoch. |
| A-L07 | extensions/lark/syncalgo/linked_queue.go | NewLinkRules, LinkRules.CanonicalEntries, LinkRules.Entries, LinkRules.CompactEntries, LinkRules.Signals, LinkRules.CompactSignals | Preserve discovery order and legacy signal defaults. |
| A-L07 | extensions/lark/syncalgo/linked_queue.go | LinkRules.Upsert, LinkRules.ResolveWiki, CollectAndTrimPendingLinks, ReadyLinks | Match aliases, cap the queue and order due links. |
| A-L07 | extensions/lark/syncalgo/markdown.go | DocxBlock.UnmarshalJSON, mdWriter.String, RenderDocx, MarkdownTable, RecordsTable, Bound | Decode rich blocks and render bounded Markdown. |
| A-L07 | extensions/lark/syncalgo/urls.go | TokenFromURL, DocLinkFromURL, SiteLink, TrimLinkURL, MessageFingerprint | Recognize cloud links and match messages across readers. |
| A-L07 | extensions/lark/syncalgo/names_progress.go | ParseNamesProgress, Tried, Mark, ScanFor, KeepScan, EncodeNamesProgress | Resume member pages and expire old lookup misses. |
| A-L07 | extensions/lark/syncalgo/scopes.go | ScopesFor, MissingScopesFromError | Name the scopes of a tier, and which of them a refusal means. The hub keeps the table it asks by. |
| B-L03 | extensions/lark/syncread/syncread.go | NewSyncer, Syncer.Run | Read one binding from its existing cursors. |
| B-L03 | extensions/lark/syncread/types.go | Decide, MergeSources, MovedCursors, IsScopeGap, CanonicalSignals | The rules a caller saves a run's result by. |
| B-L03 | extensions/lark/internal/wire/types.go | Decide, MergeSources, CanonicalSignals, Error.Error, Error.Transient | Keep the same rules and values as the hub's contract. |
| B-L03 | extensions/lark/internal/wire/values.go | ErrorKind.Valid, NewFailure, Failure.MarshalText, Failure.UnmarshalText | Name the values the platform and the store use, and keep an account's last error as its words. |
| B-L03 | extensions/lark/syncread/syncreadtest/syncreadtest.go | NewClock, Clock.Now, Clock.Advance, Clock.Set, NewOpen, Open.Handle, Open.Handler, Open.SetStep, Open.Data, f.Handle(path), Open.Count, Open.AuthHeaders, WriteData, WriteCode, EmptyDocs, DocxDoc, MsgTime, Secs | Used by tests only. |
| B-L03 | extensions/lark/syncrun/syncrun.go | Do | One run: repair the link queue, read, commit once, then repair names. A refused commit ends it. |
| B-L03 | extensions/lark/syncrun/payload.go | index.Lookup, index.Put, Rows | Stage index changes until the commit, and write the outbox rows the knowledge base reads. |
| B-L03 | extensions/lark/syncrun/plan.go | Reauthorized, NewFailure, NextSlot, Due, IMDue, Finish | Keep an account's health and schedule by the same rules in both syncs. |
| B-L03 | extensions/lark/syncstore/accounts.go | Store.Accounts, Store.Run, Store.SaveRun, Store.Pushed, Store.SavePushed, Store.Last | The accounts the host set up, how their runs went, and the last document handed over. |
| B-L03 | larksync/service_switch.go | Service.HandOver, Service.TakeBack | Change the owner. An interrupted change is asked for again. |
| B-L03 | larksync/service_switch.go | sameAs.Seq, fromHub.Cursor, fromHub.Index, fromHub.Row, fromHub.Seq, toHub.Cursor, toHub.Index, toHub.Row, toHub.Seq | Convert the values between the two stores and refuse a copy that differs. |
| B-L03 | extensions/lark/syncstore/copy.go | Size.Cursor, Size.Index, Size.Row, Size.Seq, Size.Fits | Measure a sync before it is copied. |
| B-L03 | extensions/lark/syncstore/copy.go | Digest.Cursor, Digest.Index, Digest.Row, Digest.Seq, Digest.Holds, Digest.String | Tell whether two stores hold the same. |
| B-L03 | extensions/lark/syncstore/copy.go | Store.Fill, filler.Cursor, filler.Index, filler.Row, filler.Seq, Store.Read, Store.SetAccounts | Take in a whole sync, give it back, and set the accounts to read. |
| B-L03 | extensions/lark/syncjob/syncjob.go | New, Sync.Use, Sync.ConfigureSites, Sync.Loop, Sync.Tick, Sync.Handler | Run the due accounts, push documents and answer the knowledge base. |
| B-L03 | extensions/lark/syncstore/syncstoretest/syncstoretest.go | New, Records.StorageRequest, Records.RecordsGet, Records.RecordsScan, Records.RecordsCommit, Records.Put | Used by tests only. |
| B-L03 | larksync/service_store.go | runStore.Cursors, runStore.Index, runStore.OutboxAfter, runStore.Commit | Give a run its binding's part of the hub's tables. |
| B-L03 | extensions/lark/syncstore/syncstore.go | New, Store.For, account.Cursors, account.Index, account.OutboxAfter, account.Commit, Store.OutboxAfter, Store.Page, Store.Forget, Store.Prune | One store per process, and each account's part of it. A run over the commit limits goes through a journal. |
| A-L07 | larksync/reader.go | TokenFromURL, MessageFingerprint | Pass the shared link and fingerprint rules on to the knowledge base. |
| B-L04 | extensions/lark/syncread/sites.go | BindingSites, Sites.Allows | Check exact hosts and denied suffixes before queuing links and when verifying canonical targets. |
| B-L04 | extensions/lark/syncread/syncread.go | Syncer.ResolveUserNames, Syncer.ResolveNamesWithFallback, Syncer.Media | Resolve names and attachments within the same grant. |
| B-L05 | larksync/service.go | NewService, Service.PrimaryTier | Share the primary bot and expose its access tier. |
| B-L05 | larksync/service_connector.go | Service.Connector, syncConnector.ID, syncConnector.Name, syncConnector.Manifest, syncConnector.Changes, syncConnector.ArchiveMedia | Publish one archive connector for committed rows. |
| B-L05 | larksync/service_connector.go | syncConnector.ItemSource, syncItems.Items, syncItems.DocTitle, syncConnector.Status, syncConnector.SourceSyncIncidents, syncConnector.QueueSourceSyncNotices | Project knowledge items, incidents and sync notices. |
| B-L05 | larksync/service_routes.go | Service.Routes, api.HandleFunc("GET " + base), api.HandleFunc("PUT " + base) | Read and update settings under base /api/v1/bots/feishu/sync. |
| B-L05 | larksync/service_routes.go | api.HandleFunc("POST " + base + "/bots"), api.HandleFunc("POST " + base + "/bots/{bot}/register"), api.HandleFunc("POST " + base + "/bots/{bot}/scopes"), api.HandleFunc("DELETE " + base + "/bots/{bot}") | Create, register, scope or remove sync apps. |
| B-L05 | larksync/service_routes.go | api.HandleFunc("POST " + base + "/bots/{bot}/authorize"), api.HandleFunc("POST " + base + "/bots/{bot}/authorize/poll"), api.HandleFunc("POST " + base + "/oauth") | Resolve device or OAuth authorization once per pending request. |
| B-L05 | larksync/service_routes.go | api.HandleFunc("PUT " + base + "/bindings/{key}"), api.HandleFunc("DELETE " + base + "/bindings/{key}"), api.HandleFunc("POST " + base + "/bindings/{key}/run") | Update or revoke a binding and dispatch a manual run through the same run guard. |
| B-L03 | larksync/service_run.go | Service.Loop | Schedule due bindings and reminders once per service. |
| B-L05 | extmgr/larksync_host.go | larkSyncHost.HasSettings, larkSyncHost.Setting, larkSyncHost.PutSetting, larkSyncHost.SyncStore, larkSyncHost.SealSecret, larkSyncHost.OpenSecret | Keep settings, the index and sealed secrets in host storage. |
| B-L05 | extmgr/larksync_host.go | larkSyncHost.PrimaryApp, larkSyncHost.PrimaryTokens, larkSyncHost.Registrar, larkSyncHost.RegisteredDomain, larkSyncHost.CanWrite | Use the active primary client and check write access. |
| B-L05 | extmgr/larksync_host.go | larkSyncHost.RunContext, larkSyncHost.Logf, larkSyncHost.BotLang, larkSyncHost.UserLang, larkSyncHost.Audit, larkSyncHost.KBKick | Use the manager lifetime, audit and archive queue. |
| B-L06 | extmgr/larksync_host.go | larkSyncHost.EmitLarkMessages | Pass committed metadata to the one event publisher. |
| B-L05 | extmgr/larksync_host.go | larkSyncHost.PushLocalized, larkSyncHost.IsMember | Respect membership and localization. |
| B-L05 | extmgr/larksync_host.go | Manager.larkSync, Manager.larkSyncRoutes, Manager.larkSyncConnector, Manager.larkSyncLoop, Manager.larkSyncPrimaryTier | Reuse the same manager service for routes, connector, polling and tier. |
| B-L05 | extmgr/larksync_host.go | larkSyncHost.UpdateSettingWithPushes, larkSyncHost.BodylessKBItems | Keep notifications atomic with settings and filter bodyless archive items. |
| B-L06 | extmgr/lark_events.go | Manager.emitLarkMessages, extensions.larkMessagesWanted, larkMessageEventPages | Check subscriptions and grants, then page metadata by binding. |

### Bot transport, cards and chat

| Step | Site | Entries | Responsibility |
| --- | --- | --- | --- |
| B-L06 | feishubot/api.go | New, NewWithTokens, Client.WithHTTP, Client.WithNow, Client.WithWriteRate, Client.WithLogf, Client.AppID, Client.Domain | Create the app client and preserve its cloud, token source, clock, logger and write pacer settings. |
| B-L06 | feishubot/api.go | NewHTTPStatusError, HTTPStatusError.Error, HTTPStatusError.Unwrap, HTTPStatusError.HTTPStatus, NewMissingRealtimeEndpointError, MissingRealtimeEndpointError.Error, MissingRealtimeEndpointError.ResponseKeys | Keep HTTP failures distinct from missing meeting endpoints. |
| B-L06 | feishubot/api.go | Client.BotInfo, Client.Send, Client.SendUser, Client.Reply, Client.React, Client.Unreact | Use the active client for bot identity, sends, replies and reactions. |
| B-L06 | feishubot/api.go | Client.ChatKind, Client.InChat | Check the destination type and the bot's membership with the active app. |
| B-L06 | feishubot/api.go | Client.Pin, Client.Unpin, Client.Pins, Client.Recall, Client.UpdateCard, Client.Message, Client.MessageCardContent, Client.UserName, Client.Resource | Maintain pins, read resources and update or recall the identified message. |
| B-L08 | feishubot/api.go | Client.BotJoin, Client.BotLeave, Client.BotEvents, Client.MeetingGet, Client.RealtimeEndpoint, Client.RealtimeEndpointAsUser | Use the reserved meeting session and its chosen audio identity. |
| B-L06 | feishubot/group_messages.go | Client.GroupMessagesAsUser | Find the original open message id in a bounded group window using the owner grant. |
| B-L06 | feishubot/document_comment.go | Client.ReadDocumentComment, Client.ReplyDocumentComment | Read and reply to the targeted document comment through the bot client. |
| B-L06 | feishubot/conn.go | NewConn, Conn.State, Conn.Run | Run one connection and acknowledge each assembled callback. |
| B-L06 | extensions/lark/bot/connection.go | connection.Run | Run the candidate extension connection with heartbeats, fragmentation, reconnect and confirm-before-ack. |
| B-L06 | extensions/lark/bot/service.go | New, Service.Run, WithDomain, WithReceiveTimeout, WithPressTimeout, WithLanguage, WithPingInterval, WithWait, WithClock, WithLogf | Build and run the candidate bot service against the host and identity seams, with timing hooks. |
| B-L06 | extensions/lark/bot/send.go | Service.ChannelHandler, platformError.Error | Answer channel.send and channel.edit with per-segment receipts, media upload and card/text updates. |
| B-L06 | feishubot/register.go | NewRegistrar, Registrar.WithHost, Registrar.Begin, Registrar.BeginWith, Registrar.Poll | Register one app or add scopes to that app, then poll its ticket. |
| B-L06 | feishubot/configure.go | Client.AutoConfigure, Client.ConfigureMeeting | Configure callbacks and meeting scopes for that app. |
| B-L06 | feishubot/user_access.go | Client.WithConsole, Client.ConfigureUserAccess, Client.GrantedUserScopes, Client.BotChats | Configure and read user scopes on the correct cloud. List a bounded set of groups with the bot's tenant token. |
| A-L06 | feishubot/frame.go | UnmarshalFrame | Keep the client entry point and alias the frame and header types. |
| A-L06 | extensions/lark/botcodec/internal/wire/types.go | PayloadType.Valid | Identify known payload types without discarding future values. |
| A-L06 | extensions/lark/botcodec/frame.go | Frame.Header, Frame.HeaderInt, Frame.Marshal, UnmarshalFrame | Preserve the frame bytes and header order, including unknown payload types. |
| A-L06 | extensions/lark/botcodec/botcard.go | CardEntityContent | Encode a card entity reference as interactive message content. |
| A-L06 | extensions/lark/botcodec/cardkit.go | CardCreate, CardUpdate, CardStream, CardSettings, CardKitShouldDisableGlobally, CardKitTransientCode, CardKitSequenceCode, CardUpdateUneditableCode, NextCardKitSeq | Format card writes with escaped element paths, stable sequence keys, monotonic sequence generation, and CardKit error classification. |
| A-L06 | extensions/lark/botcodec/image.go | ImageUpload | Format the filename and multipart body with the detected extension. |
| A-L06 | extensions/lark/botcodec/quota_pause.go | QuotaPausedError.Code, QuotaPausedError.ResumeAt, QuotaPausedError.Error, NewQuotaPause, QuotaPause.Allow, QuotaPause.RecordSuccess, QuotaPause.RecordRefusal, QuotaPause.Remaining, NewWritePacer, WritePacer.WithWait, WritePacer.Wait, IsWriteMethod | Pause outbound calls on monthly quota exhaustion with exponential backoff and pace write calls with a token bucket. |
| A-L06 | extensions/lark/botcodec/retry_wait.go | RetryWait, RetryAfterDelay, RetryAfterDelayAt, WSEndpointAuthRejected, ClampWSReconnectPolicy, WSReconnectDelay, SafeTopLevelKeys, FlexInt64.UnmarshalJSON, FlexInt64.Int64, FlexString.UnmarshalJSON, FlexString.String, FlexID.UnmarshalJSON, FlexID.String | Compute retry waits and WebSocket reconnect delays from rate-limit, auth-rejection and ClientConfig signals, sanitize diagnostic keys, and decode flexible wire fields. |
| B-L06 | feishubot/image.go | Client.UploadImage | Upload once through the current bot. |
| B-L12b | feishubot/cardkit.go | Client.CardCreate, Client.CardUpdate, Client.CardStream, Client.CardSettings | Use one increasing sequence and stable UUID per entity write. |
| B-L12b | feishubot/cot.go | Client.CotCreate, Client.CotAppend, Client.CotComplete | Append and complete the same native agent message. |
| B-L12c | feishubot/source_answer.go | Client.AnswerContent | Choose inline text or a single uploaded answer. |
| B-L07 | message.go | core.FeishuMessage | Check the recipient and claim before routing. |
| B-L07 | card_actions.go | core.FeishuAction | Handle interaction, held read, batch, review, navigation, start and stop callbacks with current ownership. |
| B-L12a | menu.go | core.FeishuMenu | Accept owner menu keys through the command queue. |
| B-L12a | chat_state.go | core.FeishuRecalled, core.FeishuOwner, core.FeishuView, chatBook.Loaded, chatBook.Now | Apply recall and pairing to the current chat book. |
| B-L12a | chat_state.go | core.ResolvePVactBinding | Resolve a pvact press to the exact card-message thread binding and feature switches; never fall back to the current target. |
| B-L07 | chat_state.go | chatBook.Card, chatBook.KeepCard, chatBook.Cards, chatBook.CardRef, chatBook.ProposalFor, chatBook.NoteEnded, chatBook.Bound | Keep interaction, proposal and end references. |
| B-L11 | chat_state.go | chatBook.Board, chatBook.SetBoard, chatBook.Companions, chatBook.SetCompanions | Read or replace the standing board and companion list. |
| B-L12a | chat_state.go | chatBook.Pairing | Track the active pairing. |

### Assistant layer, supervision and output

| Step | Site | Entries | Responsibility |
| --- | --- | --- | --- |
| B-L12a | layer.go | New, Layer.Status, Layer.Features | Create the shared layer and read chat features. |
| B-L12a | layer.go | host.Lang, host.AnswerLanguage, host.WebBase, host.TodoLink, host.SessionLink, host.OpenLinkButton, host.FeishuCardChartsEnabled, host.Offline, host.Unreachable, host.Answered | Work out languages, links, the chart switch and error kinds in the module, without asking the core. |
| B-L12c | layer.go | Layer.Post, Layer.Note, Layer.Reply, Layer.UpdateCard | Use the existing host transport for posts, notes, replies and edits. |
| B-L07 | layer.go | Layer.AnswerCards | Render answer cards for the current interaction. |
| B-L10 | layer.go | Layer.ThreadPost | Deliver the bound task line once. |
| B-L12b | layer.go | Layer.TurnProgress, Layer.TurnFolded, Layer.TurnRecalled, Layer.TurnAnswer, Layer.Wait, Layer.TurnProgressAfter, Layer.TurnProgressIdle | Keep progress, final output, folding, recall and draining under the same run. |
| B-L11 | layer.go | Layer.WorkbenchCommand, Layer.WorkbenchNav, Layer.WorkbenchInboxAction, Layer.WorkbenchDraftCard, Layer.HomeCard | Gate /home, /today, /inbox, navigation and draft actions on workbench state. |
| B-L07 | layer.go | Layer.Message, Layer.Action, Layer.CardsWaiting | Handle one admitted message or card response. |
| B-L12a | layer.go | Layer.Menu, Layer.Owner, Layer.Recalled, Layer.View, Layer.StatusKept, Layer.ForgetStatus, Layer.Unpaired, Layer.LegacyRuns, Layer.Book | Dispatch commands and preserve pairing, recall, status and chat state. |
| B-L10 | layer.go | Layer.Route, Layer.SetTarget, Layer.RememberThread, Layer.RememberTopicSession, Layer.Send, Layer.TopicAnchor | Resolve targets, topic anchors and remembered sessions before sending. |
| B-L12a | commands.go | botMessage.Target, botMessage.Route, botMessage.Follow, botMessage.InThread, botMessage.Reply, botMessage.Once, botMessage.Waiting, botMessage.TurnPending, botMessage.Stop, botMessage.Draw | Say where a message goes, stop its turn and draw the bot's cards for the shared commands (`botcard.RunCommand`), which own the rules. |
| B-L11 | layer.go | Layer.CardNudged, Layer.NudgeTick | Schedule nudges against existing card progress. |
| B-L07 | layer.go | Layer.AskAnnounced, Layer.AskPost, Layer.AskWanted, Layer.AskEnded, Layer.AskDetached, Layer.AskBack, Layer.AsksCatchUp, Layer.AskSessionVerified, Layer.AskCard, Layer.AnsweredCard | Reconcile pending questions by interaction ID, including delayed and detached cards. |
| B-L12b | core.go | workerGroup.Add, workerGroup.Done, runLive.Abort, runLive.NextTurn | Drain in-flight work and retire the previous live cursor. |
| B-L10 | thread_open.go | Layer.DecideTopicTodo | Decide against the existing topic and task. |
| B-L10 | guest.go | Layer.Guest, Layer.GuestToolCall, Layer.GuestTick | Constrain guest tools, timing and output to the guest conversation. |
| B-L10 | guest_cot.go | Layer.GuestToolStep | Update only that guest turn. |
| B-L10 | handoff.go | Layer.Handoff, Layer.HandoffTools, Layer.HandoffToolCall, Layer.HandoffDecided, Layer.HandoffTick | Resume a held reply by decision ID. |
| B-L11 | layer_board.go | Layer.BoardChanged, Layer.WorkbenchOn, Layer.WorkbenchStamp, Layer.DivertNotices | Maintain the standing card or divert notices to an active companion. |
| B-L11 | layer_board.go | Layer.SetBoardTimer, Layer.HoldBoard, Layer.NoticesState, Layer.NoticesPolled, Layer.RefreshBoard | Coordinate board refresh and notice polling. |
| B-L11 | task_digest.go | keyedCoalescer[E].Add, Layer.TaskDigestMirror | Fold task notifications into the matching digest. |
| B-L12c | push.go | Layer.PushKeyed, Layer.TodoReminder, Layer.Mirror, Layer.MirrorPost, Layer.AgentDone | Preserve delivery keys across reminders, mirrors and agent completion. |

### Meetings the owner selects

The host checks the signed-in owner device in `server/internal/extmgr/bots_meeting_join.go`. Under
`/api/v1/meetings/lark`, B-L08 owns `POST /join`, `GET /join/{id}` and `GET /upcoming`. Reading the calendar
never schedules a join. B-L09 owns `POST /calendar-grant` through the same user grant that sync and meeting audio
use. An extension cannot authorize itself or bypass the host's caller check.

| Step | Site | Entries | Responsibility |
| --- | --- | --- | --- |
| B-L08 | meetingbot/meeting_join.go | Service.JoinByNumber, Service.JoinByNumberFor, Service.JoinStatus, Service.SetJoinRetry | Track a typed number or calendar selection through one cancellable wait. Preserve its expiry and status across retries. |
| B-L08 | meetingbot/meeting_join.go | Service.ForgetOwner, Service.StopWaits | Cancel retained joins and clear the previous owner's calendar and identity cache on unpairing. End the waits when joining is switched off. |
| B-L08 | feishubot/meeting_join.go | Client.BotJoinByNumber, Client.BotMessage | Keep number-based refusals distinct from invite retries. Key the in-meeting announcement by UUID. |
| B-L08 | extmgr/larkmeeting_host.go | larkMeetingHost.Setting, larkMeetingHost.PutSetting, larkMeetingHost.SealSecret, larkMeetingHost.OpenSecret, larkMeetingHost.MeetingJoinGen, larkMeetingHost.MeetingsSettingsKnown | The host persists pending joins and seals meeting passwords for recovery. It reports the joining generation its settings keep, and whether they could be read. |
| B-L08 | meetingbot/meeting_join.go | Service.Upcoming | List current and upcoming meetings for the paired owner only. |
| B-L08 | feishubot/meeting_join.go | Client.CalendarPrimaryAsUser, Client.CalendarMeetingsAsUser, Client.CalendarSeriesAsUser, Client.CalendarEventAsUser | Read the owner's primary calendar, a series' occurrences and one event with the supplied user token. Leave refresh to the binding. |
| B-L08 | meetingbot/meeting_provider.go | Service.MeetingProvider, feishuProvider.ID, feishuProvider.Binding, feishuProvider.Calendar, feishuProvider.Event, feishuProvider.Series, feishuProvider.ParseMeeting, feishuProvider.CheckPasscode, feishuProvider.Join, feishuProvider.JoinStatus, feishuProvider.StopJoin, feishuProvider.Holds, feishuProvider.TellOwner | Serve the meetings layer through the owner's picks and waits, under the joining generation read when each acts. |
| B-L09 | meetingbot/meeting_join.go | Service.AskCalendarGrant | Join or start the owner's calendar authorization. |
| B-L09 | meetingbot/meeting_provider.go | feishuProvider.AskCalendarGrant | Ask for the calendar authorization through the same grant. |
| B-L09 | extmgr/larkmeeting_host.go | ownerCalendarToken, larkMeetingHost.pairedGrants, larkMeetingHost.OwnerCalendarToken | Check the complete calendar scope set through the primary grant holder. |
| B-L09 | extmgr/larkmeeting_host.go | larkMeetingHost.OwnerCalendarGrantLink, larkMeetingHost.CanAskOwnerCalendar, larkMeetingHost.CalendarGrantReason, larkMeetingHost.AskOwnerCalendarGrant | Keep a pending grant lookup read-only and delegate explicit requests to the shared poller or browser OAuth fallback. |
| B-L09 | larksync/meeting_grant.go | Service.OwnerAskLink, Service.CanAskOwner, Service.CanAskOwnerInBrowser, Service.AskOwnerInBrowser | Check device or browser grant availability, start browser OAuth for calendar scope, and return a pending link for the matching owner and scope. |

### Meeting capture and materials

| Step | Site | Entries | Responsibility |
| --- | --- | --- | --- |
| B-L08 | meetingbot/service.go | NewService, Service.SetIntervals, Service.SetStatusPollInterval, Service.SetAutoLeaveTimeouts, Service.SetClock, Service.Wait | Create and drain one service with the configured polling and inactivity limits. |
| B-L08 | meetingbot/service.go | Service.SetAudioRetryDelay, Service.SetRealtimeRefusal, Service.SetVoiceOutdatedDelays | Keep retry and refusal state on the owning service. |
| B-L08 | meetingbot/service.go | Service.Start, Service.WaitRestored, Service.OnInvite, Service.OnEnded, Service.SetAttendance | Recover, join, change attendance or end the existing session. |
| B-L08 | meetingbot/session.go | session.SupportsSpeak | Report the live session speaking capability. |
| B-L08 | meetingbot/voice.go | Service.SetVoiceTimings | Apply timings to the live voice loop. |
| B-L09 | meetingbot/audio_ext.go | audioUplink.SupportsSpeak, audioUplink.UplinkSampleRate, audioUplink.SpeakStart, audioUplink.WriteAudio, audioUplink.UpdateText, audioUplink.SpeakEnd, audioUplink.Clear | Keep uplink audio, text and clearing bound to one utterance. |
| B-L09 | meetingbot/time_align.go | captionClock.SetAudioAnchor, captionClock.RawSeconds, captionClock.CaptionSpan, captionClock.ObserveHubLine, captionClock.MaybeCalibrate, captionClock.CalibrateFinal | Map captions to the same capture timeline across recovery. |
| B-L09 | meetingbot/id.go | RecordingID | Reuse the deterministic recording ID for a meeting. |
| B-L09 | meetingbot/card.go | Service.SetCardInterval, Service.SetCardRetryDelays, Service.OnMinutesReady | Serialize live edits and the final minutes update by recording ID. |
| B-L09 | feishubot/meeting_material.go | ParseFeishuDocURL, Client.ReadSharedDoc, Client.ReadSharedDocAsUser, ClassifyMaterialError | Read shared material only through the selected authorized identity. |
| B-L09 | larksync/meeting_grant.go | Service.OwnerToken, Service.AskOwner, Service.AwaitOwner | Resume one pending grant and join its waiters. Reuse the sync token holder. |
| B-L08 | extmgr/larkmeeting_host.go | larkMeetingHost.BotClient, larkMeetingHost.MeetingsEnabled, larkMeetingHost.Capture, larkMeetingHost.HasMeetingAudio, larkMeetingHost.DialMeetingAudio, larkMeetingHost.DialVoice, larkMeetingHost.VoiceFeatures | Check enablement and use the manager capture and audio services. |
| B-L08 | extmgr/larkmeeting_host.go | wsMeetingAudioConn.Read, wsMeetingAudioConn.WriteText, wsMeetingAudioConn.WriteBinary, wsMeetingAudioConn.Close | Close the session transport once. |
| B-L08 | extmgr/larkmeeting_host.go | larkMeetingHost.MeetingPreferences, larkMeetingHost.RunContext, larkMeetingHost.Logf, larkMeetingHost.UserLang, larkMeetingHost.UserLocation, larkMeetingHost.WebBase, larkMeetingHost.DecorateOwnerCard, larkMeetingHost.Audit, larkMeetingHost.IsMember | Use host preferences, lifetime, localized cards, audit and membership checks. |
| B-L09 | extmgr/larkmeeting_host.go | larkMeetingHost.grants, larkMeetingHost.OwnerMeetingToken, larkMeetingHost.AskOwnerMeetingGrant, larkMeetingHost.AwaitOwnerMeetingGrant | Delegate owner access to the existing grant service, only for the owner paired now with joining on. |
| B-L08 | extmgr/larkmeeting_host.go | Manager.meetingRunContextLocked, Manager.larkMeeting, Manager.larkMeetingStart, Manager.meetingProviders, Manager.revokeMeetings | Start and recover through the one manager-owned service. Hand the meetings layer its provider, and drop its bookings when joining is turned off or the owner changes. |

## Updating this inventory

Run `go test -count=1 -run '^TestLarkMigrationInventory$' ./internal/modules/lark` from `server/`.
List files once under a step and its exact state domain. List entries by site and separate names with a comma and
space. Include exported module and extension functions and methods, all functions in the nine host files, provider slots,
registration calls, routes and dispatch cases. In the manager's other files, list the file and its Lark routes. The
shared bot handler's event switch is listed too. The test reads all of `server/internal` and `server/extensions/lark`.
A new manager file fails it by name, by import or by declaration, including the types in its signatures and fields, so
renaming a file does not hide it. A migration that creates a Lark table also needs an owner.
Update the tables in the same PR that moves or removes a source. Check both old and new paths before transferring state.

## Successor wiring entries

The verified-successor source rule, owner-gated connector registration and pre-handover token check added for the
sync handover; the candidate stays unregistered in production.

| Step | File | Entries | Responsibility and handoff |
| --- | --- | --- | --- |
| B-L05 | extmgr/larksync_host.go | larkSyncHost.SyncSuccessor, larkSyncHost.SwitchLock, Manager.successorRule, syncRuntime.Record, syncRuntime.Proc, syncRuntime.Apply, syncRuntime.StopRuntime, syncRuntime.Backend, syncRuntime.VerifyToken | Answer the sync service's successor port through the normal runtime, storage run and connector paths; the rule only reads the saved owner and verified source. SwitchLock queues the whole handover against package replacement, upgrade and uninstall. |
| B-L13 | all/lark.go | botport.Provider.SyncSuccessor, botport.Provider.BotSuccessor, capabilitywire.SuccessorDecl.Capability@channel, capabilitywire.SuccessorDecl.Capability@connectors, capabilitywire.SuccessorDecl.Point@channel, capabilitywire.SuccessorDecl.Point@connectors, capabilitywire.SuccessorDecl.ExtensionID@channel, capabilitywire.SuccessorDecl.ExtensionID@connectors, capabilitywire.SuccessorDecl.ContributionID@channel, capabilitywire.SuccessorDecl.ContributionID@connectors, capabilitywire.SuccessorID, capabilitywire.ContributionID, larkext.Program | Declare the sync and bot successor extensions, capabilities and reserved contributions once, from the Lark module composition. |
| B-L03 | larksync/service_switch.go | syncRecords.RecordsCommit | Adapt the host wire records to the extension store's commit batch during the handover copy. |
