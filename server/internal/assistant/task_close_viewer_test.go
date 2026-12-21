//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMainConversationAcceptsWithAnIdleViewer(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	quietDigest(s)
	ctx := t.Context()
	agent := todo.Agents[0]
	clock := &fakeClock{now: time.Now().Add(-taskUserIdle - time.Minute)}
	s.taskActivity.now = clock.Now
	waitsForReview(t, s, f, todo.ID, "The result is ready.")
	s.rememberSessionActivity(ctx, agent.MachineID, agent.SessionID)
	clock.advance(taskUserIdle + time.Minute)
	setTaskViewer(t, s, agent.MachineID, agent.SessionID, true)

	reviewTask(t, s, todo.ID, map[string]any{"verdict": reviewAccepted})
	s.superviseWatch(ctx, time.Now().Add(cardlessSettle+time.Minute))

	after := todoNow(s, todo.ID)
	if after.DoneAt == nil || after.DoneBy != db.DoneByReview || after.Supervision.State != reviewAccepted {
		t.Fatalf("acceptance did not close the task: %+v", after)
	}
	if after.Supervision.CardlessToldAt != nil || slices.Contains(pendingKinds(s, todo.ID), sigCardlessWait) {
		t.Fatal("acceptance left a cardless_wait signal")
	}
	if a := askOf(s, todo.ID); a != nil && (!a.Conclusion || a.AcceptedAt.IsZero()) {
		t.Fatalf("acceptance left the owner a verification request: %+v", a)
	}
	if len(s.pendingQuestions()) != 0 || len(f.retires()) != 0 {
		t.Fatal("acceptance opened a question or retired the Agent")
	}
}

// workedTask is a started task whose Agent already answered, so the untouched-dispatch exemption
// (task_cancel_untouched.go) does not apply.
func workedTask(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newTaskService(t)
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	todo := startedTask(t, s, f)
	f.setItems(untouchedDispatchPrompt(t, s, todo),
		proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Here is what I found."})
	return s, f, todo
}

// An app or web page left on an Agent (a background tab, the task panel, another device) kept a to-do the owner
// asked to cancel open for as long as the page stayed: task_review refused with "the user is viewing Agent".
func TestMainConversationCancelIgnoresAnOpenPage(t *testing.T) {
	s, f, todo := workedTask(t)
	setTaskViewer(t, s, "box", "s1", true)
	got, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": reviewCancelled})
	if err != nil || !strings.Contains(got, "cancelled and closed") {
		t.Fatalf("cancellation with an open page: %q, %v", got, err)
	}
	after := todoNow(s, todo.ID)
	if after.DoneAt == nil || after.DoneBy != db.DoneByCancelled {
		t.Fatalf("to-do not cancelled: %+v", after)
	}
	// Closing does not stop the Agent: the open page still protects it from retirement.
	if len(f.retires()) != 0 {
		t.Fatalf("the cancellation retired the Agent: %v", f.retires())
	}
	if why := s.sessionActivityReason(context.Background(), "box", "s1", time.Now()); !strings.Contains(why, "viewing Agent") {
		t.Fatalf("retirement lost the viewer protection: %q", why)
	}
}

// A to-do without a supervision ledger, which the main conversation may still review, is cancelled the same way. Its
// first check made the open-page exemption like any other, but its write boundary rechecked without it until #18538
// handed the close the review's own exemption: the page the first check had let through refused the commit.
func TestMainConversationCancelOfALedgerlessTodoIgnoresAnOpenPage(t *testing.T) {
	s, f := newTaskService(t)
	todo := startedTask(t, s, f)
	if todo.Supervision != nil {
		t.Fatal("the fixture unexpectedly has a supervision ledger")
	}
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" }) // the main conversation reviews a task without a ledger
	f.setItems(untouchedDispatchPrompt(t, s, todo),
		proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Here is what I found."})
	agent := todo.Agents[0]
	setTaskViewer(t, s, agent.MachineID, agent.SessionID, true)
	got, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": reviewCancelled})
	if err != nil || !strings.Contains(got, "cancelled and closed") {
		t.Fatalf("cancellation with an open page: %q, %v", got, err)
	}
	if after := todoNow(s, todo.ID); after.DoneAt == nil || after.DoneBy != db.DoneByCancelled {
		t.Fatalf("to-do not cancelled: %+v", after)
	}
	if len(f.retires()) != 0 {
		t.Fatalf("the cancellation retired the Agent: %v", f.retires())
	}
	// What the owner did still holds it at the write boundary: TestTaskReviewLateOwnerActivityCommitsNothing
	// (no ledger/cancelled/message/closure).
}

func TestMainConversationCancelOnlyHoldsForRecentOwnerInput(t *testing.T) {
	for _, activity := range []string{"message", "read"} {
		t.Run(activity, func(t *testing.T) {
			s, f, todo := workedTask(t)
			ctx := context.Background()
			setTaskViewer(t, s, "box", "s1", true)
			if activity == "message" {
				s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "s1"})
			} else {
				s.markSeen(ctx, "box", "s1")
			}
			_, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": reviewCancelled})
			if activity == "message" {
				if err == nil || !strings.Contains(err.Error(), "cannot be closed") || todoNow(s, todo.ID).DoneAt != nil {
					t.Fatalf("owner input did not hold the cancellation: %v", err)
				}
			} else if err != nil || todoNow(s, todo.ID).DoneBy != db.DoneByCancelled {
				t.Fatalf("reading the Agent held the cancellation: %v", err)
			}
			if len(f.retires()) != 0 {
				t.Fatalf("cancellation retired the Agent: %v", f.retires())
			}
		})
	}
}

func TestBackgroundAcceptWithViewerProtectsOwnerActivity(t *testing.T) {
	for _, tc := range []struct {
		name string
		hold string
	}{
		{name: "passive viewer"},
		{name: "expired input"},
		{name: "recent input", hold: "within the last 10 minutes"},
		{name: "pending interaction", hold: "unanswered user interaction"},
		{name: "owner wait", hold: "Waiting for the owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := newBackgroundService(t)
			ctx, agent := t.Context(), todo.Agents[0]
			const bg = "bg1"
			f.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				proto.Session{SessionID: bg, MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = bg, "server" })
			tellLegacyBackground(t, s, f, todo.ID, bg)
			setTaskViewer(t, s, agent.MachineID, agent.SessionID, true)
			switch tc.name {
			case "expired input":
				s.taskActivity.now = func() time.Time { return time.Now().Add(-taskUserIdle - time.Minute) }
				s.UserSpoke(ctx, SessionRef{MachineID: agent.MachineID, SessionID: agent.SessionID})
			case "recent input":
				s.UserSpoke(ctx, SessionRef{MachineID: agent.MachineID, SessionID: agent.SessionID})
			case "pending interaction":
				ix := proto.Interaction{ID: "question", MachineID: agent.MachineID, SessionID: agent.SessionID, Kind: proto.IxQuestion}
				s.fleet.mu.Lock()
				s.ixMapLocked()[ix.ID] = &pending{ix: ix}
				s.fleet.mu.Unlock()
			case "owner wait":
				if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
					v.Waits = &OwnerWait{At: time.Now(), Reason: "Waiting for the owner"}
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			_, err := runJSON(t, s, bg, "task_review", map[string]any{
				"todo_id": todo.ID, "verdict": reviewAccepted, "checks": completeReviewChecks(todo),
			})
			after := todoNow(s, todo.ID)
			if tc.hold == "" {
				if err != nil || after.DoneAt == nil || after.DoneBy != db.DoneByReview || after.Supervision.State != reviewAccepted {
					t.Fatalf("background acceptance did not close the task: %v, %+v", err, after.Supervision)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.hold) || after.DoneAt != nil {
				t.Fatalf("background acceptance did not preserve %q: %v, done=%v", tc.hold, err, after.DoneAt)
			}
			if len(f.retires()) != 0 {
				t.Fatal("review retired an Agent with a viewer")
			}
		})
	}
}

func TestBackgroundAcceptHoldsAliasedOfflineInteraction(t *testing.T) {
	s := &Service{taskActivity: taskActivityBook{loaded: true}}
	s.devs = logicalTestDevices(&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"old-box": "box"}}, s)
	todo := Todo{ID: "todo", Agents: []TodoAgent{{MachineID: "box", SessionID: "worker"}}}
	ix := proto.Interaction{ID: "question", MachineID: "old-box", SessionID: "worker", Kind: proto.IxQuestion}
	s.fleet.mu.Lock()
	s.ixMapLocked()[ix.ID] = &pending{ix: ix}
	s.fleet.mu.Unlock()
	if _, ok := s.logicalHistory().NodeSessionNoDB("box", "worker"); ok {
		t.Fatal("the offline worker unexpectedly has live state")
	}
	err := s.taskCloseActivitySnapshotErrorExcept(todo, time.Now(), taskCloseExempt{viewers: true, protectInteractions: true})
	if err == nil || !strings.Contains(err.Error(), "unanswered user interaction") {
		t.Fatalf("the aliased pending interaction did not hold the close: %v", err)
	}
}

// Automatic closes still wait for an open page.
func TestTaskCloseExemptionDropsOnlyTheOpenPage(t *testing.T) {
	s, _, todo := workedTask(t)
	setTaskViewer(t, s, "box", "s1", true)
	if err := s.taskCloseActivityErrorExcept(context.Background(), todo, time.Now(), taskCloseExempt{}); err == nil ||
		!strings.Contains(err.Error(), "viewing") {
		t.Fatalf("an open page no longer holds an ordinary close: %v", err)
	}
	if err := s.taskCloseActivityErrorExcept(context.Background(), todo, time.Now(), taskCloseExempt{viewers: true}); err != nil {
		t.Fatalf("the viewer exemption still holds: %v", err)
	}
}
