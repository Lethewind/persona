package taskapp

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func TestReadonlyReuseNeedsExplicitScopeChange(t *testing.T) {
	writable := "acceptEdits"
	for _, tc := range []struct {
		name, why, capability string
		mode                  *string
		approval              bool
	}{
		{name: "omitted readonly and permission", why: "continue the work"},
		{name: "reuse without continuation", mode: &writable},
		{name: "generated continuation reason", why: "continuation", mode: &writable},
		{name: "explicit continuation", why: "implement the diagnosed fix", mode: &writable, approval: true},
		{name: "explicit capability", why: "implement the diagnosed fix", capability: "workspace", approval: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approval, err := CheckReadonlyReuse("todo_example", tc.why, tc.mode, tc.capability)
			if approval != tc.approval || tc.approval && err != nil || !tc.approval && (err == nil || !strings.Contains(err.Error(), "todo_example")) {
				t.Fatalf("approval = %v, error = %v", approval, err)
			}
		})
	}
}

func TestOwnerReadonlyApproval(t *testing.T) {
	at := time.Now().UTC()
	scoped := db.TodoDecisionRow{Source: db.DecisionCard, CreatedAt: at.Add(time.Minute), ExecutionMode: "default"}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{scoped}, at); ok {
		t.Fatal("a scoped permission cannot authorize an unrelated writable assignment")
	}
	for _, tc := range []struct {
		name           string
		source         string
		question       string
		choice, reason string
		at             time.Time
		grants         bool
		want           bool
	}{
		{name: "writable option without explicit grant", source: db.DecisionManual, choice: "Approve and use a writable Agent", at: at.Add(time.Minute)},
		{name: "implementation words without explicit grant", source: db.DecisionThread, choice: "Investigation done", reason: "直接修复并提交", at: at.Add(time.Minute)},
		{name: "card yes without grants_execute", source: db.DecisionCard, question: "Allow a writable implementation Agent?", choice: "Yes", at: at.Add(time.Minute)},
		{name: "explicit execute grant", source: db.DecisionCard, choice: "Execute the implementation", grants: true, at: at.Add(time.Minute), want: true},
		{name: "agent note", source: db.DecisionAgent, choice: "Use writable permissions", at: at.Add(time.Minute)},
		{name: "outcome", source: db.DecisionOutcome, choice: "Approved writable implementation", at: at.Add(time.Minute)},
		{name: "ordinary owner question", source: db.DecisionManual, question: "Which region?", choice: "Production", at: at.Add(time.Minute)},
		{name: "owner keeps readonly", source: db.DecisionManual, choice: "Keep investigating", reason: "Do not edit yet", at: at.Add(time.Minute)},
		{name: "before start", source: db.DecisionManual, choice: "Approve writable implementation", at: at.Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := tc.at
			if created.IsZero() {
				created = at
			}
			_, got := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: tc.source, Question: tc.question, Choice: tc.choice,
				Reason: tc.reason, GrantsExecute: tc.grants, CreatedAt: created}}, at)
			if got != tc.want {
				t.Fatalf("approved = %v, want %v", got, tc.want)
			}
		})
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionManual, Choice: "Approve writable Agent",
		CreatedAt: at.Add(time.Minute)}}, time.Time{}); ok {
		t.Fatal("legacy read-only start without a timestamp must fail closed")
	}
}

func TestPersistedReadonlyTaskModes(t *testing.T) {
	if !IsReadonlyTask(true, "bypassPermissions", "") || !IsReadonlyTask(false, "plan", "") || !IsReadonlyTask(false, "", "readonly") ||
		IsReadonlyTask(false, "default", "workspace") {
		t.Fatal("persisted read-only task markers were interpreted incorrectly")
	}
}

func TestReadonlyPermissionKeepsExplicitPlan(t *testing.T) {
	plan, defaultMode := "plan", "default"
	if ReadonlyPermission(true, &plan) != "plan" || ReadonlyPermission(true, &defaultMode) != "default" ||
		ReadonlyPermission(true, nil) != "default" || ReadonlyPermission(false, nil) != "plan" {
		t.Fatal("read-only permission did not retain the requested sandbox")
	}
}

func TestAdvanceReadonlyFallbackIgnoresAnswerResume(t *testing.T) {
	start := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	approved := start.Add(10 * time.Minute)
	resumed := approved.Add(time.Second)

	var got, resume time.Time
	got, resume = AdvanceReadonlyFallback(got, resume, "role_pipeline", start)
	got, resume = AdvanceReadonlyFallback(got, resume, "answer_resume", resumed)
	got = ResolveReadonlyFallback(got, resume)
	if !got.Equal(start) {
		t.Fatalf("readonly fallback = %v, want %v (answer_resume must not advance readonlyAt)", got, start)
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionCard, Choice: "Apply fix", GrantsExecute: true, CreatedAt: approved}}, got); !ok {
		t.Fatal("owner decision after original start must approve writable continuation after answer_resume relink")
	}

	var onlyPrimary, onlyResume time.Time
	onlyPrimary, onlyResume = AdvanceReadonlyFallback(onlyPrimary, onlyResume, "answer_resume", resumed)
	onlyGot := ResolveReadonlyFallback(onlyPrimary, onlyResume)
	if !onlyGot.Equal(resumed) {
		t.Fatalf("resume-only readonly fallback = %v, want %v", onlyGot, resumed)
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionCard, Choice: "Stale choice", GrantsExecute: true, CreatedAt: approved}}, onlyGot); ok {
		t.Fatal("decision before answer_resume lower bound must not approve legacy resume-only task")
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionCard, Choice: "Post-resume approval", GrantsExecute: true, CreatedAt: resumed.Add(time.Second)}}, onlyGot); !ok {
		t.Fatal("decision after answer_resume lower bound must approve legacy resume-only task")
	}

	sliceFallback := ReadonlyAgentsFallback(2, func(i int) (string, time.Time) {
		if i == 0 {
			return "role_pipeline", start
		}
		return "answer_resume", resumed
	})
	if !sliceFallback.Equal(start) {
		t.Fatalf("ReadonlyAgentsFallback = %v, want %v", sliceFallback, start)
	}
}

func TestRecordAndCheckNoReportChannel(t *testing.T) {
	// Empty / unmarked input is fail-closed.
	type worker struct {
		active, released, review bool
		machine, session         string
	}
	check := func(noReport []string, ws ...worker) bool {
		return AllWorkersConfirmedNoReportChannel(noReport, len(ws), func(i int) (bool, bool, bool, string, string) {
			w := ws[i]
			return w.active, w.released, w.review, w.machine, w.session
		})
	}

	if check(nil, worker{active: true, machine: "box", session: "s1"}) {
		t.Fatal("nil noReportSessions must fail closed")
	}
	if check([]string{"box/s1"}) {
		t.Fatal("zero workers must fail closed")
	}
	if check([]string{"box/s1"}, worker{active: false, released: false, machine: "box", session: "s1"}) {
		t.Fatal("dismissed/inactive workers only must fail closed")
	}
	if check([]string{"box/s1"}, worker{active: true, review: true, machine: "box", session: "s1"}) {
		t.Fatal("review-only active sessions must fail closed")
	}
	if check([]string{"box/s1"}, worker{released: true, review: true, machine: "box", session: "s1"}) {
		t.Fatal("review-only released sessions must fail closed")
	}
	if check([]string{"box/s1"}, worker{active: true, machine: "", session: "s1"}) ||
		check([]string{"box/s1"}, worker{active: true, machine: "box", session: ""}) ||
		check([]string{"box/s1"}, worker{released: true, machine: "", session: "s1"}) ||
		check([]string{"box/s1"}, worker{released: true, machine: "box", session: ""}) {
		t.Fatal("missing machine or session identity must fail closed")
	}

	var list []string
	// Recording empty identity is a no-op.
	if got := RecordNoReportChannel(list, "", "s1", false); len(got) != 0 {
		t.Fatalf("empty machine recorded: %v", got)
	}
	if got := RecordNoReportChannel(list, "box", "", false); len(got) != 0 {
		t.Fatalf("empty session recorded: %v", got)
	}

	// Recording a no-channel worker enables confirmation idempotently without mutating the input slice.
	list = RecordNoReportChannel(list, "box", "s1", false)
	again := RecordNoReportChannel(list, "box", "s1", false)
	if len(again) != 1 || again[0] != "box/s1" {
		t.Fatalf("idempotent no-channel record = %v, want [box/s1]", again)
	}
	if !check(list,
		worker{active: true, machine: "box", session: "s1"},
		worker{active: true, review: true, machine: "box", session: "rev1"},
		worker{active: false, released: true, machine: "box", session: "old-channel"},
	) {
		t.Fatal("all active non-review workers confirmed without channel should return true")
	}

	// When all non-review workers have exited and been released (workers == 0 active),
	// confirmed no-report-channel released workers must NOT deadlock on findings_required (#39513).
	if !check(list,
		worker{active: false, released: true, machine: "box", session: "s1"},
		worker{active: true, review: true, machine: "box", session: "rev1"},
		worker{active: false, released: false, machine: "box", session: "dismissed-unmarked"},
	) {
		t.Fatal("released non-review workers all confirmed without channel should return true")
	}
	// If any released non-review worker was unmarked/channel-capable, stay fail-closed.
	if check(list,
		worker{active: false, released: true, machine: "box", session: "s1"},
		worker{active: false, released: true, machine: "box", session: "old-channel"},
	) {
		t.Fatal("unmarked released non-review worker must fail closed")
	}

	// Adding an unmarked or channel-capable active worker immediately flips back to fail-closed.
	if check(list,
		worker{active: true, machine: "box", session: "s1"},
		worker{active: true, machine: "box", session: "s2"},
	) {
		t.Fatal("unmarked second active worker must fail closed")
	}

	// Confirming a second no-channel worker allows both together (active or released).
	list2 := RecordNoReportChannel(list, "box", "s2", false)
	if len(list) != 1 {
		t.Fatalf("RecordNoReportChannel mutated caller slice: %v", list)
	}
	if !check(list2,
		worker{active: true, machine: "box", session: "s1"},
		worker{active: true, machine: "box", session: "s2"},
	) {
		t.Fatal("two confirmed active no-channel workers should return true")
	}
	if !check(list2,
		worker{released: true, machine: "box", session: "s1"},
		worker{released: true, machine: "box", session: "s2"},
	) {
		t.Fatal("two confirmed released no-channel workers should return true")
	}

	// Recording hasChannel=true removes the session and restores fail-closed enforcement.
	cleared := RecordNoReportChannel(list2, "box", "s1", true)
	if len(cleared) != 1 || cleared[0] != "box/s2" {
		t.Fatalf("removing s1 = %v, want [box/s2]", cleared)
	}
	if check(cleared, worker{active: true, machine: "box", session: "s1"}) {
		t.Fatal("removed active session must fail closed")
	}
	if check(cleared, worker{released: true, machine: "box", session: "s1"}) {
		t.Fatal("removed released session must fail closed")
	}
	if empty := RecordNoReportChannel(cleared, "box", "s2", true); empty != nil {
		t.Fatalf("removing last session = %v, want nil", empty)
	}
}

func TestAllWorkersConfirmedNoReportChannelRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		type worker struct {
			active, released, review bool
			machine, session         string
		}
		machines := []string{"", "box", "m2"}
		sessions := []string{"", "s1", "s2", "s3"}
		noReport := rapid.SliceOfN(rapid.SampledFrom([]string{"box/s1", "box/s2", "m2/s3"}), 0, 4).Draw(t, "noReport")
		n := rapid.IntRange(0, 6).Draw(t, "n")
		ws := make([]worker, n)
		for i := range n {
			active := rapid.Bool().Draw(t, "active")
			released := !active && rapid.Bool().Draw(t, "released")
			ws[i] = worker{
				active:   active,
				released: released,
				review:   rapid.Bool().Draw(t, "review"),
				machine:  rapid.SampledFrom(machines).Draw(t, "machine"),
				session:  rapid.SampledFrom(sessions).Draw(t, "session"),
			}
		}
		got := AllWorkersConfirmedNoReportChannel(noReport, len(ws), func(i int) (bool, bool, bool, string, string) {
			w := ws[i]
			return w.active, w.released, w.review, w.machine, w.session
		})

		// Independent reference oracle for the fail-closed invariant.
		confirmed := func(w worker) bool {
			return w.machine != "" && w.session != "" && slices.Contains(noReport, w.machine+"/"+w.session)
		}
		var activeNonReview, releasedNonReview []worker
		for _, w := range ws {
			if w.review {
				continue
			}
			if w.active {
				activeNonReview = append(activeNonReview, w)
			} else if w.released {
				releasedNonReview = append(releasedNonReview, w)
			}
		}
		want := false
		if len(noReport) > 0 {
			if len(activeNonReview) > 0 {
				want = !slices.ContainsFunc(activeNonReview, func(w worker) bool { return !confirmed(w) })
			} else if len(releasedNonReview) > 0 {
				want = !slices.ContainsFunc(releasedNonReview, func(w worker) bool { return !confirmed(w) })
			}
		}
		if got != want {
			t.Fatalf("AllWorkersConfirmedNoReportChannel(%v, %+v) = %v, want %v", noReport, ws, got, want)
		}
	})
}

func TestHasPriorAgentRoundAndNonReviewWorker(t *testing.T) {
	type agent struct {
		sid                            string
		dismissed, startFailed, review bool
	}
	checkRound := func(as ...agent) bool {
		return HasPriorAgentRound(len(as), func(i int) (string, bool, bool) {
			return as[i].sid, as[i].dismissed, as[i].startFailed
		})
	}
	checkWorker := func(as ...agent) bool {
		return HasPriorNonReviewWorker(len(as), func(i int) (string, bool, bool, bool) {
			return as[i].sid, as[i].dismissed, as[i].startFailed, as[i].review
		})
	}
	if checkRound() || checkWorker() {
		t.Fatal("empty agents must return false")
	}
	if checkRound(agent{sid: "", dismissed: false}, agent{sid: "s1", dismissed: true}, agent{sid: "s2", startFailed: true}) {
		t.Fatal("empty, dismissed, and failed-start agents must not count as prior rounds")
	}
	if !checkRound(agent{sid: "rev1", review: true}) || checkWorker(agent{sid: "rev1", review: true}) {
		t.Fatal("review-only agent counts as round but not non-review worker")
	}
	if !checkRound(agent{sid: "w1"}) || !checkWorker(agent{sid: "w1"}) {
		t.Fatal("completed worker must count for both prior round and non-review worker")
	}
}

func TestValidateSupervisorFindingsSupplement(t *testing.T) {
	// Neither field set -> ordinary findings disposition review.
	sup, clean, err := ValidateSupervisorFindingsSupplement("", false, 1, true, false, true, true, true, true)
	if sup || clean != "" || err != nil {
		t.Fatalf("ordinary review returned sup=%v clean=%q err=%v", sup, clean, err)
	}

	// Valid supplement succeeds with version 0 or 1 (conforming to pinned task_review JSON schema) and clips/flattens whitespace.
	for _, ver := range []uint64{0, 1} {
		sup, clean, err := ValidateSupervisorFindingsSupplement("  Codex sandbox\nblocked CLI report channel  ", true, ver, false, false, true, true, true, false)
		if !sup || err != nil || clean != "Codex sandbox blocked CLI report channel" {
			t.Fatalf("valid supplement (version=%d) returned sup=%v clean=%q err=%v", ver, sup, clean, err)
		}
	}

	// Every boundary / anti-bypass condition must fail closed.
	for _, tc := range []struct {
		name                                                          string
		reason                                                        string
		hasFindings                                                   bool
		version                                                       uint64
		hasDispositions                                               bool
		closed, readonly, hasSupervision, hasPriorWorker, hasExisting bool
		wantSubstr                                                    string
	}{
		{"combined_with_version_gt_1", "no channel", true, 2, false, false, true, true, true, false, "cannot be combined"},
		{"combined_with_dispositions", "no channel", true, 1, true, false, true, true, true, false, "cannot be combined"},
		{"missing_reason", "   ", true, 1, false, false, true, true, true, false, "report_channel_unavailable_reason"},
		{"missing_findings", "no channel", false, 1, false, false, true, true, true, false, "findings is required"},
		{"closed_task", "no channel", true, 1, false, true, true, true, true, false, "closed task"},
		{"writable_task", "no channel", true, 1, false, false, false, true, true, false, "read-only tasks"},
		{"no_supervision", "no channel", true, 1, false, false, true, false, true, false, "supervision ledger"},
		{"existing_report", "no channel", true, 1, false, false, true, true, true, true, "already has a findings report"},
		{"no_prior_worker", "no channel", true, 1, false, false, true, true, false, false, "before a worker has run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sup, _, err := ValidateSupervisorFindingsSupplement(
				tc.reason, tc.hasFindings, tc.version, tc.hasDispositions,
				tc.closed, tc.readonly, tc.hasSupervision, tc.hasPriorWorker, tc.hasExisting,
			)
			if !sup || err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("got sup=%v err=%v, want error containing %q", sup, err, tc.wantSubstr)
			}
		})
	}
}

func TestValidateSupervisorFindingsSupplementRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		reason := rapid.SampledFrom([]string{"", "   ", "sandbox blocked CLI"}).Draw(t, "reason")
		hasFindings := rapid.Bool().Draw(t, "hasFindings")
		version := rapid.SampledFrom([]uint64{0, 1, 2}).Draw(t, "version")
		hasDispositions := rapid.Bool().Draw(t, "hasDispositions")
		closed := rapid.Bool().Draw(t, "closed")
		readonly := rapid.Bool().Draw(t, "readonly")
		hasSup := rapid.Bool().Draw(t, "hasSup")
		hasWorker := rapid.Bool().Draw(t, "hasWorker")
		hasExisting := rapid.Bool().Draw(t, "hasExisting")

		sup, _, err := ValidateSupervisorFindingsSupplement(reason, hasFindings, version, hasDispositions, closed, readonly, hasSup, hasWorker, hasExisting)
		hasReason := strings.TrimSpace(reason) != ""
		wantSup := hasReason || hasFindings
		if sup != wantSup {
			t.Fatalf("supplement=%v want=%v", sup, wantSup)
		}
		if !wantSup {
			if err != nil {
				t.Fatalf("non-supplement unexpectedly failed: %v", err)
			}
			return
		}
		wantOK := version <= 1 && !hasDispositions && hasReason && hasFindings && !closed && readonly && hasSup && hasWorker && !hasExisting
		if (err == nil) != wantOK {
			t.Fatalf("err=%v wantOK=%v", err, wantOK)
		}
	})
}

func TestParentCloseoutReadyRespectsFollowUpStartFailure(t *testing.T) {
	if ParentCloseoutReady(false, 1, func(int) bool { return false }) {
		t.Fatal("closed/active parent must not be closeout ready")
	}
	if ParentCloseoutReady(true, 0, func(int) bool { return false }) {
		t.Fatal("parent with zero children must not be closeout ready")
	}
	// A child whose follow-up start failed after a prior round is still open -> parent NOT ready.
	if ParentCloseoutReady(true, 2, func(i int) bool { return i == 1 }) {
		t.Fatal("parent with an open/follow-up-failed child must not emit premature closeout")
	}
	if !ParentCloseoutReady(true, 2, func(int) bool { return false }) {
		t.Fatal("parent with all terminal children should be closeout ready")
	}
}

func TestInternalClosedReadonlyEligible(t *testing.T) {
	for _, tc := range []struct {
		by, trigger                             string
		reconstructed, requested, scopeDecision bool
		rows                                    []db.TodoDecisionRow
		want                                    bool
	}{
		{by: "assistant", trigger: "supervision", want: true},
		{by: "leader", trigger: "supervision", rows: []db.TodoDecisionRow{{Source: db.DecisionAgent}, {Source: db.DecisionOutcome}}, want: true},
		{by: "routine", trigger: "supervision", rows: []db.TodoDecisionRow{{Source: db.DecisionCard, SupersededBy: "later"}}, want: true},
		{by: "leader", trigger: "supervision", reconstructed: true},
		{by: "leader", trigger: "supervision", requested: true},
		{by: "leader", trigger: "supervision", scopeDecision: true},
		{by: "leader", trigger: "supervision", rows: []db.TodoDecisionRow{{Source: db.DecisionCard}}},
		{by: "leader", trigger: "supervision", rows: []db.TodoDecisionRow{{Source: db.DecisionAgent}, {Source: db.DecisionThread}}},
		{by: "leader", trigger: "supervision", rows: []db.TodoDecisionRow{{Source: db.DecisionManual}}},
		{by: "leader", trigger: "supervision", rows: []db.TodoDecisionRow{{Source: "other"}}},
	} {
		if got := InternalClosedReadonlyEligible(tc.by, tc.trigger, tc.reconstructed, tc.requested, tc.scopeDecision, tc.rows); got != tc.want {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
	for _, by := range []string{"", "owner", "unknown", "hub", "other"} {
		if InternalClosedReadonlyEligible(by, "supervision", false, false, false, nil) {
			t.Errorf("accepted %q", by)
		}
	}
	for _, trigger := range []string{"", "conversation", "meeting", "notice", "routine", "followup", "wake"} {
		if InternalClosedReadonlyEligible("leader", trigger, false, false, false, nil) {
			t.Errorf("accepted %q", trigger)
		}
	}
}

func TestReadonlyClosedAdmit(t *testing.T) {
	ctx, a := CollectReadonlyClosed(t.Context())
	if ReadonlyClosedFrom(ctx) != a || ReadonlyClosedFrom(t.Context()) != nil || a.MatchedTodoIDs() != nil {
		t.Fatal("admission escaped its request")
	}
	if !a.Match(0, "b") || !a.Match(1, "a") || !a.Match(1, "b") || a.WasApproved(0, "b") || a.Recheck(0, "plan", nil, nil) != nil {
		t.Fatal("invalid collection")
	}
	ids := a.MatchedTodoIDs()
	if !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatal(ids)
	}
	ids[0] = "other"
	a.Freeze("plan", "host")
	a.Freeze("other", "other")
	if !a.WasApproved(1, "a") || !a.Match(0, "b") || a.Match(0, "a") || a.Match(1, "c") || a.Match(2, "b") {
		t.Fatal("changed the audited pairs")
	}
	allowed := func(machine string) bool { return machine == "host" }
	valid := func(string) bool { return true }
	if err := a.Recheck(1, "plan", allowed, valid); err != nil {
		t.Fatal(err)
	}
	if a.Recheck(1, "wrong", allowed, valid) == nil || a.Recheck(1, "plan", func(string) bool { return false }, valid) == nil ||
		a.Recheck(1, "plan", allowed, func(id string) bool { return id == "a" }) == nil {
		t.Fatal("accepted a changed plan, caller or review")
	}
}
