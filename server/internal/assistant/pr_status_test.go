//go:build !assistant_shard || assistant_repo_pr

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPRStatusPollsNodeAdapterDelivery(t *testing.T) {
	ctx := t.Context()
	s, _, _, task := newLinkedDeliveryTask(t, repository.TaskLink{
		Kind: "pull_request", CanonicalURL: adapterTaskLink, Role: repository.LinkRoleDelivery,
	})
	s.deploy.forge = &fakeForge{}
	d := reviewAdapterDevices(s, repositorywire.AdapterLinkMerged, repositorywire.AdapterLinkOpen)
	now := time.Now().UTC()
	s.sweepPRStatuses(ctx, now)
	checkReviewAdapterCalls(t, d.takeCalls(), repositorywire.AdapterOpRepoGet, repositorywire.AdapterOpLinkResolve, repositorywire.AdapterOpPRGet)
	facts := prFacts(todoNow(s, task.ID), adapterTaskLink)
	if facts == nil || facts.State != "open" || facts.Title != "Check the app" || !facts.Draft ||
		facts.HeadOID != "0123456789abcdef0123456789abcdef01234567" || !facts.Own ||
		facts.Review != "changes_requested" || facts.Checks != "failure" || !facts.Conflicts || !facts.CheckedAt.Equal(now) {
		t.Fatalf("polled adapter facts: %+v", facts)
	}
	node := d.nodes["computer-a"]
	node.online = false
	d.set("computer-a", node)
	s.sweepPRStatuses(ctx, now.Add(deployRecheck))
	if got := prFacts(todoNow(s, task.ID), adapterTaskLink); got == nil || !got.CheckedAt.Equal(now) || got.State != "open" {
		t.Fatalf("offline poll changed the last observation: %+v", got)
	}
	if calls := d.takeCalls(); len(calls) != 0 {
		t.Fatalf("offline poll called the adapter: %+v", calls)
	}
	node.online = true
	node.connected = node.connected.Add(time.Second)
	d.set("computer-a", node)
	next, revision := now.Add(2*deployRecheck), s.trevision.listRevision()
	s.sweepPRStatuses(ctx, next)
	if got := prFacts(todoNow(s, task.ID), adapterTaskLink); got == nil || !got.CheckedAt.Equal(next) || s.trevision.listRevision() != revision {
		t.Fatalf("poll did not resume after reconnect, or finding the same facts changed the to-do list (#36284): %+v", got)
	}
}

func TestPRStatusPublishesObservedFactsAfterExplicitBlockerWrites(t *testing.T) {
	st := todoTestDB(t)
	s, _ := newQuietServiceOn(t, st)
	ctx := t.Context()
	const pr = "https://github.com/example/repo/pull/61"
	upstream := newMergeTrainTask(t, s, "Upstream PR", pr)
	waiter := mustCreateTodo(t, ctx, s, "Wait for upstream", "")
	mustAddTodoBlocker(t, ctx, s, waiter.ID, todoBlockerKindPRMerged, pr, "")
	todosTold(t, s)
	type observed struct {
		conflict bool
		waiting  int
	}
	var pushes []observed
	var mu sync.Mutex
	s.tpush.SetAfter(func(_ time.Duration, send func()) {
		current, ok := s.todoNow(upstream.ID)
		facts := prFacts(current, pr)
		wait, waitErr := st.ListTodoBlockersByTodo(ctx, waiter.ID)
		mu.Lock()
		var state observed
		state.conflict = facts != nil && facts.Conflicts
		for _, row := range wait {
			if row.State == db.TodoBlockerStateActive {
				state.waiting++
			}
		}
		if !ok || facts == nil || waitErr != nil {
			t.Errorf("read PR facts and blockers when publishing: facts = %+v, wait error = %v", facts, waitErr)
		}
		pushes = append(pushes, state)
		mu.Unlock()
		send()
	})
	t.Cleanup(func() { s.tpush.SetAfter(nil) })
	now := time.Now()
	for _, step := range []struct {
		status TodoPRStatus
		want   observed
	}{
		{TodoPRStatus{URL: pr, State: "open", HeadOID: "current", Conflicts: true, CheckedAt: now}, observed{conflict: true, waiting: 1}},
		{TodoPRStatus{URL: pr, State: "closed", CheckedAt: now.Add(time.Second)}, observed{waiting: 1}},
		{TodoPRStatus{URL: pr, State: "merged", CheckedAt: now.Add(2 * time.Second)}, observed{}},
	} {
		if err := s.applyPRStatus(ctx, upstream, step.status); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		got := append([]observed(nil), pushes...)
		pushes = nil
		mu.Unlock()
		if len(got) == 0 || got[len(got)-1] != step.want {
			t.Fatalf("final %s push did not see committed blockers: got %v, want %+v", step.status.State, got, step.want)
		}
	}
}

func TestApplyPRStatusRefreshesOnlyMatchingLinkTitle(t *testing.T) {
	st := repositorystore.New(todoTestDB(t))
	s, _, todo := newPRConflictTask(t, st)
	ctx := t.Context()
	issue := "https://github.com/example/app/issues/12"
	before, _, err := st.ImportTodoRepositoryLinks(ctx, todo.ID, []string{todo.PRURL, issue}, "explicit")
	if err != nil {
		t.Fatal(err)
	}
	status := TodoPRStatus{URL: todo.PRURL, State: "open", CheckedAt: time.Now().UTC()}
	long := strings.Repeat("界", 342)
	for _, tc := range []struct {
		observed, saved string
		bumps           int64
	}{
		{"  Improve search  ", "Improve search", 1},
		{"Improve search", "Improve search", 1},
		{"   ", "Improve search", 1},
		{long, strings.Repeat("界", 341), 2},
		{long, strings.Repeat("界", 341), 2},
	} {
		status.Title = tc.observed
		status.CheckedAt = status.CheckedAt.Add(time.Second)
		if err := s.applyPRStatus(ctx, todo, status); err != nil {
			t.Fatal(err)
		}
		got, err := st.TodoRepositories(ctx, todo.ID)
		if err != nil {
			t.Fatal(err)
		}
		links := got.Repositories[0].Links
		if got.Revision != before.Revision+tc.bumps || len(links) != 2 || links[0].Title != tc.saved || links[1].Title != "" {
			t.Fatalf("revision %d, links %+v", got.Revision, links)
		}
	}
}

func TestPRStatusPollReturnsTerminalPRToSupervision(t *testing.T) {
	for _, terminal := range []string{"merged", "closed"} {
		t.Run(terminal, func(t *testing.T) {
			s, _, task := newSupervisedService(t)
			ctx := context.Background()
			url := "https://github.com/example/app/pull/12"
			s.setTaskStage(ctx, task.ID, "review", url)
			if _, err := reviewErr(s, task.ID, mergePark(url)); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			f := &statusForge{status: TodoPRStatus{State: "open", Checks: "success", Review: "required"}}
			s.deploy.forge = f
			s.sweepPRStatuses(ctx, now)
			got := todoNow(s, task.ID)
			if got.DoneAt != nil || got.Supervision.State != reviewParked || got.PRStatus == nil || got.PRStatus.State != "open" {
				t.Fatalf("ready PR lost its open parked task: %+v", got)
			}
			s.sweepPRStatuses(ctx, now.Add(time.Minute))
			if f.statusCalls != 1 {
				t.Fatalf("polled a fresh observation %d times", f.statusCalls)
			}
			f.status.State = terminal
			s.sweepPRStatuses(ctx, now.Add(deployRecheck))
			got = todoNow(s, task.ID)
			if got.DoneAt != nil || got.PRStatus.State != terminal || got.Supervision.State != reviewPending || got.Supervision.Parked != nil {
				t.Fatalf("terminal PR did not return to review, or auto-closed: %+v, %+v", got, got.Supervision)
			}
			if terminal == "merged" && got.Stage != "merge" {
				t.Fatalf("merged PR stage = %q", got.Stage)
			}
			if terminal == "closed" && got.Stage != "review" {
				t.Fatalf("closed PR advanced as if merged: %q", got.Stage)
			}
			b := &s.supervise
			b.mu.Lock()
			found := false
			for _, signal := range b.pending {
				found = found || signal.Todo == task.ID && signal.Kind == sigReview
			}
			b.mu.Unlock()
			if !found {
				t.Fatal("no supervisor wake was queued")
			}
			raw, _ := json.Marshal(got)
			if !strings.Contains(string(raw), `"pr_status"`) {
				t.Fatal("PR facts not published on Todo")
			}
		})
	}
}

func TestPRStatusFailurePreservesLastObservation(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx, now := context.Background(), time.Now()
	s.setTaskStage(ctx, task.ID, "review", "https://github.com/example/app/pull/12")
	f := &statusForge{status: TodoPRStatus{State: "open", Checks: "failure"}}
	s.deploy.forge = f
	s.sweepPRStatuses(ctx, now)
	before := *todoNow(s, task.ID).PRStatus
	f.statusErr = errors.New("forge unavailable")
	s.sweepPRStatuses(ctx, now.Add(deployRecheck))
	got := todoNow(s, task.ID)
	if got.PRStatus == nil || *got.PRStatus != before || got.Supervision.State == reviewPending {
		t.Fatalf("failure replaced facts or triggered acceptance: %+v", got)
	}
	s.sweepPRStatuses(ctx, now.Add(deployRecheck+time.Minute))
	if f.statusCalls != 2 {
		t.Fatalf("an outage bypassed the polling interval: %d calls", f.statusCalls)
	}
}

func TestPRStatusDoesNotWakeAnUnrelatedLaterPark(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx, now := context.Background(), time.Now()
	s.setTaskStage(ctx, task.ID, "deploy", "https://github.com/example/app/pull/12")
	if _, err := reviewErr(s, task.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	f := &statusForge{status: TodoPRStatus{State: "merged"}}
	s.deploy.forge = f
	s.sweepPRStatuses(ctx, now)
	if got := todoNow(s, task.ID); got.Supervision.State != reviewParked || got.DoneAt != nil {
		t.Fatalf("an already merged task's unrelated park was disturbed: %+v", got)
	}
}

func TestPRStatusPassDoesNotNeedRunningHubCommit(t *testing.T) {
	s, _, task := newSupervisedService(t)
	s.setTaskStage(context.Background(), task.ID, "review", "https://github.com/example/app/pull/12")
	f := &statusForge{status: TodoPRStatus{State: "open", Checks: "success"}}
	s.deploy.forge = f
	s.deploy.hubBuild = func(context.Context) (string, string, error) {
		return "", "", errors.New("hub build unavailable")
	}
	s.sweepDeploys(time.Now())
	if got := todoNow(s, task.ID); got.PRStatus == nil || got.PRStatus.State != "open" || f.statusCalls != 1 {
		t.Fatalf("PR observations depend on the hub's repository/build: calls=%d, facts=%+v", f.statusCalls, got.PRStatus)
	}
}

func TestPRStatusIgnoresAReplacedPR(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx := context.Background()
	oldURL, newURL := "https://github.com/example/app/pull/12", "https://github.com/example/app/pull/13"
	s.setTaskStage(ctx, task.ID, "review", oldURL)
	old := todoNow(s, task.ID)
	if _, err := reviewErr(s, task.ID, mergePark(oldURL)); err != nil {
		t.Fatal(err)
	}
	s.setTaskStage(ctx, task.ID, "review", newURL)
	if err := s.applyPRStatus(ctx, old, TodoPRStatus{URL: oldURL, State: "merged", CheckedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := todoNow(s, task.ID); got.PRStatus != nil || got.Supervision.State != reviewParked || got.PRURL != newURL {
		t.Fatalf("a stale response changed the replacement PR's task: %+v", got)
	}
}

func TestParkWaitsOnPR(t *testing.T) {
	url := "https://github.com/example/app/pull/12"
	for reason, want := range map[string]bool{
		"Waiting for the maintainers to merge " + url:                   true,
		"Waiting for review of https://github.com/Example/App/pull/12":  true,
		"PR #12 waits for the maintainer":                               true,
		"The design team has to pick the icon set first":                false,
		"Waiting for https://github.com/example/app/pull/120 to merge":  false,
		"Waiting for https://github.com/example/other/pull/12 to merge": false,
		"Release 2.1 has to ship first (#120)":                          false,
	} {
		if got := parkWaitsOnPR(&TaskReview{Verdict: reviewParked, WaitingOn: parkSomeoneElse, Reason: reason}, url); got != want {
			t.Errorf("%q: %v, want %v", reason, got, want)
		}
	}
	if parkWaitsOnPR(&TaskReview{Verdict: reviewParked, WaitingOn: parkDate, Reason: "PR #12"}, url) {
		t.Error("a date park waits on the PR")
	}
}

// A park for something else, made before the PR was seen open or after, is not the PR's merge wait: the PR merging
// or closing leaves it parked and queues no review (#7614 review).
func TestPRStatusTerminalPRLeavesAnUnrelatedParkAlone(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		t.Run(when, func(t *testing.T) {
			s, _, task := newSupervisedService(t)
			ctx, now := context.Background(), time.Now()
			s.setTaskStage(ctx, task.ID, "review", "https://github.com/example/app/pull/12")
			park := func() {
				if _, err := reviewErr(s, task.ID, waitingPark()); err != nil {
					t.Fatal(err)
				}
			}
			if when == "before" {
				park()
			}
			f := &statusForge{status: TodoPRStatus{State: "open", Checks: "success"}}
			s.deploy.forge = f
			s.sweepPRStatuses(ctx, now)
			if when == "after" {
				park()
			}
			f.status.State = "merged"
			s.sweepPRStatuses(ctx, now.Add(deployRecheck))
			got := todoNow(s, task.ID)
			if got.PRStatus == nil || got.PRStatus.State != "merged" {
				t.Fatalf("merged PR facts not kept: %+v", got.PRStatus)
			}
			if got.Supervision.State != reviewParked || pendingReviewSignal(s, task.ID) {
				t.Fatalf("a merged PR woke a park for something else: %+v", got.Supervision)
			}
		})
	}
}

// A merged observation moves the stage only while the open to-do and its stage still name that PR: one replaced, or a
// to-do closed, between the facts being kept and the stage update stays where it is (#7614 review).
func TestPRStatusMergedStageNeedsTheSamePR(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx := context.Background()
	oldURL, newURL := "https://github.com/example/app/pull/12", "https://github.com/example/app/pull/13"
	s.setTaskStage(ctx, task.ID, "review", oldURL)
	s.setTaskStage(ctx, task.ID, "review", newURL) // the replacement lands after the old PR's facts were applied
	s.setTaskStageOn(ctx, task.ID, "merge", "", "", false, oldURL)
	if got := todoNow(s, task.ID); got.Stage != "review" || got.PRURL != newURL {
		t.Fatalf("a replaced PR's merge moved the stage: %q (%s)", got.Stage, got.PRURL)
	}
	s.setTaskStageOn(ctx, task.ID, "merge", "", "", false, newURL)
	if got := todoNow(s, task.ID); got.Stage != "merge" {
		t.Fatalf("the current PR's merge did not move the stage: %q", got.Stage)
	}
}

// A terminal PR wakes only a park waiting on an outside event or someone else: a task at work (no review yet) keeps
// its state, and no review is queued (#7614).
func TestPRStatusTerminalPRLeavesAnUnparkedTaskAlone(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx, now := context.Background(), time.Now()
	s.setTaskStage(ctx, task.ID, "review", "https://github.com/example/app/pull/12")
	f := &statusForge{status: TodoPRStatus{State: "open", Checks: "success"}}
	s.deploy.forge = f
	s.sweepPRStatuses(ctx, now)
	before := todoNow(s, task.ID).Supervision.State
	f.status.State = "merged"
	s.sweepPRStatuses(ctx, now.Add(deployRecheck))
	got := todoNow(s, task.ID)
	if got.PRStatus == nil || got.PRStatus.State != "merged" {
		t.Fatalf("merged PR facts not kept: %+v", got.PRStatus)
	}
	if got.Supervision.State != before || got.Supervision.State == reviewPending || pendingReviewSignal(s, task.ID) {
		t.Fatalf("a merged PR changed an unparked task's supervision %q -> %q", before, got.Supervision.State)
	}
}

// The stage's PR is checked before the supervision: an observation of a PR replaced while it was read (the to-do
// still names the old one, the stage the new) neither wakes the park nor keeps its facts (#7614).
func TestPRStatusReplacedInFlightDoesNotWakeTheSupervisor(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx := context.Background()
	oldURL, newURL := "https://github.com/example/app/pull/12", "https://github.com/example/app/pull/13"
	s.setTaskStage(ctx, task.ID, "review", oldURL)
	if _, err := reviewErr(s, task.ID, mergePark(oldURL)); err != nil {
		t.Fatal(err)
	}
	old := todoNow(s, task.ID)
	b := &s.reports
	b.mu.Lock()
	st := b.stages[task.ID]
	st.PR = newURL // the replacement landed in the stages; the to-do is published next
	b.stages[task.ID] = st
	b.mu.Unlock()
	if err := s.applyPRStatus(ctx, old, TodoPRStatus{URL: oldURL, State: "merged", CheckedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := todoNow(s, task.ID); got.Supervision.State != reviewParked || pendingReviewSignal(s, task.ID) {
		t.Fatalf("a replaced PR's observation woke the supervisor: %+v", got.Supervision)
	}
}

type hangingStatusForge struct {
	fakeForge
	called func()
}

func (f *hangingStatusForge) PRStatus(ctx context.Context, _ string, _ int) (TodoPRStatus, error) {
	f.called()
	<-ctx.Done()
	return TodoPRStatus{}, ctx.Err()
}

// PR observations come after the deploy checks, on a deadline of their own: a hanging forge read neither runs
// before the hub's commit is read nor holds the pass for the deploy checks' two minutes (#7614).
func TestPRStatusPassRunsAfterTheDeployChecksOnItsOwnDeadline(t *testing.T) {
	s, _, task := newSupervisedService(t)
	s.setTaskStage(context.Background(), task.ID, "review", "https://github.com/example/app/pull/12")
	var mu sync.Mutex
	var order []string
	note := func(what string) { mu.Lock(); order = append(order, what); mu.Unlock() }
	s.deploy.forge = &hangingStatusForge{called: func() { note("pr") }}
	s.deploy.hubBuild = func(context.Context) (string, string, error) {
		note("hub")
		return "", "", errors.New("hub build unavailable")
	}
	old := prStatusPassMost
	prStatusPassMost = 50 * time.Millisecond
	t.Cleanup(func() { prStatusPassMost = old })
	start := time.Now()
	s.sweepDeploys(time.Now())
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("a hanging PR read held the pass for %s", took)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(order, ",") != "hub,pr" {
		t.Fatalf("order %v, want the hub's commit before the PR reads", order)
	}
}

func pendingPRConflictFor(s *Service, id, url string) (superviseSignal, bool) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	g, ok := b.pending[(superviseSignal{Todo: id, Kind: sigPRConflict, PRURL: url}).id()]
	return g, ok
}

func TestPRStatusConflictSignalsWithoutRunningAgents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status TodoPRStatus
		want   bool
	}{
		{"conflicting", TodoPRStatus{State: "open", HeadOID: "head-a", Conflicts: true}, true},
		{"clean", TodoPRStatus{State: "open", HeadOID: "head-a"}, false},
		{"failed checks only", TodoPRStatus{State: "open", HeadOID: "head-a", Checks: "failure"}, false},
		{"closed", TodoPRStatus{State: "closed", HeadOID: "head-a", Conflicts: true}, false},
		{"merged", TodoPRStatus{State: "merged", HeadOID: "head-a", Conflicts: true}, false},
		{"missing head", TodoPRStatus{State: "open", Conflicts: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task := newPRConflictTask(t, nil)
			if agents := s.taskAgents(context.Background(), task); len(agents) != 0 {
				t.Fatalf("fixture has task agents: %+v", agents)
			}
			s.deploy.forge = &statusForge{status: tc.status}
			s.sweepPRStatuses(context.Background(), time.Now())
			g, ok := pendingPRConflict(s, task.ID)
			if ok != tc.want {
				t.Fatalf("conflict signal = %+v, %v; want %v", g, ok, tc.want)
			}
			if tc.want && (!g.immediate() || g.level() != supervisionTriage) {
				t.Fatalf("conflict is not actionable and urgent: %+v", g)
			}
			sendPendingPRConflicts(t, s)
			notices := f.notices()
			if !tc.want {
				if len(notices) != 0 {
					t.Fatalf("non-conflict notified the supervisor: %q", notices)
				}
				return
			}
			if len(notices) != 1 || !strings.Contains(notices[0], task.PRURL) ||
				!strings.Contains(notices[0], "head-a") || !strings.Contains(notices[0], "PR 有合并冲突") {
				t.Fatalf("supervisor did not receive the conflict facts: %q", notices)
			}
		})
	}
}

func TestPRStatusConflictQueuedSignalRechecksCurrentFacts(t *testing.T) {
	for _, changed := range []string{"resolved", "closed", "new head", "new task PR", "new stage PR", "unlinked", "completed", "no status"} {
		t.Run(changed, func(t *testing.T) {
			s, f, task := newPRConflictTask(t, nil)
			ctx := context.Background()
			status := TodoPRStatus{URL: task.PRURL, State: "open", HeadOID: "head-a", Conflicts: true, CheckedAt: time.Now()}
			if err := s.applyPRStatus(ctx, task, status); err != nil {
				t.Fatal(err)
			}
			g, ok := pendingPRConflict(s, task.ID)
			if !ok {
				t.Fatal("no conflict queued before the facts changed")
			}
			switch changed {
			case "resolved", "closed", "new head":
				switch changed {
				case "resolved":
					status.Conflicts = false
				case "closed":
					status.State = "closed"
				case "new head":
					status.HeadOID = "head-b"
				}
				if err := s.applyPRStatus(ctx, task, status); err != nil {
					t.Fatal(err)
				}
			case "new task PR":
				s.setTaskStage(ctx, task.ID, "review", "https://github.com/example/app/pull/13")
				// The old PR remains followed; remove its facts to model a replaced observation.
				s.todos.mu.Lock()
				s.todos.todos[task.ID].OtherPRs = nil
				s.todos.mu.Unlock()
			case "new stage PR":
				b := &s.reports
				b.mu.Lock()
				stage := b.stages[task.ID]
				stage.PR, stage.PRs = "https://github.com/example/app/pull/13", nil
				b.stages[task.ID] = stage
				b.mu.Unlock()
			case "unlinked":
				s.todos.mu.Lock()
				row := s.todos.todos[task.ID]
				row.PRURL, row.PRs, row.OtherPRs = "https://github.com/example/app/pull/13", nil, []TodoPRStatus{status}
				s.todos.mu.Unlock()
			case "completed", "no status":
				s.todos.mu.Lock()
				if changed == "completed" {
					now := time.Now()
					s.todos.todos[task.ID].DoneAt = &now
				} else {
					s.todos.todos[task.ID].PRStatus = nil
				}
				s.todos.mu.Unlock()
			}
			if _, holds := s.digestEntry(ctx, g, ""); holds {
				t.Fatal("the old queued conflict still holds")
			}
			if s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{g}, "", time.Now(), time.Time{}) ||
				len(f.notices()) != 0 {
				t.Fatalf("a stale queued conflict was delivered: %q", f.notices())
			}
			if changed == "resolved" {
				sendPendingPRConflicts(t, s)
				if len(f.notices()) != 0 {
					t.Fatal("resolved conflict escaped the pending queue recheck")
				}
			}
		})
	}
}

func TestPRStatusConflictIgnoresStalePRAndFailedPersistence(t *testing.T) {
	for _, changed := range []string{"task PR", "stage PR", "persistence"} {
		t.Run(changed, func(t *testing.T) {
			st := &memStore{}
			s, _, task := newPRConflictTask(t, st)
			switch changed {
			case "task PR":
				if err := s.forgetTaskPR(context.Background(), task.ID, task.PRURL, "https://github.com/example/app/pull/13"); err != nil {
					t.Fatal(err)
				}
			case "stage PR":
				b := &s.reports
				b.mu.Lock()
				stage := b.stages[task.ID]
				stage.PR, stage.PRs = "https://github.com/example/app/pull/13", nil
				b.stages[task.ID] = stage
				b.mu.Unlock()
			case "persistence":
				st.FailPuts(errors.New("synthetic stage write failure"))
			}
			err := s.applyPRStatus(context.Background(), task, TodoPRStatus{
				URL: task.PRURL, State: "open", HeadOID: "head-a", Conflicts: true, CheckedAt: time.Now(),
			})
			if (err != nil) != (changed == "persistence") {
				t.Fatalf("apply error = %v", err)
			}
			if g, ok := pendingPRConflict(s, task.ID); ok {
				t.Fatalf("uncommitted or stale facts signalled: %+v", g)
			}
			if got := todoNow(s, task.ID); got.PRStatus != nil {
				t.Fatalf("uncommitted or stale facts published: %+v", got.PRStatus)
			}
		})
	}
}

func TestPRStatusConflictTellsEachHeadOnlyOnce(t *testing.T) {
	st := &memStore{}
	s, f, task := newPRConflictTask(t, st)
	for i, head := range []string{"head-a", "head-a", "head-b", "head-a"} {
		s.deploy.forge = &statusForge{status: TodoPRStatus{State: "open", HeadOID: head, Conflicts: true}}
		s.sweepPRStatuses(context.Background(), time.Now().Add(time.Duration(i)*deployRecheck))
		sendPendingPRConflicts(t, s)
		want := 1
		if i >= 2 {
			want = 2
		}
		if notices := f.notices(); len(notices) != want {
			t.Fatalf("head %s at pass %d: %d notices; want %d: %q", head, i, len(notices), want, notices)
		}
	}
	if got := todoNow(s, task.ID); got.PRStatus.HeadOID != "head-a" {
		t.Fatalf("the current observation did not return to head-a: %+v", got.PRStatus)
	}
}

func TestPRStatusConflictResolvedWhileSupervisorBusyIsNotDelivered(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing relay %v", existing), func(t *testing.T) {
			s, f, task := newPRConflictTask(t, nil)
			ctx := context.Background()
			supervisor, ok := s.session(ctx, "server", "conv1")
			if !ok {
				t.Fatal("missing supervisor")
			}
			supervisor.Status = "working"
			f.setSessions("server", supervisor)
			want := 0
			if existing {
				s.signal(superviseSignal{Todo: task.ID, Kind: sigStalled, Key: "earlier", Detail: "Earlier status event."})
				sendPendingPRConflicts(t, s)
				want = 1
			}
			status := TodoPRStatus{URL: task.PRURL, State: "open", HeadOID: "head-a", Conflicts: true, CheckedAt: time.Now()}
			if err := s.applyPRStatus(ctx, task, status); err != nil {
				t.Fatal(err)
			}
			sendPendingPRConflicts(t, s)
			if _, pending := pendingPRConflict(s, task.ID); !pending || s.queuedFor("conv1") != want || len(f.notices()) != 0 {
				t.Fatal("the conflict was not left pending outside the rendered relay queue")
			}
			for _, msg := range queuedRelays(s, "conv1") {
				if strings.Contains(msg.Text, "head-a") {
					t.Fatal("the conflict was merged into an existing rendered relay")
				}
			}
			status.Conflicts = false
			if err := s.applyPRStatus(ctx, task, status); err != nil {
				t.Fatal(err)
			}
			supervisor.Status = "idle"
			f.setSessions("server", supervisor)
			sessions, err := s.sessions(ctx, "server")
			if err != nil {
				t.Fatal(err)
			}
			s.drainRelays("server", sessions)
			if existing {
				waitFor(t, "the unrelated relay to drain", func() bool { return len(f.notices()) == want })
			}
			sendPendingPRConflicts(t, s)
			if len(f.notices()) != want {
				t.Fatalf("a resolved conflict escaped while its supervisor was busy: %q", f.notices())
			}
		})
	}
}

func TestPRStatusConflictRetriesAfterBusySupervisor(t *testing.T) {
	st := &memStore{}
	s, f, task := newPRConflictTask(t, st)
	ctx := context.Background()
	supervisor, ok := s.session(ctx, "server", "conv1")
	if !ok {
		t.Fatal("missing supervisor")
	}
	supervisor.Status = "working"
	f.setSessions("server", supervisor)
	if err := s.applyPRStatus(ctx, task, TodoPRStatus{
		URL: task.PRURL, State: "open", HeadOID: "head-a", Conflicts: true, CheckedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	sendPendingPRConflicts(t, s)
	key := wakeDeliveryKey(superviseSignal{Todo: task.ID, Kind: sigPRConflict, Key: task.PRURL + "@head-a"})
	requireTodoDeliveryState(t, s, key, todoruntime.Queued())
	supervisor.Status = "idle"
	f.setSessions("server", supervisor)
	sendPendingPRConflicts(t, s)
	if len(f.notices()) != 1 || s.queuedFor("conv1") != 0 {
		t.Fatalf("the still-current conflict did not retry once: %q", f.notices())
	}
	requireTodoDeliveryState(t, s, key, todoruntime.Acked())
}

// Work spanning several PRs (#7935): the poll reads the earlier ones too, the task waits for merge while any of them
// is open, and its supervisor is woken only once the last open one is merged or closed.
func TestPRStatusFollowsEveryPROfTheTask(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx, now := context.Background(), time.Now()
	first, second, last := "https://github.com/example/app/pull/11", "https://github.com/example/app/pull/12", "https://github.com/example/app/pull/13"
	for _, u := range []string{first, second, last} {
		s.setTaskStage(ctx, task.ID, "review", u)
	}
	if _, err := reviewErr(s, task.ID, mergePark(last)); err != nil {
		t.Fatal(err)
	}
	f := &prsForge{byNumber: map[int]TodoPRStatus{
		11: {State: "merged"},
		12: {State: "open", Review: "required", Checks: "success"},
		13: {State: "merged"},
	}}
	s.deploy.forge = f
	s.sweepPRStatuses(ctx, now)
	got := todoNow(s, task.ID)
	if f.calls[11] != 1 || f.calls[12] != 1 || f.calls[13] != 1 {
		t.Fatalf("not every PR was read: %v", f.calls)
	}
	if open := triageOpenPRs(got, now); len(open) != 1 || open[0].URL != second {
		t.Fatalf("open PRs = %+v (current %+v, others %+v)", open, got.PRStatus, got.OtherPRs)
	}
	if tr := triageTodo(listedTodo{Todo: got}, noSessions, now, time.Time{}, time.UTC, false); tr.Section != triagePR {
		t.Fatalf("a task whose earlier PR is open is not waiting for merge: %+v (review %q, status %q, open %d)", tr, triageReviewState(got), triageStatus(got, noSessions, now), len(triageOpenPRs(got, now)))
	}
	if got.Supervision.State != reviewParked {
		t.Fatalf("woken while a PR is still open: %+v", got.Supervision)
	}
	raw, _ := json.Marshal(got)
	if !strings.Contains(string(raw), `"other_prs"`) {
		t.Fatal("earlier PR facts not published on Todo")
	}
	// The last open one merges: woken now; a merged PR is not polled again.
	f.byNumber[12] = TodoPRStatus{State: "merged"}
	s.sweepPRStatuses(ctx, now.Add(deployRecheck))
	got = todoNow(s, task.ID)
	if got.Supervision.State != reviewPending {
		t.Fatalf("last open PR merged without a wake: %+v", got.Supervision)
	}
	if f.calls[11] != 1 {
		t.Fatalf("a merged earlier PR was polled again: %v", f.calls)
	}
}

// A task held at its PRs whose PRs are all found merged the first time they are read is woken once the last one is
// read, not by the first one while the others are still unknown (#7935).
func TestPRStatusWakesAPRHoldOnlyAfterEveryPRIsRead(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx, now := context.Background(), time.Now()
	for _, u := range []string{"https://github.com/example/app/pull/11", "https://github.com/example/app/pull/12"} {
		s.setTaskStage(ctx, task.ID, "review", u)
	}
	if _, err := reviewErr(s, task.ID, mergePark("https://github.com/example/app/pull/12")); err != nil {
		t.Fatal(err)
	}
	f := &prsForge{byNumber: map[int]TodoPRStatus{11: {State: "merged"}, 12: {State: "merged"}}}
	s.deploy.forge = f
	s.sweepPRStatuses(ctx, now)
	if got := todoNow(s, task.ID); got.Supervision.State != reviewPending {
		t.Fatalf("all PRs merged, not woken: %+v", got.Supervision)
	}
}

// Any followed open delivery PR raises a conflict signal (not only the current PR), revalidates against its own facts
// in digestEntry, and deduplicates per PR+head without overwriting sibling PR conflict signals (#15611).
func TestPRStatusConflictSignalsEveryFollowedOpenPR(t *testing.T) {
	st := &memStore{}
	s, f, task := newPRConflictTask(t, st)
	ctx := context.Background()
	first := task.PRURL
	second := "https://github.com/example/app/pull/13"
	current := "https://github.com/example/app/pull/14"
	s.setTaskStage(ctx, task.ID, "review", second)
	s.setTaskStage(ctx, task.ID, "review", current)

	// Sweep 1: only earlier open PR #12 conflicts while #13 and current #14 are clean.
	now := time.Now()
	s.deploy.forge = &prsForge{byNumber: map[int]TodoPRStatus{
		12: {State: "open", HeadOID: "head-12a", Conflicts: true},
		13: {State: "open", HeadOID: "head-13a"},
		14: {State: "open", HeadOID: "head-14a"},
	}}
	s.sweepPRStatuses(ctx, now)
	g12, ok := pendingPRConflictFor(s, task.ID, first)
	if !ok || g12.Key != first+"@head-12a" || g12.PRURL != first {
		t.Fatalf("earlier PR conflict signal = %+v, %v", g12, ok)
	}
	if _, holds := s.digestEntry(ctx, g12, ""); !holds {
		t.Fatal("earlier PR conflict was dropped by digestEntry revalidation")
	}
	sendPendingPRConflicts(t, s)
	if notices := f.notices(); len(notices) != 1 || !strings.Contains(notices[0], first) || !strings.Contains(notices[0], "head-12a") {
		t.Fatalf("supervisor did not receive earlier PR conflict: %q", notices)
	}

	// Sweep 2: #12 stays conflicting at the same head-12a (must dedup), while #13 and current #14 both conflict simultaneously.
	s.deploy.forge = &prsForge{byNumber: map[int]TodoPRStatus{
		12: {State: "open", HeadOID: "head-12a", Conflicts: true},
		13: {State: "open", HeadOID: "head-13a", Conflicts: true},
		14: {State: "open", HeadOID: "head-14a", Conflicts: true},
	}}
	s.sweepPRStatuses(ctx, now.Add(deployRecheck))
	if _, ok := pendingPRConflictFor(s, task.ID, second); !ok {
		t.Fatal("earlier PR #13 conflict overwritten or missing while sibling #14 also conflicts")
	}
	if _, ok := pendingPRConflictFor(s, task.ID, current); !ok {
		t.Fatal("current PR #14 conflict missing while sibling #13 also conflicts")
	}
	sendPendingPRConflicts(t, s)
	notices := f.notices()
	if len(notices) != 2 || !strings.Contains(notices[1], second) || !strings.Contains(notices[1], current) || strings.Contains(notices[1], first) {
		t.Fatalf("multi-PR conflict batch = %q, want #13 and #14 without re-notifying #12@head-12a", notices)
	}

	// Sweep 3: repeated sweep with unchanged heads must not spam.
	s.sweepPRStatuses(ctx, now.Add(2*deployRecheck))
	sendPendingPRConflicts(t, s)
	if got := len(f.notices()); got != 2 {
		t.Fatalf("repeated multi-PR sweep sent duplicate notices: %d", got)
	}

	// Sweep 4: resolving #13 drops a queued conflict for #13 during digest revalidation.
	s.deploy.forge = &prsForge{byNumber: map[int]TodoPRStatus{
		12: {State: "open", HeadOID: "head-12a", Conflicts: true},
		13: {State: "open", HeadOID: "head-13b", Conflicts: true},
		14: {State: "open", HeadOID: "head-14a", Conflicts: true},
	}}
	s.sweepPRStatuses(ctx, now.Add(3*deployRecheck))
	g13b, ok := pendingPRConflictFor(s, task.ID, second)
	if !ok {
		t.Fatal("new conflicting head on earlier PR #13 was not queued")
	}
	if err := s.applyPRStatus(ctx, todoNow(s, task.ID), TodoPRStatus{
		URL: second, State: "open", HeadOID: "head-13b", Conflicts: false, CheckedAt: now.Add(3*deployRecheck + time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if _, holds := s.digestEntry(ctx, g13b, ""); holds {
		t.Fatal("resolved earlier PR conflict still held in digestEntry")
	}
}

// A task whose delivery PRs live only in stage.PRs (with PRURL empty, as populated by repository-link following)
// is still selected by sweepPRStatuses and wakes on merge conflict without repeating for the same head (#15611).
func TestPRStatusConflictPollsAndWakesPRsOnlyTask(t *testing.T) {
	st := &memStore{}
	s, f, task := newPRConflictTask(t, st)
	ctx := context.Background()
	linkedPR := "https://github.com/example/app/pull/21"
	s.reports.mu.Lock()
	stage := s.reports.stages[task.ID]
	stage.PR, stage.PRs, stage.PRStatus, stage.EarlierPRStatus = "", []string{linkedPR}, nil, nil
	s.reports.stages[task.ID] = stage
	s.reports.mu.Unlock()
	s.todos.mu.Lock()
	row := s.todos.todos[task.ID]
	row.PRURL, row.PRs, row.PRStatus, row.OtherPRs = "", []string{linkedPR}, nil, nil
	s.todos.mu.Unlock()

	now := time.Now()
	s.deploy.forge = &prsForge{byNumber: map[int]TodoPRStatus{
		21: {State: "open", HeadOID: "head-linked-1", Conflicts: true},
	}}
	s.sweepPRStatuses(ctx, now)
	g, ok := pendingPRConflictFor(s, task.ID, linkedPR)
	if !ok || g.Key != linkedPR+"@head-linked-1" {
		t.Fatalf("PRs-only task did not queue conflict: %+v, %v", g, ok)
	}
	sendPendingPRConflicts(t, s)
	if notices := f.notices(); len(notices) != 1 || !strings.Contains(notices[0], linkedPR) || !strings.Contains(notices[0], "head-linked-1") {
		t.Fatalf("PRs-only task did not wake supervisor: %q", notices)
	}
	s.sweepPRStatuses(ctx, now.Add(deployRecheck))
	sendPendingPRConflicts(t, s)
	if len(f.notices()) != 1 {
		t.Fatalf("PRs-only task repeated conflict for the same head: %q", f.notices())
	}
}

// Merge conflicts block upstream merge, so parked merge waits must wake the supervisor once per PR+head
// (both when observed during the park and when queued just before parking), without repeating for the same head (#15611).
func TestPRStatusConflictWakesDuringMergeParkAndDeduplicates(t *testing.T) {
	for _, parkFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("park first %t", parkFirst), func(t *testing.T) {
			st := &memStore{}
			s, f, task := newPRConflictTask(t, st)
			ctx := context.Background()
			park := func() {
				t.Helper()
				if _, err := reviewErr(s, task.ID, mergePark(task.PRURL)); err != nil {
					t.Fatal(err)
				}
			}
			if parkFirst {
				park()
			}
			now := time.Now()
			task, _ = s.todoNow(task.ID)
			status := TodoPRStatus{URL: task.PRURL, State: "open", HeadOID: "conflicting-head", Conflicts: true, CheckedAt: now}
			if err := s.applyPRStatus(ctx, task, status); err != nil {
				t.Fatal(err)
			}
			if !parkFirst {
				if _, ok := pendingPRConflictFor(s, task.ID, task.PRURL); !ok {
					t.Fatal("ordinary conflict was not queued before the park")
				}
				park()
			} else if _, ok := pendingPRConflictFor(s, task.ID, task.PRURL); !ok {
				t.Fatal("merge-parked conflict did not queue sigPRConflict")
			}
			sendPendingPRConflicts(t, s)
			task, _ = s.todoNow(task.ID)
			if task.PRStatus == nil || !task.PRStatus.Conflicts || task.Supervision.parking() == nil {
				t.Fatalf("fact=%+v park=%+v", task.PRStatus, task.Supervision.parking())
			}
			if notices := f.notices(); len(notices) != 1 || !strings.Contains(notices[0], task.PRURL) || !strings.Contains(notices[0], "conflicting-head") {
				t.Fatalf("merge-parked conflict did not wake supervisor once: %q", notices)
			}
			// Repeated observation at the same conflicting head must not spam.
			status.CheckedAt = now.Add(deployRecheck)
			if err := s.applyPRStatus(ctx, task, status); err != nil {
				t.Fatal(err)
			}
			sendPendingPRConflicts(t, s)
			if len(f.notices()) != 1 {
				t.Fatalf("repeated parked conflict head spammed supervisor: %q", f.notices())
			}
			// A new conflicting head notifies once more.
			status.HeadOID = "conflicting-head-2"
			status.CheckedAt = now.Add(2 * deployRecheck)
			if err := s.applyPRStatus(ctx, todoNow(s, task.ID), status); err != nil {
				t.Fatal(err)
			}
			sendPendingPRConflicts(t, s)
			if notices := f.notices(); len(notices) != 2 || !strings.Contains(notices[1], "conflicting-head-2") {
				t.Fatalf("new conflicting head while parked did not wake once: %q", notices)
			}
		})
	}
}

func closeTodoAt(s *Service, id string, at time.Time) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	s.todos.todos[id].DoneAt = &at
}

func prStatusClaimCount(t *testing.T, st Store) int {
	t.Helper()
	claims, err := st.(interface {
		SettingsPrefix(context.Context, string) (map[string]json.RawMessage, error)
	}).SettingsPrefix(context.Background(), prStatusClaimPrefix)
	if err != nil {
		t.Fatal(err)
	}
	return len(claims)
}

func TestPRStatusCarriesTheForgeMergeTime(t *testing.T) {
	body := `{"state":"closed","merged":true,"merged_at":"2026-03-04T13:06:07+08:00","closed_at":"2026-03-04T13:06:08+08:00"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/repos/example/app/pulls/12" {
			t.Errorf("unexpected request: %s", r.URL)
			http.Error(w, "unexpected", http.StatusNotFound)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	forge := githubForge{base: srv.URL, client: srv.Client()}
	got, err := forge.PRStatus(context.Background(), "example/app", 12)
	want := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if err != nil || got.State != "merged" || got.MergedAt == nil || !got.MergedAt.Equal(want) {
		t.Fatalf("merged PR = %+v, %v; want merged_at %s", got, err, want)
	}
	raw, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(raw), `"merged_at":"2026-03-04T05:06:07Z"`) {
		t.Fatalf("the wire lacks the merge time: %s %v", raw, err)
	}
	body = `{"state":"closed","merged":false,"closed_at":"2026-03-04T13:06:08+08:00"}`
	got, err = forge.PRStatus(context.Background(), "example/app", 12)
	raw, _ = json.Marshal(got)
	if err != nil || got.State != "closed" || got.MergedAt != nil || strings.Contains(string(raw), "merged_at") {
		t.Fatalf("a PR closed without a merge is dated as one: %s %v", raw, err)
	}
}

func TestClosedTaskGetsOneFinalLookAtItsPR(t *testing.T) {
	st := &todoReadyRepoStore{memStore: &memStore{}}
	s, f, task := newPRConflictTask(t, st)
	ctx, now := context.Background(), time.Now()
	forge := &prsForge{byNumber: map[int]TodoPRStatus{12: {State: "open", HeadOID: "h"}}}
	s.deploy.forge = forge
	s.sweepPRStatuses(ctx, now)
	if got := todoNow(s, task.ID).PRStatus; got == nil || got.State != "open" || got.MergedAt != nil {
		t.Fatalf("premise: the open PR was not observed open: %+v", got)
	}
	signals, notices, cards, claims := pendingKinds(s, task.ID), len(f.notices()), len(s.pendingQuestions()), prStatusClaimCount(t, st)

	closeTodoAt(s, task.ID, now.Add(time.Minute))
	mergedAt := now.Add(30 * time.Second).UTC().Truncate(time.Second)
	forge.byNumber[12] = TodoPRStatus{State: "merged", HeadOID: "h", MergedAt: &mergedAt}
	s.sweepPRStatuses(ctx, now.Add(2*time.Minute))
	got := todoNow(s, task.ID)
	if got.PRStatus == nil || got.PRStatus.State != "merged" || got.PRStatus.MergedAt == nil || !got.PRStatus.MergedAt.Equal(mergedAt) {
		t.Fatalf("the closed task's PR facts = %+v; want merged at %s", got.PRStatus, mergedAt)
	}
	if got.DoneAt == nil || got.Stage != task.Stage || got.Supervision.State != task.Supervision.State {
		t.Fatalf("the final look changed the task: done=%v stage=%q state=%q", got.DoneAt, got.Stage, got.Supervision.State)
	}
	var stages map[string]todoStage
	if ok, err := st.Setting(ctx, reportStagesKey, &stages); err != nil || !ok || stages[task.ID].PRStatus == nil ||
		stages[task.ID].PRStatus.State != "merged" || stages[task.ID].PRStatus.MergedAt == nil {
		t.Fatalf("the facts were not saved: %+v %v", stages[task.ID].PRStatus, err)
	}
	if !slices.Equal(pendingKinds(s, task.ID), signals) || len(f.notices()) != notices || len(s.pendingQuestions()) != cards || prStatusClaimCount(t, st) != claims {
		t.Fatalf("the final look produced side effects")
	}
	if n := s.mergedPRsSince(now.Add(-time.Hour), now.Add(2*time.Minute)); n != 1 {
		t.Errorf("merged in the past hour = %d, want 1", n)
	}
	for i := 1; i <= 3; i++ {
		s.sweepPRStatuses(ctx, now.Add(2*time.Minute+time.Duration(i)*deployRecheck))
	}
	if forge.calls[12] != 2 {
		t.Fatalf("PR read %d times, want once open and once after the close", forge.calls[12])
	}
}

func TestFinalLookReadsOnlyTheTasksOwnPRsOnce(t *testing.T) {
	const own, earlier, reference, external = "https://github.com/example/app/pull/12", "https://github.com/example/app/pull/11",
		"https://github.com/example/app/pull/99", "https://github.com/example/app/pull/77"
	st := &todoReadyRepoStore{memStore: &memStore{}}
	s, _, task := newPRConflictTask(t, st)
	ctx, now := context.Background(), time.Now()
	for _, u := range []string{reference, earlier, own} {
		s.setTaskStage(ctx, task.ID, "review", u)
	}
	st.setRepo(task.ID, repository.TaskSet{TodoID: task.ID, Repositories: []repository.TaskRepository{{Links: []repository.TaskLink{
		{Kind: "pull_request", CanonicalURL: own, Role: repository.LinkRoleDelivery},
		{Kind: "pull_request", CanonicalURL: earlier, Role: repository.LinkRoleDelivery},
		{Kind: "pull_request", CanonicalURL: reference, Role: repository.LinkRoleReference},
	}}}})
	if _, err := reviewErr(s, task.ID, externalPRParkArgs(external)); err != nil {
		t.Fatal(err)
	}
	forge := &prsForge{byNumber: map[int]TodoPRStatus{
		11: {State: "merged", HeadOID: "a"}, 12: {State: "open", HeadOID: "b"}, 77: {State: "open", HeadOID: "c"}, 99: {State: "open", HeadOID: "d"}}}
	s.deploy.forge = forge
	s.sweepPRStatuses(ctx, now)
	if forge.calls[11] != 1 || forge.calls[12] != 1 || forge.calls[77] != 1 || forge.calls[99] != 0 {
		t.Fatalf("premise: reads while open = %v", forge.calls)
	}
	closeTodoAt(s, task.ID, now.Add(time.Minute))
	for i := 0; i <= 3; i++ {
		s.sweepPRStatuses(ctx, now.Add(2*time.Minute+time.Duration(i)*deployRecheck))
	}
	if forge.calls[12] != 2 || forge.calls[11] != 1 || forge.calls[77] != 1 || forge.calls[99] != 0 {
		t.Fatalf("post-close reads = %v", forge.calls)
	}
	if got := todoNow(s, task.ID).PRStatus; got == nil || got.State != "open" || got.CheckedAt.Before(now.Add(time.Minute)) {
		t.Errorf("the look after the close was not kept: %+v", got)
	}
}

func TestFinalLookSkipsCancelledAndOldTasksAndRetriesAFailedRead(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	open := func(t *testing.T) (*Service, *erringPRsForge, Todo) {
		st := &todoReadyRepoStore{memStore: &memStore{}}
		s, _, task := newPRConflictTask(t, st)
		forge := &erringPRsForge{prsForge: prsForge{byNumber: map[int]TodoPRStatus{12: {State: "open", HeadOID: "h"}}}}
		s.deploy.forge = forge
		s.sweepPRStatuses(ctx, now)
		forge.byNumber[12] = TodoPRStatus{State: "merged", HeadOID: "h"}
		return s, forge, task
	}
	t.Run("cancelled", func(t *testing.T) {
		s, forge, task := open(t)
		closeTodoAt(s, task.ID, now.Add(time.Minute))
		s.todos.mu.Lock()
		s.todos.todos[task.ID].DoneBy = db.DoneByCancelled
		s.todos.mu.Unlock()
		s.sweepPRStatuses(ctx, now.Add(deployRecheck+time.Minute))
		if forge.calls[12] != 1 {
			t.Fatalf("a cancelled task's PR was read %d more time(s)", forge.calls[12]-1)
		}
	})
	t.Run("closed a day ago", func(t *testing.T) {
		s, forge, task := open(t)
		closeTodoAt(s, task.ID, now.Add(time.Minute))
		s.sweepPRStatuses(ctx, now.Add(time.Minute+prFinalLookWindow))
		if forge.calls[12] != 1 {
			t.Fatalf("a task closed a day ago had its PR read %d more time(s)", forge.calls[12]-1)
		}
	})
	t.Run("failed read", func(t *testing.T) {
		s, forge, task := open(t)
		closeTodoAt(s, task.ID, now.Add(time.Minute))
		forge.fail = map[int]bool{12: true}
		s.sweepPRStatuses(ctx, now.Add(2*time.Minute))
		forge.fail = nil
		s.sweepPRStatuses(ctx, now.Add(3*time.Minute))
		if got := todoNow(s, task.ID).PRStatus; got == nil || got.State != "open" || forge.calls[12] != 1 {
			t.Fatalf("a failed read was retried at once: %+v, %d reads", got, forge.calls[12])
		}
		s.sweepPRStatuses(ctx, now.Add(2*time.Minute+deployRecheck))
		got := todoNow(s, task.ID).PRStatus
		if got == nil || got.State != "merged" || got.MergedAt == nil || forge.calls[12] != 2 || !got.MergedAt.Equal(now.Add(2*time.Minute+deployRecheck)) {
			t.Fatalf("the read was not retried after deployRecheck: %+v, %d reads", got, forge.calls[12])
		}
	})
}

func TestLinkOnlyDeliveryPROfAClosedTaskIsFollowed(t *testing.T) {
	const delivery = "https://github.com/example/app/pull/21"
	s, f, st, task := newLinkedDeliveryTask(t)
	ctx, now := context.Background(), time.Now()
	forge := &prsForge{byNumber: map[int]TodoPRStatus{}}
	s.deploy.forge = forge
	s.sweepPRStatuses(ctx, now)
	st.setRepo(task.ID, repository.TaskSet{TodoID: task.ID, Repositories: []repository.TaskRepository{{Links: []repository.TaskLink{
		{Kind: "pull_request", CanonicalURL: delivery, Role: repository.LinkRoleDelivery}}}}})
	mergedAt := now.Add(30 * time.Second).UTC().Truncate(time.Second)
	forge.byNumber[21] = TodoPRStatus{State: "merged", HeadOID: "a", MergedAt: &mergedAt}
	closeTodoAt(s, task.ID, now.Add(time.Minute))
	notices := len(f.notices())

	s.sweepPRStatuses(ctx, now.Add(2*time.Minute))
	if got := todoNow(s, task.ID); forge.calls[21] != 0 || len(got.PRs) != 0 {
		t.Fatalf("links read again before deployRecheck: PRs %v, reads %v", got.PRs, forge.calls)
	}
	s.sweepPRStatuses(ctx, now.Add(deployRecheck))
	got := todoNow(s, task.ID)
	i := slices.IndexFunc(got.OtherPRs, func(p TodoPRStatus) bool { return p.URL == delivery })
	if !slices.Contains(got.PRs, delivery) || forge.calls[21] != 1 || i < 0 || got.OtherPRs[i].State != "merged" || got.OtherPRs[i].MergedAt == nil || !got.OtherPRs[i].MergedAt.Equal(mergedAt) {
		t.Fatalf("linked PR not followed and dated: PRs=%v other=%+v reads=%v", got.PRs, got.OtherPRs, forge.calls)
	}
	if _, ok := pendingPRMerged(s, task.ID, delivery); ok || len(f.notices()) != notices {
		t.Fatalf("closed task supervisor was woken: %v", pendingKinds(s, task.ID))
	}
	s.sweepPRStatuses(ctx, now.Add(2*deployRecheck))
	if forge.calls[21] != 1 {
		t.Fatalf("merged PR read again: %d", forge.calls[21])
	}
}

func TestMergedPRsAreCountedByTheirMergeTime(t *testing.T) {
	const first, second, old = "https://github.com/example/app/pull/21", "https://github.com/example/app/pull/22", "https://github.com/example/app/pull/20"
	s, _, _, task := newLinkedDeliveryTask(t,
		repository.TaskLink{Kind: "pull_request", CanonicalURL: first, Role: repository.LinkRoleDelivery},
		repository.TaskLink{Kind: "pull_request", CanonicalURL: second, Role: repository.LinkRoleDelivery})
	ctx := context.Background()
	day1 := time.Now().Add(-48 * time.Hour)
	day3 := day1.Add(48 * time.Hour)
	mergedDay1, mergedDay3 := day1.Add(-time.Minute).UTC(), day3.Add(-10*time.Minute).UTC()
	forge := &prsForge{byNumber: map[int]TodoPRStatus{21: {State: "merged", HeadOID: "a", MergedAt: &mergedDay1}, 22: {State: "open", HeadOID: "b"}}}
	s.deploy.forge = forge
	s.sweepPRStatuses(ctx, day1)
	forge.byNumber[22] = TodoPRStatus{State: "merged", HeadOID: "b", MergedAt: &mergedDay3}
	closeTodoAt(s, task.ID, day3.Add(-5*time.Minute))
	s.sweepPRStatuses(ctx, day3)
	if s.mergedPRsSince(day3.Add(-24*time.Hour), day3) != 1 || s.mergedPRsSince(day1.Add(-24*time.Hour), day1) != 1 || s.mergedPRsSince(day3.Add(-time.Minute), day3) != 0 {
		t.Fatalf("unexpected mergedPRsSince counts")
	}
	other, err := s.createTodo(ctx, "Follow the reminder fix", "Uses the same PR.", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos[other.ID].PRStatus = &TodoPRStatus{URL: second + "/files", State: "merged", MergedAt: &mergedDay3, CheckedAt: day3}
	s.todos.todos[other.ID].OtherPRs = []TodoPRStatus{{URL: old, State: "merged", CheckedAt: day3}}
	s.todos.mu.Unlock()
	if n := s.mergedPRsSince(day3.Add(-24*time.Hour), day3); n != 1 {
		t.Fatalf("merged on day 3 = %d, want 1", n)
	}
}

func TestScheduledWorkQueueStartsWithMergedPRCount(t *testing.T) {
	s, _, _, task := newLinkedDeliveryTask(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
	if block := s.scheduledWorkQueueBlock(ctx, "sched"); !strings.HasPrefix(block, "<persona-work-queue>\nPRs merged in the past hour: 0\n") || !strings.Contains(block, "\nActive tasks: ") {
		t.Fatalf("block without merges:\n%s", block)
	}
	recent, stale := time.Now().Add(-10*time.Minute), time.Now().Add(-2*time.Hour)
	s.todos.mu.Lock()
	s.todos.todos[task.ID].PRStatus = &TodoPRStatus{URL: "https://github.com/example/app/pull/21", State: "merged", MergedAt: &recent}
	s.todos.todos[task.ID].OtherPRs = []TodoPRStatus{{URL: "https://github.com/example/app/pull/20", State: "merged", MergedAt: &stale}, {URL: "https://github.com/example/app/pull/22", State: "open"}}
	for i := range 20 {
		id := fmt.Sprintf("todo_busy_%02d", i)
		s.todos.todos[id] = &Todo{ID: id, Title: strings.Repeat("VeryLongTaskTitleSegment", 6), Origin: "conv1",
			CreatedAt: recent.Add(time.Duration(i) * time.Second), Agents: []TodoAgent{{MachineID: "box", SessionID: "s-" + id}}}
	}
	s.todos.mu.Unlock()
	block := s.scheduledWorkQueueBlock(ctx, "sched")
	if !strings.HasPrefix(block, "<persona-work-queue>\nPRs merged in the past hour: 1\n") || !strings.Contains(block, "\nActive tasks (20): ") || !strings.HasSuffix(block, "\n</persona-work-queue>") {
		t.Fatalf("block with one merge:\n%s", block)
	}
	if n := len([]rune(block)); n > scheduledWorkQueueMaxRunes {
		t.Fatalf("block is %d runes, over %d", n, scheduledWorkQueueMaxRunes)
	}
}
