package taskapp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCloseHelpers(t *testing.T) {
	if !RetirementPaneMissing(&rpc.Error{Code: "pane_not_found"}) {
		t.Fatal("coded pane_not_found should match")
	}
	if !RetirementPaneMissing(&rpc.Error{Message: "pane_not_found: gone"}) {
		t.Fatal("legacy uncoded pane_not_found should match")
	}
	if RetirementPaneMissing(errors.New("plain error")) || IsRPCRefusal(errors.New("plain error")) {
		t.Fatal("non-RPC error must not match")
	}
	if !IsRPCRefusal(&rpc.Error{Code: "busy"}) {
		t.Fatal("RPC error should be recognized as refusal")
	}
	if got := RetireOutcomeLog("idle", "m1", "s1", false, true); got == "" {
		t.Fatal("expected closed outcome log")
	}
	if got := RetireOutcomeLog("idle", "m1", "s1", true, false); got == "" {
		t.Fatal("expected stopped outcome log")
	}
	if got := RetireOutcomeLog("idle", "m1", "s1", false, false); got != "" {
		t.Fatalf("unexpected outcome log: %q", got)
	}
	shown, more := BriefCriteriaPreview([]string{"a", "b", "c"}, 2)
	if len(shown) != 2 || more != 1 {
		t.Fatalf("BriefCriteriaPreview = (%v, %d)", shown, more)
	}
	if ReceiptReviewState(true) != "awaiting" || ReceiptReviewState(false) != "checking" {
		t.Fatal("unexpected ReceiptReviewState")
	}
	idx := IndexSessionsByID([]proto.Session{{SessionID: "s1", Title: "one"}})
	if idx["s1"].Title != "one" {
		t.Fatalf("IndexSessionsByID = %+v", idx)
	}
	if line, refusal := TaskCloseErrorLog("idle", "m1", "s1", &rpc.Error{Code: "busy"}, "", false); !refusal || line == "" {
		t.Fatalf("first refusal = (%q, %v)", line, refusal)
	}
	if line, refusal := TaskCloseErrorLog("idle", "m1", "s1", &rpc.Error{Code: "busy"}, (&rpc.Error{Code: "busy"}).Error(), true); !refusal || line != "" {
		t.Fatalf("duplicate refusal should suppress log: (%q, %v)", line, refusal)
	}
	if src := TaskRetiredArchiveSource("todo-1"); src.TodoID != "todo-1" || src.Kind != proto.ArchiveSourceTaskRetired {
		t.Fatalf("TaskRetiredArchiveSource = %+v", src)
	}
	items := []proto.Item{{ID: "i1"}}
	if got := SameSessionItems("m1", "s1", "m1", "s1", items); len(got) != 1 {
		t.Fatalf("SameSessionItems same = %+v", got)
	}
	if got := SameSessionItems("m1", "s1", "m2", "s1", items); got != nil {
		t.Fatalf("SameSessionItems different machine = %+v", got)
	}
	uErr := AgentUnavailable("assistant-tasks.route_offline")
	if !IsAgentUnavailable(uErr) || IsAgentUnavailable(errors.New("plain")) {
		t.Fatalf("IsAgentUnavailable mismatch for %v", uErr)
	}
	t0 := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	ctx := WithTaskDecisionSend(context.Background(), t0)
	if got, ok := TaskDecisionSend(ctx); !ok || !got.Equal(t0) {
		t.Fatalf("TaskDecisionSend = (%v, %v), want (%v, true)", got, ok, t0)
	}
	id := DecisionSendClientMsgID("todo-1", t0, "s1", "yes")
	if !strings.HasPrefix(id, "task-decision:todo-1:") || id != DecisionSendClientMsgID("todo-1", t0, "s1", "yes") {
		t.Fatalf("unexpected DecisionSendClientMsgID: %q", id)
	}
}
