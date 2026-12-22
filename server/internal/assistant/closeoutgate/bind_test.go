package closeoutgate

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestBindPlanRepairsOpenSupervisedTarget(t *testing.T) {
	next := "Diagnose the missing log"
	target := NewFollowUp("todo_1", "todo_parent", "", "Follow-up", "some notes", "agent", "",
		nil, nil, nil, nil, false, false, true)
	plan := target.BindPlanFor(next)
	if !plan.SetPartOf() {
		t.Fatal("missing part_of must be repaired")
	}
	if !strings.Contains(plan.Note(), next) {
		t.Fatalf("note must carry exact next action, got %q", plan.Note())
	}
}

func TestBindPlanAlreadyLinkedOnlyAppendsNote(t *testing.T) {
	next := "Diagnose the missing log"
	target := NewFollowUp("todo_1", "todo_parent", "todo_parent", "Follow-up", "notes", "agent", "",
		nil, nil, nil, nil, false, false, true)
	plan := target.BindPlanFor(next)
	if plan.SetPartOf() {
		t.Fatal("part_of already correct: must not rewrite it")
	}
	if !strings.Contains(plan.Note(), next) {
		t.Fatalf("missing exact next in notes must still be appended, got %q", plan.Note())
	}
}

func TestBindPlanSkipsClosedOrUnsupervised(t *testing.T) {
	next := "do x"
	closedAt := time.Now()
	closed := NewFollowUp("todo_1", "p", "", "t", "", "", "", nil, nil, nil, &closedAt, false, false, true)
	if p := closed.BindPlanFor(next); p.SetPartOf() || p.Note() != "" {
		t.Fatalf("closed target must not be auto-bound, got %+v", p)
	}
	unsupervised := NewFollowUp("todo_2", "p", "", "t", "", "", "", nil, nil, nil, nil, false, false, false)
	if p := unsupervised.BindPlanFor(next); p.SetPartOf() || p.Note() != "" {
		t.Fatalf("unsupervised target must not be auto-bound, got %+v", p)
	}
}

// TestAutoBindThenOneClosePasses is the rule-level closed loop for the
// incident scenario: an open supervised follow-up that lacks the exact next
// action first produces one unbound gap; applying the structured auto-bind
// (part_of + note) makes the same finding closeable in one review call.
func TestAutoBindThenOneClosePasses(t *testing.T) {
	next := "Diagnose the missing log"
	openTarget := NewFollowUp("todo_1", "p", "", "Follow-up", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true)

	before := ForFinding(NewFacts("f1", "Late freeze", next).
		FollowUp("todo_1", true, true, true, false, openTarget.HandoffBound(next), false).Build())
	if len(before) != 1 || before[0].Kind() != KindFollowUpUnbound {
		t.Fatalf("unbound follow-up must report exactly one unbound gap, got %+v", before)
	}

	plan := openTarget.BindPlanFor(next)
	if !plan.SetPartOf() || !strings.Contains(plan.Note(), next) {
		t.Fatalf("auto-bind plan incomplete: %+v", plan)
	}
	// The executor writes part_of=parent and appends plan.Note() to notes;
	// rebuild the fact set the way the root adapter does after those writes.
	bound := NewFollowUp("todo_1", "p", "p", "Follow-up",
		strings.TrimRight("generic notes", "\n")+"\n"+plan.Note(), "agent", "",
		nil, nil, nil, nil, false, false, true)
	after := ForFinding(NewFacts("f1", "Late freeze", next).
		FollowUp("todo_1", true, true, true, true, bound.HandoffBound(next), false).Build())
	if len(after) != 0 {
		t.Fatalf("after the structured auto-bind the finding must pass, got %+v", after)
	}
}

func TestOpenUnsupervisedFollowUpStillRejected(t *testing.T) {
	got := ForFinding(NewFacts("f2", "Block", "next y").
		FollowUp("todo_9", true, true, false, false, false, false).Build())
	if len(got) != 1 || got[0].Kind() != KindFollowUpUnsupervised {
		t.Fatalf("open unsupervised follow-up must still be rejected, got %+v", got)
	}
}

func TestFollowUpCriteriaSatisfyAndCompletedMet(t *testing.T) {
	next := "Fix retry backoff"
	metCriteria := []db.TodoCriterion{{
		Criterion: "PR merged and verified",
		State:     "met",
		Evidence:  "PR #42 merged",
		By:        "supervisor:conv1",
	}}
	// Open bound follow-up with supervisor-verified criteria satisfies closure check.
	openBound := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "Finding: "+next, "", "",
		[]string{"PR merged and verified"}, metCriteria, nil, nil, false, false, true)
	if !openBound.CriteriaSatisfy(next) {
		t.Fatal("bound follow-up with supervisor-verified criteria must satisfy CriteriaSatisfy")
	}
	// Unverified criteria (or agent-only criteria) must stay blocked.
	agentOnly := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "Finding: "+next, "", "",
		[]string{"PR merged and verified"}, []db.TodoCriterion{{Criterion: "PR merged and verified", State: "met", Evidence: "done", By: "agent"}},
		nil, nil, false, false, true)
	if agentOnly.CriteriaSatisfy(next) {
		t.Fatal("agent-only criteria must not satisfy CriteriaSatisfy")
	}
	// If next itself is a done_when criterion, it must be met explicitly.
	explicitUnmet := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "", "", "",
		[]string{next}, []db.TodoCriterion{{Criterion: next, State: "open"}}, nil, nil, false, false, true)
	if explicitUnmet.CriteriaSatisfy(next) {
		t.Fatal("unmet explicit next criterion must not satisfy CriteriaSatisfy")
	}
	// Completed via task_complete (doneBy="") with supervisor-verified criteria satisfies CompletedMet,
	// while auto-closed (doneBy="auto") or cancelled never qualifies.
	now := time.Now().UTC()
	completedTool := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "Finding: "+next, "", "",
		[]string{"PR merged and verified"}, metCriteria, nil, &now, false, false, true)
	if !completedTool.CompletedMet(next) {
		t.Fatal("supervisor-verified follow-up completed via tool should satisfy CompletedMet")
	}
	autoClosed := NewFollowUp("todo_child", "todo_parent", "todo_parent", "Fix retry", "Finding: "+next, db.DoneByAuto, "",
		[]string{"PR merged and verified"}, metCriteria, nil, &now, false, false, true)
	if autoClosed.CompletedMet(next) {
		t.Fatal("auto-closed follow-up must not satisfy CompletedMet")
	}
}

func TestBindPlanPieceUsesRequestRoot(t *testing.T) {
	next := "Inspect missing logs"
	unbound := NewFollowUp("todo_follow", "todo_piece", "", "Follow-up", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true).WithBindRoot("todo_root")
	plan := unbound.BindPlanFor(next)
	if !plan.SetPartOf() {
		t.Fatal("unbound follow-up under a piece must request PartOf binding to the root")
	}
	if !strings.Contains(plan.Note(), next) {
		t.Fatalf("missing exact next in notes must still be appended, got %q", plan.Note())
	}

	sibling := NewFollowUp("todo_follow", "todo_piece", "todo_root", "Follow-up", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true).WithBindRoot("todo_root")
	if sibling.BindPlanFor(next).SetPartOf() {
		t.Fatal("sibling already bound to request root must not rewrite PartOf")
	}
	if !sibling.HandoffBound(next) {
		t.Fatal("sibling bound to request root must satisfy HandoffBound")
	}

	rootTarget := NewFollowUp("todo_root", "todo_piece", "", "Request root", "generic notes", "agent", "",
		nil, nil, nil, nil, false, false, true).WithBindRoot("todo_root")
	if rootTarget.BindPlanFor(next).SetPartOf() {
		t.Fatal("follow-up targeting the request root itself must not set self PartOf")
	}
}

func TestInvestigationSuccessorAfterReview(t *testing.T) {
	const next = "Diagnose the missing log"
	after := []string{"review"}
	follow := NewFollowUp("follow", "review", "", "Follow up", "", "", "", nil, nil, after, nil, false, false, true)
	plan := follow.BindPlanFor(next)
	if plan.SetPartOf() || !strings.Contains(plan.Note(), next) {
		t.Fatalf("successor must remain independent and carry the action: %+v", plan)
	}
	bound := NewFollowUp("follow", "review", "", "Follow up", plan.Note(), "", "", nil, nil, after, nil, false, false, true)
	if !bound.OpenCovered(true, next) || bound.OpenCovered(false, next) {
		t.Fatal("only closing the review releases its successor")
	}
}
