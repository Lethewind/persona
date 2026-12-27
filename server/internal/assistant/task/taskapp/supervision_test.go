package taskapp

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestApplySupervisedWorkingAndStaleAcceptRefusal(t *testing.T) {
	now := time.Date(2026, 12, 14, 16, 30, 0, 123456789, time.UTC)
	wantAt := now.Truncate(time.Microsecond)

	t.Run("never judged or reviewed stays unmarked", func(t *testing.T) {
		state := ""
		var resumed *time.Time
		changed, clearWait, endedPending := ApplySupervisedWorking(&state, 0, 0, false, now, &resumed)
		if changed || clearWait || endedPending || state != "" || resumed != nil {
			t.Fatalf("got changed=%v clearWait=%v endedPending=%v state=%q resumed=%v", changed, clearWait, endedPending, state, resumed)
		}
		if err := StaleAcceptRefusal("todo_1", "accepted", true, true, resumed); err != nil {
			t.Fatalf("unexpected refusal: %v", err)
		}
	})

	t.Run("pending_review sets resumed_at and resets state", func(t *testing.T) {
		state := reviewPendingState
		var resumed *time.Time
		changed, clearWait, endedPending := ApplySupervisedWorking(&state, 0, 0, false, now, &resumed)
		if !changed || clearWait || !endedPending || state != "" || resumed == nil || !resumed.Equal(wantAt) {
			t.Fatalf("got changed=%v clearWait=%v endedPending=%v state=%q resumed=%v", changed, clearWait, endedPending, state, resumed)
		}
		if err := StaleAcceptRefusal("todo_1", "accepted", true, true, resumed); err == nil || !strings.Contains(err.Error(), "new round of work") {
			t.Fatalf("expected refusal, got %v", err)
		}
		if err := StaleAcceptRefusal("todo_1", "accepted", false, true, resumed); err == nil {
			t.Fatal("expected refusal when reopened before lock")
		}
		if err := StaleAcceptRefusal("todo_1", "accepted", false, false, resumed); err != nil {
			t.Fatalf("closed task should not be refused: %v", err)
		}
		for _, verdict := range []string{"rework", "needs_user", "parked", "cancelled"} {
			if err := StaleAcceptRefusal("todo_1", verdict, true, true, resumed); err != nil {
				t.Fatalf("verdict %q should not be refused: %v", verdict, err)
			}
		}
	})

	t.Run("rework keeps state and marks resumed_at", func(t *testing.T) {
		state := reviewReworkState
		var resumed *time.Time
		changed, clearWait, endedPending := ApplySupervisedWorking(&state, 1, 1, false, now, &resumed)
		if !changed || clearWait || endedPending || state != reviewReworkState || resumed == nil || !resumed.Equal(wantAt) {
			t.Fatalf("got changed=%v clearWait=%v endedPending=%v state=%q resumed=%v", changed, clearWait, endedPending, state, resumed)
		}
	})

	t.Run("empty state after prior review marks resumed_at", func(t *testing.T) {
		// Covers endParkOnDecision and ownerCannotAnswer clearing round-0 state to "".
		state := ""
		var resumed *time.Time
		changed, clearWait, endedPending := ApplySupervisedWorking(&state, 0, 1, false, now, &resumed)
		if !changed || clearWait || endedPending || state != "" || resumed == nil || !resumed.Equal(wantAt) {
			t.Fatalf("got changed=%v clearWait=%v endedPending=%v state=%q resumed=%v", changed, clearWait, endedPending, state, resumed)
		}
	})

	t.Run("needs_user without wait preserves state and marks resumed_at", func(t *testing.T) {
		state := reviewNeedsUserState
		var resumed *time.Time
		changed, clearWait, endedPending := ApplySupervisedWorking(&state, 0, 1, false, now, &resumed)
		if !changed || clearWait || endedPending || state != reviewNeedsUserState || resumed == nil || !resumed.Equal(wantAt) {
			t.Fatalf("got changed=%v clearWait=%v endedPending=%v state=%q resumed=%v", changed, clearWait, endedPending, state, resumed)
		}
	})

	t.Run("owner wait clears wait and marks resumed_at", func(t *testing.T) {
		state := ""
		var resumed *time.Time
		changed, clearWait, endedPending := ApplySupervisedWorking(&state, 0, 0, true, now, &resumed)
		if !changed || !clearWait || endedPending || state != "" || resumed == nil || !resumed.Equal(wantAt) {
			t.Fatalf("got changed=%v clearWait=%v endedPending=%v state=%q resumed=%v", changed, clearWait, endedPending, state, resumed)
		}
	})
}

func TestTaskHealthByAgentsActiveTime(t *testing.T) {
	moved := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	resumed := moved.Add(2 * time.Hour)
	agents := []proto.Session{{State: proto.StateWorking, UpdatedAt: moved}}
	activeSince := func(since, now time.Time) time.Duration {
		return ActiveTimeOutsideParks(since, now, 1, func(int) (time.Time, time.Time) { return moved, resumed })
	}
	for _, tc := range []struct {
		name        string
		sinceResume time.Duration
		clock       func(time.Time, time.Time) time.Duration
		wantStall   time.Duration
	}{
		{"recently resumed", 10 * time.Minute, activeSince, 0},
		{"stalled after resuming", 25 * time.Minute, activeSince, 25 * time.Minute},
		{"nil clock uses wall time", 10 * time.Minute, nil, 130 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			label, rank, ok := TaskHealthByAgents(agents, resumed.Add(tc.sinceResume), 20*time.Minute,
				func(proto.Session, time.Time) bool { return false },
				func(c proto.Session) time.Time { return c.UpdatedAt }, tc.clock, time.Duration.String)
			if tc.wantStall == 0 {
				if ok {
					t.Fatalf("unexpected stall: %q (rank %d)", label, rank)
				}
				return
			}
			if !ok || rank != 2 || !strings.HasSuffix(label, " "+tc.wantStall.String()) {
				t.Fatalf("got label=%q rank=%d ok=%t, want a %v stall", label, rank, ok, tc.wantStall)
			}
		})
	}
}

func TestPendingOwnerQuestion(t *testing.T) {
	pending := []proto.Interaction{
		{TodoID: "other", ToolName: "ask_user", ToolInput: []byte(`{"why_owner":"priority"}`)},
		{TodoID: "task", ToolName: "ask_user", ToolInput: []byte(`{"decision_scope":"internal"}`)},
	}
	if PendingOwnerQuestion("task", pending) {
		t.Fatal("an unrelated or internal question held the task")
	}
	pending = append(pending, proto.Interaction{TodoID: "task", ToolName: "ask_user", ToolInput: []byte(`{"why_owner":"irreversible"}`)})
	if !PendingOwnerQuestion("task", pending) {
		t.Fatal("missed the task's pending owner question")
	}
}

func TestDoneSupersedesOwnerWait(t *testing.T) {
	wait := time.Now().UTC()
	assigned := wait.Add(time.Second)
	sent := assigned.Add(time.Second)
	done := sent.Add(time.Second)
	for _, tc := range []struct {
		name, state, interaction string
		assigned                 time.Time
		followed                 *time.Time
		reported                 time.Time
		want                     bool
	}{
		{"answered", "", "", assigned, &sent, done, true},
		{"answered during rework", reviewReworkState, "", assigned, &sent, done, true},
		{"no supervisor send", "", "", assigned, nil, done, false},
		{"no fresh assignment to reporter", "", "", wait, &sent, done, false},
		{"assignment after follow-up", "", "", sent, &assigned, done, false},
		{"replayed report", "", "", assigned, &sent, assigned, false},
		{"simultaneous report", "", "", assigned, &sent, sent, false},
		{"pending question", "", "ask", assigned, &sent, done, false},
		{"owner decision", reviewNeedsUserState, "", assigned, &sent, done, false},
		{"owner verification", UserCheckState, "", assigned, &sent, done, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DoneSupersedesOwnerWait(tc.state, tc.interaction, wait, tc.assigned, tc.followed, tc.reported); got != tc.want {
				t.Fatalf("superseded = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestOwnerWaitError(t *testing.T) {
	for _, reason := range []string{"", "Choose a version"} {
		msg := OwnerWaitError("task_1", reason).Error()
		for _, want := range []string{
			"task_1", reason, "review it needs_user", "agent_send", "resolved or no longer needs owner input",
			"task_review", "verdict=accepted", "withdraw_needs_user=true", "note", "silently",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("missing %q in %q", want, msg)
			}
		}
	}
}
