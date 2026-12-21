package taskapp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

type fakeDetailedStopLossDevs struct {
	nodeInterrupted [][2]string
}

func (f *fakeDetailedStopLossDevs) BroadcastStopLossDetailed(_ context.Context, _ proto.StopLossSnapshot) (int, int, [][2]string) {
	return len(f.nodeInterrupted), 1, f.nodeInterrupted
}

func TestApplyStopLossEffectsDeduplicatesNodeInterruptsAndPreservesAllOwnerCards(t *testing.T) {
	ctrl := stoploss.NewController(nil)
	d, snap, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
		ID: "sl-dedup", Scope: proto.StopLossScopeMachine, Target: "box", Action: proto.StopLossActionCancel, Reason: "halt",
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	devs := &fakeDetailedStopLossDevs{
		nodeInterrupted: [][2]string{{"box", "s-node-already"}},
	}
	var mgrInterrupted []string
	interrupted, _ := ApplyStopLossEffects(
		t.Context(), ctrl, d, snap, devs,
		nil,
		func() []proto.Interaction {
			return []proto.Interaction{
				{ID: "ix-perm", MachineID: "box", SessionID: "s-perm", Kind: proto.IxPermission, ToolName: "Bash", Summary: "Delete production release and send announcement", ToolInput: json.RawMessage(`{"command":"delete prod release and send announcement"}`)},
				{ID: "ix-q", MachineID: "box", SessionID: "s-form", Kind: proto.IxQuestion, Fields: []proto.Field{{Key: "token", Label: "Token", Secret: true}}},
			}
		},
		func(m string) string { return m },
		func(context.Context) []proto.Session {
			return []proto.Session{
				{MachineID: "box", SessionID: "s-node-already", Launcher: "claude", Status: proto.StatusWorking, State: proto.StateWorking},
				{MachineID: "box", SessionID: "s-mgr-only", Launcher: "claude", Status: proto.StatusWorking, State: proto.StateWorking},
				{MachineID: "box", SessionID: "s-perm", Launcher: "claude", Status: proto.StatusWorking, State: proto.StateWorking},
				{MachineID: "box", SessionID: "s-form", Launcher: "claude", Status: proto.StatusWorking, State: proto.StateWorking},
			}
		},
		func(_ context.Context, sess proto.Session) stoploss.Target {
			return StopLossTarget("", "", "", sess.MachineID, sess.Launcher, sess.Model, sess.SessionID)
		},
		func(_ context.Context, _ string, sid string) error {
			mgrInterrupted = append(mgrInterrupted, sid)
			return nil
		},
	)
	if len(mgrInterrupted) != 1 || mgrInterrupted[0] != "s-mgr-only" {
		t.Fatalf("mgrInterrupted = %v, want [s-mgr-only] (node-interrupted & ownerDecides sessions must be skipped)", mgrInterrupted)
	}
	if interrupted != 2 {
		t.Fatalf("total interrupted = %d, want 2 (1 node + 1 manager, zero double-count)", interrupted)
	}
}
