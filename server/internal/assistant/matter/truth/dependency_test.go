package truth

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDependencyBlocked(t *testing.T) {
	open := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDependency,
		Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetTodo, Ref: "todo_pre"}}
	cases := []struct {
		name      string
		after     []string
		wait      *assistantwire.TaskWaitState
		satisfied map[string]bool
		want      bool
	}{
		{name: "open after edge", after: []string{"todo_pre"}, want: true},
		{name: "unknown after row stays blocked", after: []string{"todo_missing"}, want: true},
		{name: "all after edges closed", after: []string{"todo_pre", "todo_done"},
			satisfied: map[string]bool{"todo_pre": true, "todo_done": true}},
		{name: "one open edge still blocks", after: []string{"todo_pre", "todo_other"},
			satisfied: map[string]bool{"todo_pre": true}, want: true},
		{name: "runtime todo wait open", wait: open, want: true},
		{name: "runtime todo wait closed", wait: open, satisfied: map[string]bool{"todo_pre": true}},
		{name: "runtime dependency without target is not independently live",
			wait: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDependency}},
		{name: "non-todo runtime dependency needs its own bounded watch",
			wait: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDependency,
				Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: "https://example.invalid/pr/1"}}},
		{name: "non dependency wait is not dependency blocked",
			wait: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DependencyBlocked(tc.after, tc.wait, tc.satisfied); got != tc.want {
				t.Fatalf("DependencyBlocked() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestSameTreeOpenPrerequisiteDoesNotMaskADeadStep(t *testing.T) {
	now := time.Date(2030, 1, 2, 20, 30, 0, 0, time.UTC)
	parents := map[string]string{"matter_root": "", "todo_dead": "matter_root", "todo_dep": "matter_root"}
	roots := MatterRoots(parents)
	wait := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDependency,
		Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetTodo, Ref: "todo_dead"}}
	s := NewSweep(Projection{}, now, map[string]bool{}).WithMatterRoots(roots)
	s.Observe("todo_dep", false, time.Time{}, wait, []string{"todo_dead"})
	s.Observe("todo_dead", false, time.Time{}, nil, nil)
	if len(s.live) != 0 {
		t.Fatalf("same-tree successor masked its prerequisite: live=%v", s.live)
	}
}

func TestDeletedPrerequisiteDoesNotSilenceTheTree(t *testing.T) {
	now := time.Date(2030, 1, 2, 20, 30, 0, 0, time.UTC)
	roots := MatterRoots(map[string]string{"todo_dep": ""})
	if dependencyBlocked("todo_dep", []string{"todo_deleted"}, nil, map[string]bool{}, roots) {
		t.Fatal("a deleted after edge must not permanently suppress the dependent")
	}
	s := NewSweep(Projection{}, now, map[string]bool{}).WithMatterRoots(roots)
	s.Observe("todo_dep", false, time.Time{}, nil, []string{"todo_deleted"})
	if len(s.live) != 0 {
		t.Fatalf("deleted edge unexpectedly made the task live: %v", s.live)
	}
}

func TestEmptyAndUnboundedNonTodoDependencyWaitsStayBounded(t *testing.T) {
	now := time.Date(2030, 1, 2, 20, 30, 0, 0, time.UTC)
	roots := MatterRoots(map[string]string{"todo_dep": ""})
	for _, wait := range []*assistantwire.TaskWaitState{
		{WaitingOn: assistantwire.WaitDependency},
		{WaitingOn: assistantwire.WaitDependency, Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: "https://example.invalid/pr/1"}},
	} {
		s := NewSweep(Projection{}, now).WithMatterRoots(roots)
		s.Observe("todo_dep", false, time.Time{}, wait)
		if len(s.live) != 0 {
			t.Fatalf("unbounded wait without a target/watch became live: %+v", wait)
		}
	}
	bounded := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDependency, Until: now.Add(time.Hour),
		Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: "https://example.invalid/pr/1"}}
	s := NewSweep(Projection{}, now).WithMatterRoots(roots)
	s.Observe("todo_dep", false, time.Time{}, bounded)
	if len(s.live) != 1 {
		t.Fatalf("bounded external wait should stay live: %v", s.live)
	}
	watched := NewSweep(Projection{ids: map[string]bool{"todo_dep": true}}, now).WithMatterRoots(roots)
	watched.Observe("todo_dep", false, time.Time{}, bounded)
	if len(watched.live) != 1 {
		t.Fatalf("registered watch should stay live: %v", watched.live)
	}
}

// A park ending at 20:00 can hand the same task to an after-prerequisite wait
// with no deadline of its own. It must stay live at the 20:30 escalation
// boundary instead of being reclassified as unattended empty waiting.
func TestExpiredParkIntoDependencyWaitStaysLiveAtEscalationBoundary(t *testing.T) {
	at := time.Date(2030, 1, 2, 20, 0, 0, 0, time.UTC)
	parkUntil := at.Add(-time.Minute)
	wait := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDependency,
		Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetTodo, Ref: "todo_pre"}}
	for _, now := range []time.Time{at, at.Add(30 * time.Minute)} {
		roots := MatterRoots(map[string]string{"todo_dependent": "matter_a", "matter_a": "", "todo_pre": "matter_b", "matter_b": ""})
		s := NewSweep(Projection{}, now).WithMatterRoots(roots)
		s.Observe("todo_dependent", false, parkUntil, wait, []string{"todo_pre"})
		var got capture
		if err := s.Apply(t.Context(), &got, "", nil); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.live, []string{"todo_dependent"}) {
			t.Fatalf("%s: dependency wait was not treated as live: %v", now.Format(time.RFC3339), got.live)
		}
	}

	closed := map[string]bool{"todo_pre": true}
	released := NewSweep(Projection{}, at.Add(31*time.Minute), closed).WithMatterRoots(
		MatterRoots(map[string]string{"todo_dependent": "matter_a", "todo_pre": "matter_b"}))
	released.Observe("todo_dependent", false, parkUntil, wait, []string{"todo_pre"})
	if len(released.live) != 0 {
		t.Fatalf("closed prerequisite must release the dependency suppression: %v", released.live)
	}
}
