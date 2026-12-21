package afterwake

import (
	"testing"
	"time"

	wire "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestAfterWaitBinding(t *testing.T) {
	after := []string{"first", "last"}
	w := wire.TaskWaitState{WaitingOn: wire.WaitDependency, Target: wire.TaskWaitTarget{Kind: wire.WaitTargetTodo, Ref: "first"}}
	if !AfterWait(after, wire.TaskPhaseWaiting, &w) || AfterWait(nil, wire.TaskPhaseWaiting, &w) || AfterWait(after, wire.TaskPhaseWorking, &w) || AfterWait(after, wire.TaskPhaseWaiting, nil) {
		t.Fatal("only an explicit waiting phase with an edge can resume")
	}
	for _, kind := range []wire.WaitKind{wire.WaitDate, wire.WaitExternal, wire.WaitUser} {
		w.WaitingOn = kind
		if AfterWait(after, wire.TaskPhaseWaiting, &w) {
			t.Errorf("released %s", kind)
		}
	}
	w.WaitingOn = wire.WaitDependency
	w.Target.Kind = wire.WaitTargetPR
	if AfterWait(after, wire.TaskPhaseWaiting, &w) {
		t.Fatal("released a separate PR wait")
	}
	w.Target.Kind, w.Target.Ref = "", "other"
	if AfterWait(after, wire.TaskPhaseWaiting, &w) {
		t.Fatal("released another dependency")
	}
}

func TestAfterParkBinding(t *testing.T) {
	for _, tc := range []struct {
		target, path string
		want         bool
	}{
		{"first", "/todos/first", true}, {"last", "/app/todos?id=last", true},
		{"first", "/todos/last", false}, {"other", "/todos/other", false},
		{"first", "/todos/first-extra", false}, {"first", "/pull/1", false},
	} {
		if got := AfterPark([]string{"first", "last"}, tc.target, "https://example.org"+tc.path); got != tc.want {
			t.Errorf("%+v got %v", tc, got)
		}
	}
}

func TestAfterKeyRounds(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 123456789, time.UTC)
	ids := []string{"b", "a"}
	if key := AfterKey(ids, nil, nil, ""); key != "after:a,b" || ids[0] != "b" {
		t.Fatal(key)
	}
	key := AfterKey(ids, &at, func(id string) *time.Time {
		if id == "a" {
			return &at
		}
		return nil
	}, "round")
	if key != "after:a,b@reopen:2026-01-01T00:00:00.123456Z@a:2026-01-01T00:00:00.123456Z@blocker:round" {
		t.Fatal(key)
	}
}

func TestAfterOwnerDirectionBoundary(t *testing.T) {
	live := func(id string) bool { return id == "owner" }
	leader := func(id string) string { return "upstream" }
	for _, tc := range []struct{ direction, want string }{{"owner", "owner"}, {"inactive", "main"}, {"", "upstream"}} {
		if got := AfterOwner("main", "", tc.direction, "", "", "", []string{"first"}, live, leader); got != tc.want {
			t.Errorf("direction %q routed to %q", tc.direction, got)
		}
	}
}
