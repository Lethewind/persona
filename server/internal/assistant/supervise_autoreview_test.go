//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// supervisedReview is a supervised task whose agent just finished (the judge says done) with the review configured;
// its reviewer started (s2).
func supervisedReview(t *testing.T) (*Service, *fakeHub, Todo, *reviewNode) {
	t.Helper()
	s, f, todo, n := autoReviewTask(t, nil)
	reviewWorkerTurn(s, f, proto.StatusWorking, "")
	reviewWorkerTurn(s, f, proto.StatusDone, "修好了，我的思路是先改 layout 再补测试，PR https://github.com/o/r/pull/901")
	waitFor(t, "the reviewer", func() bool {
		a := autoReviewOf(s, todo.ID)
		return a.SessionID != "" && s.isReviewer(a.MachineID, a.SessionID)
	})
	return s, f, todo, n
}

// Off unless agents.review names a launcher: a finished task waits for review at once, no copy, no second agent.
func TestAutoReviewOnlyWhenConfigured(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	n := &reviewNode{change: reviewChangeOf()}
	withReviewNode(f, n)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "修好了", 0)
	waitFor(t, "the wait for review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	if v := todoNow(s, todo.ID).Supervision; v.AutoReview != nil {
		t.Fatalf("a review ran unconfigured: %+v", v.AutoReview)
	}
	if len(n.snapshots) != 0 || len(startsOf(f)) != 1 {
		t.Fatalf("snapshots %v, starts %d", n.snapshots, len(startsOf(f)))
	}
}

func TestAutoReviewSkipsUnattributedCheckout(t *testing.T) {
	s, f, todo, _ := autoReviewTask(t, nil)
	// Even a node-verified physical directory can be the main checkout. The
	// runtime can report a different project root for its own grouping.
	bindExistingReviewTree(t, s, todo, true)
	editReviewPlan(t, s, todo, func(task *PlanTask) {
		task.Workspace.Existing = "/code/app"
		task.WorkspaceResolved.Path = "/code/app"
	})
	s.tasks.workspaces.Release(todo.ID)
	if id, _, _ := s.tasks.workspaces.Reserve(t.Context(), s, "box", "/code/app", todo.ID, false); id != "" {
		t.Fatalf("could not claim the main checkout for the fixture")
	}
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", WorkspaceCwd: "/code/app",
		RepoRoot: "/projects/app", Worktree: "/code/app", Status: proto.StatusIdle})
	s.superviseJudged(t.Context(), todo, time.Now(), taskDoneCheck{Verdict: verdictDone, Reason: "Work reported complete"}, nil)
	if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending || v.AutoReview != nil {
		t.Fatalf("shared checkout entered automatic review: %+v", v)
	}
	assertNoAutoReviewCalls(t, f)
	waitFor(t, "the supervisor's review reason", func() bool {
		return slices.ContainsFunc(f.notices(), func(msg string) bool { return strings.Contains(msg, "主工作区") })
	})
}

func assertNoAutoReviewCalls(t *testing.T, f *fakeHub) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call.Method == "git.review" || call.Method == "worktree.snapshot" {
			t.Errorf("unexpected automatic review call: %s", call.Method)
		}
	}
	if len(f.starts) != 1 {
		t.Errorf("started %d sessions, want only the task worker", len(f.starts))
	}
}

func TestAutoReviewAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*testing.T, *Service, Todo, *proto.Session) []proto.Session
	}{
		{"readonly", "只读", func(t *testing.T, s *Service, todo Todo, _ *proto.Session) []proto.Session {
			editReviewPlan(t, s, todo, func(p *PlanTask) { p.Readonly = true })
			return nil
		}},
		{"research", "research", func(t *testing.T, s *Service, todo Todo, _ *proto.Session) []proto.Session {
			setReviewWorkMode(t, s, todo, assistantwire.WorkModeResearch)
			return nil
		}},
		{"coordinate", "coordinate", func(t *testing.T, s *Service, todo Todo, _ *proto.Session) []proto.Session {
			setReviewWorkMode(t, s, todo, assistantwire.WorkModeCoordinate)
			return nil
		}},
		{"loop in a second worker", "活跃的 /loop", func(t *testing.T, s *Service, todo Todo, _ *proto.Session) []proto.Session {
			peer := reviewPeer("/wt/app/other-login")
			peer.Loop = &proto.LoopInfo{Kind: "cron"}
			requireSupervisionOK(t, s.linkTodoAgent(t.Context(), todo.ID, "box", peer.SessionID, "Monitor tests", peer.Cwd, "claude"))
			return []proto.Session{peer}
		}},
		{"parked after judge snapshot", "已停泊", func(t *testing.T, s *Service, todo Todo, _ *proto.Session) []proto.Session {
			parkReviewTask(t, s, todo, nil)
			return nil
		}},
		{"workspace unclaimed", "独占归属", func(t *testing.T, s *Service, todo Todo, _ *proto.Session) []proto.Session {
			bindExistingReviewTree(t, s, todo, false)
			return nil
		}},
		{"git metadata absent", "核实", func(_ *testing.T, _ *Service, _ Todo, worker *proto.Session) []proto.Session {
			worker.Worktree = ""
			return nil
		}},
		{"binding mismatch", "独占归属", func(_ *testing.T, _ *Service, _ Todo, worker *proto.Session) []proto.Session {
			worker.Worktree, worker.Cwd, worker.WorkspaceCwd = "/wt/app/unrelated", "/wt/app/unrelated", "/wt/app/unrelated"
			return nil
		}},
		{"peer in a subdirectory of the same tree", "其他活跃会话", func(_ *testing.T, _ *Service, _ Todo, _ *proto.Session) []proto.Session {
			peer := reviewPeer(reviewWork)
			peer.Cwd, peer.WorkspaceCwd = "/workspace-alias/package", reviewWork+"/package"
			return []proto.Session{peer}
		}},
		{"other unfinished task", "未结束任务", func(t *testing.T, s *Service, _ Todo, _ *proto.Session) []proto.Session {
			addReviewPeerTask(t, s, reviewWork+"/package")
			return nil // its worker is no longer in the node inventory
		}},
		{"claimed existing worktree", "", func(t *testing.T, s *Service, todo Todo, _ *proto.Session) []proto.Session {
			bindExistingReviewTree(t, s, todo, true)
			return nil
		}},
		{"same repository distinct worktree", "", func(t *testing.T, s *Service, _ Todo, _ *proto.Session) []proto.Session {
			peer := reviewPeer("/wt/app/other-login")
			addReviewPeerTask(t, s, peer.Cwd)
			return []proto.Session{peer}
		}},
		{"worker uses a subdirectory of its own tree", "", func(_ *testing.T, _ *Service, _ Todo, worker *proto.Session) []proto.Session {
			worker.Cwd, worker.WorkspaceCwd = reviewWork+"/package", reviewWork+"/package"
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, n := autoReviewTask(t, nil)
			worker := reviewWorker(proto.StatusDone)
			peers := tc.change(t, s, todo, &worker)
			f.setSessions("box", append([]proto.Session{worker}, peers...)...)
			s.superviseJudged(t.Context(), todo, time.Now(), taskDoneCheck{Verdict: verdictDone, Reason: "Work reported complete"}, nil)
			if tc.reason == "" {
				waitFor(t, "the automatic reviewer", func() bool { return autoReviewOf(s, todo.ID).SessionID != "" })
				run := autoReviewOf(s, todo.ID)
				n.answer(f, run.SessionID, "No findings.\n<review-findings count=0 blocking=0/>")
				s.autoReviewTurnEnded(t.Context(), "box", run.SessionID)
				if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending || v.AutoReview.State != autoClean {
					t.Fatalf("eligible worktree did not finish automatic review: %+v", v)
				}
				return
			}
			if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending || v.AutoReview != nil {
				t.Fatalf("ineligible task entered automatic review: %+v", v)
			}
			assertNoAutoReviewCalls(t, f)
			waitFor(t, "skip reason in the supervisor's review", func() bool {
				return slices.ContainsFunc(f.notices(), func(msg string) bool { return strings.Contains(msg, tc.reason) })
			})
		})
	}
}

func bindExistingReviewTree(t *testing.T, s *Service, todo Todo, claim bool) {
	t.Helper()
	editReviewPlan(t, s, todo, func(p *PlanTask) {
		p.Workspace = &TaskWorkspace{Mode: workspaceExisting, Existing: reviewWork}
		p.WorkspaceInferred = false
		p.WorkspaceResolved = &TaskWorkspaceResolved{Machine: "box", Path: reviewWork}
	})
	s.tasks.workspaces.Release(todo.ID)
	if claim {
		if id, _, _ := s.tasks.workspaces.Reserve(t.Context(), s, "box", reviewWork, todo.ID, false); id != "" {
			t.Fatal("could not claim the existing worktree")
		}
	}
}

func parkReviewTask(t *testing.T, s *Service, todo Todo, evidence *ParkEvidence) {
	t.Helper()
	_, _, err := s.updateSupervision(t.Context(), todo.ID, func(v *Supervision) bool {
		now := time.Now().UTC()
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: evidence})
		return true
	})
	requireSupervisionOK(t, err)
}

func reviewPeer(path string) proto.Session {
	peer := reviewWorker(proto.StatusIdle)
	peer.SessionID, peer.Cwd, peer.WorkspaceCwd, peer.Worktree = "peer", path, path, path
	return peer
}

func addReviewPeerTask(t *testing.T, s *Service, cwd string) {
	t.Helper()
	peer, err := s.createTodo(t.Context(), "Peer task", "Another task runs here", "conv1", "")
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, s.linkTodoAgent(t.Context(), peer.ID, "box", "peer", "Peer task", cwd, "claude"))
}

func TestAutoReviewPreservesCommandWatch(t *testing.T) {
	s, f, todo, _ := autoReviewTask(t, nil)
	parkReviewTask(t, s, todo, &ParkEvidence{Kind: "watch", Watch: &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"}})
	s.superviseJudged(t.Context(), todo, time.Now(), taskDoneCheck{Verdict: verdictDone, Reason: "Work reported complete"}, nil)
	if v := todoNow(s, todo.ID).Supervision; v.parking() == nil || v.AutoReview != nil {
		t.Fatalf("agent completion replaced the command watch: %+v", v)
	}
	assertNoAutoReviewCalls(t, f)
}

func TestAutoReviewCleansCopyIfTreeBecomesShared(t *testing.T) {
	s, f, todo, n := autoReviewTask(t, nil)
	f.mu.Lock()
	n.onSnapshot = func() {
		f.sessions["box"] = []proto.Session{reviewWorker(proto.StatusIdle), reviewPeer(reviewWork)}
	}
	f.mu.Unlock()
	s.superviseJudged(t.Context(), todo, time.Now(), taskDoneCheck{Verdict: verdictDone, Reason: "Work reported complete"}, nil)
	waitFor(t, "the copy to be removed", func() bool {
		_, removed := n.cleaned(f)
		return len(removed) == 1 && removed[0]["path"] == reviewCopy
	})
	if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending || v.AutoReview.State != autoFailed ||
		!strings.Contains(v.AutoReview.Error, "其他活跃会话") || len(startsOf(f)) != 1 {
		t.Fatalf("the copy escaped the changed worktree scope: %+v", v)
	}
}

func TestAutoReviewRechecksBeforeRework(t *testing.T) {
	for _, change := range []string{"peer joined", "worker changed", "tree changed", "claim lost", "loop started", "readonly", "research", "coordinate", "parked"} {
		t.Run(change, func(t *testing.T) {
			s, f, todo, n := autoReviewTask(t, nil)
			if change == "claim lost" {
				bindExistingReviewTree(t, s, todo, true)
			}
			reviewWorkerTurn(s, f, proto.StatusWorking, "")
			reviewWorkerTurn(s, f, proto.StatusDone, "Implemented the change.")
			waitFor(t, "the reviewer", func() bool { return autoReviewOf(s, todo.ID).SessionID != "" })
			run := autoReviewOf(s, todo.ID)
			worker := reviewWorker(proto.StatusIdle)
			switch change {
			case "peer joined":
				f.setSessions("box", worker, reviewPeer(reviewWork))
			case "worker changed":
				worker.SessionID = "replacement"
				requireSupervisionOK(t, s.linkTodoAgent(t.Context(), todo.ID, "box", worker.SessionID, "Replacement", reviewWork, "claude"))
				f.setSessions("box", worker)
			case "tree changed":
				worker.Cwd, worker.WorkspaceCwd, worker.Worktree = "/wt/app/replacement", "/wt/app/replacement", "/wt/app/replacement"
				f.setSessions("box", worker)
			case "claim lost":
				s.tasks.workspaces.Release(todo.ID)
			case "loop started":
				worker.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: time.Now().Add(time.Hour)}
				f.setSessions("box", worker)
			case "readonly":
				editReviewPlan(t, s, todo, func(p *PlanTask) { p.Readonly = true })
			case "research":
				setReviewWorkMode(t, s, todo, assistantwire.WorkModeResearch)
			case "coordinate":
				setReviewWorkMode(t, s, todo, assistantwire.WorkModeCoordinate)
			case "parked":
				parkReviewTask(t, s, todo, nil)
			}
			n.answer(f, run.SessionID, "P1 login/view.swift:11 Missing regression coverage\n<review-findings count=1 blocking=1/>")
			s.autoReviewTurnEnded(t.Context(), "box", run.SessionID)
			v := todoNow(s, todo.ID).Supervision
			if v.State != reviewPending || v.Round != 0 || v.AutoReview.State != autoBlocking || v.AutoReview.Error == "" || len(sentToAgent(f)) != 0 {
				t.Fatalf("unsafe automatic rework was not handed back: state=%s round=%d review=%+v sends=%q", v.State, v.Round, v.AutoReview, sentToAgent(f))
			}
			waitFor(t, "findings and the reason in the supervisor's review", func() bool {
				return slices.ContainsFunc(f.notices(), func(msg string) bool {
					return strings.Contains(msg, v.AutoReview.Error) && strings.Contains(msg, "Missing regression coverage")
				})
			})
		})
	}
}

// The reviewer starts in the change's own copy, with its own launcher and model, read-only where the launcher can, and
// sees the task's ask, its criteria and the diff, never what the working agent said or where it works. Its blocking
// findings are the next rework round, sent to the working agent; then the reviewer is closed, its copy removed, and it
// never was one of the task's agents.
func TestAutoReviewBlockingFindingsRework(t *testing.T) {
	s, f, todo, n := supervisedReview(t)
	ctx := context.Background()
	if v := todoNow(s, todo.ID).Supervision; v.State != "" || v.AutoReview.State != autoRunning || v.AutoReview.Worktree != reviewCopy {
		t.Fatalf("while it runs: state %q, run %+v", v.State, v.AutoReview)
	}
	if len(n.snapshots) != 1 || n.snapshots[0]["cwd"] != reviewWork {
		t.Fatalf("snapshot asked %v", n.snapshots)
	}
	starts := startsOf(f)
	if len(starts) != 2 {
		t.Fatalf("%d starts", len(starts))
	}
	r := starts[1]
	failSupervisionIf(t, r["cwd"] != reviewCopy || r["launcher"] != "claude-review" || r["model"] != "review-model" || r["permission_mode"] != "plan", "the reviewer's start: %v", r)
	prompt, _ := r["prompt"].(string)
	for _, want := range []string{"任务：修登录崩溃", "iPad 横屏时登录页崩溃，修好并补测试", "- PR 合并到 master", "- 浅色 / 深色截图贴进 PR",
		"+if landscape { layout() }", "login/view.swift", `<review-findings count="N" blocking="M"/>`} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the reviewer's prompt lacks %q", want)
		}
	}
	for _, never := range []string{"我的思路是", "pull/901", "/code/app", reviewWork} {
		if strings.Contains(prompt, never) {
			t.Errorf("the reviewer's prompt has the working agent's %q:\n%s", never, prompt)
		}
	}
	a := autoReviewOf(s, todo.ID)
	if !s.isReviewer("box", a.SessionID) || slices.ContainsFunc(s.taskAgents(ctx, todoNow(s, todo.ID)), func(c proto.Session) bool { return c.SessionID == a.SessionID }) {
		t.Fatalf("the reviewer is not linked apart from the task's agents: %+v", todoNow(s, todo.ID).Agents)
	}
	var link TodoAgent
	for _, ag := range todoNow(s, todo.ID).Agents {
		if ag.SessionID == a.SessionID {
			link = ag
		}
	}
	failSupervisionIf(t, link.Source != sourceReview || link.Via != a.ID || link.ReleasedAt == nil, "the reviewer's link: %+v", link)
	failSupervisionIf(t, !slices.ContainsFunc(s.todoReport(ctx).Quiet, func(q SessionRef) bool { return q.SessionID == a.SessionID }), "the reviewer is not quiet")

	n.answer(f, a.SessionID, "1. P0 login/view.swift:11 横屏仍会走旧路径 → 改成 layout()\n2. P2 命名\n<review-findings count=\"2\" blocking=\"1\"/>")
	s.autoReviewTurnEnded(ctx, "box", a.SessionID)
	v := todoNow(s, todo.ID).Supervision
	if v.State != reviewRework || v.Round != 1 || v.AutoReview.State != autoBlocking || v.AutoReview.Count != 2 || v.AutoReview.Blocking != 1 {
		t.Fatalf("after blocking findings: state %q round %d run %+v", v.State, v.Round, v.AutoReview)
	}
	if last := v.Reviews[len(v.Reviews)-1]; last.By != reviewerBy || last.Verdict != reviewRework || !strings.Contains(last.Note, "横屏仍会走旧路径") {
		t.Fatalf("the review on the ledger: %+v", last)
	}
	sent := sentToAgent(f)
	if len(sent) != 1 || !strings.Contains(sent[0], "独立评审没通过，第 1 轮返工") || !strings.Contains(sent[0], "P0 login/view.swift:11") ||
		strings.Contains(sent[0], "review-findings") {
		t.Fatalf("sent to the agent: %q", sent)
	}
	waitFor(t, "the reviewer closed and its copy removed", func() bool {
		closed, removed := n.cleaned(f)
		return slices.Equal(closed, []string{a.SessionID}) && len(removed) == 1 && removed[0]["path"] == reviewCopy && removed[0]["force"] == true
	})
	// The same turn end again decides nothing more.
	s.autoReviewTurnEnded(ctx, "box", a.SessionID)
	if got := len(sentToAgent(f)); got != 1 {
		t.Fatalf("sent %d times", got)
	}
}

// A reviewer linked to a todo is left out of the session list the apps get, while the node lists it.
func TestReviewerHiddenFromTheSessionList(t *testing.T) {
	s, _, d := boxInventory()
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "修登录崩溃", "iPad 横屏时登录页崩溃", "conv1", "")
	requireSupervisionOK(t, err)
	d.setSessions("box", []proto.Session{{SessionID: "worker", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone},
		{SessionID: "reviewer", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusWorking}})
	ids := func(list []proto.Session) []string {
		var out []string
		for _, c := range list {
			out = append(out, c.SessionID)
		}
		return out
	}
	if got := ids(s.publishList("box")); !slices.Equal(got, []string{"worker", "reviewer"}) {
		t.Fatalf("before the link: %v", got)
	}
	requireSupervisionOK(t, s.linkReviewer(ctx, todo.ID, "box", "reviewer", reviewCopy, "claude", "rv_1"))
	if got := ids(s.publishList("box")); !slices.Equal(got, []string{"worker"}) {
		t.Fatalf("the apps' list: %v", got)
	}
	rows, _ := s.decoratedUnarchived("box", true)
	if got := ids(rows); len(got) != 2 {
		t.Fatalf("the node's list: %v", got)
	}
	if got, ok := s.decoratedSession("box", "reviewer"); !ok || got.SessionID != "reviewer" {
		t.Fatalf("the manager's own lookup lost the reviewer: %+v", got)
	}
}

// No blocking findings: the task waits for review, the result on its ledger, and the supervisor's one message about
// the task carries it.
func TestAutoReviewCleanWaitsForReview(t *testing.T) {
	s, f, todo, n := supervisedReview(t)
	a := autoReviewOf(s, todo.ID)
	n.answer(f, a.SessionID, "没有阻断问题。\n1. P2 login/view.swift:12 变量名可以更清楚\n<review-findings count=\"1\" blocking=\"0\"/>")
	s.autoReviewTurnEnded(context.Background(), "box", a.SessionID)
	v := todoNow(s, todo.ID).Supervision
	if v.State != reviewPending || v.Round != 0 || v.AutoReview.State != autoClean || v.AutoReview.Count != 1 ||
		!strings.Contains(v.AutoReview.Findings, "变量名可以更清楚") || strings.Contains(v.AutoReview.Findings, "review-findings") {
		t.Fatalf("after a clean review: state %q run %+v", v.State, v.AutoReview)
	}
	if len(sentToAgent(f)) != 0 {
		t.Fatalf("sent to the agent: %q", sentToAgent(f))
	}
	waitFor(t, "the supervisor's message", func() bool { return len(f.notices()) == 1 })
	msg := f.notices()[0]
	for _, want := range []string{"待逐项复核，不代表完成", "独立评审（评审员只看了任务要求和改动", "没有阻断问题，1 条非阻断发现", "变量名可以更清楚"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the message lacks %q:\n%s", want, msg)
		}
	}
}

// Blocking findings once the rework rounds are used: no more rework, the task waits for review with them attached.
func TestAutoReviewRoundLimit(t *testing.T) {
	s, f, todo, n := autoReviewTask(t, nil)
	ctx := context.Background()
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.State, v.Round = reviewRework, maxReworkRounds
		return true
	}); err != nil {
		t.Fatal(err)
	}
	reviewWorkerTurn(s, f, proto.StatusWorking, "")
	reviewWorkerTurn(s, f, proto.StatusDone, "又改了一版")
	waitFor(t, "the reviewer", func() bool { return autoReviewOf(s, todo.ID).SessionID != "" })
	a := autoReviewOf(s, todo.ID)
	n.answer(f, a.SessionID, "P0 login/view.swift:11 还是会崩\n<review-findings count=\"1\" blocking=\"1\"/>")
	s.autoReviewTurnEnded(ctx, "box", a.SessionID)
	v := todoNow(s, todo.ID).Supervision
	if v.State != reviewPending || v.Round != maxReworkRounds || v.AutoReview.State != autoBlocking || len(sentToAgent(f)) != 0 {
		t.Fatalf("over the limit: state %q round %d run %+v sent %q", v.State, v.Round, v.AutoReview, sentToAgent(f))
	}
	waitFor(t, "the supervisor's message", func() bool { return len(f.notices()) == 1 })
	if msg := f.notices()[0]; !strings.Contains(msg, "返工轮数用完了，还剩 1 条阻断问题") || !strings.Contains(msg, "还是会崩") {
		t.Fatalf("message:\n%s", msg)
	}
}

// A reviewer whose turn end nobody heard (the hub restarted meanwhile) is found by the tick: its answer ends the
// review. One that never answers fails at its deadline, and the task waits for review as without one.
func TestAutoReviewTickEndsAndTimesOut(t *testing.T) {
	s, f, todo, n := supervisedReview(t)
	ctx := context.Background()
	a := autoReviewOf(s, todo.ID)
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle},
		proto.Session{SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusWorking})
	s.autoReviewTick(ctx, time.Now())
	failSupervisionIf(t, autoReviewOf(s, todo.ID).State != autoRunning, "ended while the reviewer works")
	n.answer(f, a.SessionID, "没有问题。\n<review-findings count=\"0\" blocking=\"0\"/>")
	f.setSessions("box", proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle},
		proto.Session{SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusIdle})
	s.autoReviewTick(ctx, time.Now())
	if v := todoNow(s, todo.ID).Supervision; todoNow(s, todo.ID).DoneAt != nil || v.State != reviewPending || v.AutoReview.State != autoClean {
		t.Fatalf("after the tick: %q %+v", v.State, v.AutoReview)
	}

	s2, f2, todo2, _ := supervisedReview(t)
	s2.autoReviewTick(ctx, time.Now().Add(31*time.Minute))
	if v := todoNow(s2, todo2.ID).Supervision; v.State != reviewPending || v.AutoReview.State != autoFailed || v.AutoReview.Error != "评审超时" {
		t.Fatalf("past the deadline: %q %+v", v.State, v.AutoReview)
	}
	waitFor(t, "the supervisor's message", func() bool { return len(f2.notices()) == 1 })
	if msg := f2.notices()[0]; !strings.Contains(msg, "signal=review") || !strings.Contains(msg, "没评审成（评审超时）") {
		t.Fatalf("message:\n%s", msg)
	}
}

// The working agent starts again while its last work is under review: the review is moot, cancelled and cleaned up;
// nothing follows from its answer.
func TestAutoReviewCancelledWhenTheAgentWorks(t *testing.T) {
	s, f, todo, n := supervisedReview(t)
	a := autoReviewOf(s, todo.ID)
	reviewWorkerTurn(s, f, proto.StatusWorking, "")
	if v := todoNow(s, todo.ID).Supervision; v.AutoReview.State != autoCancelled || v.State != "" {
		t.Fatalf("after the agent went on: %q %+v", v.State, v.AutoReview)
	}
	waitFor(t, "cleaned up", func() bool { closed, removed := n.cleaned(f); return len(closed) == 1 && len(removed) == 1 })
	n.answer(f, a.SessionID, "P0 x\n<review-findings count=\"1\" blocking=\"1\"/>")
	s.autoReviewTurnEnded(context.Background(), "box", a.SessionID)
	if v := todoNow(s, todo.ID).Supervision; v.Round != 0 || len(sentToAgent(f)) != 0 {
		t.Fatalf("a cancelled review reworked: %+v", v)
	}
}

// A copy that cannot be made, or a reviewer that does not start, fails the run: the task waits for review as before.
func TestAutoReviewStartFailures(t *testing.T) {
	for _, c := range []struct {
		name, want, state string
		breakIt           func(f *fakeHub)
	}{
		{"no copy", "没能为评审建一份改动的副本", autoFailed, func(f *fakeHub) {
			f.nodes["worktree.snapshot"] = func(string, json.RawMessage) (any, error) { return nil, fmt.Errorf("unknown method worktree.snapshot") }
		}},
		{"no reviewer", "评审员没开起来", autoFailed, func(f *fakeHub) { f.failStart = fmt.Errorf("launcher not found") }},
		{"no change", "没有可评审的代码改动", autoSkipped, func(f *fakeHub) {
			f.nodes["git.review"] = func(string, json.RawMessage) (any, error) { return proto.GitReview{Scope: proto.ReviewBranch}, nil }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f, todo, _ := autoReviewTask(t, nil)
			reviewWorkerTurn(s, f, proto.StatusWorking, "")
			f.mu.Lock()
			c.breakIt(f)
			f.mu.Unlock()
			reviewWorkerTurn(s, f, proto.StatusDone, "修好了")
			waitFor(t, "the wait for review", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
			if a := autoReviewOf(s, todo.ID); a.State != c.state || !strings.Contains(a.Error, c.want) {
				t.Fatalf("run %+v", a)
			}
		})
	}
}

// The run is on the ledger in Postgres: a manager started again on the same database knows the running review, its
// reviewer and copy, and its tick ends it from the reviewer's answer.
func TestAutoReviewSurvivesRestart(t *testing.T) {
	database, err := db.Open(context.Background(), newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	requireSupervisionOK(t, err)
	t.Cleanup(database.Close)
	s, f, todo, n := autoReviewTask(t, database)
	reviewWorkerTurn(s, f, proto.StatusWorking, "")
	reviewWorkerTurn(s, f, proto.StatusDone, "修好了")
	waitFor(t, "the reviewer", func() bool { return autoReviewOf(s, todo.ID).SessionID != "" })
	a := autoReviewOf(s, todo.ID)

	again, f2 := newQuietServiceOn(t, database) // the manager after a restart: memory gone, the database kept
	reviewConfigured(f2)
	withReviewNode(f2, n)
	withReviewWorktreeStatus(f2)
	f2.setSessions("box", reviewWorker(proto.StatusIdle),
		proto.Session{SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusIdle})
	requireSupervisionOK(t, again.ensureTodosLoaded(context.Background()))
	got := autoReviewOf(again, todo.ID)
	if got.ID != a.ID || got.State != autoRunning || got.SessionID != a.SessionID || got.Worktree != reviewCopy || !again.isReviewer("box", a.SessionID) {
		t.Fatalf("after the restart: %+v", got)
	}
	n.answer(f2, a.SessionID, "P1 login/view.swift:11 缺测试\n<review-findings count=\"1\" blocking=\"1\"/>")
	again.autoReviewTick(context.Background(), time.Now())
	if v := todoNow(again, todo.ID).Supervision; v.State != reviewRework || v.Round != 1 || v.AutoReview.State != autoBlocking {
		t.Fatalf("ended after the restart: %q %d %+v", v.State, v.Round, v.AutoReview)
	}
	rows, err := database.ListTodoSupervision(context.Background())
	var stored AutoReview
	if err != nil || len(rows) != 1 || json.Unmarshal(rows[0].AutoReview, &stored) != nil || stored.State != autoBlocking || stored.SessionID != a.SessionID {
		t.Fatalf("stored: %+v %v", rows, err)
	}
}

func TestGoldenSuperviseAutoReview(t *testing.T) {
	golden(t, "agent_review.prompt", prompts.RenderAgentReview(prompts.AgentReview{Title: "修登录崩溃", Ask: "iPad 横屏时登录页崩溃，修好并补测试",
		DoneWhen: []string{"PR 合并到 master", "浅色 / 深色截图贴进 PR"}, Scope: codereview.ScopeLine(reviewChangeOf()),
		Diff: func() string { d, _ := codereview.RenderDiff(reviewChangeOf()); return d }(), Omitted: 2}))
	golden(t, "supervise.review_rework", prompts.RenderSuperviseReviewRework(prompts.SuperviseReviewRework{Round: 1, Max: 2, Count: 2, Blocking: 1,
		Findings: "1. P0 login/view.swift:11 横屏仍会走旧路径 → 改成 layout()\n2. P2 命名"}))
}

func blockedTrackerCount(s *Service) int           { return s.codeReviewCoord().BlockedCount() }
func blockedTrackerHas(s *Service, id string) bool { return s.codeReviewCoord().HasBlocked(id) }

func TestAutoReviewBlockedFastFailAndCleanup(t *testing.T) {
	t.Run("status blocked past threshold fails fast and cleans resources", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		// Even if the reviewer wrote preliminary mid-turn text before hitting a permission dialog,
		// a blocked tick must not read partial output and misclassify it as whyNoMarker.
		n.answer(f, a.SessionID, "Checking the diff before running tests...")
		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: proto.StatusBlocked, PermissionMode: proto.ModePlan,
			},
		)

		t0 := a.StartedAt.Add(15 * time.Second)
		for _, offset := range []time.Duration{0, 30 * time.Second, 60 * time.Second, autoReviewBlockedTimeout - time.Second} {
			s.autoReviewTick(ctx, t0.Add(offset))
			if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
				t.Fatalf("at +%s: failed early: %+v", offset, got)
			}
			closed, removed := n.cleaned(f)
			failSupervisionIf(t, len(closed) != 0 || len(removed) != 0, "at +%s: cleaned resources prematurely: closed=%v removed=%v", offset, closed, removed)
		}
		if !blockedTrackerHas(s, a.ID) {
			t.Fatalf("expected run %s to be tracked while blocked", a.ID)
		}

		// Crossing autoReviewBlockedTimeout triggers fast-fail, closes the hidden reviewer, removes the snapshot,
		// notifies the supervisor with an actionable config hint, and removes the tracker entry.
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewPending || v.AutoReview.State != autoFailed {
			t.Fatalf("after blocked threshold: state=%q review=%+v", v.State, v.AutoReview)
		}
		if v.AutoReview.Error != whyBlocked ||
			!strings.Contains(v.AutoReview.Error, "agents.review.permission") ||
			!strings.Contains(v.AutoReview.Error, proto.ModeBypass) {
			t.Fatalf("unexpected error: %q", v.AutoReview.Error)
		}
		waitFor(t, "reviewer closed and worktree removed", func() bool {
			closed, removed := n.cleaned(f)
			return slices.Equal(closed, []string{a.SessionID}) &&
				len(removed) == 1 && removed[0]["path"] == reviewCopy && removed[0]["force"] == true
		})
		waitFor(t, "supervisor review notice", func() bool { return len(f.notices()) == 1 })
		msg := f.notices()[0]
		if !strings.Contains(msg, "signal=review") ||
			!strings.Contains(msg, "agents.review.permission") ||
			!strings.Contains(msg, proto.ModeBypass) {
			t.Fatalf("supervisor notice missing actionable hint:\n%s", msg)
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("blocked tracker leaked %d entries after fast-fail", blockedTrackerCount(s))
		}
	})

	t.Run("working session with pending permission card fast-fails and cancels card without approving", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		// Hook-paused permission prompt: node status is still working, while manager holds an unclaimed card.
		cardDone := cardbooktest.AnswersTo(t, &s.fleet.cards, pendCard(s, cardbooktest.Card{
			Ix: proto.Interaction{
				ID: "ix_rev_perm", MachineID: "box", SessionID: a.SessionID, Kind: proto.IxPermission,
				ToolName: "Bash", CreatedAt: a.StartedAt,
			},
		}))

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: proto.StatusWorking, PermissionMode: proto.ModePlan,
			},
		)

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout-time.Second))
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("failed before threshold: %+v", got)
		}

		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewPending || v.AutoReview.State != autoFailed || v.AutoReview.Error != whyBlocked {
			t.Fatalf("after pending-interaction threshold: state=%q review=%+v", v.State, v.AutoReview)
		}
		waitFor(t, "reviewer closed and worktree removed", func() bool {
			closed, removed := n.cleaned(f)
			return slices.Equal(closed, []string{a.SessionID}) && len(removed) == 1
		})
		failSupervisionIf(t, s.fleet.cards.Has("ix_rev_perm"), "pending permission card for closed hidden reviewer was not cancelled")
		select {
		case res := <-cardDone:
			failSupervisionIf(t, (res.Allow != nil && *res.Allow) || (res.Approve != nil && *res.Approve), "hidden reviewer permission card must never be auto-approved: %+v", res)
		default:
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("blocked tracker leaked %d entries", blockedTrackerCount(s))
		}
	})
}

func TestAutoReviewTransientBlockResetsAndCompletes(t *testing.T) {
	s, f, todo, n := supervisedReview(t)
	ctx := context.Background()
	a := autoReviewOf(s, todo.ID)

	setReviewer := func(status string) {
		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: status, PermissionMode: proto.ModePlan,
			},
		)
	}

	t0 := a.StartedAt.Add(10 * time.Second)
	// First transient block: 60s (< 75s threshold).
	setReviewer(proto.StatusBlocked)
	s.autoReviewTick(ctx, t0)
	s.autoReviewTick(ctx, t0.Add(30*time.Second))
	s.autoReviewTick(ctx, t0.Add(60*time.Second))
	if autoReviewOf(s, todo.ID).State != autoRunning {
		t.Fatalf("killed during transient 60s block: %+v", autoReviewOf(s, todo.ID))
	}

	// Resumes working -> continuous blocked timer must reset.
	setReviewer(proto.StatusWorking)
	s.autoReviewTick(ctx, t0.Add(65*time.Second))
	failSupervisionIf(t, blockedTrackerHas(s, a.ID), "blocked timer was not reset when reviewer resumed working")

	// Second transient block: 45s (cumulative 105s > 75s, but continuous streak is only 45s < 75s).
	setReviewer(proto.StatusBlocked)
	s.autoReviewTick(ctx, t0.Add(80*time.Second))
	s.autoReviewTick(ctx, t0.Add(125*time.Second))
	if autoReviewOf(s, todo.ID).State != autoRunning {
		t.Fatalf("killed on non-continuous cumulative block time: %+v", autoReviewOf(s, todo.ID))
	}

	// Completes review normally -> autoClean, zero false kill.
	n.answer(f, a.SessionID, "Looks clean.\n<review-findings count=\"0\" blocking=\"0\"/>")
	setReviewer(proto.StatusIdle)
	s.autoReviewTick(ctx, t0.Add(130*time.Second))
	v := todoNow(s, todo.ID).Supervision
	if v.State != reviewPending || v.AutoReview.State != autoClean {
		t.Fatalf("expected clean completion after transient block, got state=%q review=%+v", v.State, v.AutoReview)
	}
	if blockedTrackerCount(s) != 0 {
		t.Fatalf("blocked tracker not cleared after clean completion: %d", blockedTrackerCount(s))
	}
}

func TestAutoReviewAutoDegradedDistinguishesWorkingVsStalled(t *testing.T) {
	t.Run("active working AutoDegraded session is not killed and completes normally", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusWorking, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)

		t0 := a.StartedAt.Add(10 * time.Second)
		for _, offset := range []time.Duration{0, 30 * time.Second, 90 * time.Second, 5 * time.Minute} {
			s.autoReviewTick(ctx, t0.Add(offset))
			if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
				t.Fatalf("active working AutoDegraded reviewer killed at +%s: %+v", offset, got)
			}
			failSupervisionIf(t, blockedTrackerCount(s) != 0, "active working AutoDegraded reviewer should not arm blocked timer at +%s", offset)
		}

		// Finishes with a blocking finding -> normal rework path, never false-failed.
		n.answer(f, a.SessionID, "P1 login/view.swift:11 Missing edge-case test\n<review-findings count=\"1\" blocking=\"1\"/>")
		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusDone, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)
		s.autoReviewTick(ctx, t0.Add(6*time.Minute))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewRework || v.Round != 1 || v.AutoReview.State != autoBlocking {
			t.Fatalf("AutoDegraded reviewer did not finish normally: state=%q round=%d review=%+v", v.State, v.Round, v.AutoReview)
		}
	})

	t.Run("non-working AutoDegraded session with no output fails fast after threshold", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusIdle, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(60*time.Second))
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("stalled AutoDegraded reviewer failed before threshold: %+v", got)
		}

		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewPending || v.AutoReview.State != autoFailed || v.AutoReview.Error != whyAutoDegradedStalled {
			t.Fatalf("stalled AutoDegraded reviewer did not fast-fail: state=%q review=%+v", v.State, v.AutoReview)
		}
		if !strings.Contains(v.AutoReview.Error, "agents.review.permission") || !strings.Contains(v.AutoReview.Error, proto.ModeBypass) {
			t.Fatalf("error missing actionable config guidance: %q", v.AutoReview.Error)
		}
		waitFor(t, "reviewer closed and worktree removed", func() bool {
			closed, removed := n.cleaned(f)
			return slices.Equal(closed, []string{a.SessionID}) && len(removed) == 1 && removed[0]["path"] == reviewCopy
		})
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("blocked tracker leaked %d entries", blockedTrackerCount(s))
		}
	})

	t.Run("AutoDegraded blocked session fails fast with auto-degraded diagnostic", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusBlocked, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewPending || v.AutoReview.State != autoFailed || v.AutoReview.Error != whyAutoDegradedStalled {
			t.Fatalf("blocked AutoDegraded reviewer did not fast-fail: state=%q review=%+v", v.State, v.AutoReview)
		}
		waitFor(t, "cleaned up", func() bool {
			closed, removed := n.cleaned(f)
			return slices.Equal(closed, []string{a.SessionID}) && len(removed) == 1
		})
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("blocked tracker leaked %d entries", blockedTrackerCount(s))
		}
	})

	t.Run("AutoDegraded session with active background work or working state is not killed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*proto.Session)
		}{
			{"BackgroundWorking true", func(c *proto.Session) {
				c.Status = proto.StatusDone
				c.BackgroundWorking = true
			}},
			{"StateWorking true", func(c *proto.Session) {
				c.Status = proto.StatusIdle
				c.State = proto.StateWorking
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f, todo, n := supervisedReview(t)
				ctx := context.Background()
				a := autoReviewOf(s, todo.ID)

				sess := proto.Session{
					SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
					PermissionMode: proto.ModeBypass, AutoDegraded: true,
				}
				tc.edit(&sess)
				f.setSessions("box", reviewWorker(proto.StatusIdle), sess)

				t0 := a.StartedAt.Add(10 * time.Second)
				s.autoReviewTick(ctx, t0)
				s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+time.Minute))
				if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
					t.Fatalf("killed active background/working AutoDegraded reviewer: %+v", got)
				}
				if blockedTrackerCount(s) != 0 {
					t.Fatalf("expected 0 tracked blocked runs, got %d", blockedTrackerCount(s))
				}

				// Finishes cleanly once background work completes.
				n.answer(f, a.SessionID, "All checks passed.\n<review-findings count=\"0\" blocking=\"0\"/>")
				f.setSessions("box",
					reviewWorker(proto.StatusIdle),
					proto.Session{
						SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
						Status: proto.StatusDone, PermissionMode: proto.ModeBypass, AutoDegraded: true,
					},
				)
				s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+2*time.Minute))
				if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending || v.AutoReview.State != autoClean {
					t.Fatalf("expected clean completion after background work, got state=%q review=%+v", v.State, v.AutoReview)
				}
			})
		}
	})

	t.Run("transient DeviceSessionItems RPC error does not arm blocked timer or drop completed review", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusDone, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)

		var failItems bool
		f.mu.Lock()
		origItems := f.nodes[DeviceSessionItems]
		failItems = true
		f.nodes[DeviceSessionItems] = func(machine string, raw json.RawMessage) (any, error) {
			if failItems {
				return nil, errors.New("temporary node rpc timeout")
			}
			return origItems(machine, raw)
		}
		f.mu.Unlock()

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+30*time.Second))
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("transient items RPC error killed AutoDegraded review: %+v", got)
		}
		if closed, removed := n.cleaned(f); len(closed) != 0 || len(removed) != 0 {
			t.Fatalf("transient items RPC error cleaned resources prematurely: closed=%v removed=%v", closed, removed)
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("transient items RPC error armed blocked tracker: %d", blockedTrackerCount(s))
		}

		// Once DeviceSessionItems recovers, the finished review completes normally.
		n.answer(f, a.SessionID, "No issues found.\n<review-findings count=\"0\" blocking=\"0\"/>")
		f.mu.Lock()
		failItems = false
		f.mu.Unlock()
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+45*time.Second))
		if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending || v.AutoReview.State != autoClean {
			t.Fatalf("expected clean completion after RPC recovery, got state=%q review=%+v", v.State, v.AutoReview)
		}
	})

	t.Run("AutoDegraded offline/interrupted/unknown or explicit non-permission error is never misattributed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*proto.Session)
		}{
			{"StatusOffline", func(c *proto.Session) { c.Status = proto.StatusOffline }},
			{"StatusInterrupted", func(c *proto.Session) { c.Status = proto.StatusInterrupted }},
			{"StatusUnknown", func(c *proto.Session) { c.Status = proto.StatusUnknown }},
			{"TurnError", func(c *proto.Session) {
				c.Status = proto.StatusDone
				c.TurnError = "API Error: 503 upstream overloaded"
			}},
			{"TurnErrorCode", func(c *proto.Session) {
				c.Status = proto.StatusIdle
				c.TurnErrorCode = proto.TurnErrorRateLimited
			}},
			{"StartError", func(c *proto.Session) {
				c.Status = proto.StatusIdle
				c.StartError = "launcher crashed"
			}},
			{"FailureReason", func(c *proto.Session) {
				c.Status = proto.StatusDone
				c.FailureReason = "upstream stream closed"
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f, todo, n := supervisedReview(t)
				ctx := context.Background()
				a := autoReviewOf(s, todo.ID)

				sess := proto.Session{
					SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
					PermissionMode: proto.ModeBypass, AutoDegraded: true,
				}
				tc.edit(&sess)
				f.setSessions("box", reviewWorker(proto.StatusIdle), sess)

				t0 := a.StartedAt.Add(10 * time.Second)
				s.autoReviewTick(ctx, t0)
				s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+30*time.Second))
				if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
					t.Fatalf("%s misattributed to permission fast-fail: %+v", tc.name, got)
				}
				if closed, removed := n.cleaned(f); len(closed) != 0 || len(removed) != 0 {
					t.Fatalf("%s cleaned resources unexpectedly: closed=%v removed=%v", tc.name, closed, removed)
				}
				if blockedTrackerCount(s) != 0 {
					t.Fatalf("%s unexpectedly armed blocked tracker: %d", tc.name, blockedTrackerCount(s))
				}
			})
		}
	})
}

func TestAutoReviewTurnEndedYieldsWhenReviewerBlocked(t *testing.T) {
	t.Run("blocked status with partial text yields to tick recovery window", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		// Mid-turn text before hitting a permission dialog (no <review-findings/> marker yet).
		n.answer(f, a.SessionID, "Let me run git diff to inspect the patch...")
		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: proto.StatusBlocked, PermissionMode: proto.ModePlan,
			},
		)

		s.autoReviewTurnEnded(ctx, "box", a.SessionID)
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("autoReviewTurnEnded preempted blocked reviewer with %+v", got)
		}

		// Tick still drives the 75s fast-fail with whyBlocked if it never unblocks.
		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		if got := autoReviewOf(s, todo.ID); got.State != autoFailed || got.Error != whyBlocked {
			t.Fatalf("expected whyBlocked fast-fail after yielding, got %+v", got)
		}
	})

	t.Run("pending interaction card yields instead of failing whySilent", func(t *testing.T) {
		s, f, todo, _ := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		pendCard(s, cardbooktest.Card{
			Ix: proto.Interaction{
				ID: "ix_rev_turn_end", MachineID: "box", SessionID: a.SessionID, Kind: proto.IxPermission,
				ToolName: "Bash", CreatedAt: a.StartedAt,
			},
		})

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: proto.StatusIdle, PermissionMode: proto.ModePlan,
			},
		)

		s.autoReviewTurnEnded(ctx, "box", a.SessionID)
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("autoReviewTurnEnded failed with pending card: %+v", got)
		}
	})
}

func TestAutoReviewBlockedTrackerCleanupAndConcurrency(t *testing.T) {
	t.Run("cancellation, timeout, backward clock, and orphan pruning clean up tracker", func(t *testing.T) {
		s, f, todo, _ := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusBlocked},
		)
		t0 := a.StartedAt.Add(20 * time.Second)
		s.autoReviewTick(ctx, t0)
		failSupervisionIf(t, !blockedTrackerHas(s, a.ID), "expected blocked run to be tracked")

		// Backward clock step must reset since safely instead of triggering false fast-fail.
		s.autoReviewTick(ctx, t0.Add(-5*time.Second))
		if autoReviewOf(s, todo.ID).State != autoRunning {
			t.Fatalf("backward clock step caused false fast-fail: %+v", autoReviewOf(s, todo.ID))
		}

		// Worker starts working again -> review cancelled -> tracker entry removed.
		reviewWorkerTurn(s, f, proto.StatusWorking, "")
		if autoReviewOf(s, todo.ID).State != autoCancelled {
			t.Fatalf("expected review cancelled, got %+v", autoReviewOf(s, todo.ID))
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("cancelled review leaked tracker entry: %d", blockedTrackerCount(s))
		}

		// Seed a stale orphan entry and verify autoReviewTick prunes it.
		s.codeReviewCoord().NoteBlocked("rv_stale_deleted", "s-gone", t0)
		s.autoReviewTick(ctx, t0.Add(time.Minute))
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("stale orphan entry was not pruned: %d", blockedTrackerCount(s))
		}

		// Timeout path also cleans tracker.
		s2, f2, todo2, _ := supervisedReview(t)
		a2 := autoReviewOf(s2, todo2.ID)
		f2.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{SessionID: a2.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusBlocked},
		)
		s2.autoReviewTick(ctx, a2.StartedAt.Add(10*time.Second))
		failSupervisionIf(t, !blockedTrackerHas(s2, a2.ID), "expected blocked run tracked before timeout")
		s2.autoReviewTick(ctx, a2.StartedAt.Add(31*time.Minute))
		if autoReviewOf(s2, todo2.ID).Error != whyTimeout {
			t.Fatalf("expected timeout error, got %+v", autoReviewOf(s2, todo2.ID))
		}
		if blockedTrackerCount(s2) != 0 {
			t.Fatalf("timed-out review leaked tracker entry: %d", blockedTrackerCount(s2))
		}
	})

	t.Run("concurrent tick, turn-end, and cancellation are race-free and leak-free", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusBlocked},
		)
		n.answer(f, a.SessionID, "Clean.\n<review-findings count=\"0\" blocking=\"0\"/>")

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)

		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		}()
		go func() {
			defer wg.Done()
			s.autoReviewTurnEnded(ctx, "box", a.SessionID)
		}()
		go func() {
			defer wg.Done()
			s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+5*time.Second))
		}()
		wg.Wait()

		// One final sweep guarantees no stale entry survives concurrent races.
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+10*time.Second))
		if got := autoReviewOf(s, todo.ID); got.State == autoRunning {
			t.Fatalf("review stayed running after concurrent terminal events: %+v", got)
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("concurrent transitions leaked %d tracker entries", blockedTrackerCount(s))
		}
	})
}

func TestAutoReviewGovernancePR2(t *testing.T) {
	ctx := context.Background()
	t.Run("serialization leader guard anti-skip and observability", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		cur := todoNow(s, todo.ID)
		if !cur.Supervision.AutoReviewRunning || len(watchSignals(cur, nil, time.Now())) != 0 {
			t.Fatalf("expected AutoReviewRunning=true and silent watchSignals: %+v", cur.Supervision)
		}
		if _, err := s.reportToSupervisor(ctx, "box", "s1", json.RawMessage(`{"kind":"done","text":"done","skip_review":true}`), time.Now()); err == nil {
			t.Fatal("expected worker skip_review rejection")
		}
		if rep, err := s.reportToSupervisor(ctx, "box", "s1", json.RawMessage(`{"kind":"done","text":"finished"}`), time.Now()); err != nil || !strings.Contains(rep, "auto_review_running") {
			t.Fatalf("reportToSupervisor(done) = (%q, %v)", rep, err)
		}
		if _, err := s.toolTaskReview(ctx, cur.Supervision.Supervisor, json.RawMessage(fmt.Sprintf(`{"todo_id":%q,"verdict":"accepted","note":"ok"}`, todo.ID))); err == nil || !strings.Contains(err.Error(), "auto-review is still running") {
			t.Fatalf("expected accept refusal while auto-review running, got %v", err)
		}
		if got, err := s.toolTodoGet(ctx, "box", cur.Supervision.Supervisor, json.RawMessage(fmt.Sprintf(`{"id":%q}`, todo.ID))); err != nil || !strings.Contains(got, "auto_review_running: true") {
			t.Fatalf("todo_get = (%q, %v)", got, err)
		}
		a := autoReviewOf(s, todo.ID)
		n.answer(f, a.SessionID, "LGTM\n<review-findings count=\"0\" blocking=\"0\"/>")
		s.autoReviewTurnEnded(ctx, "box", a.SessionID)
		if v := todoNow(s, todo.ID).Supervision; v.AutoReviewRunning || v.State != reviewPending || v.AutoReview.Outcome != assistantwire.AutoReviewOutcomeClean {
			t.Fatalf("expected clean pending_review: %+v", v.AutoReview)
		}
	})
	t.Run("hard 2-round rework cap budget breach and direction policy", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		five := 5
		_, _ = s.updateSettings(ctx, func(st *Settings) error { st.MaxReworkRounds = &five; return nil })
		a := autoReviewOf(s, todo.ID)
		_, _, _ = s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
			now := time.Now().UTC()
			v.Reviews, v.StalledReworkRounds = []TaskReview{{At: now, Verdict: reviewRework, By: reviewerBy, Round: 1}, {At: now, Verdict: reviewRework, ReworkKind: reworkSubstantiveNew, Round: 2}, {At: now, Verdict: reviewRework, By: reviewerBy, Round: 3}}, 0
			return true
		})
		n.answer(f, a.SessionID, "P0 bug\n<review-findings count=\"1\" blocking=\"1\"/>")
		s.autoReviewTurnEnded(ctx, "box", a.SessionID)
		if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending || v.AutoReview.Outcome != assistantwire.AutoReviewOutcomeReworkCapReached || v.AutoReview.Blocking != 1 {
			t.Fatalf("expected rework_cap_reached: state=%q review=%+v", v.State, v.AutoReview)
		}
		s2, f2, todo2, _ := supervisedReview(t)
		a2 := autoReviewOf(s2, todo2.ID)
		f2.mu.Lock()
		f2.hello.Agents.Review.MaxToolCalls = 2
		f2.nodes[DeviceSessionItems] = func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{"items": []proto.Item{{Seq: 1, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read"}, {Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Grep"}, {Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read"}}}, nil
		}
		f2.mu.Unlock()
		f2.setSessions("box", reviewWorker(proto.StatusIdle), proto.Session{SessionID: a2.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusWorking})
		s2.autoReviewTick(ctx, a2.StartedAt.Add(30*time.Second))
		if v := todoNow(s2, todo2.ID).Supervision; v.State != reviewPending || v.AutoReview.Outcome != assistantwire.AutoReviewOutcomeBudgetExceeded || v.AutoReview.ToolCalls != 3 {
			t.Fatalf("expected budget_exceeded: state=%q review=%+v", v.State, v.AutoReview)
		}
		e := directionFilingEnv(t, nil)
		if code, _ := doRoute(t, e.s, http.MethodPut, "/api/v1/assistant/directions/conv_lead_a/auto-review-policy", `{"auto_review_policy":"before_leader"}`, roleFull); code != http.StatusOK || e.s.directions().Of("conv_lead_a").AutoReviewPolicy != assistantwire.AutoReviewPolicyBeforeLeader {
			t.Fatalf("PUT policy failed: code=%d policy=%q", code, e.s.directions().Of("conv_lead_a").AutoReviewPolicy)
		}
		if res := e.s.toolPersonaSettings(ctx, ToolCall{MachineID: "box", SessionID: "conv_lead_a"}, json.RawMessage(`{"action":"set","key":"direction.conv_lead_a.auto_review_policy","value":"off"}`)); !res.IsError {
			t.Fatalf("direction lead must not set own auto_review_policy: %+v", res)
		}
		// P0-1 & P1-3 & P2-4: mid-RPC FlightResult fallback avoids whySilent on cross-path close, and human close cancels active auto-review + drops held done report.
		s3, f3, todo3, _ := supervisedReview(t)
		a3 := autoReviewOf(s3, todo3.ID)
		fl3, _, ok3 := s3.codeReviewCoord().FlightOf(a3.ID)
		failSupervisionIf(t, !ok3, "expected flight binding")
		f3.mu.Lock()
		f3.nodes[DeviceSessionItems] = func(_ string, _ json.RawMessage) (any, error) {
			s3.codeReviewCoord().Flights().Complete(fl3, assistantwire.CodeReviewResult{Reply: "OK\n<review-findings count=\"0\" blocking=\"0\"/>", Outcome: assistantwire.AutoReviewOutcomeClean})
			return nil, errors.New("session closed")
		}
		f3.mu.Unlock()
		s3.autoReviewTurnEnded(ctx, "box", a3.SessionID)
		if v := todoNow(s3, todo3.ID).Supervision; v.AutoReview.State != autoClean || v.AutoReview.Outcome != assistantwire.AutoReviewOutcomeClean {
			t.Fatalf("expected post-ReadReplyAndBudget FlightResult clean fallback, got %+v", v.AutoReview)
		}
		s4, _, todo4, _ := supervisedReview(t)
		_, _ = s4.reportToSupervisor(ctx, "box", "s1", json.RawMessage(`{"kind":"done","text":"done"}`), time.Now())
		doneTrue := true
		if _, err := s4.editTodo(ctx, todo4.ID, db.TodoEdit{Done: &doneTrue}); err != nil {
			t.Fatalf("human editTodo close: %v", err)
		}
		var heldPending *superviseSignal
		defer func() {
			if heldPending != nil {
				t.Logf("cancelled auto-review left held done report pending: %+v", *heldPending)
			}
		}()
		waitFor(t, "human close to cancel auto-review and drop held done report", func() bool {
			s4.supervise.mu.Lock()
			heldPending = nil
			for _, g := range s4.supervise.pending {
				if g.Todo == todo4.ID && g.Kind == sigReport && g.Report == upReportDone {
					heldPending = &g
					break
				}
			}
			s4.supervise.mu.Unlock()
			return heldPending == nil && autoReviewOf(s4, todo4.ID).State == autoCancelled
		})
	})
}
