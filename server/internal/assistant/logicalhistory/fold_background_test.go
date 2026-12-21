package logicalhistory

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestWithPendingInteractionsResolvesLiveCardIDs proves the root-injected fleet callback reaches the background
// fold's O(1) active set without a database or a host interface method.
func TestWithPendingInteractionsResolvesLiveCardIDs(t *testing.T) {
	var gotMachine, gotSession string
	c := New(nil, nil, WithPendingInteractions(func(machine, sid string) []proto.Interaction {
		gotMachine, gotSession = machine, sid
		return []proto.Interaction{{ToolUseID: "ask-7"}, {ToolUseID: "ask-7"}, {ToolUseID: "ask-8"}}
	}))
	ids := c.backgroundPendingIDs("pc", "logical-1")
	if gotMachine != "pc" || gotSession != "logical-1" {
		t.Fatalf("callback args=%q,%q want pc,logical-1", gotMachine, gotSession)
	}
	if len(ids) != 2 || ids[0] != "ask-7" || ids[1] != "ask-8" {
		t.Fatalf("ids=%v want [ask-7 ask-8]", ids)
	}
	if ids := New(nil, nil).backgroundPendingIDs("pc", "logical-1"); ids != nil {
		t.Fatalf("without injection ids=%v want nil", ids)
	}
}

// TestWithOpenPlanIDsResolvesOpenPlanIDs proves the root-injected open-plan reader reaches the logical background
// fold's O(1) active set.
func TestWithOpenPlanIDsResolvesOpenPlanIDs(t *testing.T) {
	var gotMachine, gotSession string
	c := New(nil, nil, WithOpenPlanIDs(func(_ context.Context, machine, sid string) []string {
		gotMachine, gotSession = machine, sid
		return []string{"plan-9"}
	}))
	ids := c.backgroundOpenPlanIDs(context.Background(), "pc", "logical-1")
	if gotMachine != "pc" || gotSession != "logical-1" {
		t.Fatalf("callback args=%q,%q want pc,logical-1", gotMachine, gotSession)
	}
	if len(ids) != 1 || ids[0] != "plan-9" {
		t.Fatalf("ids=%v want [plan-9]", ids)
	}
	if ids := New(nil, nil).backgroundOpenPlanIDs(context.Background(), "pc", "logical-1"); ids != nil {
		t.Fatalf("without injection ids=%v want nil", ids)
	}
}
