// Wave 12-3b Codex Send-now state machine: deliver the first/unique queued
// message immediately, steering the running turn or starting the stored
// submission on a paused/idle thread. The displayed revision comes from the click.
package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CodexSendNowDeps is the locked node state Send-now reads and mutates. Each
// accessor copies under the same lock the original code held.
type CodexSendNowDeps interface {
	ThreadSnapshot() (thread, turnID, endedTurn string)
	// TurnStarted records the turn Codex started and marks the conversation busy.
	TurnStarted(id string)
	DisplayedQueue() (string, *QueueRecovery)
	RememberTexts(thread string, texts []string, revision string)
	RememberQueue(ctx context.Context, thread string)
	// A missing steer receipt never authorizes deleting the queued input.
	SendNowDoubt(thread string) (submissionID, clientMsgID string, steerUnknown bool)
	SetSendNowDoubt(thread, submissionID, clientMsgID string, steerUnknown bool)
}

// CodexSendNow runs the Send-now flow for one assistant conversation. A nil
// error means the queue or turn changed and the caller announces it.
func CodexSendNow(ctx context.Context, call CodexQueueCallFunc, d CodexSendNowDeps) error {
	thread, turnID, endedTurn := d.ThreadSnapshot()
	if thread == "" {
		return queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	// Read the unknown-delivery state before any queue read: a read failure
	// while removal is unconfirmed must keep delivered="unknown", not report
	// "none" and invite another steer (#44285).
	doubtID, doubtCID, steerUnknown := d.SendNowDoubt(thread)
	revision, recovery := d.DisplayedQueue()
	entries, err := ListCodexQueue(ctx, call, thread)
	if err != nil {
		if doubtID != "" {
			return inDoubtRefusal("Persona could not check the pending Codex delivery: " + err.Error())
		}
		return queueRefusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	if steerUnknown && doubtID != "" {
		if !codexQueueHasID(entries, doubtID) {
			d.SetSendNowDoubt(thread, "", "", false)
			rememberCodexQueueTexts(d, thread, entries)
			return pendingQueueRefusal("The previous message has left the queue. Check the conversation before sending again.", "codex_queue_departed")
		}
		return inDoubtRefusal("Codex did not confirm delivery. Check the conversation before sending again.")
	}
	if doubtID != "" && !codexQueueHasID(entries, doubtID) {
		return reconcileSendNowDoubt(ctx, call, d, thread, doubtID, doubtCID, entries)
	}
	if len(entries) == 0 {
		rememberCodexQueueTexts(d, thread, entries)
		return queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	// Compare the immutable click, never a newer projection. A retry may
	// finish deleting only its already acknowledged ID, even after a move.
	entry := entries[0]
	if revision == "" || revision != CodexQueueRevision(thread, entries) || entry.Text() == "" {
		rememberCodexQueueTexts(d, thread, entries)
		if doubtID != "" {
			return inDoubtRefusal("Check the pending delivery against the current queue.")
		}
		return queueRefusal("send_now_unrecognized", "The queued head cannot be identified safely.", map[string]any{"reason": "codex_head_changed"})
	}
	if doubtID != "" {
		return reconcileSendNowDoubt(ctx, call, d, thread, doubtID, doubtCID, entries)
	}
	activeTurn := turnID != "" && turnID != endedTurn
	interrupted := false
	if !activeTurn {
		if id, paused, ok := CodexTurnState(ctx, call, thread); ok {
			interrupted = paused
			if id != "" {
				activeTurn, turnID = true, id
			}
		}
	}
	if !activeTurn && !interrupted {
		return queueRefusal("send_now_unsupported",
			"the Codex turn just ended, so Send now cannot steer into it without starting a new turn", nil)
	}
	if activeTurn {
		if perr := entry.SteerInputsValid(); perr != nil {
			return perr
		}
	}
	// Finish only the selected input's move before committing to a steer or
	// start. Its surviving ID also owns any subsequent delivery doubt.
	entry, err = recovery.prepareSend(ctx, call, d, thread, entries)
	if err != nil {
		return err
	}
	if activeTurn {
		steerFields := map[string]any{
			"threadId":       thread,
			"expectedTurnId": turnID,
			// Forward every original input item (text, image, file/video
			// references) in order. The planner validated them; never rebuild
			// from Text(), which would drop attachments and captions.
			"input": entry.Inputs(),
		}
		// Keep the original client message identity on the steer too.
		if cid := entry.ClientUserMessageID(); cid != "" {
			steerFields["clientUserMessageId"] = cid
		}
		steerParams, _ := json.Marshal(steerFields)
		if err := ctx.Err(); err != nil {
			return err
		}
		// Record before writing so a runner handover during the call is conservative.
		d.SetSendNowDoubt(thread, entry.ID(), entry.ClientUserMessageID(), true)
		if err := call(ctx, "turn/steer", steerParams, nil); err != nil {
			var rejected *nodekit.CodexError
			if errors.As(err, &rejected) {
				d.SetSendNowDoubt(thread, "", "", false)
				return err
			}
			return inDoubtRefusal("Codex did not confirm delivery. Check the conversation before sending again.")
		}
		d.SetSendNowDoubt(thread, entry.ID(), entry.ClientUserMessageID(), false)
		if err := deleteCodexSubmission(ctx, call, thread, entry.ID()); err != nil {
			return inDoubtRefusal("the Codex message was sent into the running turn but could not be removed from its queue: " + err.Error())
		}
		// The delete receipt alone is not enough: verify the submission is actually gone, as the
		// shared driver does, so a stale entry cannot be delivered again at turn end.
		after, lerr := ListCodexQueue(ctx, call, thread)
		if lerr != nil {
			return inDoubtRefusal("the Codex message was steered in but Persona could not verify its queue removal: " + lerr.Error())
		}
		if codexQueueHasID(after, entry.ID()) {
			return inDoubtRefusal("the Codex message was steered in but the queue still lists it")
		}
		d.SetSendNowDoubt(thread, "", "", false)
		rememberCodexQueueTexts(d, thread, after)
		return nil
	}

	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	startParams, _ := json.Marshal(map[string]any{
		"threadId":           thread,
		"queuedSubmissionId": entry.ID(),
	})
	if err := call(ctx, "thread/queue/start", startParams, &started); err != nil {
		var rejected *nodekit.CodexError
		if errors.As(err, &rejected) {
			return queueRefusal("send_now_unsupported", rejected.Error(), nil)
		}
		return err
	}
	d.TurnStarted(started.Turn.ID)
	d.RememberQueue(ctx, thread)
	return nil
}

// reconcileSendNowDoubt resolves a previously steered submission whose queue
// removal was unconfirmed. The steer already succeeded, so it must never be
// sent again: this only re-checks the queue and finishes the delete. Other
// entries are left untouched and the next Send-now click handles them.
func reconcileSendNowDoubt(
	ctx context.Context,
	call CodexQueueCallFunc,
	d CodexSendNowDeps,
	thread, doubtID, doubtCID string,
	entries []CodexQueueEntry,
) error {
	if !codexQueueHasID(entries, doubtID) {
		// Codex drained the entry (turn end) or the earlier delete landed;
		// the acknowledged steer is the delivery record.
		d.SetSendNowDoubt(thread, "", "", false)
		rememberCodexQueueTexts(d, thread, entries)
		return nil
	}

	if err := deleteCodexSubmission(ctx, call, thread, doubtID); err != nil {
		// The delete response may have been lost while the server removed the
		// row. Re-list before giving up: an absent entry means it is done.
		after, lerr := ListCodexQueue(ctx, call, thread)
		if lerr == nil && !codexQueueHasID(after, doubtID) {
			d.SetSendNowDoubt(thread, "", "", false)
			rememberCodexQueueTexts(d, thread, after)
			return nil
		}
		d.SetSendNowDoubt(thread, doubtID, doubtCID, false)
		return inDoubtRefusal("the Codex message was steered in but its queue removal is still unconfirmed: " + err.Error())
	}

	after, lerr := ListCodexQueue(ctx, call, thread)
	if lerr != nil {
		d.SetSendNowDoubt(thread, doubtID, doubtCID, false)
		return inDoubtRefusal("the Codex message was steered in but Persona could not verify its queue removal: " + lerr.Error())
	}
	if codexQueueHasID(after, doubtID) {
		d.SetSendNowDoubt(thread, doubtID, doubtCID, false)
		return inDoubtRefusal("the Codex message was steered in but the queue still lists it")
	}
	d.SetSendNowDoubt(thread, "", "", false)
	rememberCodexQueueTexts(d, thread, after)
	return nil
}

func deleteCodexSubmission(ctx context.Context, call CodexQueueCallFunc, thread, submissionID string) error {
	deleteParams, _ := json.Marshal(map[string]any{
		"threadId":           thread,
		"queuedSubmissionId": submissionID,
	})
	return call(ctx, "thread/queue/delete", deleteParams, nil)
}

func codexQueueHasID(entries []CodexQueueEntry, id string) bool {
	for _, e := range entries {
		if e.ID() == id {
			return true
		}
	}
	return false
}

func rememberCodexQueueTexts(d CodexSendNowDeps, thread string, entries []CodexQueueEntry) {
	d.RememberTexts(thread, ListedCodexQueueTexts(entries), CodexQueueRevision(thread, entries))
}

// inDoubtRefusal keeps delivered="unknown": the steer may have arrived.
func inDoubtRefusal(message string) error {
	return pendingQueueRefusal(message, "codex_queue_pending")
}

func pendingQueueRefusal(message, reason string) error {
	return queueRefusal("send_now_in_doubt", message, map[string]any{"delivered": "unknown", "reason": reason})
}

// queueRefusal matches the node refusal envelope: delivery is never "none"
// because the message was not completed through this path.
func queueRefusal(code, message string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	if _, ok := data["delivered"]; !ok {
		data["delivered"] = "none"
	}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}
