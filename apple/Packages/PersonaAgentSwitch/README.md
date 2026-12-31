# PersonaAgentSwitch

This package serves people switching a terminal Agent between Claude Code and Codex from an Agents chat. PR 2 can link
the `PersonaAgentSwitch` product and keep one `SwitchState` on the existing chat's serial owner. The package uses
`PersonaWire` for generated wire types, IDs, model ID validation and dates. It has no app, UI or networking dependency.

## Session and picker

Decode `AgentSwitchSessionFields` from a **complete** session row and adapt it to `SwitchSession`. Keep reducer state
separate per hub/account and conversation. Initialize `engineSwitchAdvertised` from `SwitchAccess.feature`
(`engine_switch`) in the current Hub's hello or health features and update it with that capability. An older Hub
without the flag keeps ordinary sends. Historical data remains readable if present.

Use `SwitchAccess` with the app's existing send/model affordances and resolved activity. It checks the terminal row,
engine pair and current launcher. The node still decides whether it can restart the terminal and find the transcript
folder and launcher. Busy Agents can accept a pick. Use the selected computer's launcher row and its model list to
build `SwitchLauncher`. `SwitchPick.resolve` uses the provider's engine first and its model list's engine when the
provider omits it. Pass a model row ID, a valid typed ID, or nil for the provider default. A locked provider accepts
its default. Supply only the chosen effort. Node validation decides whether it can use that effort.

`SwitchPick.needsConfirmation` uses the current scheduled engine and the existing confirmation preference. After
confirmation, resolve the selection again against the latest row and capabilities. Route picks on the running
launcher to the existing model controls. Selecting it to cancel a waiting engine switch first dispatches `.cancel`.

## ViewState and actions

| ViewState | Presentation |
| --- | --- |
| `.idle` | Show the running setup. |
| `.pending(target)` | Reflect the pick immediately while the modes write is in flight. |
| `.scheduled(pick)` | Show the target and that the next composer send can carry it out. A missing `recordedAt` means the pick was acknowledged and its complete row is on the way. |
| `.applied(target, session)` | The successor row confirms the new engine and launcher and carries the previous leg. |
| `.cancelled(target)` | A cancellation was acknowledged. |
| `.failed(target, reason)` | A confirmed refusal or rollback ended this attempt. |
| `canCancel`, `isCancelling`, `isReconciling`, `sending`, `failure` | Drive the cancel action and progress, including a failed edit to a pick that remains scheduled. Keep message delivery feedback in the outbox. |

Pass actions on the chat's serial owner. Effects identify the matching operation or the session to read.

- `.pick(pick, id:)` and `.cancel(id:)` yield `.postModes` with the original session and a typed body. POST it to
  `/api/v1/sessions/{mid}/{sid}/modes`. A pick uses `{launcher, from, model?, effort?}`. Cancellation sends
  `{launcher: current, from: current}`. Use the app's path escaping. Decode `SwitchModesResult` from the HTTP status
  and body or report `.uncertain` if transport loses the reply. Pass it to `.modesFinished` with the command's ID.
- `.refresh` requests a complete session read. Observe it and full session pushes using `.observe(row, revision:)`.
  Assign strictly increasing revisions to accepted snapshots on the chat owner. Discard detail reads superseded by
  a push or by a local write before you assign a revision. Feed the post-write refresh used for reconciliation.
  List summaries can omit the pending pick. Resolve those to full rows before observation.
- Feed the outgoing row and its announced successor; `.follow` moves the chat to the successor. A temporary
  `starting` row can already name the target while still using the outgoing ID. A cleared outgoing row can arrive
  before the successor. Recreate the reducer from the active row on reopening the chat.

## Outbox and message receipts

1. For a new owner-composer message, call `planSend(origin:id:)` with the existing client message ID. Other send
   origins use `.ordinary`. On `.waitForSwitch`, keep the message locally while the modes write or complete-row
   read settles. On `.handoff(intent)`, persist the intent alongside the original payload. Make the stored intent
   optional so older outbox entries decode as ordinary messages.
2. Before the first dispatch after an offline wait, refresh the complete row and pass the saved intent to
   `.beginSend`. It yields `.postHandoff` only while the same pick still waits on the same session. If the
   pick was cancelled, replaced or moved, keep the text available for review. The intent's timestamp distinguishes
   repeated picks of the same model. The Hub's message API accepts a boolean and checks the pick it currently holds,
   so another device can still race the client after its last read.
3. Wrap the original keyed message body in `SwitchMessageBody(_:applySwitch:)` for the existing POST encoder.
   Pass true for `.postHandoff`.
   The message goes to `POST …/messages` with its normal `client_msg_id` and app operation ID. Persist dispatch
   state with the payload. Give the transport time for the Hub's eight-minute switch-send deadline. It can deliver to the old engine
   while busy or queue there. Let the Hub enforce the text-only handoff when it can switch, including the case where
   a photo message goes to the busy old engine.
4. Decode `SwitchSendResult` and deliver it to the outbox and to `.sendFinished` with the same message ID.
   `.accepted(queued:waitsOnComputer:)` describes delivery only. The switch takes effect when the successor row
   joins the previous leg. For `.refused(_, restoreDraft: true)`, restore the original text and attachments after
   confirmed non-delivery. A photo refusal, open dialog or draft can leave the pick waiting. Refresh the row.
5. For a lost or uncertain response, keep the original path, body and operation ID and use the app's existing
   operation receipt and transcript echo reconciliation. Feed a matching echo as accepted into the reducer.
   An uncertain handoff can have switched engines while message delivery is still unknown. Consult a receipt or
   echo before any retry and keep a changed or cancelled intent for user review. The reducer gates new switch
   writes during an unresolved send on the original row. Outbox settlement belongs to the message ID even when
   a successor push has already moved the chat.

## Timeline and divider

Pass the active row and a source per session ID to `EngineTimeline.stitch`, using the transcript's stable item ID and
timestamp. Keep source pages in transcript order with their existing cursor and history generation. Each section
carries its session, engine and window. An ID is deduplicated within its source because two sessions can use the same
ID. For row identity across sections, use the source session and item ID. Render `visibleSections` and request
`next` on demand. Map `.unavailable` to the history notice and `.failed` to retry. Read and expand earlier
transcripts with their section's session ID. Apply normal generation checks to incoming pages after rewind or route
changes.

Use the existing context parser to pass the unescaped `kind`, attributes and body to `EngineHandoff`. A recognized
handoff supplies the divider's engines, optional model, resumed flag and expandable handoff text. It can appear in any
section, including an earlier one. Render it in place of the generic context chip after the transcript parser
identifies the handoff. Use `EngineHistoryRoute.activeSession` for links to parked legs, within the current Hub
and computer's listed rows.

The window partition follows Web and Android. It retains the whole transcript for sessions that occur once, splits
reused sessions at their strictly exclusive starts, and carries untimed items with adjacent timed items. Missing or
invalid history leaves the current transcript intact. The server's recorded launcher and row lineage remain the
authority for applying a switch.

## References and verification

- [Cross-client tracking](../../../spec/cross-client-tracking.yaml), `agent-engine-switch`.
- [Protocol](../../../docs/protocol/protocol.md#switching-a-running-agent-to-another-engine-engine_switch-5054),
  [Hub modes](../../../server/internal/hub/ultracode.go), [Hub send](../../../server/internal/hub/send.go),
  [node switch](../../../server/internal/node/sessionexec/switchflow/move.go) and [session wire](../../../server/internal/proto/session_wire.go).
- [Web picker](../../../web/src/lib/session-panel.ts), [Web modes client](../../../web/src/views/chat/SessionDialogs.tsx),
  [Web send](../../../web/src/views/shell/chat/ChatView.tsx) and [Web windows](../../../web/src/lib/engine-stretches.ts).
- [Android outbox transport](../../../android/core/hub/src/main/kotlin/persona/core/hub/HttpMessageTransport.kt) and
  [Android window projection](../../../android/core/domain/src/main/kotlin/persona/core/domain/lines/EngineHistoryWindows.kt).

Run `swift test -Xswiftc -warnings-as-errors` from this package.
