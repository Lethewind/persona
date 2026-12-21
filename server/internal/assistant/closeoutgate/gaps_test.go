package closeoutgate

import (
	"strings"
	"testing"
	"time"
)

func TestAggregateReturnsEveryGapWithCopyableFix(t *testing.T) {
	review := ReviewRequired(NewReviewFacts(true, false, false, "Main chat"))
	f1 := ForFinding(NewFacts("f1", "First issue", "do action one").Build())
	f2 := ForFinding(NewFacts("f2", "Second issue", "do action two").
		FollowUp("todo_x", true, false, true, false, false, false).Build())
	f3 := ForFinding(NewFacts("f3", "Third issue", "do action three").
		Done("observed").Build())
	accept := []AcceptanceGap{NewAcceptanceGap("unmet criterion", "criterion A", "mark it met with evidence")}

	text := Aggregate(review, append(append(f1, f2...), f3...), accept)
	// 1 review + 1 f1 + 1 f2 (unsupervised closed target) + 1 f3 + 1 acceptance = 5.
	for _, want := range []string{
		"5 unresolved item(s)",
		"5. [acceptance:unmet criterion]",
		"[findings_review_required]",
		"[finding:f1]",
		"[finding:f2]",
		"[finding:f3]",
		"[acceptance:unmet criterion]",
		"do action one",
		"follow_up_todo_id",
		"task_review(verdict=\"accepted\")",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("aggregated report missing %q\n%s", want, text)
		}
	}
	// Numbering must be complete and ordered.
	if strings.Index(text, "[findings_review_required]") > strings.Index(text, "[finding:f1]") {
		t.Fatal("review gate must be listed before findings")
	}
	if strings.Index(text, "[finding:f1]") > strings.Index(text, "[acceptance:") {
		t.Fatal("findings must be listed before ordinary acceptance gaps")
	}
}

func TestForFindingCollectsMultipleProblemsAtOnce(t *testing.T) {
	// A follow-up that is unknown must report only the unknown-id problem,
	// while a known-but-unlinked/unsupervised/unbound target reports every
	// distinct defect in one pass.
	// Open, supervised but not bound to the exact next action: one unbound gap.
	got := ForFinding(NewFacts("f9", "Multi", "next nine").
		FollowUp("todo_9", true, true, true, true, false, false).Build())
	kinds := map[string]bool{}
	for _, g := range got {
		kinds[g.Kind()] = true
	}
	if !kinds[KindFollowUpUnbound] {
		t.Fatalf("want %s among %v", KindFollowUpUnbound, kinds)
	}
	if len(got) != 1 {
		t.Fatalf("expected exactly one actionable gap, got %d: %+v", len(got), got)
	}
	// A known closed-but-unverified target reports the supervision gap.
	closed := ForFinding(NewFacts("f10", "Closed", "next ten").
		FollowUp("todo_10", true, false, true, true, false, false).Build())
	if len(closed) != 1 || closed[0].Kind() != KindFollowUpUnsupervised {
		t.Fatalf("closed unverified target should be one unsupervised gap, got %+v", closed)
	}
}

func TestForFindingDoneEvidenceMissingStillRejected(t *testing.T) {
	got := ForFinding(NewFacts("d1", "Done", "next d").Done("   ").Build())
	kinds := map[string]bool{}
	for _, g := range got {
		kinds[g.Kind()] = true
	}
	if !kinds[KindDoneEvidenceWeak] {
		t.Fatalf("blank evidence must raise weak-evidence gap, got %+v", got)
	}
	if !kinds[KindDoneUnscoped] {
		t.Fatalf("unscoped next must also be listed in one pass, got %+v", got)
	}
}

func TestForFindingDoneScopedButUnmetReportsWeakOnly(t *testing.T) {
	got := ForFinding(NewFacts("d2", "Done", "next d2").
		Done("proof").Scope(true, false, false, false).Build())
	if len(got) != 1 || got[0].Kind() != KindDoneEvidenceWeak {
		t.Fatalf("scoped but unmet should be weak-evidence gap, got %+v", got)
	}
}

func TestForFindingDoneFindingScopedPasses(t *testing.T) {
	got := ForFinding(NewFacts("d3", "Done", "next d3").
		Done("proof").Scope(false, false, false, true).Build())
	if len(got) != 0 {
		t.Fatalf("finding-scoped evidence should cover over-capacity next, got %+v", got)
	}
}

func TestForFindingHealthyFollowUpHasNoGap(t *testing.T) {
	got := ForFinding(NewFacts("fok", "OK", "next ok").
		FollowUp("todo_ok", true, true, true, true, true, false).Build())
	if len(got) != 0 {
		t.Fatalf("healthy bound open supervised follow-up should pass, got %+v", got)
	}
}

func TestReviewRequiredStates(t *testing.T) {
	if g := ReviewRequired(NewReviewFacts(false, false, false, "")); g.Kind() != "" {
		t.Fatalf("no report must not gate: %+v", g)
	}
	if g := ReviewRequired(NewReviewFacts(true, true, true, "")); g.Kind() != "" {
		t.Fatalf("confirmed current report must pass")
	}
	if g := ReviewRequired(NewReviewFacts(true, false, false, "")); g.Kind() != KindFindingsReviewRequired {
		t.Fatalf("stale report must gate")
	}
	if g := ReviewRequired(NewReviewFacts(true, true, false, "Main chat")); !strings.Contains(g.Fix(), "Main chat") {
		t.Fatalf("review fix should name supervisor: %s", g.Fix())
	}
}

func TestReminderDueOncePerRound(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	if ReminderDue(0, base, time.Time{}, base.Add(ReminderDelay)) {
		t.Fatal("no rejection must not remind")
	}
	if ReminderDue(1, base, time.Time{}, base.Add(9*time.Minute)) {
		t.Fatal("before 10m must not remind")
	}
	if !ReminderDue(1, base, time.Time{}, base.Add(10*time.Minute)) {
		t.Fatal("at 10m must remind")
	}
	if ReminderDue(1, base, base.Add(10*time.Minute), base.Add(20*time.Minute)) {
		t.Fatal("already reminded round must not remind again")
	}
	// A new rejection starts a fresh round: lastAt moves but RemindedAt is
	// reset by the root ledger Record helper (tested via the root type).
	if !ReminderDue(2, base.Add(11*time.Minute), time.Time{}, base.Add(21*time.Minute)) {
		t.Fatal("new rejection round should be due after 10m")
	}
}

func TestHealthLabel(t *testing.T) {
	if HealthLabel(0) != "" {
		t.Fatal("zero rejection must have no health label")
	}
	if got := HealthLabel(3); got != "结项被拒，等主管处理" {
		t.Fatalf("health label = %q", got)
	}
}

func TestEvidenceBindingCapacity(t *testing.T) {
	if EvidenceBinding(6, false) != BindingFindingScoped {
		t.Fatal("six existing criteria leaves no room")
	}
	if EvidenceBinding(5, false) != BindingDoneWhen {
		t.Fatal("five criteria still has room")
	}
	if EvidenceBinding(10, true) != BindingDoneWhen {
		t.Fatal("already scoped next stays done_when even at capacity")
	}
}

func TestAllowParkWithFindings(t *testing.T) {
	if AllowParkWithFindings(NewParkFacts(false, true, false)) {
		t.Fatal("switch off must preserve the #15578 refusal")
	}
	if !AllowParkWithFindings(NewParkFacts(true, true, false)) {
		t.Fatal("switch on should allow parking with open findings")
	}
	if AllowParkWithFindings(NewParkFacts(true, false, false)) {
		t.Fatal("no unresolved findings: nothing special to allow")
	}
	if !AllowParkWithFindings(NewParkFacts(false, true, true)) {
		t.Fatal("verified external wait carve-out must hold even with switch off")
	}
}

// TestOpenFindingCopySpecifiesWaitTargetRequirements pins the rework clarity
// fix: the disposition refusal must say what a legal wait_target is (a real
// external target that exactly matches the park evidence), not just list the
// field name. The literal internal marker is deliberately absent from the
// public copy.
func TestOpenFindingCopySpecifiesWaitTargetRequirements(t *testing.T) {
	gaps := ForFinding(NewFacts("mem-leak", "Main process memory leak", "Diagnose the leak").Build())
	if len(gaps) != 1 || gaps[0].Kind() != KindFindingOpen {
		t.Fatalf("want one open-finding gap, got %+v", gaps)
	}
	text := Aggregate(Gap{}, gaps, nil)
	for _, want := range []string{
		"wait_target",
		"exactly equal",
		"evidence.target",
		"real external actor, object or date",
		"not an arbitrary marker",
		"not an unrelated open todo id",
		"at most one finding may use wait_target per review",
		"kind watch/external_event",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("wait_target refusal copy missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "guard-r4.done") {
		t.Fatal("public copy must not embed the internal incident marker")
	}
}

func TestClosedParentDoneScopeAndRefusalCopyNeverSuggestTaskScope(t *testing.T) {
	// Closed parent whose done_when has room must bind directly to the finding
	// (MarkScoped) instead of appending to frozen done_when.
	plan := PlanDoneScopeForClosed(false, true, true, false)
	if plan.AppendCriterion() || !plan.MarkScoped() || plan.Skip() {
		t.Fatalf("closed parent PlanDoneScopeForClosed = %+v, want MarkScoped only", plan)
	}
	// Already-scoped criterion on closed parent marks met without appending.
	already := PlanDoneScopeForClosed(true, true, true, false)
	if already.AppendCriterion() || already.MarkScoped() || already.Skip() {
		t.Fatalf("already-scoped closed parent = %+v, want neither append nor markScoped", already)
	}
	// Contradiction still skips mutation on closed parent.
	contra := PlanDoneScopeForClosed(false, true, true, true)
	if !contra.Skip() || contra.AppendCriterion() || contra.MarkScoped() {
		t.Fatalf("contradictory closed parent = %+v, want Skip", contra)
	}
	// Open parent retains auto-append behavior when capacity remains.
	open := PlanDoneScopeForClosed(false, true, false, false)
	if !open.AppendCriterion() || open.MarkScoped() {
		t.Fatalf("open parent PlanDoneScopeForClosed = %+v, want AppendCriterion", open)
	}

	// Refusal copy on a closed parent never recommends task_scope or verdict="accepted".
	gaps := ForFinding(NewFacts("f_closed", "Follow-up gap", "Verify migration").
		Done("   ").BriefClosed(true).Build())
	msg := AggregateFor(Gap{}, gaps, nil, true)
	for _, want := range []string{"already closed", "done_when is frozen", `verdict="findings"`, "finding-scoped"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("closed-parent refusal missing %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "add it with task_scope") || strings.Contains(msg, `Then call task_review(verdict="accepted")`) {
		t.Fatalf("closed-parent refusal recommended an illegal action:\n%s", msg)
	}

	if got := FindingsReviewReply(3, true); !strings.Contains(got, "remains closed") {
		t.Fatalf("closed FindingsReviewReply = %q", got)
	}
	if got := FindingsReviewReply(3, false); !strings.Contains(got, "stays open") {
		t.Fatalf("open FindingsReviewReply = %q", got)
	}
}

func TestUnreportedInvestigation(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name          string
		version       uint64
		confirmed     uint64
		round         int
		stale         bool
		required      bool
		reportedAt    time.Time
		workerMachine string
		workerSession string
		itemCount     int
		want          bool
	}{
		{"all_zero", 0, 0, 0, false, false, time.Time{}, "", "", 0, true},
		{"version_nonzero", 1, 0, 0, false, false, time.Time{}, "", "", 0, false},
		{"confirmed_nonzero", 0, 1, 0, false, false, time.Time{}, "", "", 0, false},
		{"round_nonzero", 0, 0, 1, false, false, time.Time{}, "", "", 0, false},
		{"stale_true", 0, 0, 0, true, false, time.Time{}, "", "", 0, false},
		{"required_true", 0, 0, 0, false, true, time.Time{}, "", "", 0, false},
		{"reported_at_nonzero", 0, 0, 0, false, false, now, "", "", 0, false},
		{"worker_machine_set", 0, 0, 0, false, false, time.Time{}, "box", "", 0, false},
		{"worker_session_set", 0, 0, 0, false, false, time.Time{}, "", "s1", 0, false},
		{"items_present", 0, 0, 0, false, false, time.Time{}, "", "", 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := UnreportedInvestigation(tc.version, tc.confirmed, tc.round, tc.stale, tc.required, tc.reportedAt, tc.workerMachine, tc.workerSession, tc.itemCount)
			if got != tc.want {
				t.Fatalf("UnreportedInvestigation(%s) = %t, want %t", tc.name, got, tc.want)
			}
		})
	}
}
