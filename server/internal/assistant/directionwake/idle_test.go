package directionwake

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestIdleHoursOf(t *testing.T) {
	three := 3
	zero := 0
	big := IdleHoursMax + 1
	for _, tc := range []struct {
		name string
		in   *int
		want int
	}{
		{"unset defaults to 3", nil, 3},
		{"explicit 3", &three, 3},
		{"zero turns off", &zero, 0},
		{"negative turns off", &zero, 0},
		{"over max clamps", &big, IdleHoursMax},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IdleHoursOf(tc.in); got != tc.want {
				t.Fatalf("IdleHoursOf() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestIdleDueBoundary(t *testing.T) {
	base := time.Date(2026, 12, 18, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		last  time.Time
		now   time.Time
		hours int
		want  bool
	}{
		{"2h59m59s not due", base, base.Add(3*time.Hour - time.Second), 3, false},
		{"exactly 3h inclusive", base, base.Add(3 * time.Hour), 3, true},
		{"3h01m due", base, base.Add(3*time.Hour + time.Minute), 3, true},
		{"4h still due", base, base.Add(4 * time.Hour), 3, true},
		{"zero hours off", base, base.Add(4 * time.Hour), 0, false},
		{"negative hours off", base, base.Add(4 * time.Hour), -1, false},
		{"zero last turn unknown", time.Time{}, base.Add(4 * time.Hour), 3, false},
		{"clock before last turn", base, base.Add(-time.Minute), 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IdleDue(tc.last, tc.now, tc.hours); got != tc.want {
				t.Fatalf("IdleDue() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIdleKeyDedupStretchAndNewRound(t *testing.T) {
	last1 := time.Date(2026, 12, 18, 1, 0, 0, 0, time.UTC)
	last1b := last1.Add(0) // same instant, e.g. a re-read with equal precision
	k1 := IdleKey("lead_a", last1)
	k1again := IdleKey("lead_a", last1b)
	if k1 != k1again {
		t.Fatalf("same stretch must key identically: %q vs %q", k1, k1again)
	}
	if want := "idle@lead_a@2026-12-18T01:00:00Z"; k1 != want {
		t.Fatalf("key = %q, want %q", k1, want)
	}
	// A new round moves the last turn end: a new key, so it can notify again.
	last2 := last1.Add(2 * time.Hour)
	k2 := IdleKey("lead_a", last2)
	if k2 == k1 {
		t.Fatalf("a new round must produce a new key: both %q", k1)
	}
	if !strings.HasPrefix(k2, "idle@lead_a@") {
		t.Fatalf("key keeps idle@<lead>@ prefix: %q", k2)
	}
	// Different leads never collide.
	if IdleKey("lead_b", last1) == k1 {
		t.Fatalf("different leads must differ")
	}
}

func TestFullyEmpty(t *testing.T) {
	now := time.Now()
	future := now.Add(time.Hour)
	cases := []struct {
		name string
		in   Inputs
		want bool
	}{
		{"nothing at all", NewInputs(now, 0, ""), true},
		{"a follow-up remains", NewInputs(now, 1, ""), false},
		{"a future park remains", NewInputs(now, 0, "", NewTodoFacts("t1", false, false, future, false, false)), false},
		{"a watch remains", NewInputs(now, 0, "", NewTodoFacts("t1", false, true, time.Time{}, false, false)), false},
		{"active task remains", NewInputs(now, 0, "", NewTodoFacts("t1", true, false, time.Time{}, false, false)), false},
		{"pushed owner decision blocks", NewInputs(now, 0, "", NewTodoFacts("t1", false, false, time.Time{}, false, true)), false},
		{"held can_wait decision blocks", NewInputs(now, 0, "", NewTodoFacts("t1", false, false, time.Time{}, true, false)), false},
		{"past park does not block", NewInputs(now, 0, "", NewTodoFacts("t1", false, false, now.Add(-time.Hour), false, false)), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := Count(tc.in)
			if got := w.FullyEmpty(); got != tc.want {
				t.Fatalf("FullyEmpty() = %v, want %v (active=%d follow=%d watch=%d park=%d owner=%d held=%v)",
					got, tc.want, w.Active(), w.Followups(), w.Watches(), w.Parked(), w.OwnerAsks(), w.HeldAsks())
			}
		})
	}
}

func TestFollowupFromLeaderOrigin(t *testing.T) {
	const leader = "conv_lead_a"
	for _, tc := range []struct {
		name    string
		session string
		origins []string
		leader  string
		want    bool
	}{
		{"stored source session matches", leader, nil, leader, true},
		{"fresh each run current session is a new chat but origin matches", "conv_fresh_9", []string{leader}, leader, true},
		{"current session matches even without run origins", leader, []string{"conv_other"}, leader, true},
		{"only a run origin matches", "conv_fresh_9", []string{"conv_fresh_8", leader}, leader, true},
		{"unrelated task", "conv_fresh_9", []string{"conv_main"}, leader, false},
		{"blank leader never matches", leader, nil, "  ", false},
		{"whitespace is trimmed", "  " + leader + "  ", nil, leader, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := FollowupFromLeader(tc.session, tc.origins, tc.leader); got != tc.want {
				t.Fatalf("FollowupFromLeader() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReceiptApplies(t *testing.T) {
	for _, tc := range []struct {
		name          string
		tool, verdict string
		close         bool
		want          bool
	}{
		{"todo_complete", "todo_complete", "", false, true},
		{"cancel_followup", "cancel_followup", "", false, true},
		{"supervision_finish", "supervision_finish", "", false, true},
		{"task_review accepted", "task_review", "accepted", false, true},
		{"task_review cancelled", "task_review", "cancelled", false, true},
		{"task_review needs_user excluded", "task_review", "needs_user", false, false},
		{"task_review rework excluded", "task_review", "rework", false, false},
		{"agent_archive close", "agent_archive", "", true, true},
		{"agent_archive plain archive excluded", "agent_archive", "", false, false},
		{"other tool excluded", "todo_create", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReceiptApplies(tc.tool, tc.verdict, tc.close); got != tc.want {
				t.Fatalf("ReceiptApplies() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReceiptHintCopy(t *testing.T) {
	if !strings.Contains(ReceiptHint, "Nothing will wake this direction now") {
		t.Fatalf("hint copy missing the opening sentence: %q", ReceiptHint)
	}
	if !strings.Contains(ReceiptHint, "schedule_followup") || !strings.Contains(ReceiptHint, "if the direction is done, say so") {
		t.Fatalf("hint copy must name the follow-up escape and the done option: %q", ReceiptHint)
	}
}

func TestAppendReceiptHint(t *testing.T) {
	hint := ReceiptHint
	t.Run("plain text gets a blank line and the hint", func(t *testing.T) {
		got := AppendReceiptHint("Cancelled.", hint)
		if !strings.HasPrefix(got, "Cancelled.\n\n") || !strings.HasSuffix(got, hint) || strings.Count(got, hint) != 1 {
			t.Fatalf("plain append wrong: %q", got)
		}
	})
	t.Run("empty receipt is just the hint", func(t *testing.T) {
		if got := AppendReceiptHint("  \n", hint); got != hint {
			t.Fatalf("empty receipt: %q", got)
		}
	})
	t.Run("json object stays valid with a hint field", func(t *testing.T) {
		got := AppendReceiptHint(`{"visibility":"silent","summary":"done"}`, hint)
		var obj map[string]any
		if err := json.Unmarshal([]byte(got), &obj); err != nil {
			t.Fatalf("result not valid JSON: %v (%s)", err, got)
		}
		if obj["visibility"] != "silent" || obj["direction_idle_hint"] != hint {
			t.Fatalf("json fields wrong: %v", obj)
		}
	})
	t.Run("json array is treated as text", func(t *testing.T) {
		got := AppendReceiptHint(`[1,2]`, hint)
		if !strings.Contains(got, "[1,2]") || !strings.Contains(got, hint) {
			t.Fatalf("array should be text-appended: %q", got)
		}
	})
}

func TestReceiptAppliesArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		tool string
		args string
		want bool
	}{
		{"accepted json", "task_review", `{"verdict":"accepted"}`, true},
		{"cancelled json", "task_review", `{"verdict":"cancelled"}`, true},
		{"needs_user json", "task_review", `{"verdict":"needs_user"}`, false},
		{"close archive", "agent_archive", `{"close":true}`, true},
		{"plain archive", "agent_archive", `{"close":false}`, false},
		{"malformed args are non-trigger", "task_review", `{not json`, false},
		{"nil args", "todo_complete", ``, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReceiptAppliesArgs(tc.tool, []byte(tc.args)); got != tc.want {
				t.Fatalf("ReceiptAppliesArgs()=%v want %v", got, tc.want)
			}
		})
	}
}
