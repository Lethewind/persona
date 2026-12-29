//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The first signal waits superviseGather; after a message, a notice waits superviseEvery from it, and a signal that
// hands work back or waits on a decision (custodyClass, #22427) only its gather.
func TestDigestWait(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	stalled := superviseSignal{Kind: sigStalled, At: now}
	review := superviseSignal{Kind: sigReview, At: now}
	needs := superviseSignal{Kind: sigNeedsYou, At: now}
	for _, c := range []struct {
		name    string
		last    time.Time
		pending []superviseSignal
		want    time.Duration
		ok      bool
	}{
		{"none", time.Time{}, nil, 0, false},
		{"first", time.Time{}, []superviseSignal{stalled}, superviseGather, true},
		{"gathered", time.Time{}, []superviseSignal{{Kind: sigStalled, At: now.Add(-time.Minute)}}, 0, true},
		{"notice after a message", now.Add(-time.Minute), []superviseSignal{stalled}, superviseEvery - time.Minute, true},
		{"review after a message", now.Add(-time.Minute), []superviseSignal{review}, superviseGather, true},
		{"done report after a message", now.Add(-time.Minute), []superviseSignal{{Kind: sigReport, Report: upReportDone, At: now}}, superviseGather, true},
		{"decision after a message", now.Add(-time.Minute), []superviseSignal{needs}, superviseGather, true},
		{"the soonest of them", now.Add(-time.Minute), []superviseSignal{stalled, needs}, superviseGather, true},
		{"long after", now.Add(-time.Hour), []superviseSignal{stalled}, superviseGather, true},
	} {
		got, ok := digestWait(now, c.last, c.pending, (withKnowledge(&Service{})).superviseTimings())
		if got != c.want || ok != c.ok {
			t.Errorf("%s: digestWait = %v, %v; want %v, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

// A Service's own supervision timings take the place of the package's, each one it sets; the rest stay the package's.
func TestSuperviseTimingsOnService(t *testing.T) {
	want := superviseTimings{gather: superviseGather, every: superviseEvery, urgent: superviseUrgentEvery}
	if got := (withKnowledge(&Service{})).superviseTimings(); got != want {
		t.Fatalf("defaults = %+v; want %+v", got, want)
	}
	s := withKnowledge(&Service{superviseTimes: superviseTimings{every: time.Second}})
	want.every = time.Second
	if got := s.superviseTimings(); got != want {
		t.Fatalf("with every set = %+v; want %+v", got, want)
	}
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	short := withKnowledge(&Service{superviseTimes: shortSuperviseTimings})
	got, ok := digestWait(now, now, []superviseSignal{{Kind: sigNeedsYou, At: now}}, short.superviseTimings())
	failSupervisionIf(t, !ok || got != shortSuperviseTimings.gather, "digestWait with short timings = %v, %v; want %v, true", got, ok, shortSuperviseTimings.gather)
}

// What the agents' state alone says: waiting for an answer for 3 minutes (a quiet task's at once), working with
// nothing moving for max(20 minutes, 1.5× the expected time); nothing for a task waiting for review or the user, done,
// or not supervised. The key is the stretch of state: the same wait is the same key.
func TestWatchSignals(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	sup := &Supervision{Supervisor: "main", ExpectMinutes: 40}
	waiting := func(ago time.Duration) proto.Session {
		return proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateNeedsYou, PendingInteractions: 1, StateSince: now.Add(-ago)}
	}
	working := func(ago time.Duration) proto.Session {
		return proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateWorking, UpdatedAt: now.Add(-ago), Activity: "在编译"}
	}
	kinds := func(list []superviseSignal) string {
		var out []string
		for _, g := range list {
			out = append(out, g.Kind)
		}
		return strings.Join(out, ",")
	}
	// #5124: a supervised agent waiting on its background work (or stopped) whose transcript stays silent is told past
	// max(2h, 1.5 × expect), whatever its state says.
	background := func(ago time.Duration) proto.Session {
		return proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateIdle, Status: proto.StatusInterrupted, UpdatedAt: now.Add(-ago),
			Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: "1 background task running"}}
	}
	long := &Supervision{Supervisor: "main", ExpectMinutes: 180} // 180 × 1.5 = 4.5 h
	leader := proto.Session{MachineID: "box", SessionID: "s1", Assistant: true, State: proto.StateIdle, UpdatedAt: now.Add(-10 * time.Hour)}
	for _, c := range []struct {
		name   string
		todo   Todo
		agents []proto.Session
		want   string
	}{
		{"waits a minute", Todo{ID: "t", Supervision: sup}, []proto.Session{waiting(time.Minute)}, ""},
		{"waits long", Todo{ID: "t", Supervision: sup}, []proto.Session{waiting(4 * time.Minute)}, sigNeedsYou},
		{"quiet waits", Todo{ID: "t", Supervision: sup, Quiet: true}, []proto.Session{waiting(time.Second)}, sigNeedsYou},
		{"works", Todo{ID: "t", Supervision: sup}, []proto.Session{working(30 * time.Minute)}, ""},         // 40 × 1.5 = 60
		{"stuck", Todo{ID: "t", Supervision: sup}, []proto.Session{working(61 * time.Minute)}, sigStalled}, // over 60
		{"unverified terminal turn stuck", Todo{ID: "t", Supervision: sup}, []proto.Session{{Agent: "agy", PaneID: "pane", State: proto.StateWorking, UpdatedAt: now.Add(-61 * time.Minute)}}, sigStalled},
		{"stuck, no estimate", Todo{ID: "t", Supervision: &Supervision{}}, []proto.Session{working(21 * time.Minute)}, sigStalled},
		{"waits for review", Todo{ID: "t", Supervision: &Supervision{State: reviewPending}}, []proto.Session{waiting(time.Hour)}, sigReview},
		{"waits for the user", Todo{ID: "t", Supervision: &Supervision{State: reviewNeedsUser}}, []proto.Session{working(time.Hour)}, ""},
		{"done", Todo{ID: "t", Supervision: sup, DoneAt: &now}, []proto.Session{waiting(time.Hour)}, ""},
		{"not supervised", Todo{ID: "t"}, []proto.Session{waiting(time.Hour)}, ""},
		{"waits, transcript silent under 2h", Todo{ID: "t", Supervision: sup}, []proto.Session{background(119 * time.Minute)}, ""},
		{"waits, transcript silent past 2h", Todo{ID: "t", Supervision: sup}, []proto.Session{background(2 * time.Hour)}, sigStalled},
		{"waits, under 1.5 × expect", Todo{ID: "t", Supervision: long}, []proto.Session{background(4 * time.Hour)}, ""},
		{"waits, past 1.5 × expect", Todo{ID: "t", Supervision: long}, []proto.Session{background(270 * time.Minute)}, sigStalled},
		{"a leader conversation waits on its workers", Todo{ID: "t", Supervision: sup}, []proto.Session{leader}, ""},
	} {
		if got := kinds(watchSignals(c.todo, c.agents, now)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	a := watchSignals(Todo{ID: "t", Supervision: sup}, []proto.Session{waiting(4 * time.Minute)}, now)
	b := watchSignals(Todo{ID: "t", Supervision: sup}, []proto.Session{waiting(4 * time.Minute)}, now.Add(time.Minute))
	if a[0].Key != b[0].Key || a[0].Minutes != 4 || b[0].Minutes != 5 {
		t.Fatalf("the same wait: %+v / %+v", a[0], b[0])
	}
}

func TestWatchSignalsSettledAgents(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	todo := Todo{ID: "t", Supervision: &Supervision{Supervisor: "main"}}
	old := now.Add(-silentAfter(todo.Supervision.ExpectMinutes) - time.Minute)
	recent := now.Add(-time.Minute)
	agents := []proto.Session{
		{MachineID: "box", SessionID: "done", State: proto.StateIdle, Status: proto.StatusDone,
			StateSince: old, UpdatedAt: old, Work: &proto.WorkState{Phase: proto.WorkDone, TurnAt: old}},
		{MachineID: "box", SessionID: "idle", State: proto.StateIdle, Status: proto.StatusIdle,
			StateSince: old, UpdatedAt: old},
		{MachineID: "box", SessionID: "newer", State: proto.StateWorking, Status: proto.StatusWorking,
			StateSince: recent, UpdatedAt: recent},
	}
	for _, c := range agents {
		todo.Agents = append(todo.Agents, TodoAgent{MachineID: c.MachineID, SessionID: c.SessionID, LinkedAt: c.StateSince})
	}
	if got := watchSignals(todo, agents, now); len(got) != 0 {
		t.Errorf("while the newer agent works, want no signals, got %+v", got)
	}
	for _, tc := range []struct {
		name string
		work proto.WorkState
	}{
		{"blocked", proto.WorkState{Phase: proto.WorkBlocked, TurnAt: old}},
		{"missed wake", proto.WorkState{Phase: proto.WorkDone, TurnAt: old, WakeAt: old}},
		{"work interaction", proto.WorkState{Phase: proto.WorkDone, TurnAt: old, InteractionID: "question"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessions := slices.Clone(agents)
			sessions[0].Work = &tc.work
			if got := watchSignals(todo, sessions, now); len(got) != 1 || got[0].Kind != sigStalled || got[0].Session != sessions[0].SessionID {
				t.Fatalf("want one stalled signal for %s, got %+v", sessions[0].SessionID, got)
			}
		})
	}
	agents[2].State, agents[2].Status, agents[2].UpdatedAt = proto.StateUnread, proto.StatusDone, old
	if got := watchSignals(todo, agents, now); len(got) != 0 {
		t.Errorf("before the all-stopped interval, want no signals, got %+v", got)
	}
	if got := watchSignals(todo, agents, recent.Add(superviseAllStoppedAfter)); len(got) != 1 || got[0].Kind != sigAllStopped {
		t.Errorf("after the all-stopped interval, want one group signal, got %+v", got)
	}
}

func TestWatchSignalsIgnoresAliveBackgroundWork(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * time.Hour)
	fresh := now.Add(-2 * time.Minute)
	future := now.Add(10 * time.Minute)
	todo := Todo{ID: "t", Supervision: &Supervision{Supervisor: "main"}}
	base := proto.Session{
		MachineID: "box", SessionID: "s1", Status: proto.StatusDone, State: proto.StateWorking,
		BackgroundWorking: true, UpdatedAt: old,
	}
	for _, tc := range []struct {
		name      string
		edit      func(*proto.Session)
		wantStall bool
	}{
		{"running workflow", func(c *proto.Session) {
			c.Workflows = []proto.Workflow{{RunID: "wf_1", TaskID: "w1", Status: proto.WorkflowRunning, Running: true, Phase: "Verify", AgentsDone: 4, StartedAt: old, UpdatedAt: fresh}}
		}, false},
		{"running subagent", func(c *proto.Session) {
			c.Subagents = []proto.Subagent{{ID: "sub1", Running: true, StartedAt: old, UpdatedAt: fresh}}
		}, false},
		{"active background shell", func(c *proto.Session) {
			c.Status = proto.StatusWorking
			c.Background = []proto.BackgroundTask{{ID: "sh1", Kind: "shell", StartedAt: old}}
		}, false},
		{"unexpired monitor", func(c *proto.Session) {
			c.Background = []proto.BackgroundTask{{ID: "m1", Kind: "monitor", StartedAt: old, ExpiresAt: &future}}
		}, false},
		{"stalled workflow", func(c *proto.Session) {
			c.Status = proto.StatusWorking
			c.Workflows = []proto.Workflow{{RunID: "wf_dead", TaskID: "w2", Status: proto.WorkflowStalled, Running: false, StartedAt: old, UpdatedAt: old}}
		}, true},
		{"waiting background shell", func(c *proto.Session) {
			c.Status = proto.StatusWorking
			c.BackgroundWaiting = true
			c.Background = []proto.BackgroundTask{{ID: "sh2", Kind: "shell", StartedAt: old}}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := base
			tc.edit(&c)
			sigs := watchSignals(todo, []proto.Session{c}, now)
			gotStall := slices.ContainsFunc(sigs, func(g superviseSignal) bool { return g.Kind == sigStalled })
			failSupervisionIf(t, gotStall != tc.wantStall, "watchSignals = %+v, stalled=%v want %v", sigs, gotStall, tc.wantStall)
			label, _ := taskHealth(todo, []proto.Session{c}, now)
			failSupervisionIf(t, !tc.wantStall && strings.HasPrefix(label, "卡住"), "taskHealth flagged alive background work as stuck: %q", label)
		})
	}
}

func TestSupervisionRejectsStaleLedgerOnSameRun(t *testing.T) {
	ctx := t.Context()
	database := taskRecoveryDatabase(t)
	s, _, todo := newSupervisedServiceOn(t, database)
	peer, _ := restartedOn(t, database)
	requireSupervisionOK(t, peer.ensureTodosLoaded(ctx))
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	update := func(v *Supervision) bool {
		v.ExpectMinutes++
		return true
	}
	if _, _, err := peer.updateSupervision(ctx, todo.ID, update); !errors.Is(err, db.ErrTodoSupervisionChanged) {
		t.Fatalf("stale ledger update = %v", err)
	}
	if got, _, err := peer.updateSupervision(ctx, todo.ID, update); err != nil || got.State != reviewPending || got.ExpectMinutes != todo.Supervision.ExpectMinutes+1 {
		t.Fatalf("retry must keep the committed review round: %+v, %v", got, err)
	}
}

// The whole round: the agent is told the criteria; it stops asking which way to go and the main conversation hears
// it (one message, not pushed); it answers, stops with the work done: waits for review; rework sends the gaps back
// (round 1, 2); a third rework goes to the user; accepted closes the todo by review.
func TestSupervisedTaskRound(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	f.mu.Lock()
	prompt, _ := f.starts[0]["prompt"].(string)
	f.mu.Unlock()
	failSupervisionIf(t, !strings.Contains(prompt, "验收标准") || !strings.Contains(prompt, "- 浅色 / 深色截图贴进 PR"), "the agent was not told the criteria:\n%s", prompt)
	// It stops to ask: the judge says it waits for the user; the main conversation is told so.
	f.judge = `{"verdict":"needs_user","reason":"问用两种部署走法里的哪一种"}`
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "两种走法：A 先灰度，B 直接全量。你选一个？", 0)
	waitFor(t, "the message", func() bool { return len(f.notices()) == 1 })
	n := f.notices()[0]
	for _, want := range []string{"📋 督办", "Agent 停下了，但没做完（要用户决定：问用两种部署走法里的哪一种；用户还没收到", "task_review needs_user", "验收标准用 task_get 取原文",
		"A 先灰度，B 直接全量", "signal=idle"} {
		if !strings.Contains(n, want) {
			t.Errorf("message lacks %q:\n%s", want, n)
		}
	}
	failSupervisionIf(t, !s.supervising("conv1"), "its turn would be pushed")
	var held bool
	for _, v := range s.snapshotWithCards(ctx).Sessions {
		held = held || v.SessionID == "conv1" && v.Supervising
	}
	failSupervisionIf(t, !held, "the snapshot does not say the turn is held")
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	failSupervisionIf(t, s.supervising("conv1"), "still held after the user spoke")
	// The owner's turn and presence window have ended before the next review.
	s.relays.mu.Lock()
	delete(s.relays.ownerTurns, "conv1")
	delete(s.relays.st.Spoke, "conv1")
	s.relays.mu.Unlock()
	// The same stop is told once.
	s.taskTurnEnded(ctx, "box", "s1")
	time.Sleep(4 * shortSuperviseTimings.every)
	requireSupervisionEqual(t, len(f.notices()), 1, "%d messages")
	// The assistant decided; the agent works and is done: waits for review, told again.
	f.judge = `{"verdict":"done","reason":"PR 已合并"}`
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "按 A 做完了，PR https://github.com/o/r/pull/901 已合并", 0)
	waitFor(t, "the review message", func() bool { return len(f.notices()) == 2 })
	if n := f.notices()[1]; !strings.Contains(n, "待逐项复核，不代表完成（PR 已合并）") || !strings.Contains(n, "pull/901") {
		t.Fatalf("message:\n%s", n)
	}
	if now := todoNow(s, todo.ID); now.DoneAt != nil || now.Supervision.State != reviewPending {
		t.Fatalf("not waiting for review: %+v", now.Supervision)
	}
	review := func(verdict, note string, checks ...ReviewCheck) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": verdict, "note": note, "checks": checks})
		res, err := s.runTool(ctx, "server", "conv1", "task_review", raw)
		failSupervisionIf(t, err != nil, "%s: %v", verdict, err)
		return res
	}
	for round := 1; round <= maxReworkRounds; round++ {
		res := review("rework", "截图只有浅色，补深色", ReviewCheck{Criterion: "PR 合并到 master", Met: true, Evidence: "pull/901 merged"},
			ReviewCheck{Criterion: "浅色 / 深色截图贴进 PR", Met: false, Evidence: "只有浅色"})
		failSupervisionIf(t, !strings.Contains(res, "Rework round"), "round %d: %s", round, res)
		sent := sentToAgent(f)
		if len(sent) != round || !strings.Contains(sent[round-1], "第 "+string(rune('0'+round))+" 轮返工") ||
			!strings.Contains(sent[round-1], "❌ 浅色 / 深色截图贴进 PR：只有浅色") || !strings.Contains(sent[round-1], "补深色") {
			t.Fatalf("round %d sent: %q", round, sent)
		}
		if v := todoNow(s, todo.ID).Supervision; v.State != reviewRework || v.Round != round {
			t.Fatalf("round %d: %+v", round, v)
		}
		agentTurn(s, f, proto.StatusWorking, "", 0)
		if v := todoNow(s, todo.ID).Supervision; v.State != reviewRework {
			t.Fatalf("working on round %d: %+v", round, v)
		}
		agentTurn(s, f, proto.StatusDone, "补了深色截图", 0)
		waitFor(t, "the review again", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })
	}
	// A third rework goes to the owner, and only as a decision they can answer (#3804): without one it is refused.
	raw3, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "rework", "note": "还是不对"})
	if _, err := s.runTool(ctx, "server", "conv1", "task_review", raw3); err == nil || !strings.Contains(err.Error(), "sent back 2 times") {
		t.Fatalf("third rework with no decision: %v", err)
	}
	raw3, _ = json.Marshal(map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context", "todo_id": todo.ID, "verdict": "rework", "note": "还是不对", "why_owner": "priority",
		"reason": "两轮返工后截图还是不对，怎么办", "recommend": "再返工一轮", "cost_of_waiting": "PR 一直开着",
		"options": []map[string]string{{"label": "再返工一轮", "leads_to": "再等半小时"}, {"label": "不做了", "leads_to": "关掉任务"}}})
	if res, err := s.runTool(ctx, "server", "conv1", "task_review", raw3); err != nil || !strings.Contains(res, "waits for the user") {
		t.Fatalf("third rework: %s %v", res, err)
	}
	if v := todoNow(s, todo.ID).Supervision; v.State != reviewNeedsUser || v.Round != maxReworkRounds || len(sentToAgent(f)) != maxReworkRounds {
		t.Fatalf("after the third: %+v, sent %d", v, len(sentToAgent(f)))
	}
	requireSupervisionText(t, review("accepted", "用户看过截图，可以", completeReviewChecks(todoNow(s, todo.ID))...), "accepted and closed", true, "accepted: %s")
	done := todoNow(s, todo.ID)
	if done.DoneAt == nil || done.DoneBy != db.DoneByReview || done.DoneReason != "用户看过截图，可以" || done.Supervision.State != reviewAccepted ||
		len(done.Supervision.Reviews) != maxReworkRounds+2 {
		t.Fatalf("accepted: %+v %+v", done, done.Supervision)
	}
	if !strings.Contains(feedKinds(s, "conv1"), "review") {
		t.Fatalf("feed: %s", feedKinds(s, "conv1"))
	}
	// Done: rework is refused (a new task for what is left).
	raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "rework", "note": "x"})
	if _, err := s.runTool(ctx, "server", "conv1", "task_review", raw); err == nil {
		t.Fatal("rework on a done task")
	}
	// Another conversation does not review it.
	raw, _ = json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "accepted"})
	if _, err := s.runTool(ctx, "server", "conv2", "task_review", raw); err == nil {
		t.Fatal("reviewed from another conversation")
	}
}

// Several tasks' signals within the gather time are one message, what waits on a decision first; a message still
// queued behind the main conversation's turn takes the next ones in instead of being followed by another.
func TestDigestBatches(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	var ids []string
	for _, title := range []string{"甲", "乙"} {
		todo, err := s.createTodo(ctx, title, "做"+title, "conv1", "")
		requireSupervisionOK(t, err)
		s.superviseTodo(ctx, todo.ID, "conv1", []string{"PR 合并"}, 0)
		ids = append(ids, todo.ID)
	}
	requireSupervisionOK(t, supervisionChangeError(s.updateSupervision(ctx, ids[0], func(v *Supervision) bool { v.State = reviewPending; return true })))
	s.signal(superviseSignal{Todo: ids[0], Kind: sigReview, Key: "1", Detail: "做完了"})
	s.signal(superviseSignal{Todo: ids[1], Kind: sigFailed, Key: "x", Detail: "box 离线"})
	waitFor(t, "the message", func() bool { return len(f.notices()) == 1 })
	if n := f.notices()[0]; !strings.Contains(n, "有 2 个要你处理") || strings.Index(n, "任务「乙」") > strings.Index(n, "任务「甲」") {
		t.Fatalf("message:\n%s", n)
	}
	busy := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
	f.setSessions("server", busy)
	requireSupervisionOK(t, supervisionChangeError(s.updateSupervision(ctx, ids[0], func(v *Supervision) bool { v.State = ""; return true })))
	s.signal(superviseSignal{Todo: ids[0], Kind: sigStalled, Key: "a", Minutes: 25})
	waitFor(t, "the queued message", func() bool { return s.queuedFor("conv1") == 1 })
	s.signal(superviseSignal{Todo: ids[1], Kind: sigIdle, Key: "b", Detail: "没做完"})
	time.Sleep(3 * shortSuperviseTimings.every)
	requireSupervisionEqual(t, s.queuedFor("conv1"), 1, "%d queued")
	busy.Status = proto.StatusIdle
	f.setSessions("server", busy)
	s.drainRelays("server", []proto.Session{busy})
	waitFor(t, "the merged message", func() bool { return len(f.notices()) == 2 })
	if n := f.notices()[1]; !strings.Contains(n, "25 分钟没有进展") || !strings.Contains(n, "Agent 停下了，但没做完（没做完）") {
		t.Fatalf("merged:\n%s", n)
	}
}

func TestTaskHealth(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	done := now
	for _, c := range []struct {
		todo   Todo
		agents []proto.Session
		want   string
	}{
		{Todo{}, nil, ""},
		{Todo{Supervision: &Supervision{}}, []proto.Session{{State: proto.StateWorking, UpdatedAt: now}}, "正常"},
		{Todo{Supervision: &Supervision{}}, []proto.Session{{State: proto.StateWorking, UpdatedAt: now.Add(-25 * time.Minute)}}, "卡住 25 分钟"},
		{Todo{Supervision: &Supervision{}}, []proto.Session{{State: proto.StateNeedsYou, StateSince: now.Add(-5 * time.Minute)}}, "等回答 5 分钟"},
		{Todo{Supervision: &Supervision{State: reviewPending}}, nil, "已交付·待看"},
		{Todo{Supervision: &Supervision{State: reviewRework, Round: 2}}, []proto.Session{{State: proto.StateWorking, UpdatedAt: now}}, "返工第 2 轮"},
		{Todo{Supervision: &Supervision{State: reviewNeedsUser}}, nil, "等你处理"},
		{Todo{Supervision: &Supervision{State: reviewAccepted}, DoneAt: &done}, nil, "已验收"},
		{Todo{Supervision: &Supervision{State: reviewAccepted}}, nil, "正常"}, // reopened by the user
		{Todo{Supervision: &Supervision{Waits: &OwnerWait{At: now}}}, nil, "Agent 停下说要用户拍板：先判断是不是用户的事，别直接验收"},
	} {
		if got, _ := taskHealth(c.todo, c.agents, now); got != c.want {
			t.Errorf("%+v: %q, want %q", c.todo.Supervision, got, c.want)
		}
	}
}

// task_plan says what looks like work already going on, and plans it all the same.
func TestTaskPlanSaysDuplicates(t *testing.T) {
	s, f := newQuietService(t)
	f.setSessions("box", proto.Session{SessionID: "busy", MachineID: "box", Cwd: "/code/app", Title: "修登录崩溃的问题", State: proto.StateWorking,
		Status: proto.StatusWorking})
	res, err := s.toolTaskPlan(context.Background(), "conv1", planArgs(true))
	requireSupervisionOK(t, err)
	failSupervisionIf(t, !strings.Contains(res, "Possible duplicates") || !strings.Contains(res, "「修登录崩溃」可能和这些重复"), "result: %s", res)
	waitFor(t, "the task", func() bool { return todoCount(s) == 1 })
}

func TestTaskPlanSuggestsIdleAgentAfterPreviousTodoClosed(t *testing.T) {
	ctx := context.Background()
	agent := proto.Session{MachineID: "box", SessionID: "idle-session-full-id", Cwd: "/code/app",
		Status: proto.StatusIdle, State: proto.StateIdle}
	s, f := leadTakeEnv(t, agent)
	if _, err := runJSON(t, s, "lead0001", "agent_send", map[string]any{
		"machine": "box", "session_id": agent.SessionID, "text": "Inspect yesterday's logs",
		"task": map[string]any{"title": "Inspect logs"},
	}); err != nil {
		t.Fatal(err)
	}
	previous := onlyTodo(s)
	requireSupervisionOK(t, supervisionEditError(runJSON(t, s, "lead0001", "task_review", map[string]any{"todo_id": previous.ID, "verdict": "accepted"})))
	failSupervisionIf(t, todoNow(s, previous.ID).DoneAt == nil, "prior to-do is still open")
	f.setSessions("box", agent,
		proto.Session{SessionID: "busy-session", Cwd: agent.Cwd, Status: proto.StatusWorking, State: proto.StateWorking},
		proto.Session{SessionID: "assigned-session", Cwd: agent.Cwd, Status: proto.StatusIdle},
		proto.Session{SessionID: "waiting-session", Cwd: agent.Cwd, Status: proto.StatusIdle, PendingInteractions: 1},
		proto.Session{SessionID: "readonly-session", Cwd: agent.Cwd, Status: proto.StatusIdle, SourceKind: "external"},
		proto.Session{SessionID: "other-checkout", Cwd: "/code/app-feature", Worktree: "/code/app-feature", Status: proto.StatusIdle},
		proto.Session{SessionID: "same-worktree", Cwd: "/code/app/test", Worktree: "/code/app", Status: proto.StatusIdle})
	onBoxTask(t, s, "assigned-session", "conv1", false)
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "other-machine", MachineID: "server", Cwd: agent.Cwd, Status: proto.StatusIdle})
	// Direction leads can start writable plans directly. Main exercises the approval receipt.
	for _, tc := range []struct {
		caller   string
		readonly bool
		receipt  string
	}{
		{"conv1", false, "nothing has started"},
		{"lead0001", true, "Queued 1 task"},
	} {
		res, err := s.toolTaskPlan(ctx, tc.caller, planArgs(tc.readonly))
		requireSupervisionOK(t, err)
		for _, want := range []string{`agent_send`, `machine="box" session_id="idle-session-full-id"`, `machine="box" session_id="same-worktree"`} {
			if !strings.Contains(res, want) {
				t.Errorf("missing %q in receipt %q", want, res)
			}
		}
		for _, id := range []string{"busy-session", "assigned-session", "waiting-session", "readonly-session", "other-checkout", "other-machine"} {
			if strings.Contains(res, id) {
				t.Errorf("unexpected %q in receipt %q", id, res)
			}
		}
		if !strings.Contains(res, tc.receipt) {
			t.Errorf("expected receipt %q, got %q", tc.receipt, res)
		}
	}
}

// When the main conversation changes, the new main conversation can review older supervised tasks (#4262).
func TestSupervisedTaskNewMainConversationCanReview(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	f.known["conv2"] = true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv3", MachineID: "server", Assistant: true, Status: proto.StatusIdle})

	// Make the agent finish its work and wait for review.
	f.judge = `{"verdict":"done","reason":"PR 已合并"}`
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "修好了，提了 PR", 0)
	waitFor(t, "the review state", func() bool { return todoNow(s, todo.ID).Supervision.State == reviewPending })

	// Switch main conversation to conv2.
	setSettings(t, s, func(v *Settings) { v.Main = "conv2" })

	// conv3 is neither origin, nor supervisor, nor main -> refused.
	raw, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": "accepted", "note": "验收通过", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	if _, err := s.runTool(ctx, "server", "conv3", "task_review", raw); err == nil {
		t.Fatal("conv3 should not be allowed to review")
	}

	// conv2 is the new main conversation -> succeeds!
	res, err := s.runTool(ctx, "server", "conv2", "task_review", raw)
	failSupervisionIf(t, err != nil, "conv2 review failed: %v", err)
	failSupervisionIf(t, !strings.Contains(res, "accepted and closed"), "unexpected review result: %s", res)
	done := todoNow(s, todo.ID)
	failSupervisionIf(t, done.DoneAt == nil || done.Supervision.State != reviewAccepted || done.Supervision.Supervisor != "conv2", "unexpected done todo: %+v, supervision: %+v", done, done.Supervision)
}

func TestSnapshotReportTimeIsStable(t *testing.T) {
	loc := time.FixedZone("test", 9*60*60)
	at := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	row := func(now, reportedAt time.Time) string {
		t.Helper()
		task := prompts.SnapshotTask{ID: "todo_1", Title: "Publish notes", State: "done"}
		reported(&task, &TaskProgress{Kind: "done", Text: "Notes published", At: reportedAt}, proto.Session{}, now.Location())
		snapshot := prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "test", Tasks: []prompts.SnapshotTask{task}})
		for line := range strings.SplitSeq(snapshot, "\n") {
			if strings.Contains(line, "todo_1") {
				return line
			}
		}
		t.Fatal("snapshot has no task row")
		return ""
	}
	first := row(at.Add(50*time.Second).In(loc), at)
	next := row(at.Add(70*time.Second).In(loc), at)
	if first != next {
		t.Errorf("the same report changed across a minute:\n%s\n%s", first, next)
	}
	if !strings.Contains(first, "2026-11-05 19:00:00") {
		t.Errorf("task row lacks the report's time in the owner's zone: %s", first)
	}
	if later := row(at.Add(2*time.Minute).In(loc), at.Add(time.Minute)); first == later {
		t.Errorf("the next report must change the row even with identical words: %s", later)
	}
}

func TestStalledTimeExcludesParkedIntervals(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	firstPark := now.Add(-10 * time.Hour)
	secondPark := now.Add(-5 * time.Hour)
	_, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool {
		v.State, v.ExpectMinutes = reviewParked, 0
		v.Reviews = []TaskReview{
			{At: firstPark, Verdict: reviewParked, ParkEndedAt: secondPark.Add(-3 * time.Minute)},
			{At: secondPark, Verdict: reviewParked},
		}
		return true
	})
	requireSupervisionOK(t, err)
	task, _ = s.todoNow(task.ID)
	s.supervisedWorking(ctx, task)
	task, _ = s.todoNow(task.ID)
	v := task.Supervision
	resumed := v.Reviews[1].ParkEndedAt
	failSupervisionIf(t, resumed.IsZero() || v.parking() != nil, "did not track the end of the park: %+v", v)
	// A later ledger edit must not move the recorded resume time.
	v.UpdatedAt = resumed.Add(time.Hour)
	c := proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateWorking, UpdatedAt: firstPark.Add(-2 * time.Minute)}
	if got := watchSignals(task, []proto.Session{c}, resumed.Add(5*time.Minute)); len(got) != 0 {
		t.Fatalf("stalled after ten active minutes: %+v", got)
	}
	if got := watchSignals(task, []proto.Session{c}, resumed.Add(17*time.Minute)); len(got) != 1 || got[0].Kind != sigStalled || got[0].Minutes != 22 {
		t.Fatalf("want 22 active minutes, got %+v", got)
	}
}

func TestStopSuperviseTimersDrainsInFlightRetryAndPreventsRearm(t *testing.T) {
	t.Run("in_flight_retry_finishes_and_cannot_rearm", func(t *testing.T) {
		var finished bool
		st := &blockingRelayStore{
			memStore: &memStore{},
			started:  make(chan struct{}),
			release:  make(chan struct{}),
			onDone:   func() { finished = true },
		}
		s := newServiceOn(t, newFakeHub(), st)
		s.superviseTimes = shortSuperviseTimings
		s.relays.mu.Lock()
		s.relays.loaded = false
		s.relays.mu.Unlock()
		st.mu.Lock()
		st.block = true
		st.mu.Unlock()

		b := &s.supervise
		b.mu.Lock()
		b.init()
		s.retryDigestLocked(time.Nanosecond)
		b.mu.Unlock()

		select {
		case <-st.started:
		case <-time.After(5 * time.Second):
			t.Fatal("retry digest timer did not start")
		}

		drained := make(chan struct{})
		go func() {
			defer close(drained)
			s.stopSuperviseTimers()
		}()
		waitFor(t, "stopSuperviseTimers to mark stopped", func() bool {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.stopped
		})
		select {
		case <-drained:
			t.Fatal("stopSuperviseTimers returned while retry digest callback was still in flight")
		default:
		}

		close(st.release)
		select {
		case <-drained:
		case <-time.After(5 * time.Second):
			t.Fatal("stopSuperviseTimers did not finish after callback was released")
		}
		failSupervisionIf(t, !finished, "callback did not complete before stopSuperviseTimers returned")
		b.mu.Lock()
		timer := b.timer
		b.mu.Unlock()
		failSupervisionIf(t, timer != nil, "in-flight retry callback re-armed supervise timer after stop")
	})

	t.Run("late_timer_callback_noops_after_stop", func(t *testing.T) {
		called := false
		st := &blockingRelayStore{
			memStore: &memStore{},
			block:    true,
			started:  make(chan struct{}),
			release:  make(chan struct{}),
			onDone:   func() { called = true },
		}
		close(st.release)
		s := newServiceOn(t, newFakeHub(), st)
		s.relays.mu.Lock()
		s.relays.loaded = false
		s.relays.mu.Unlock()
		s.stopSuperviseTimers()
		s.runDigestTimer()
		failSupervisionIf(t, called, "late digest timer callback ran after stopSuperviseTimers")
	})

	t.Run("stop_quiet_timers_blocks_late_callback_and_rearm", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopQuietTimers()
		s.quietNotify(context.Background(), Todo{ID: "t1", Title: "甲", Origin: "conv1", Quiet: true}, "box", "done", "", "修好了", nil)
		s.runQuietNoticeTimer("t1")
		s.quiet.mu.Lock()
		nTimers := len(s.quiet.timers)
		s.quiet.mu.Unlock()
		if nTimers != 0 || len(f.notices()) != 0 {
			t.Fatalf("stopped quiet book armed %d timer(s) and sent %d notice(s)", nTimers, len(f.notices()))
		}
	})
}

func TestSupervisionTriageSettingsRequiresOwnerApproval(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := newTestService(t, newFakeHub().withMachine())
	call := func(args string) proto.ToolResult {
		return s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "c1"})
	}
	read := func(want string) {
		t.Helper()
		got := call(`{"action":"get","key":"assistant.supervision_triage"}`)
		failSupervisionIf(t, got.IsError || len(got.Content) == 0 || got.Content[0].Text != want, "get supervision triage = %+v, want %s", got, want)
	}
	read("false")
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- call(`{"action":"set","key":"assistant.supervision_triage","value":true}`)
	}()
	card, ok := awaitCard(s)
	failSupervisionIf(t, !ok || card.ToolName != "persona_settings", "owner approval card = %+v", card)
	read("false")
	allow := true
	raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
	requireSupervisionOK(t, supervisionEditError(s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: raw})))
	select {
	case got := <-done:
		failSupervisionIf(t, got.IsError, "approved setting change = %+v", got)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	read("true")
	failSupervisionIf(t, !s.view(ctx, false).SupervisionTriage, "approved change did not reach the Assistant settings view")
}

func TestRoutineSupervisionFiltersBeforeDelivery(t *testing.T) {
	for _, state := range []string{reviewUserCheck, reviewParked, reviewNeedsUser, "recent owner input", "expired owner input"} {
		t.Run(state, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			stopSupervisionTimers(s)
			now := time.Now()
			switch state {
			case "recent owner input", "expired owner input":
				age := time.Second
				if state == "expired owner input" {
					age = ownerPresentFor + time.Second
				}
				a := todo.Agents[0]
				s.noteOwnerInstruction(t.Context(), SessionRef{MachineID: a.MachineID, SessionID: a.SessionID},
					"I am working through the findings here.", assistantwire.OwnerInputApp, "direct-message", now.Add(-age))
			default:
				todo.Supervision.State = state
				putTodo(s, todo)
			}
			for _, kind := range []string{sigStalled, sigInterrupted, sigFailed} {
				s.signal(superviseSignal{Todo: todo.ID, Kind: kind, Key: kind, At: now.Add(-time.Minute), Detail: "synthetic task signal"})
			}
			s.sendDigest(t.Context())
			got := strings.Join(f.sentTexts("conv1"), "\n")
			failSupervisionIf(t, !strings.Contains(got, "signal="+sigFailed), "launch failure did not reach the supervisor: %q", got)
			for _, kind := range []string{sigStalled, sigInterrupted} {
				if gotSignal, want := strings.Contains(got, "signal="+kind), state == "expired owner input"; gotSignal != want {
					t.Errorf("%s delivered = %v, want %v: %q", kind, gotSignal, want, got)
				}
			}
		})
	}
}

func TestRoutineSupervisionSignalRules(t *testing.T) {
	now := time.Now()
	todo := Todo{ID: "todo_example", Supervision: &Supervision{State: reviewUserCheck}}
	for _, kind := range []string{sigOrphaned, sigEstimateDue, sigOverdue, sigStalled, sigNoProgress, sigIdle, sigInterrupted} {
		if !defaultRelayTimings().routineSupervisionSuppressed(todo, superviseSignal{Kind: kind}, now) {
			t.Errorf("%s can wake a task waiting for acceptance", kind)
		}
	}
	for _, g := range []superviseSignal{
		{Kind: sigReview}, {Kind: sigReport}, {Kind: sigAsk}, {Kind: sigNeedsYou}, {Kind: sigDecide},
		{Kind: sigFailed}, {Kind: sigEscalated}, {Kind: sigOwnerCannot}, {Kind: sigPRConflict},
		{Kind: sigNeedsUserExternalInfo}, {Kind: sigIdle, Handoff: true}, {Kind: sigPREvent, Report: prEventKindConflict},
	} {
		if defaultRelayTimings().routineSupervisionSuppressed(todo, g, now) || supervisionTriageEligible(g) {
			t.Errorf("%+v must take the direct path", g)
		}
	}
	if supervisionTriageEligible(superviseSignal{Kind: sigUnjudged}) || supervisionTriageEligible(superviseSignal{Kind: sigUnjudged, JudgeDown: true}) {
		t.Errorf("unjudged stops must bypass triage even when the judge is down")
	}
}

func TestSupervisionTriageDeliversWakeAndListsDeferral(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, todoTestDB(t))
	stopSupervisionTimers(s)
	ctx := t.Context()
	var calls atomic.Int32
	model := httptest.NewServer(noCatalog(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []struct{ Content string } }
		var items supervision.TriageBatch
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 1 {
			t.Errorf("invalid model request: %+v, %v", req, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal([]byte(req.Messages[0].Content), &items); err != nil {
			t.Errorf("invalid model input: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		calls.Add(1)
		if len(items) != 2 {
			t.Errorf("expected only the stalled and idle signals, got %+v", items)
		}
		var verdicts []map[string]any
		for _, item := range items {
			if item.Signal == sigStalled {
				verdicts = append(verdicts, map[string]any{"number": item.Number, "decision": supervisionWake, "reason": "A live build needs intervention."})
			} else if item.Signal == sigIdle {
				verdicts = append(verdicts, map[string]any{"number": item.Number, "decision": supervisionDefer, "reason": "Can wait until the next briefing."})
			} else {
				t.Errorf("direct signal sent to the sorting model: %+v", item)
			}
		}
		reply, _ := json.Marshal(map[string]any{"verdicts": verdicts})
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": string(reply)}}})
	}))
	t.Cleanup(model.Close)
	f.mu.Lock()
	f.hello.Models.AI, f.hello.Locale = ai.Config{BaseURL: model.URL, APIKey: "test-key", Model: "sorting-model"}, "en"
	f.mu.Unlock()
	if get := getAssistantView(t, s); get["supervision_triage"] != false {
		t.Fatalf("fresh setting: %v", get["supervision_triage"])
	}
	if code, view := putAssistant(t, s, `{"supervision_triage":true}`); code != http.StatusOK || view["supervision_triage"] != true {
		t.Fatalf("enable triage: %d, %v", code, view["supervision_triage"])
	}
	now := time.Now()
	wake := superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "build", At: now.Add(-time.Minute), Detail: "Build is stuck"}
	deferSignal := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "idle", At: now.Add(-time.Minute), Detail: "Routine pause"}
	down := superviseSignal{Todo: todo.ID, Kind: sigUnjudged, JudgeDown: true, Key: "down", At: now.Add(-time.Minute), Detail: "Judge unavailable"}
	failed := superviseSignal{Todo: todo.ID, Kind: sigFailed, Key: "launch", At: now.Add(-time.Minute), Detail: "Start failed"}
	for _, g := range []superviseSignal{wake, deferSignal, down, failed} {
		s.signal(g)
	}
	s.sendDigest(ctx)
	got := strings.Join(f.sentTexts("conv1"), "\n")
	if !strings.Contains(got, "signal="+sigStalled) || !strings.Contains(got, "signal="+sigFailed) ||
		!strings.Contains(got, "signal="+sigUnjudged) || strings.Contains(got, "signal="+sigIdle) {
		t.Fatalf("supervision delivery: %q", got)
	}
	s.signal(superviseSignal{Todo: todo.ID, Kind: sigUnjudged, Key: "unsure-stop", At: now, Detail: "Judge unsure on read-only stop"})
	s.sendDigest(ctx)
	requireSupervisionText(t, strings.Join(f.sentTexts("conv1"), "\n"), "Judge unsure on read-only stop", true, "stopped-turn sigUnjudged (JudgeDown=false) was swallowed by triage: %q")
	failSupervisionIf(t, calls.Load() != 1, "expected one sorting request, got %d", calls.Load())
	failSupervisionIf(t, !s.noteOwnerWait(ctx, todo, time.Now(), "Please confirm the release scope."), "could not record the new owner decision")
	s.sendDigest(ctx)
	requireSupervisionText(t, strings.Join(f.sentTexts("conv1"), "\n"), "Please confirm the release scope.", true, "a new owner decision did not reach the supervisor: %q")
	failSupervisionIf(t, calls.Load() != 1, "the owner decision was submitted to the sorting model")
	if verdicts, err := s.store().(supervisionDecisionStore).SupervisionTriage(ctx, []string{supervisionTriageID(wake), supervisionTriageID(deferSignal)}); err != nil || verdicts[supervisionTriageID(wake)] != "wake" || verdicts[supervisionTriageID(deferSignal)] != "defer" {
		t.Fatalf("durable verdicts: %v, %v", verdicts, err)
	}
	needsBriefingModule(t)
	brief, _ := s.briefingRunner(t.Context())
	for _, kind := range []string{"morning", "evening"} {
		facts := brief.FactsAt(ctx, time.Now().Add(time.Second), kind)
		if rows := brief.Body(facts, kind).DeferredSupervision; len(rows) != 1 || rows[0].TodoID.String() != todo.ID || rows[0].Reason != "Can wait until the next briefing." {
			t.Fatalf("%s briefing rows: %+v", kind, rows)
		}
		if text := brief.ModelText(facts); !strings.Contains(text, "Can wait until the next briefing.") {
			t.Fatalf("%s model facts omitted the saved decision: %s", kind, text)
		}
	}
	if code, view := putAssistant(t, s, `{"supervision_triage":false}`); code != http.StatusOK || view["supervision_triage"] != false {
		t.Fatalf("disable triage: %d, %v", code, view["supervision_triage"])
	}
}

func TestGoldenSupervisionTriageLanguages(t *testing.T) {
	for _, l := range []string{"en", "zh-Hans", "ja"} {
		golden(t, "supervision_triage."+l, prompts.RenderSupervisionTriage(answerLanguage(l)))
	}
}

var silentOwnerResultFinish = json.RawMessage(`{"visibility":"silent","summary":"Checked the samples."}`)

func ownerDeliveryFinish(at time.Time, visibility string) []proto.Item {
	return []proto.Item{
		{ID: "call", Seq: 2, TS: at, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp__persona__supervision_finish"},
		{ID: "receipt", Seq: 3, TS: at, Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"` + visibility + `"}`},
	}
}

func assertOwnerResultClosed(t *testing.T, s *Service, id string, phase assistantwire.TodoPhase) {
	t.Helper()
	cur := todoNow(s, id)
	review := triageLatestReview(cur.Supervision)
	failSupervisionIf(t, cur.DoneAt == nil || cur.DoneBy != db.DoneByReview || review == nil || review.Verdict != reviewAccepted || review.UserCheck, "expected supervisor acceptance without Pass: done=%v, review=%+v", cur.DoneAt, review)
	if a, ok := s.todoAsks(t.Context())[id]; ok {
		t.Fatalf("a finished investigation is still in Needs you: %+v", a)
	}
	projection, err := s.todoViewsOf(t.Context(), map[string]bool{id: true}, time.Now())
	view := projection.byID()[id]
	if needsYou := projection.counts().NeedsYou; err != nil || view.Phase != phase || needsYou != 0 {
		t.Fatalf("expected a finished investigation in phase %s and no attention count: view=%+v, count=%d, err=%v", phase, view, needsYou, err)
	}
}

func assertOwnerResultRefused(t *testing.T, s *Service, id string, err error) {
	t.Helper()
	if !errors.Is(err, errOwnerResultNeedsReview) && (err == nil || !strings.Contains(err.Error(), "new round of work")) { // #32112 stale-round earlier refusal
		t.Fatalf("expected owner-result or stale-round refusal, got %v", err)
	}
	if cur := todoNow(s, id); cur.DoneAt != nil || len(cur.Supervision.Reviews) != 0 {
		t.Fatalf("refusal wrote a review or closed the task: %+v", cur.Supervision)
	}
}

func TestOwnerResultRequiresCurrentVisibleReply(t *testing.T) {
	for _, name := range []string{"visible", "promoted", "stale", "same time", "new Agent turn", "Agent resumed", "silent", "empty promoted",
		"narration", "other conversation", "missing reply ID", "unbound legacy reply", "queued wake", "late duration"} {
		t.Run(name, func(t *testing.T) {
			s, f, todo, at := ownerDeliveryTask(t, nil)
			after := at.Add(time.Nanosecond)
			turn, _ := s.turnOf(t.Context(), todo.ID)
			input := ownerDeliveryInput(after, true)
			input.Source.ConversationID = todo.Origin
			input.Source.TaskResultTurnID = proto.TaskResultTurnID(receiptID(todo.ID, turn))
			items := ownerDeliveryReply(input, after)
			switch name {
			case "promoted", "silent", "empty promoted":
				visibility := "user"
				if name == "silent" {
					visibility = "silent"
				}
				items = ownerDeliveryReply(input, after, ownerDeliveryFinish(at, visibility)...)
				if name == "empty promoted" {
					items[3].Text = "  "
				}
			case "stale":
				items = ownerDeliveryReply(input, at.Add(-time.Second))
			case "same time":
				items = ownerDeliveryReply(input, at)
			case "new Agent turn":
				latest := ownerDeliveryAgentTurn(t, s, f, todo.ID)
				failSupervisionIf(t, !latest.After(after), "the second Agent turn must end after the visible reply")
				// A delayed wake can land after the next worker turn, while still naming the previous one.
				input.TS = latest.Add(time.Second)
				items = ownerDeliveryReply(input, input.TS)
			case "Agent resumed":
				// The start arrived before the new runtime row. Its prior, stopped row still looks current.
				s.taskWorking(t.Context(), "box", "s1", startRow{})
			case "narration":
				items[1].Narration = true
			case "other conversation":
				input.Source.ConversationID = "other"
			case "missing reply ID":
				items[1].ID = ""
			case "unbound legacy reply":
				input.Source.TaskResultTurnID = ""
			case "queued wake":
				items[0].Queued = true
			case "late duration":
				items[2].TurnDuration = &proto.TurnDuration{UserItemID: "previous-input"}
			}
			ownerDeliveryHistory(f, todo.Origin, items...)
			_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted}))
			if name == "visible" || name == "promoted" {
				failSupervisionIf(t, err != nil, "visible reply should settle the task: %v", err)
				assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
			} else {
				assertOwnerResultRefused(t, s, todo.ID, err)
			}
		})
	}
}

func TestOwnerResultDoesNotCrossInvestigationsInOneConversation(t *testing.T) {
	s, f, first, _ := ownerDeliveryTask(t, nil)
	second := startOwnerDeliveryTask(t, s, PlanTask{Title: "Check data format", Prompt: "Identify the input file format.", Cwd: "/code/data"})
	afterBoth := ownerDeliveryAgentTurn(t, s, f, second.ID).Add(time.Nanosecond)
	ctx := t.Context()
	var turn taskTurn
	waitFor(t, "review wake for the first investigation", func() bool {
		turn, _ = s.turnOf(ctx, first.ID)
		return turn.Signal != nil && turn.Signal.Kind == sigReview
	})
	g := superviseSignal{Todo: first.ID, Kind: sigReview, Key: turn.Signal.Key, Recipient: turn.Signal.Recipient}
	msg := relayMsg{Tool: superviseTool, Text: "Review the sample comparison.", Signals: encodeDigestSignals([]superviseSignal{g}), At: afterBoth}
	if _, _, err := s.sendRelay(ctx, "server", first.Origin, msg); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	wakes := slices.Clone(f.sentItems[first.Origin])
	f.mu.Unlock()
	failSupervisionIf(t, len(wakes) != 1, "expected one wake in the original conversation, got %d", len(wakes))
	wake := wakes[0]
	if source := prompts.ItemSource(wake); source == nil || source.ConversationID != first.Origin ||
		source.TaskResultTurnID != proto.TaskResultTurnID(receiptID(first.ID, turn)) {
		t.Fatalf("missing task result correlation on the persisted wake: %+v", source)
	}
	ownerDeliveryHistory(f, first.Origin, ownerDeliveryReply(wake, wake.TS.Add(time.Nanosecond))...)

	_, err := s.runTool(ctx, "server", second.Origin, "task_review", reviewRaw(t, second.ID, map[string]any{"verdict": reviewAccepted}))
	assertOwnerResultRefused(t, s, second.ID, err)
	if _, err := s.runTool(ctx, "server", first.Origin, "task_review", reviewRaw(t, first.ID, map[string]any{"verdict": reviewAccepted})); err != nil {
		t.Fatalf("the reply should settle the task named by the wake: %v", err)
	}
	assertOwnerResultClosed(t, s, first.ID, assistantwire.TodoPhaseDone)
}

func TestOwnerResultIgnoresStaleOrdinaryReply(t *testing.T) {
	s, f, todo, at := ownerDeliveryTask(t, nil)
	input := ownerDeliveryInput(at.Add(-2*time.Second), false)
	input.Text = "What is the capital of Portugal?"
	items := ownerDeliveryReply(input, at.Add(-time.Second))
	items[1].Text = "Lisbon."
	ownerDeliveryHistory(f, todo.Origin, items...)

	s.reports.mu.Lock()
	if s.reports.pending == nil {
		s.reports.pending = make(map[string]*reportItem)
	}
	s.reports.pending[todo.ID] = &reportItem{todo: todo.ID, state: reportDone}
	s.reports.mu.Unlock()
	_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted}))
	assertOwnerResultRefused(t, s, todo.ID, err)
	s.reports.mu.Lock()
	_, pending := s.reports.pending[todo.ID]
	s.reports.mu.Unlock()
	failSupervisionIf(t, !pending, "the stale reply withdrew the pending report")
}

func TestOwnerResultDeliveryDuringSupervision(t *testing.T) {
	for _, name := range []string{"visible delivery", "empty", "already silent", "group Inbox", "group with visible reply", "other supervisor"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s, f, todo, at := ownerDeliveryTask(t, nil)
			self := todo.Origin
			if name == "other supervisor" {
				self = "background"
				setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor = self })
				requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, self, nil, 0))
				failSupervisionIf(t, !s.backgroundSupervises(ctx, self, todoNow(s, todo.ID)), "the background reviewer lacks review authority")
			}
			if name == "group Inbox" || name == "group with visible reply" {
				id := "connector:example"
				requireSupervisionOK(t, s.inboxReady(ctx))
				s.inbox.Hold()
				s.inbox.look().Items()[id] = &record.InboxItem{ID: id, Kind: KindMention}
				s.inbox.Release()
				requireSupervisionOK(t, supervisionEditError(s.editTodo(ctx, todo.ID, db.TodoEdit{InboxItem: &id})))
			}
			requireSupervisionOK(t, s.holdPushes(ctx, self))
			input := ownerDeliveryInput(at.Add(time.Nanosecond), true)
			items := []proto.Item{input}
			if name == "already silent" {
				requireSupervisionOK(t, supervisionEditError(s.toolSupervisionFinish(ctx, self, silentOwnerResultFinish)))
				items = append(items, ownerDeliveryFinish(input.TS, "silent")...)
			}
			if name == "group with visible reply" {
				items = ownerDeliveryReply(input, input.TS.Add(time.Nanosecond))
			}
			ownerDeliveryHistory(f, self, items...)
			fields := map[string]any{"verdict": reviewAccepted, "note": investigationAnswer}
			if name == "empty" {
				fields["note"] = "  "
				fields["delivery_ack"] = "notify_only"
			}
			_, err := s.runTool(ctx, "server", self, "task_review", reviewRaw(t, todo.ID, fields))
			if name != "visible delivery" {
				assertOwnerResultRefused(t, s, todo.ID, err)
				return
			}
			requireSupervisionOK(t, err)
			assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
			assertOwnerResultNotice(t, s, todo, at)
			res, err := s.toolSupervisionFinish(ctx, self, silentOwnerResultFinish)
			failSupervisionIf(t, !keptVisible(res, err), "a promoted turn accepted a silent finish: %q, %v", res, err)
		})
	}
}

func assertOwnerResultNotice(t *testing.T, s *Service, todo Todo, after time.Time) (notice FeedItem) {
	t.Helper()
	items, err := s.feedItems(t.Context(), todo.Origin, time.Time{})
	requireSupervisionOK(t, err)
	count := 0
	for _, item := range items {
		if item.Kind == feedNotice && item.Ref == todo.ID && item.At.After(after) && strings.Contains(string(item.Body), investigationAnswer) {
			count, notice = count+1, item
		}
	}
	failSupervisionIf(t, count != 1, "expected one visible result notice in %s, got %d", todo.Origin, count)
	return notice
}

func TestOwnerResultVisibleReplyKeepsExplicitHumanGates(t *testing.T) {
	for _, verdict := range []string{reviewUserCheck, reviewNeedsUser} {
		t.Run(verdict, func(t *testing.T) {
			ctx := t.Context()
			s, f, todo, at := ownerDeliveryTask(t, nil)
			ownerDeliveryHistory(f, todo.Origin, ownerDeliveryReply(ownerDeliveryInput(at, false), at.Add(time.Nanosecond))...)
			fields := map[string]any{"verdict": reviewAccepted, "user_check": true, "note": investigationAnswer}
			if verdict == reviewNeedsUser {
				fields = map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
					"verdict": reviewNeedsUser, "why_owner": "priority", "reason": "Do you want a second comparison?", "recommend": "Keep the result",
					"options":         []DecisionOption{{Label: "Keep the result", LeadsTo: "Finish the comparison"}, {Label: "Compare again", LeadsTo: "Check the next sample"}},
					"cost_of_waiting": "The comparison stays open.",
				}
			}
			requireSupervisionOK(t, supervisionEditError(s.runTool(ctx, "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, fields))))
			if _, ok := s.todoAsks(ctx)[todo.ID]; !ok {
				t.Fatal("the explicit human gate is missing from Needs you")
			}
			_, err := s.runTool(ctx, "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted}))
			failSupervisionIf(t, !errors.Is(err, errOwnerResultNeedsReview), "the visible reply should not supersede an explicit human gate: %v", err)
			if cur := todoNow(s, todo.ID); cur.DoneAt != nil || cur.Supervision.State != verdict || len(cur.Supervision.Reviews) != 1 {
				t.Fatalf("the explicit human gate changed: done=%v, review=%+v", cur.DoneAt, cur.Supervision)
			}
		})
	}
}

func TestOwnerResultDeliveryPersistsWithReview(t *testing.T) {
	database := todoTestDB(t)
	s, f, todo, at := ownerDeliveryTask(t, database)
	requireSupervisionOK(t, s.holdPushes(t.Context(), todo.Origin))
	ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
	turn := feedwindow.WithTurnAnchor(t.Context(), todo.Origin, "input", "input")
	_, err := s.runTool(turn, "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{"verdict": reviewAccepted, "reason": investigationAnswer}))
	requireSupervisionOK(t, err)
	// The V2 projection files the unseen delivery under Just finished (phase done) with no Pass or attention count (#21481).
	assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
	if projection, err := s.todoViewsOf(t.Context(), map[string]bool{todo.ID: true}, time.Now()); err != nil {
		t.Fatal(err)
	} else if view := projection.byID()[todo.ID]; view.Section != assistantwire.TodoListSectionJustFinished || view.Reason != assistantwire.TodoReasonClosedUnseen || view.Seen {
		t.Fatalf("expected unseen delivery in just_finished/closed_unseen: view=%+v", view)
	}
	assertOwnerResultNotice(t, s, todo, at)
	if row, err := database.GetTodo(t.Context(), todo.ID); err != nil || row.DoneAt == nil || row.DoneBy != db.DoneByReview {
		t.Fatalf("review closure was not persisted: %+v, %v", row, err)
	}
	// A new manager reads the result and the promotion from storage, before the model writes any final reply.
	restarted, _ := newQuietServiceTimed(t, database, heldSuperviseTimings())
	notice := assertOwnerResultNotice(t, restarted, todo, at)
	failSupervisionIf(t, notice.TurnID != "input" || notice.AfterItemID != "input", "the notice names turn %q after %q, want the turn that accepted the work", notice.TurnID, notice.AfterItemID)
	restarted.supervise.mu.Lock()
	err = restarted.loadSupervisionHoldsLocked(t.Context())
	held := restarted.supervise.holds[todo.Origin]
	restarted.supervise.mu.Unlock()
	failSupervisionIf(t, err != nil || !held.active(time.Now()) || !held.Visible, "expected the active promotion from storage: %+v, %v", held, err)
	res, err := restarted.toolSupervisionFinish(t.Context(), todo.Origin, silentOwnerResultFinish)
	failSupervisionIf(t, !keptVisible(res, err), "the persisted promotion was lost across a manager restart: %q, %v", res, err)
}

func TestOwnerResultDeliveryRollsBackWhenAgentResumes(t *testing.T) {
	st := &reviewActivityStore{DB: todoTestDB(t)}
	s, f, todo, at := ownerDeliveryTask(t, overrideDB(st.DB, st))
	requireSupervisionOK(t, s.holdPushes(t.Context(), todo.Origin))
	ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
	st.beforeCommit = func() {
		s.tasks.mu.Lock()
		s.tasks.working[todo.ID] = time.Now()
		s.tasks.mu.Unlock()
	}
	_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, "note": investigationAnswer,
	}))
	assertOwnerResultRefused(t, s, todo.ID, err)
	if row, err := st.DB.GetTodo(t.Context(), todo.ID); err != nil || row.DoneAt != nil {
		t.Fatalf("stale closure escaped rollback: %+v, %v", row, err)
	}
	items, err := s.feedItems(t.Context(), todo.Origin, time.Time{})
	requireSupervisionOK(t, err)
	for _, item := range items {
		failSupervisionIf(t, item.Ref == todo.ID && (item.Kind == feedNotice || item.Kind == feedReview), "stale delivery escaped rollback: %+v", item)
	}
}

// A dedup-hit member needs a receipt after a mixed send, but it was not in the failed message and must not escalate.
func TestLeaderFailedMixedDeliveryEscalatesOnlyTheSentSignals(t *testing.T) {
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f, todo := newSupervisedServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	ctx := context.Background()
	requireSupervisionOK(t, supervisionChangeError(s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.Supervisor, v.State = "box/s1", reviewPending; return true })))
	putTodo(s, Todo{ID: "leader-task", Title: "Leader", Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1"},
		Agents: []TodoAgent{{MachineID: "box", SessionID: "s1", Source: sourceLeader, Agent: "claude"}}})
	todo = todoNow(s, todo.ID)
	todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "worker", Source: sourceWorker, Via: "leader-task", Agent: "claude"}}
	putTodo(s, todo)
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusInterrupted, Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true}, UpdatedAt: time.Now()},
		proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone, State: proto.StateUnread, LastText: "已完成", UpdatedAt: time.Now()})
	other := Todo{ID: "other-worker", Title: "Other worker", Origin: "conv1", Supervision: &Supervision{Supervisor: "box/s1", State: reviewPending}}
	putTodo(s, other)
	old := superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "leader-mixed-acknowledged", At: time.Now()}
	newer := superviseSignal{Todo: other.ID, Kind: sigReview, Key: "leader-mixed-new-send", At: time.Now()}
	s.signal(old)
	markLeaderTurnSignalled(t, s, old)
	reserveUndelivered(t, s, old)
	s.ackSupervisePending([]superviseSignal{old})
	s.signal(newer)
	markLeaderTurnSignalled(t, s, newer)
	f.mu.Lock()
	f.failSend = &rpc.Error{Code: proto.CodeAgentStopped, Message: "这个 Agent 已经停了，这次没有发送", Data: json.RawMessage(`{"delivered":"none"}`)}
	f.mu.Unlock()
	lead := TodoAgent{MachineID: "box", SessionID: "s1"}
	failSupervisionIf(t, s.deliverToLeaderAgent(ctx, lead, []superviseSignal{old, newer}, testWeb, time.Now(), time.Time{}), "a stopped leader did not take the escalation path")
	var oldEscalated, newEscalated bool
	for _, g := range storedSupervisePending(t, s) {
		if !strings.HasPrefix(g.Key, "leader-unreachable@") {
			continue
		}
		oldEscalated = oldEscalated || g.Todo == old.Todo
		newEscalated = newEscalated || g.Todo == newer.Todo
	}
	t.Logf("pending after the failed mixed send: %+v", storedSupervisePending(t, s))
	if oldEscalated || !newEscalated {
		t.Fatalf("escalations: old dedup-hit=%v, actually sent=%v; pending=%+v", oldEscalated, newEscalated, storedSupervisePending(t, s))
	}
}
