//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodoReadySupervisorDirectionFallbackAndTaskLeaderContract(t *testing.T) {
	s, f := newTodoReadyService(t, &memStore{})
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "dir1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	cfg := s.settings(ctx)
	failSupervisionIf(t, s.todoReadySupervisor(ctx, cfg, Todo{DirectionID: "inactive", Origin: "conv1"}) != "conv1", "inactive direction swallowed main origin")
	failSupervisionIf(t, s.todoReadySupervisor(ctx, cfg, Todo{DirectionID: "dir1", Origin: "conv1"}) != "dir1", "live direction was not preferred")
	putTestTodo(s, &Todo{ID: "leader-task", Agents: []TodoAgent{{MachineID: "server", SessionID: "lead-agent", Source: sourceLeader}}})
	worker := Todo{DirectionID: "dir1", Origin: "conv1", Supervision: &Supervision{Supervisor: leaderRef("server", "lead-agent")}}
	failSupervisionIf(t, s.todoReadySupervisor(ctx, cfg, worker) != "", "task leader route must return empty for leaderRoute")
}

func TestTodoAfterReadySinglePrereqTodoCompleteRoutesToMainNotBackground(t *testing.T) {
	s, f := newTodoReadyService(t, &memStore{})
	ctx := context.Background()

	// Enable background supervisor to verify todo_ready wakes Main chat directly rather than BackgroundSupervisor.
	s.noBackground = false
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor = "bg1"
		v.BackgroundSupervisorMachineID = "server"
		now := time.Now().UTC()
		v.BackgroundSupervisorAt = &now
	})
	f.known["bg1"] = true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	f.setHello(func(h *Hello) { h.Assistant.CompleteAgentlessTodos = true })

	root := createRequestAndPiece(t, s, "conv1", "Batch rollout", "", "", nil)
	pre := createRequestAndPiece(t, s, "conv1", "Batch 1 schema", "", root.ID, nil)
	dep := createRequestAndPiece(t, s, "conv1", "Batch 2 migration", "Launch on box:/code/app with readonly=false", root.ID, []string{pre.ID})

	raw, _ := json.Marshal(map[string]any{"id": pre.ID})
	if _, err := s.toolTodo(ctx, "server", "conv1", "todo_complete", raw); err != nil {
		t.Fatalf("todo_complete: %v", err)
	}

	waitFor(t, "todo_ready wake to main", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
	msg := sendsToConversation(f, "conv1")[0]
	for _, want := range []string{
		"signal=todo_ready",
		dep.ID,
		dep.Title,
		"https://persona.example/todos/" + dep.ID,
		pre.ID,
		pre.Title,
		"Launch on box:/code/app with readonly=false",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("wake message missing %q:\n%s", want, msg)
		}
	}
	failSupervisionIf(t, len(sendsToConversation(f, "bg1")) != 0, "background supervisor got %d wakes, want 0", len(sendsToConversation(f, "bg1")))
	// Safety: dependent to-do must remain open with no auto-started Agent.
	afterDep := todoNow(s, dep.ID)
	if afterDep.DoneAt != nil || todoHasActiveAgent(afterDep) {
		t.Fatalf("dependent to-do was silently closed or started: %+v", afterDep)
	}
	if len(f.starts) != 0 {
		t.Fatalf("expected 0 auto-started agents, got %d", len(f.starts))
	}
}

func TestTodoAfterReadyMultiPrereqPartialAndTaskReviewAccepted(t *testing.T) {
	s, f := newTodoReadyService(t, &memStore{})
	ctx := context.Background()

	root := createRequestAndPiece(t, s, "conv1", "Release train", "", "", nil)
	p1 := createRequestAndPiece(t, s, "conv1", "Prereq 1", "", root.ID, nil)
	p2 := createRequestAndPiece(t, s, "conv1", "Prereq 2", "", root.ID, nil)
	p3 := createRequestAndPiece(t, s, "conv1", "Prereq 3 (cancelled)", "", root.ID, nil)
	dep := createRequestAndPiece(t, s, "conv1", "Batch 2 task", "Start after p1 and p2", root.ID, []string{p1.ID, p2.ID})
	depCancelled := createRequestAndPiece(t, s, "conv1", "Depends on cancelled", "", root.ID, []string{p2.ID, p3.ID})

	s.superviseTodo(ctx, dep.ID, "conv1", nil, 0)
	_, err := reviewErr(s, dep.ID, map[string]any{
		"verdict": "parked", "waiting_on": parkExternalEvent, "reason": "Wait for both upstream tasks",
		"evidence": map[string]any{"kind": parkExternalEvent, "next_actor": "external", "target": p1.ID, "url": "https://persona.example/todos/" + p1.ID, "wake": "All prerequisites settle"},
	})
	failSupervisionIf(t, err != nil, "park: %v", err)
	s.superviseTodo(ctx, p1.ID, "conv1", nil, 0)
	s.superviseTodo(ctx, p2.ID, "conv1", nil, 0)
	s.superviseTodo(ctx, p3.ID, "conv1", nil, 0)

	// A cancelled prerequisite alone cannot wake a dependent with other open prerequisites.
	if closed, err := s.reviewDoneTodo(ctx, p3.ID, "cancelled", false); err != nil || !closed {
		t.Fatalf("cancel p3: closed=%v err=%v", closed, err)
	}
	// Completing only 1 of 2 prerequisites must NOT emit a premature wake.
	if closed, err := s.reviewDoneTodo(ctx, p1.ID, "accepted", true); err != nil || !closed {
		t.Fatalf("accept p1: closed=%v err=%v", closed, err)
	}
	requireNoTodoReadyQueued(t, s, "premature wake after partial satisfaction / cancellation")
	failSupervisionIf(t, len(sendsToConversation(f, "conv1")) != 0, "premature wake after partial satisfaction / cancellation: %v", sendsToConversation(f, "conv1"))

	failSupervisionIf(t, !todoNow(s, dep.ID).parkedAfter(), "early park release")
	// The second completion unblocks dep and raises a separate decision for depCancelled.
	if closed, err := s.reviewDoneTodo(ctx, p2.ID, "accepted", true); err != nil || !closed {
		t.Fatalf("accept p2: closed=%v err=%v", closed, err)
	}
	waitFor(t, "both todo_ready wakes", func() bool {
		msg := strings.Join(sendsToConversation(f, "conv1"), "\n")
		return strings.Contains(msg, dep.ID) && strings.Contains(msg, depCancelled.ID)
	})
	msg := strings.Join(sendsToConversation(f, "conv1"), "\n")
	for _, want := range []string{"signal=todo_ready", dep.ID, p1.ID, p1.Title, p2.ID, p2.Title, "Start after p1 and p2"} {
		if !strings.Contains(msg, want) {
			t.Errorf("multi-prereq wake missing %q:\n%s", want, msg)
		}
	}
	if !strings.Contains(msg, p3.ID+"，已取消") || !strings.Contains(msg, "调整依赖") {
		t.Fatalf("cancelled prerequisite did not explain the decision:\n%s", msg)
	}
	waitFor(t, "dependency park released", func() bool { return todoNow(s, dep.ID).Supervision.parking() == nil })
	got := prompts.RenderSnapshot(prompts.Snapshot{Tasks: s.snapshotTasksIncludingRecent(ctx, "", false)})
	for _, want := range []string{"子项 2/5 已完成", "前置已就绪，待执行或收口", "前置阻塞，待处置（1 项已取消）"} {
		if !strings.Contains(got, want) {
			t.Errorf("snapshot missing %q:\n%s", want, got)
		}
	}
}

func TestTodoAfterReadyPRMergeExactDelivery(t *testing.T) {
	t.Run("single delivery PR open and closed do not satisfy; merged satisfies once", func(t *testing.T) {
		s, f := newTodoReadyService(t, &memStore{})
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Feature", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Backend PR", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Frontend follow-up", "Rebase onto main after backend merge", root.ID, []string{pre.ID})

		prURL := "https://github.com/example/app/pull/101"
		s.setTaskStage(ctx, pre.ID, "review", prURL)
		now := time.Now().UTC()

		// Merely opening a PR must NOT satisfy a merge dependency.
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: prURL, State: "open", CheckedAt: now}); err != nil {
			t.Fatalf("apply open PR: %v", err)
		}
		// Closing without merging must NOT satisfy either.
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: prURL, State: "closed", CheckedAt: now.Add(time.Second)}); err != nil {
			t.Fatalf("apply closed PR: %v", err)
		}
		requireNoTodoReadyQueued(t, s, "non-merged PR emitted premature wake")
		failSupervisionIf(t, len(sendsToConversation(f, "conv1")) != 0, "non-merged PR emitted premature wake: %v", sendsToConversation(f, "conv1"))

		// Merging the delivery PR emits todo_ready with the merged PR URL.
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: prURL, State: "merged", CheckedAt: now.Add(2 * time.Second)}); err != nil {
			t.Fatalf("apply merged PR: %v", err)
		}
		waitFor(t, "PR merge todo_ready wake", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		msg := sendsToConversation(f, "conv1")[0]
		for _, want := range []string{"signal=todo_ready", dep.ID, pre.ID, prURL, "PR 已合并", "Rebase onto main after backend merge"} {
			if !strings.Contains(msg, want) {
				t.Errorf("PR merge wake missing %q:\n%s", want, msg)
			}
		}

		// Later accepting/completing pre must NOT emit a duplicate todo_ready wake for dep.
		if closed, err := s.reviewDoneTodo(ctx, pre.ID, "accepted after merge", true); err != nil || !closed {
			t.Fatalf("reviewDoneTodo after merge: closed=%v err=%v", closed, err)
		}
		requireNoTodoReadyQueued(t, s, "completing already-merged prerequisite re-emitted wake")
		if got := len(sendsToConversation(f, "conv1")); got != 1 {
			t.Fatalf("completing already-merged prerequisite re-emitted wake: got %d wakes", got)
		}
	})

	t.Run("multi-PR prerequisite waits until all bound delivery PRs merge", func(t *testing.T) {
		s, f := newTodoReadyService(t, &memStore{})
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Multi-PR feature", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Two-PR backend", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Dependent task", "Notes", root.ID, []string{pre.ID})

		pr1 := "https://github.com/example/app/pull/201"
		pr2 := "https://github.com/example/app/pull/202"
		s.setTaskStage(ctx, pre.ID, "review", pr1)
		s.setTaskStage(ctx, pre.ID, "review", pr2) // pr1 moves to pre.PRs, pr2 is pre.PRURL
		now := time.Now().UTC()

		// Merge pr1 while pr2 is still open -> no wake.
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: pr1, State: "merged", CheckedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: pr2, State: "open", CheckedAt: now}); err != nil {
			t.Fatal(err)
		}
		requireNoTodoReadyQueued(t, s, "partial PR merge emitted premature wake")
		failSupervisionIf(t, len(sendsToConversation(f, "conv1")) != 0, "partial PR merge emitted premature wake: %v", sendsToConversation(f, "conv1"))

		// Merge pr2 -> now all bound delivery PRs are merged.
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: pr2, State: "merged", CheckedAt: now.Add(time.Second)}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "all-PRs-merged wake", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		msg := sendsToConversation(f, "conv1")[0]
		for _, want := range []string{dep.ID, pr1, pr2} {
			if !strings.Contains(msg, want) {
				t.Errorf("multi-PR wake missing %q:\n%s", want, msg)
			}
		}
	})

	t.Run("reference-role PR is ignored while unmerged delivery-role repo PR blocks", func(t *testing.T) {
		repoStore := &todoReadyRepoStore{
			memStore: &memStore{},
			repos:    map[string]repository.TaskSet{},
		}
		s, f := newTodoReadyService(t, repoStore)
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Repo roles", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Prereq with repo bindings", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Next piece", "", root.ID, []string{pre.ID})

		prDelivery1 := "https://github.com/example/app/pull/301"
		prDelivery2 := "https://github.com/example/app/pull/302"
		prRef := "https://github.com/example/app/pull/999"
		s.setTaskStage(ctx, pre.ID, "review", prDelivery1)

		// Bind prDelivery2 as delivery (unmerged) and prRef as reference.
		repoStore.repos[pre.ID] = repository.TaskSet{
			TodoID: pre.ID,
			Repositories: []repository.TaskRepository{{
				RepoID: "repo_1",
				Links: []repository.TaskLink{
					{Kind: "pull_request", CanonicalURL: prDelivery1, Role: repository.LinkRoleDelivery},
					{Kind: "pull_request", CanonicalURL: prDelivery2, Role: repository.LinkRoleDelivery},
					{Kind: "pull_request", CanonicalURL: prRef, Role: repository.LinkRoleReference},
				},
			}},
		}
		now := time.Now().UTC()
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: prDelivery1, State: "merged", CheckedAt: now}); err != nil {
			t.Fatal(err)
		}
		requireNoTodoReadyQueued(t, s, "unmerged delivery repo PR failed to block wake")
		failSupervisionIf(t, len(sendsToConversation(f, "conv1")) != 0, "unmerged delivery repo PR failed to block wake: %v", sendsToConversation(f, "conv1"))

		// Downgrade prDelivery2 to reference (only prDelivery1 is a delivery PR, and it is already merged).
		repoStore.repos[pre.ID] = repository.TaskSet{
			TodoID: pre.ID,
			Repositories: []repository.TaskRepository{{
				RepoID: "repo_1",
				Links: []repository.TaskLink{
					{Kind: "pull_request", CanonicalURL: prDelivery1, Role: repository.LinkRoleDelivery},
					{Kind: "pull_request", CanonicalURL: prDelivery2, Role: repository.LinkRoleReference},
					{Kind: "pull_request", CanonicalURL: prRef, Role: repository.LinkRoleReference},
				},
			}},
		}
		s.sweepTodoAfterReady(ctx)
		waitFor(t, "reference-only remaining PR unblocks", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		msg := sendsToConversation(f, "conv1")[0]
		if !strings.Contains(msg, dep.ID) || !strings.Contains(msg, prDelivery1) || strings.Contains(msg, prRef) {
			t.Fatalf("unexpected wake payload:\n%s", msg)
		}
	})
}

func TestTodoAfterReadySkipsAlreadyStartedDependent(t *testing.T) {
	s, f := newTodoReadyService(t, &memStore{})
	ctx := context.Background()

	root := createRequestAndPiece(t, s, "conv1", "Skip started", "", "", nil)
	pre := createRequestAndPiece(t, s, "conv1", "Prereq", "", root.ID, nil)
	dep := createRequestAndPiece(t, s, "conv1", "Already started dependent", "", root.ID, []string{pre.ID})

	// Link an active Agent to dep before pre completes.
	if err := s.linkTodoAgent(ctx, dep.ID, "box", "agent_dep", "Working on dep", "/code/app", "claude"); err != nil {
		t.Fatalf("linkTodoAgent: %v", err)
	}
	done := true
	if _, err := s.editTodo(ctx, pre.ID, db.TodoEdit{Done: &done}); err != nil {
		t.Fatalf("complete pre: %v", err)
	}
	requireNoTodoReadyQueued(t, s, "already-started dependent received unexpected wake")
	failSupervisionIf(t, len(sendsToConversation(f, "conv1")) != 0, "already-started dependent received unexpected wake: %v", sendsToConversation(f, "conv1"))

	// Also verify delivery-time revalidation: if a dependent gains an active Agent while the signal is gathered,
	// digestEntry drops the stale wake.
	pre2 := createRequestAndPiece(t, s, "conv1", "Prereq 2", "", root.ID, nil)
	dep2 := createRequestAndPiece(t, s, "conv1", "Started during gather", "", root.ID, []string{pre2.ID})
	s.superviseTimes.gather = 5 * time.Second
	if _, err := s.editTodo(ctx, pre2.ID, db.TodoEdit{Done: &done}); err != nil {
		t.Fatalf("complete pre2: %v", err)
	}
	if err := s.linkTodoAgent(ctx, dep2.ID, "box", "agent_dep2", "Started meanwhile", "/code/app", "claude"); err != nil {
		t.Fatalf("linkTodoAgent dep2: %v", err)
	}
	if _, ok := s.digestEntry(ctx, superviseSignal{Todo: dep2.ID, Kind: sigTodoReady, Key: todoReadyKey(dep2), To: "conv1"}, "https://persona.example"); ok {
		t.Fatal("digestEntry did not drop stale todo_ready after dependent gained an active Agent")
	}
}

func TestTodoAfterReadyLinkedWait(t *testing.T) {
	s, f := newTodoReadyService(t, newMemBlockerStore())
	ctx := t.Context()
	pre := createRequestAndPiece(t, s, "conv1", "Source", "", "", nil)
	dep := createRequestAndPiece(t, s, "conv1", "Resume", "", "", []string{pre.ID})
	err := s.linkTodoAgent(ctx, dep.ID, "box", "worker", "Resume", "/code/app", "claude")
	failSupervisionIf(t, err != nil, "link: %v", err)
	w := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDependency, Target: assistantwire.TaskWaitTarget{Ref: pre.ID}, Reason: "Await source"}
	err = s.recordTaskRuntimeReport(ctx, todoNow(s, dep.ID), "box", "worker", upReportProgress, assistantwire.TaskPhaseWaiting, w, "", nil, time.Now())
	failSupervisionIf(t, err != nil, "wait: %v", err)
	closed, err := s.reviewDoneTodo(ctx, pre.ID, "accepted", true)
	failSupervisionIf(t, !closed || err != nil, "accept: %v", err)
	waitFor(t, "resume linked wait", func() bool { return len(sendsToConversation(f, "conv1")) == 1 && todoNow(s, dep.ID).WaitState == nil })
	msg := sendsToConversation(f, "conv1")[0]
	failSupervisionIf(t, !strings.Contains(msg, "agent_send 让原 Agent 继续，不要重新派发") || strings.Contains(msg, "未自动启动"), "wrong resume instructions: %s", msg)
	err = s.recordTaskRuntimeReport(ctx, todoNow(s, dep.ID), "box", "worker", upReportProgress, assistantwire.TaskPhaseWaiting, w, "", nil, time.Now())
	failSupervisionIf(t, err != nil, "new wait: %v", err)
	s.evaluateTodoAfterDependents(ctx, pre.ID)
	requireNoTodoReadyQueued(t, s, "duplicate completion")
	failSupervisionIf(t, !todoNow(s, dep.ID).waitingAfter(), "replay cleared newer wait")
}

func TestTodoAfterReadyRoutesToOwningLeader(t *testing.T) {
	s, f := newTodoReadyService(t, &memStore{})
	ctx := context.Background()

	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	f.known["lead1"] = true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)

	root := createRequestAndPiece(t, s, "lead1", "Leader project", "", "", nil)
	pre := createRequestAndPiece(t, s, "conv1", "Upstream step", "", "", nil)
	after := []string{pre.ID}
	dep, err := s.createDirectionTodo(ctx, "lead1", "Leader step 2", "Run leader step 2 on box", db.TodoEdit{PartOf: &root.ID, After: &after})
	failSupervisionIf(t, err != nil, "create dependent: %v", err)

	if closed, err := s.reviewDoneTodo(ctx, pre.ID, "accepted", true); err != nil || !closed {
		t.Fatalf("accept pre: closed=%v err=%v", closed, err)
	}
	waitFor(t, "leader todo_ready wake", func() bool { return len(sendsToConversation(f, "lead1")) == 1 })
	msg := sendsToConversation(f, "lead1")[0]
	for _, want := range []string{"signal=todo_ready", dep.ID, dep.Title, pre.ID, "Run leader step 2 on box"} {
		if !strings.Contains(msg, want) {
			t.Errorf("leader wake missing %q:\n%s", want, msg)
		}
	}
	if got := len(sendsToConversation(f, "conv1")); got != 0 {
		t.Fatalf("main chat received %d wakes for leader-owned dependent, want 0", got)
	}
}

func TestTodoAfterReadyRestartAndResweepIdempotency(t *testing.T) {
	st := &memStore{}
	s1, f1 := newTodoReadyService(t, st)
	ctx := context.Background()

	root := createRequestAndPiece(t, s1, "conv1", "Restart test", "", "", nil)
	pre := createRequestAndPiece(t, s1, "conv1", "Prereq A", "", root.ID, nil)
	dep := createRequestAndPiece(t, s1, "conv1", "Dependent B", "Launch instructions", root.ID, []string{pre.ID})

	// Complete pre -> emits exactly one wake and persists durable marker.
	done := true
	if _, err := s1.editTodo(ctx, pre.ID, db.TodoEdit{Done: &done}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first wake", func() bool { return len(sendsToConversation(f1, "conv1")) == 1 })

	waitForTodoReadyReceipt(t, s1, dep)

	// Repeated sweeps on the same Service must NOT re-emit.
	s1.sweepTodoAfterReady(ctx)
	s1.superviseWatch(ctx, time.Now())
	s1.evaluateTodoAfterDependents(ctx, pre.ID)
	requireNoTodoReadyQueued(t, s1, "repeated sweeps emitted")
	if got := len(sendsToConversation(f1, "conv1")); got != 1 {
		t.Fatalf("repeated sweeps emitted %d wakes, want 1", got)
	}

	// Simulate Hub restart: brand-new Service sharing the same persistent store and reloaded todos.
	s2, f2 := newTodoReadyService(t, st)
	rootCopy, preCopy, depCopy := todoNow(s1, root.ID), todoNow(s1, pre.ID), todoNow(s1, dep.ID)
	s2.todos.mu.Lock()
	s2.todos.loaded = true
	s2.todos.todos = map[string]*Todo{
		root.ID: &rootCopy,
		pre.ID:  &preCopy,
		dep.ID:  &depCopy,
	}
	s2.todos.mu.Unlock()

	s2.sweepTodoAfterReady(ctx)
	s2.superviseWatch(ctx, time.Now())
	requireNoTodoReadyQueued(t, s2, "restarted service re-emitted")
	if got := len(sendsToConversation(f2, "conv1")); got != 0 {
		t.Fatalf("restarted service re-emitted %d duplicate wakes, want 0", got)
	}

	// Crash-before-delivery recovery: a second dependent whose marker was never persisted IS recovered on sweep once.
	dep2 := createRequestAndPiece(t, s2, "conv1", "Dependent C (unwoken before crash)", "Recover me", root.ID, []string{pre.ID})
	s2.sweepTodoAfterReady(ctx)
	waitFor(t, "recovered wake for C", func() bool { return len(sendsToConversation(f2, "conv1")) == 1 })
	if msg := sendsToConversation(f2, "conv1")[0]; !strings.Contains(msg, dep2.ID) || !strings.Contains(msg, "Recover me") {
		t.Fatalf("recovered wake mismatch:\n%s", msg)
	}
	s2.sweepTodoAfterReady(ctx)
	requireNoTodoReadyQueued(t, s2, "recovered dependent re-emitted wake")
	if got := len(sendsToConversation(f2, "conv1")); got != 1 {
		t.Fatalf("recovered dependent re-emitted wake: got %d", got)
	}
}

func TestTodoAfterReadyFailedStartAndRequireAcceptedGateAndUpdatedAfterSet(t *testing.T) {
	t.Run("failed-start prerequisite wakes once without opening dispatch", func(t *testing.T) {
		st := newMemBlockerStore()
		s, f := newTodoReadyService(t, st)
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Fail gate", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Failed start prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Waiting dep", "", root.ID, []string{pre.ID})

		if err := s.failTodo(ctx, pre.ID, "launcher unavailable"); err != nil {
			t.Fatalf("failTodo: %v", err)
		}
		waitForTodoReadyReceipt(t, s, dep)
		s.sweepTodoAfterReady(ctx)
		requireNoTodoReadyQueued(t, s, "repeated failed-start wake")
		if got := sendsToConversation(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], pre.ID+"，启动失败") || s.checkTodoStartReadiness(ctx, PlanTask{TodoID: dep.ID, RequestGate: root.ID}) == nil {
			t.Fatalf("failed prerequisite must wake once and keep dispatch blocked: %q", got)
		}
	})

	t.Run("RequireAcceptedAfter root requires accepted review, not PR merge alone", func(t *testing.T) {
		s, f := newTodoReadyService(t, &memStore{})
		ctx := context.Background()

		enforced := true
		root, err := s.createPieceTodo(ctx, "conv1", "Strict root", "", db.TodoEdit{RequireAcceptedAfter: &enforced})
		if err != nil {
			t.Fatal(err)
		}
		pre := createRequestAndPiece(t, s, "conv1", "Strict prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Strict dependent", "Strict notes", root.ID, []string{pre.ID})
		s.superviseTodo(ctx, pre.ID, "conv1", nil, 0)

		prURL := "https://github.com/example/app/pull/501"
		s.setTaskStage(ctx, pre.ID, "review", prURL)
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: prURL, State: "merged", CheckedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		requireNoTodoReadyQueued(t, s, "PR merge bypassed RequireAcceptedAfter")
		if got := len(sendsToConversation(f, "conv1")); got != 0 {
			t.Fatalf("PR merge bypassed RequireAcceptedAfter: %v", sendsToConversation(f, "conv1"))
		}

		// Record accepted review and close via reviewDoneTodo.
		if _, _, err := s.updateSupervision(ctx, pre.ID, func(v *Supervision) bool {
			v.State = reviewAccepted
			v.Reviews = append(v.Reviews, TaskReview{At: time.Now().UTC(), Verdict: reviewAccepted})
			return true
		}); err != nil {
			t.Fatal(err)
		}
		if closed, err := s.reviewDoneTodo(ctx, pre.ID, "accepted", true); err != nil || !closed {
			t.Fatalf("reviewDoneTodo: closed=%v err=%v", closed, err)
		}
		waitFor(t, "strict accepted wake", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		if msg := sendsToConversation(f, "conv1")[0]; !strings.Contains(msg, dep.ID) || !strings.Contains(msg, prURL) {
			t.Fatalf("strict wake missing dep/PR:\n%s", msg)
		}
	})

	t.Run("adding a new prerequisite later emits a fresh wake once it completes", func(t *testing.T) {
		s, f := newTodoReadyService(t, &memStore{})
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Dynamic deps", "", "", nil)
		p1 := createRequestAndPiece(t, s, "conv1", "First prereq", "", root.ID, nil)
		p2 := createRequestAndPiece(t, s, "conv1", "Second prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Dynamic dependent", "", root.ID, []string{p1.ID})

		done := true
		if _, err := s.editTodo(ctx, p1.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "first wake for [p1]", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })

		// Edit dep to also wait on p2, then complete p2 -> canonical key changes and emits a fresh wake.
		both := []string{p1.ID, p2.ID}
		if _, err := s.editTodo(ctx, dep.ID, db.TodoEdit{After: &both}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.editTodo(ctx, p2.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "second wake for [p1, p2]", func() bool { return len(sendsToConversation(f, "conv1")) == 2 })
		if msg := sendsToConversation(f, "conv1")[1]; !strings.Contains(msg, dep.ID) || !strings.Contains(msg, p2.ID) {
			t.Fatalf("second wake missing p2:\n%s", msg)
		}
	})
}

func TestTodoAfterReadyFallbackWithoutSupervisionPolicyGoesToMainNotBackground(t *testing.T) {
	s, f := newTodoReadyService(t, &memStore{})
	ctx := context.Background()

	s.noBackground = false
	now := time.Now().UTC()
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead_no_policy"}
		v.BackgroundSupervisor = "bg1"
		v.BackgroundSupervisorMachineID = "server"
		v.BackgroundSupervisorAt = &now
	})
	f.known["lead_no_policy"] = true
	f.known["bg1"] = true
	// lead_no_policy is hosted by a runtime lacking supervision_policy; digestTarget must fall back to Main, not bg1.
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead_no_policy", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
			SourceKind: proto.SourceRuntime},
	)

	root, err := s.createDirectionTodo(ctx, "lead_no_policy", "Leader project", "", db.TodoEdit{})
	if err != nil {
		t.Fatal(err)
	}
	partOf := root.ID
	pre, err := s.createDirectionTodo(ctx, "lead_no_policy", "Prereq", "", db.TodoEdit{PartOf: &partOf})
	if err != nil {
		t.Fatal(err)
	}
	after := []string{pre.ID}
	dep, err := s.createDirectionTodo(ctx, "lead_no_policy", "Dependent", "Main fallback notes", db.TodoEdit{PartOf: &partOf, After: &after})
	if err != nil {
		t.Fatal(err)
	}

	cfg := s.settings(ctx)
	sig := superviseSignal{Todo: dep.ID, Kind: sigTodoReady, Key: todoReadyKey(dep), To: "lead_no_policy"}
	if got := s.digestTarget(ctx, cfg, sig); got != "conv1" {
		t.Fatalf("digestTarget(todo_ready without supervision_policy) = %q, want conv1 (not bg1)", got)
	}

	if closed, err := s.reviewDoneTodo(ctx, pre.ID, "accepted", true); err != nil || !closed {
		t.Fatalf("accept pre: closed=%v err=%v", closed, err)
	}
	waitFor(t, "fallback todo_ready wake to main", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
	if msg := sendsToConversation(f, "conv1")[0]; !strings.Contains(msg, dep.ID) || !strings.Contains(msg, "Main fallback notes") {
		t.Fatalf("unexpected fallback wake:\n%s", msg)
	}
	if got := len(sendsToConversation(f, "bg1")); got != 0 {
		t.Fatalf("background supervisor got %d todo_ready wakes, want 0", got)
	}
	if got := len(sendsToConversation(f, "lead_no_policy")); got != 0 {
		t.Fatalf("unsupported runtime leader got %d todo_ready wakes, want 0", got)
	}
}

func TestTodoAfterReadyRepoStoreUnavailableFailsClosedAndRetriesAfterRecovery(t *testing.T) {
	t.Run("store_unavailable fails closed instead of falling back to stage PRs", func(t *testing.T) {
		repoStore := &todoReadyRepoStore{
			memStore: &memStore{},
			repos:    map[string]repository.TaskSet{},
			err:      repository.Problem("store_unavailable"),
		}
		s, f := newTodoReadyService(t, repoStore)
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Fail-closed root", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Prereq with extra repo PR", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Blocked dependent", "Notes", root.ID, []string{pre.ID})

		pr1 := "https://github.com/example/app/pull/601"
		pr2 := "https://github.com/example/app/pull/602"
		s.setTaskStage(ctx, pre.ID, "review", pr1)

		// Even though pr1 is merged on stage, store_unavailable must fail closed because repo bindings may hold unmerged pr2.
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: pr1, State: "merged", CheckedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		requireNoTodoReadyQueued(t, s, "store_unavailable fell back to stage PR and emitted premature wake")
		if got := len(sendsToConversation(f, "conv1")); got != 0 {
			t.Fatalf("store_unavailable fell back to stage PR and emitted premature wake: %v", sendsToConversation(f, "conv1"))
		}

		// Once store recovers showing unmerged pr2 as delivery, dependent stays blocked.
		repoStore.setRepo(pre.ID, repository.TaskSet{
			TodoID: pre.ID,
			Repositories: []repository.TaskRepository{{
				RepoID: "repo_1",
				Links: []repository.TaskLink{
					{Kind: "pull_request", CanonicalURL: pr1, Role: repository.LinkRoleDelivery},
					{Kind: "pull_request", CanonicalURL: pr2, Role: repository.LinkRoleDelivery},
				},
			}},
		})
		repoStore.setErr(nil)
		s.sweepTodoAfterReady(ctx)
		requireNoTodoReadyQueued(t, s, "unmerged delivery PR failed to block after store recovery")
		if got := len(sendsToConversation(f, "conv1")); got != 0 {
			t.Fatalf("unmerged delivery PR failed to block after store recovery: %v", sendsToConversation(f, "conv1"))
		}

		// When only merged pr1 is a delivery PR, sweep emits todo_ready cleanly.
		repoStore.setRepo(pre.ID, repository.TaskSet{
			TodoID: pre.ID,
			Repositories: []repository.TaskRepository{{
				RepoID: "repo_1",
				Links: []repository.TaskLink{
					{Kind: "pull_request", CanonicalURL: pr1, Role: repository.LinkRoleDelivery},
				},
			}},
		})
		s.sweepTodoAfterReady(ctx)
		waitFor(t, "wake after store recovery", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		if msg := sendsToConversation(f, "conv1")[0]; !strings.Contains(msg, dep.ID) || !strings.Contains(msg, pr1) {
			t.Fatalf("unexpected recovery wake:\n%s", msg)
		}
	})

	t.Run("store_unavailable keeps stage PR write while deferring runtime delivery refresh", func(t *testing.T) {
		repoStore := &todoReadyRepoStore{
			memStore: &memStore{},
			repos:    map[string]repository.TaskSet{},
			err:      repository.Problem("store_unavailable"),
		}
		s, _ := newTodoReadyService(t, repoStore)
		ctx := context.Background()

		task, err := s.createPlainTodo(ctx, "Runtime task during repo outage", "", db.TodoEdit{})
		if err != nil {
			t.Fatal(err)
		}
		if err := repoStore.PutSetting(ctx, reportStagesKey, map[string]todoStage{task.ID: {Phase: assistantwire.TaskPhaseWorking}}); err != nil {
			t.Fatal(err)
		}

		pr := "https://github.com/example/app/pull/603"
		s.setTaskStage(ctx, task.ID, "review", pr)
		got := todoNow(s, task.ID)
		if got.Stage != "review" || got.PRURL != pr {
			t.Fatalf("stage/PR lost during store_unavailable: stage=%q pr=%q", got.Stage, got.PRURL)
		}
		if got.Delivery != nil {
			t.Fatalf("runtime delivery refreshed while PR roles were unavailable: %+v", got.Delivery)
		}
	})

	t.Run("transient readiness error during deliverDigest does not permanently suppress wake", func(t *testing.T) {
		repoStore := &todoReadyRepoStore{
			memStore: &memStore{},
			repos:    map[string]repository.TaskSet{},
		}
		s, f := newTodoReadyService(t, repoStore)
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Retry root", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Retry dependent", "Retry launch notes", root.ID, []string{pre.ID})

		pr1 := "https://github.com/example/app/pull/701"
		s.setTaskStage(ctx, pre.ID, "review", pr1)
		repoStore.setRepo(pre.ID, repository.TaskSet{
			TodoID: pre.ID,
			Repositories: []repository.TaskRepository{{
				RepoID: "repo_1",
				Links: []repository.TaskLink{
					{Kind: "pull_request", CanonicalURL: pr1, Role: repository.LinkRoleDelivery},
				},
			}},
		})

		// Pause auto-timer so we can inject a transient store outage right at sendDigest delivery time.
		s.superviseTimes.gather = 5 * time.Second
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{URL: pr1, State: "merged", CheckedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		// Make the pending signal immediately due, then inject transient store outage before sendDigest.
		s.supervise.mu.Lock()
		if s.supervise.timer != nil {
			s.supervise.timer.Stop()
			s.supervise.timer, s.supervise.timerAt = nil, time.Time{}
		}
		sigID := dep.ID + "|" + sigTodoReady
		g, ok := s.supervise.pending[sigID]
		if !ok {
			s.supervise.mu.Unlock()
			t.Fatalf("expected pending signal %s", sigID)
		}
		g.At = time.Now().Add(-10 * time.Second)
		s.supervise.pending[sigID] = g
		s.supervise.mu.Unlock()

		s.superviseTimes.gather = shortSuperviseTimings.gather
		s.superviseTimes.urgent = shortSuperviseTimings.urgent
		repoStore.setErr(repository.Problem("store_unavailable"))
		s.sendDigest(ctx)

		if got := len(sendsToConversation(f, "conv1")); got != 0 {
			t.Fatalf("outage during sendDigest unexpectedly delivered wake: %v", sendsToConversation(f, "conv1"))
		}
		// Signal must be restored to pending and b.sent cleared so recovery delivers without waiting for restart.
		s.supervise.mu.Lock()
		_, stillPending := s.supervise.pending[sigID]
		_, stuckInSent := s.supervise.sent[sigID]
		s.supervise.mu.Unlock()
		if !stillPending || stuckInSent {
			t.Fatalf("transient delivery failure poisoned signal state: pending=%v sent=%v", stillPending, stuckInSent)
		}

		// Store recovers: retry timer (or sweep) delivers the wake cleanly.
		repoStore.setErr(nil)
		waitFor(t, "retried todo_ready wake after recovery", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		if msg := sendsToConversation(f, "conv1")[0]; !strings.Contains(msg, dep.ID) || !strings.Contains(msg, pr1) || !strings.Contains(msg, "Retry launch notes") {
			t.Fatalf("unexpected retried wake:\n%s", msg)
		}
	})

	t.Run("moot todo_ready drop clears sent cache so later re-completion still wakes", func(t *testing.T) {
		s, f := newTodoReadyService(t, &memStore{})
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Reopen root", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Dependent", "Reopen notes", root.ID, []string{pre.ID})

		s.superviseTimes.gather = 5 * time.Second
		done := true
		if _, err := s.editTodo(ctx, pre.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		// Reopen pre before sendDigest runs so the queued todo_ready becomes moot at delivery time.
		open := false
		if _, err := s.editTodo(ctx, pre.ID, db.TodoEdit{Done: &open}); err != nil {
			t.Fatal(err)
		}
		s.supervise.mu.Lock()
		if s.supervise.timer != nil {
			s.supervise.timer.Stop()
			s.supervise.timer, s.supervise.timerAt = nil, time.Time{}
		}
		sigID := dep.ID + "|" + sigTodoReady
		g := s.supervise.pending[sigID]
		g.At = time.Now().Add(-10 * time.Second)
		s.supervise.pending[sigID] = g
		s.supervise.mu.Unlock()

		s.superviseTimes.gather = shortSuperviseTimings.gather
		s.sendDigest(ctx)
		if got := len(sendsToConversation(f, "conv1")); got != 0 {
			t.Fatalf("moot wake was delivered after prereq reopened: %v", sendsToConversation(f, "conv1"))
		}

		// Re-complete pre: b.sent must have been cleared on moot drop so the wake is delivered now.
		if _, err := s.editTodo(ctx, pre.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "wake after prereq re-completed", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		if msg := sendsToConversation(f, "conv1")[0]; !strings.Contains(msg, dep.ID) || !strings.Contains(msg, "Reopen notes") {
			t.Fatalf("unexpected wake after re-completion:\n%s", msg)
		}
	})
}

func TestTodoAfterReadyReopenDependentClearsWakeStateAndAllowsNextWake(t *testing.T) {
	t.Run("closing and reopening a woken dependent without intermediate prune wakes again on next prerequisite completion", func(t *testing.T) {
		st := &memStore{}
		s, f := newTodoReadyService(t, st)
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Reopen cycle root", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Dependent", "Reopen cycle notes", root.ID, []string{pre.ID})

		done, open := true, false
		if _, err := s.editTodo(ctx, pre.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "initial todo_ready wake", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })

		waitForTodoReadyReceipt(t, s, dep)
		initialKey := todoReadyKey(dep)
		initialDelivery := wakeDeliveryKey(superviseSignal{Todo: dep.ID, Kind: sigTodoReady, Key: initialKey})

		// Close and reopen dep (and reopen pre) without running any prune sweep in between.
		if _, err := s.editTodo(ctx, dep.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.editTodo(ctx, pre.ID, db.TodoEdit{Done: &open}); err != nil {
			t.Fatal(err)
		}
		reopenedDep, err := s.editTodo(ctx, dep.ID, db.TodoEdit{Done: &open})
		if err != nil {
			t.Fatal(err)
		}
		if reopenedDep.ReopenedAt == nil {
			t.Fatalf("expected ReopenedAt set on reopened dependent")
		}
		if reopenedKey := todoReadyKey(reopenedDep); reopenedKey == initialKey {
			t.Fatalf("reopened todoReadyKey stayed %q, want new generation key", reopenedKey)
		}

		// Reopening starts a new round while preserving the old receipt.
		requireTodoDeliveryState(t, s, initialDelivery, todoruntime.Acked())
		sigID := dep.ID + "|" + sigTodoReady
		s.supervise.mu.Lock()
		_, stillPending := s.supervise.pending[sigID]
		_, stillSent := s.supervise.sent[sigID]
		s.supervise.mu.Unlock()
		if stillPending || stillSent {
			t.Fatalf("reopen left stale signal state: pending=%v sent=%v", stillPending, stillSent)
		}

		// While pre is open, sweep must not wake dep prematurely.
		s.sweepTodoAfterReady(ctx)
		requireNoTodoReadyQueued(t, s, "premature wake while reopened prereq is open")
		if got := len(sendsToConversation(f, "conv1")); got != 1 {
			t.Fatalf("premature wake while reopened prereq is open: got %d, want 1", got)
		}

		// Re-completing pre must emit a fresh wake for the reopened dependent.
		if _, err := s.editTodo(ctx, pre.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "second todo_ready wake after reopen", func() bool { return len(sendsToConversation(f, "conv1")) == 2 })
		if msg := sendsToConversation(f, "conv1")[1]; !strings.Contains(msg, dep.ID) || !strings.Contains(msg, "Reopen cycle notes") {
			t.Fatalf("unexpected second wake:\n%s", msg)
		}

		waitForTodoReadyReceipt(t, s, reopenedDep)

		// Repeated sweeps and a simulated restart (with Postgres microsecond ReopenedAt truncation) must not duplicate.
		s.sweepTodoAfterReady(ctx)
		requireNoTodoReadyQueued(t, s, "re-sweep duplicated reopened wake")
		if got := len(sendsToConversation(f, "conv1")); got != 2 {
			t.Fatalf("re-sweep duplicated reopened wake: got %d, want 2", got)
		}

		s2, f2 := newTodoReadyService(t, st)
		rootCopy, preCopy, depCopy := todoNow(s, root.ID), todoNow(s, pre.ID), todoNow(s, dep.ID)
		if depCopy.ReopenedAt != nil {
			trunc := depCopy.ReopenedAt.UTC().Truncate(time.Microsecond)
			depCopy.ReopenedAt = &trunc
		}
		s2.todos.mu.Lock()
		s2.todos.loaded = true
		s2.todos.todos = map[string]*Todo{
			root.ID: &rootCopy,
			pre.ID:  &preCopy,
			dep.ID:  &depCopy,
		}
		s2.todos.mu.Unlock()

		s2.sweepTodoAfterReady(ctx)
		requireNoTodoReadyQueued(t, s2, "restarted service re-emitted")
		if got := len(sendsToConversation(f2, "conv1")); got != 0 {
			t.Fatalf("restarted service re-emitted %d duplicate wakes for reopened dependent, want 0", got)
		}
	})

	t.Run("closing and reopening a woken dependent while prerequisite remains done wakes once on sweep", func(t *testing.T) {
		st := &memStore{}
		s, f := newTodoReadyService(t, st)
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "Reopen sweep root", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Dependent", "Sweep notes", root.ID, []string{pre.ID})

		done, open := true, false
		if _, err := s.editTodo(ctx, pre.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "initial wake", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		waitForTodoReadyReceipt(t, s, dep)

		if _, err := s.editTodo(ctx, dep.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.editTodo(ctx, dep.ID, db.TodoEdit{Done: &open}); err != nil {
			t.Fatal(err)
		}

		s.sweepTodoAfterReady(ctx)
		waitFor(t, "reopened dependent sweep wake", func() bool { return len(sendsToConversation(f, "conv1")) == 2 })
		s.sweepTodoAfterReady(ctx)
		requireNoTodoReadyQueued(t, s, "second sweep duplicated reopened wake")
		if got := len(sendsToConversation(f, "conv1")); got != 2 {
			t.Fatalf("second sweep duplicated reopened wake: got %d, want 2", got)
		}
	})

	t.Run("no-op reopen on an already-open woken dependent preserves wake deduplication", func(t *testing.T) {
		st := &memStore{}
		s, f := newTodoReadyService(t, st)
		ctx := context.Background()

		root := createRequestAndPiece(t, s, "conv1", "No-op reopen root", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Dependent", "No-op notes", root.ID, []string{pre.ID})

		done, open := true, false
		if _, err := s.editTodo(ctx, pre.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "initial wake", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		waitForTodoReadyReceipt(t, s, dep)

		if _, err := s.editTodo(ctx, dep.ID, db.TodoEdit{Done: &open}); err != nil {
			t.Fatal(err)
		}
		s.sweepTodoAfterReady(ctx)
		requireNoTodoReadyQueued(t, s, "no-op reopen caused duplicate wake")
		if got := len(sendsToConversation(f, "conv1")); got != 1 {
			t.Fatalf("no-op reopen caused duplicate wake: got %d, want 1", got)
		}
	})
}

// The node records the transcript before the Outbox confirms receipt.
func waitForTodoReadyReceipt(t *testing.T, s *Service, dep Todo) {
	t.Helper()
	_, key, err := s.checkTodoAfterReadyRound(t.Context(), dep)
	if err != nil || key == "" {
		t.Fatalf("expected a readiness round for %s, err=%v", dep.ID, err)
	}
	delivery := wakeDeliveryKey(superviseSignal{Todo: dep.ID, Kind: sigTodoReady, Key: key})
	waitFor(t, "acknowledged readiness wake "+key, func() bool {
		return todoDeliveryState(t, s, delivery) == todoruntime.Acked()
	})
}

// requireNoTodoReadyQueued checks, right after the call that could have raised one, that no todo_ready wake waits to
// go out. The call checks the dependents' prerequisites itself (evaluateTodoAfterDependents, sweepTodoAfterReady) and
// queues a wake on the spot (s.signal), while the digest takes the queue only a gather later: a wake raised by the call
// is still in the queue here, and one delivered before shows in the sends the caller counts next.
func requireNoTodoReadyQueued(t *testing.T, s *Service, why string) {
	t.Helper()
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range b.pending {
		if g.Kind == sigTodoReady {
			t.Fatalf("%s: a todo_ready wake for %s is queued", why, g.Todo)
		}
	}
}

// setTodoUserCheckForTest puts a prerequisite into the effective reviewUserCheck state with a fixed round timestamp.
func setTodoUserCheckForTest(t *testing.T, s *Service, id string, at time.Time) {
	t.Helper()
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	cur := s.todos.todos[id]
	if cur == nil {
		t.Fatalf("todo %s missing", id)
	}
	cur.Supervision = &Supervision{State: reviewUserCheck, UpdatedAt: at,
		Reviews: []TaskReview{{At: at, Verdict: reviewAccepted, UserCheck: true}}}
	s.todos.todos[id] = cur
}

func TestTodoDeliveredUserCheckAdvisory(t *testing.T) {
	ctx := context.Background()
	roundAt := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)

	t.Run("ordinary after edge emits one supervisor advisory and never starts", func(t *testing.T) {
		st := &memStore{}
		s, f := newTodoReadyService(t, st)
		root := createRequestAndPiece(t, s, "conv1", "Release train", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Stats delivered", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Follow-up investigation", "Read the stats", root.ID, []string{pre.ID})
		setTodoUserCheckForTest(t, s, pre.ID, roundAt)

		prereqs, key, err := s.checkTodoDeliveredRound(ctx, todoNow(s, dep.ID))
		if err != nil || key == "" || len(prereqs) != 1 || prereqs[0].Reason != "user_check" {
			t.Fatalf("delivered round = %+v %q err=%v", prereqs, key, err)
		}
		if want := "delivered:after:" + pre.ID + "@uc:" + pre.ID + "@2026-12-12T03:00:00Z"; key != want {
			t.Fatalf("delivered key = %q, want %q", key, want)
		}

		s.evaluateTodoDeliveredDependents(ctx, pre.ID)
		waitFor(t, "one delivered advisory", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		msg := sendsToConversation(f, "conv1")[0]
		for _, want := range []string{"signal=todo_ready", dep.ID, pre.ID, pre.Title, "已交付，待用户验收"} {
			if !strings.Contains(msg, want) {
				t.Errorf("delivered wake missing %q:\n%s", want, msg)
			}
		}
		if len(f.starts) != 0 {
			t.Fatalf("delivered advisory auto-started agents: %d", len(f.starts))
		}
		if after := todoNow(s, dep.ID); after.DoneAt != nil || todoHasActiveAgent(after) {
			t.Fatalf("dependent was closed or started: %+v", after)
		}

		// Repeated evaluation and a sweep must not duplicate the advisory.
		s.evaluateTodoDeliveredDependents(ctx, pre.ID)
		s.sweepTodoAfterReady(ctx)
		requireNoTodoReadyQueued(t, s, "duplicate delivered advisory")
		if got := len(sendsToConversation(f, "conv1")); got != 1 {
			t.Fatalf("delivered advisory count = %d, want 1", got)
		}
	})

	t.Run("request-gated part_of edge stays blocked", func(t *testing.T) {
		st := &memStore{}
		s, f := newTodoReadyService(t, st)
		root := createRequestAndPiece(t, s, "conv1", "Gated request", "", "", nil)
		s.todos.mu.Lock()
		rootRow := s.todos.todos[root.ID]
		rootRow.RequireAcceptedAfter = true
		s.todos.todos[root.ID] = rootRow
		s.todos.mu.Unlock()
		pre := createRequestAndPiece(t, s, "conv1", "Gated prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Gated dependent", "", root.ID, []string{pre.ID})
		setTodoUserCheckForTest(t, s, pre.ID, roundAt)

		if _, key, err := s.checkTodoDeliveredRound(ctx, todoNow(s, dep.ID)); err != nil || key != "" {
			t.Fatalf("gated edge must not get a delivered advisory: key=%q err=%v", key, err)
		}
		s.evaluateTodoDeliveredDependents(ctx, pre.ID)
		requireNoTodoReadyQueued(t, s, "gated edge emitted delivered advisory")
		if got := len(sendsToConversation(f, "conv1")); got != 0 {
			t.Fatalf("gated edge got %d wakes", got)
		}
	})

	t.Run("new user_check round rotates the key after rework", func(t *testing.T) {
		st := &memStore{}
		s, _ := newTodoReadyService(t, st)
		root := createRequestAndPiece(t, s, "conv1", "Root", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Dependent", "", root.ID, []string{pre.ID})
		setTodoUserCheckForTest(t, s, pre.ID, roundAt)
		_, first, err := s.checkTodoDeliveredRound(ctx, todoNow(s, dep.ID))
		if err != nil || first == "" {
			t.Fatalf("first round err=%v key=%q", err, first)
		}
		// Owner rejects and the supervisor accepts a fresh user_check round later.
		setTodoUserCheckForTest(t, s, pre.ID, roundAt.Add(time.Hour))
		_, second, err := s.checkTodoDeliveredRound(ctx, todoNow(s, dep.ID))
		if err != nil || second == "" || second == first {
			t.Fatalf("re-acceptance must rotate the advisory key: first=%q second=%q err=%v", first, second, err)
		}
	})

	t.Run("persistent blocker store stays strict while the advisory fires", func(t *testing.T) {
		st := newMemBlockerStore()
		s, f := newTodoReadyService(t, st)
		root := createRequestAndPiece(t, s, "conv1", "Root", "", "", nil)
		pre := createRequestAndPiece(t, s, "conv1", "Prereq", "", root.ID, nil)
		dep := createRequestAndPiece(t, s, "conv1", "Dependent", "", root.ID, []string{pre.ID})
		setTodoUserCheckForTest(t, s, pre.ID, roundAt)
		if _, err := st.UpsertTodoBlocker(ctx, db.TodoBlockerRow{
			ID: "blk_test_delivered", TodoID: dep.ID, Kind: topology.TodoDone, TargetRef: pre.ID,
			State: db.TodoBlockerStateActive, LegacyAfter: true, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		// The strict readiness predicate still sees the active blocker: user_check is not final closure.
		strict, err := s.readTodoReadiness(ctx, todoNow(s, dep.ID), PlanTask{}, true)
		if err != nil || strict.ready() {
			t.Fatalf("strict readiness must stay false under user_check: %+v err=%v", strict, err)
		}

		// Reconciliation must not resolve the blocker from a user_check observation.
		if _, err := s.ReconcileTodoBlockers(ctx, pre.ID); err != nil {
			t.Fatal(err)
		}
		rows, err := st.ListTodoBlockersByTodo(ctx, dep.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Kind == topology.TodoDone && row.State != db.TodoBlockerStateActive {
				t.Fatalf("user_check must not satisfy the persisted blocker: %+v", row)
			}
		}

		// The separate advisory still reaches the supervisor exactly once.
		s.sweepTodoAfterReady(ctx)
		waitFor(t, "blocker-store delivered advisory", func() bool { return len(sendsToConversation(f, "conv1")) == 1 })
		if len(f.starts) != 0 {
			t.Fatalf("advisory under blocker store auto-started agents: %d", len(f.starts))
		}
	})
}

func TestTodoAfterReadyCanonicalAttention(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		cancel, mixed, recover bool
	}{
		{name: "failed start"},
		{name: "cancelled", cancel: true},
		{name: "legacy completes last", mixed: true},
		{name: "sweep recovers missing wake", recover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, f := newTodoReadyService(t, newMemBlockerStore())
			pre := createRequestAndPiece(t, s, "conv1", "Prepare data", "", "", nil)
			var after []string
			if tc.mixed {
				other := createRequestAndPiece(t, s, "conv1", "Verify inputs", "", "", nil)
				after = []string{other.ID}
			}
			dep := createRequestAndPiece(t, s, "conv1", "Publish findings", "", "", after)
			edge := mustAddTodoBlocker(t, ctx, s, dep.ID, todoBlockerKindTodoDone, pre.ID, "")
			if edge.LegacyAfter || len(todoNow(s, dep.ID).After) != len(after) {
				t.Fatal("canonical blocker must be independent of legacy After")
			}
			want := "启动失败"
			switch {
			case tc.recover:
				// Simulate a restart between recording the failure and observing the edge.
				now := time.Now()
				s.todos.mu.Lock()
				s.todos.todos[pre.ID].DoneAt = &now
				s.todos.todos[pre.ID].StartError = "launcher unavailable"
				s.todos.mu.Unlock()
				s.sweepTodoAfterReady(ctx)
			case tc.cancel:
				want = "已取消"
				if err := s.superviseTodo(ctx, pre.ID, "conv1", nil, 0); err != nil {
					t.Fatal(err)
				}
				if closed, err := s.reviewDoneTodo(ctx, pre.ID, "cancelled", false); err != nil || !closed {
					t.Fatalf("cancel prerequisite: closed=%t err=%v", closed, err)
				}
			default:
				if err := s.failTodo(ctx, pre.ID, "launcher unavailable"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.mixed {
				requireNoTodoReadyQueued(t, s, "another prerequisite is open")
				done := true
				if _, err := s.editTodo(ctx, after[0], db.TodoEdit{Done: &done}); err != nil {
					t.Fatal(err)
				}
			}
			waitForTodoReadyReceipt(t, s, dep)
			s.evaluateTodoAfterDependents(ctx, pre.ID)
			s.sweepTodoAfterReady(ctx)
			requireNoTodoReadyQueued(t, s, "duplicate canonical wake")
			got := wakeupDigests(f, "conv1", dep.ID, sigTodoReady)
			if len(got) != 1 || !strings.Contains(got[0], pre.ID+"，"+want) || !strings.Contains(got[0], "调整依赖") {
				t.Fatalf("expected one decision wake for %s, got %q", want, got)
			}
			if _, ready := s.todoAfterReadyState(ctx, dep); ready || s.checkTodoStartReadiness(ctx, PlanTask{TodoID: dep.ID}) == nil {
				t.Fatal("attention must leave dispatch blocked")
			}
			snapshot := prompts.RenderSnapshot(prompts.Snapshot{Tasks: s.snapshotTasksIncludingRecent(ctx, "", false)})
			if !strings.Contains(snapshot, "前置阻塞，待处置（1 项"+want+"）") {
				t.Fatalf("missing canonical failure in snapshot: %s", snapshot)
			}
		})
	}
}

func TestTodoAfterReadyMixedAndBlankSnapshot(t *testing.T) {
	ctx := t.Context()
	s, _ := newTodoReadyService(t, newMemBlockerStore())
	legacy := createRequestAndPiece(t, s, "conv1", "Prepare outline", "", "", nil)
	canonical := createRequestAndPiece(t, s, "conv1", "Collect examples", "", "", nil)
	dep := createRequestAndPiece(t, s, "conv1", "Write guide", "", "", []string{legacy.ID})
	mustAddTodoBlocker(t, ctx, s, dep.ID, todoBlockerKindTodoDone, canonical.ID, "")
	blank := createRequestAndPiece(t, s, "conv1", "Independent", "", "", nil)
	s.todos.mu.Lock()
	s.todos.todos[blank.ID].After = []string{" ", ""}
	s.todos.mu.Unlock()
	for i, id := range []string{legacy.ID, canonical.ID} {
		done := true
		if _, err := s.editTodo(ctx, id, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, task := range s.snapshotTasksIncludingRecent(ctx, "", false) {
			switch task.ID {
			case dep.ID:
				seen++
				if task.After == nil || task.After.Ready != (i == 1) {
					t.Fatalf("after %d completions: %+v", i+1, task.After)
				}
			case blank.ID:
				seen++
				if task.After != nil {
					t.Fatalf("blank prerequisite produced %+v", task.After)
				}
			}
		}
		if seen != 2 {
			t.Fatalf("snapshot contained %d of 2 dependents", seen)
		}
	}
}
