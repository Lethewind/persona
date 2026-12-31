//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
	"time"
)

func TestLimitFallbackRestoreKeepsOwnerSwitchBackToBackup(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	ctx := context.Background()
	const id = "main-chat"
	limitRow(r, id, usageLimitTurn(time.Now().Add(2*time.Hour)))
	r.s.limitFallbackTurnSettled(ctx, "server", id)
	batches, _ := limitFallbackBatches(limitFallbackState(t, r.s))
	if len(batches) != 1 {
		t.Fatalf("expected a fallback: %+v", batches)
	}
	b := batches[0]
	conversationSwitchTestDrive(t, r.s, b.ID, map[string]string{id: convswitch.Switched})
	// Use the owner's batch route, including a second switch with the backup's exact settings.
	for _, launcher := range []string{"third", "backup"} {
		body := fmt.Sprintf(`{"conversation_ids":["main-chat"],"launcher":%q,"permission_mode":"default"}`, launcher)
		code, raw := conversationSwitchTestCall(t, r.s, "POST", "/api/v1/assistant/conversation-switches", "", body)
		manual := conversationSwitchTestDecode(t, code, raw)
		conversationSwitchTestDrive(t, r.s, manual.BatchID, map[string]string{id: convswitch.Switched})
	}
	owner, err := r.d.LogicalConversation(ctx, "server", id)
	if err != nil {
		t.Fatal(err)
	}
	active, ok := owner.Active()
	if !ok || owner.Epoch != b.Items[0].ExpectedEpoch+3 || !models.SameConversationExecution(models.ExecutionNow("server", proto.Session{}, owner), b.Items[0].Target) {
		t.Fatalf("expected a new epoch with the original backup settings: %+v", owner)
	}
	runDueLimitRestore(t, r.s, b.ID)
	// Run another pass in case a return was scheduled. An owner message should
	// go to their explicitly selected physical session with its own handoff.
	r.s.logicalHistory().LogicalSweep(ctx)
	conversationSwitchTestStatus(t, r.s, b.ID)
	const msgID = "owner-after-reset"
	if err := r.s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": id, "text": "keep working here", "client_msg_id": msgID}, nil); err != nil {
		t.Fatal(err)
	}
	after, err := r.d.LogicalConversation(ctx, "server", id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Switch != nil || after.Epoch != owner.Epoch {
		t.Fatalf("automatic return superseded owner at epoch %d: current epoch=%d switch=%+v", owner.Epoch, after.Epoch, after.Switch)
	}
	waitFor(t, "owner input on their chosen backup", func() bool {
		r.s.logicalHistory().LogicalSweep(ctx)
		return len(sends.to(active.SessionID)) > 0
	})
	got := sends.to(active.SessionID)
	if len(got) != 1 || got[0]["client_msg_id"] != msgID {
		t.Fatalf("owner inputs on their chosen backup: %+v", got)
	}
}

func TestLimitFallbackExpiredReplayKeepsBegunOperation(t *testing.T) {
	r, sends := newLimitFallbackRig(t)
	ctx := context.Background()
	const id = "main-chat"
	limitRow(r, id, usageLimitTurn(time.Now().Add(2*time.Hour)))
	r.s.limitFallbackTurnSettled(ctx, "server", id)

	// Simulate a restart after the operation began and before its updated batch was saved.
	state := limitFallbackState(t, r.s)
	batch := &state.Batches[0]
	item := &batch.Items[0]
	op, err := r.d.ConversationSwitch(ctx, "server", id, item.OperationID)
	if err == nil && op != nil {
		item.Outcome = convswitch.Queued
		batch.Fallback.ResetsAt = time.Now().Add(-time.Second)
		batch.Fallback.RestoreAt = time.Now().Add(time.Minute)
		err = r.d.PutSetting(ctx, convswitch.SwitchesKey, state)
	}
	if err != nil || op == nil {
		t.Fatalf("expected a durable operation: %+v %v", op, err)
	}
	conversationSwitchTestDrive(t, r.s, batch.ID, map[string]string{id: convswitch.Switched})
	if got := conversationSwitchTestPreparations(r); len(got) != 1 {
		t.Fatalf("backup preparations: %+v", got)
	}
	if got := sends.to("prepared-chat-1"); len(got) != 1 || got[0]["client_msg_id"] != batch.Fallback.ContinueID {
		t.Fatalf("backup continuation: %+v", got)
	}
}
