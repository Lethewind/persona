//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/jackc/pgx/v5"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue/queuetest"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	"github.com/nwverse/persona/server/internal/assistant/task/background"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAllStoppedReviewPending(t *testing.T) {
	now := time.Now()
	task, agents := stoppedFixture(now)
	task.Supervision.State = reviewPending
	g, ok := allStoppedSignal(task, nil, agents, now)
	failSupervisionIf(t, ok, "unexpected signal %+v", g)
}

func TestAllStoppedSignal(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour)
	for _, tc := range []struct {
		name string
		edit func(*Todo, []proto.Session)
		want bool
	}{
		{"pending review", func(t *Todo, _ []proto.Session) { t.Supervision.State = reviewPending }, false},
		{"at thirty minutes", func(*Todo, []proto.Session) {}, true},
		{"twenty nine minutes", func(_ *Todo, a []proto.Session) { a[1].UpdatedAt = now.Add(-29 * time.Minute) }, false},
		{"new state", func(_ *Todo, a []proto.Session) { a[1].StateSince = now.Add(-time.Minute) }, false},
		{"new activity", func(_ *Todo, a []proto.Session) { at := now.Add(-time.Minute); a[1].ActivityAt = &at }, false},
		{"raw working", func(_ *Todo, a []proto.Session) { a[1].Status = proto.StatusWorking }, false},
		{"working", func(_ *Todo, a []proto.Session) { a[1].State = proto.StateWorking }, false},
		{"future wake", func(_ *Todo, a []proto.Session) { a[1].Work.WakeAt = future }, false},
		{"wake just expired", func(_ *Todo, a []proto.Session) { a[1].Work.WakeAt = now }, false},
		{"pending interaction", func(_ *Todo, a []proto.Session) { a[1].PendingInteractions = 1 }, false},
		{"needs you", func(_ *Todo, a []proto.Session) { a[1].State = proto.StateNeedsYou }, false},
		{"work card", func(_ *Todo, a []proto.Session) { a[1].Work.InteractionID = "question" }, false},
		{"awaits reply", func(_ *Todo, a []proto.Session) { a[1].AwaitsReply = true }, false},
		{"queued input", func(_ *Todo, a []proto.Session) { a[1].Queued = []string{"Continue"} }, false},
		{"loop", func(_ *Todo, a []proto.Session) { a[1].Loop = &proto.LoopInfo{NextAt: future} }, false},
		{"self resumes", func(_ *Todo, a []proto.Session) { a[1].TurnErrorResumes = true }, false},
		{"offline", func(_ *Todo, a []proto.Session) { a[1].Status = proto.StatusOffline; a[1].State = proto.StateOffline }, false},
		{"missing", func(_ *Todo, a []proto.Session) { a[1].SessionID = "other" }, false},
		{"parked", func(task *Todo, _ []proto.Session) {
			task.Supervision.State = reviewParked
			task.Supervision.Reviews = []TaskReview{{Verdict: reviewParked, Until: future}}
		}, false},
		{"done", func(task *Todo, _ []proto.Session) { task.DoneAt = &now }, false},
		{"unsupervised", func(task *Todo, _ []proto.Session) { task.Supervision = nil }, false},
		{"needs user without a card", func(task *Todo, _ []proto.Session) { task.Supervision.State = reviewNeedsUser }, true},
		{"needs user with a card", func(task *Todo, a []proto.Session) {
			task.Supervision.State = reviewNeedsUser
			a[0].PendingInteractions = 1
		}, false},
		{"assistant leader", func(_ *Todo, a []proto.Session) { a[0].Assistant = true }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task, agents := stoppedFixture(now)
			tc.edit(&task, agents)
			g, ok := allStoppedSignal(task, nil, agents, now)
			failSupervisionIf(t, ok != tc.want, "signal=%+v, holds=%v; want %v", g, ok, tc.want)
			watch := watchSignals(task, agents, now)
			got := slices.ContainsFunc(watch, func(g superviseSignal) bool { return g.Kind == sigAllStopped })
			failSupervisionIf(t, got != tc.want, "watch signals=%+v, want all_stopped=%v", watch, tc.want)
			failSupervisionIf(t, ok && (g.Minutes != 30 || !g.immediate() || !strings.Contains(g.Detail, "box/first: agent: the other agent's review") || !strings.Contains(g.Detail, "box/second:")), "incomplete signal: %+v", g)
		})
	}
}

func TestAllStoppedBackgroundActivity(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	old, fresh, future := now.Add(-time.Hour), now.Add(-29*time.Minute), now.Add(time.Minute)
	for _, tc := range []struct {
		name string
		edit func(*proto.Session)
		want bool
	}{
		{"recent shell", func(c *proto.Session) { c.Background = []proto.BackgroundTask{{Kind: "shell", StartedAt: fresh}} }, false},
		{"shell at thirty minutes", func(c *proto.Session) {
			c.Background = []proto.BackgroundTask{{Kind: "shell", StartedAt: now.Add(-30 * time.Minute)}}
		}, true},
		{"active long subagent", func(c *proto.Session) {
			c.Subagents = []proto.Subagent{{Running: true, StartedAt: old, UpdatedAt: fresh}}
		}, false},
		{"silent subagent", func(c *proto.Session) {
			c.Subagents = []proto.Subagent{{Running: true, StartedAt: old, UpdatedAt: old}}
		}, true},
		{"active workflow agent", func(c *proto.Session) {
			c.Workflows = []proto.Workflow{{Running: true, StartedAt: old, Agents: []proto.WorkflowAgent{{Running: true, UpdatedAt: fresh}}}}
		}, false},
		{"silent workflow", func(c *proto.Session) {
			c.Workflows = []proto.Workflow{{Running: true, StartedAt: old, UpdatedAt: old}}
		}, true},
		{"monitor will wake", func(c *proto.Session) {
			c.Background = []proto.BackgroundTask{{Kind: "monitor", StartedAt: old, ExpiresAt: &future}}
		}, false},
		{"expired monitor", func(c *proto.Session) {
			c.Background = []proto.BackgroundTask{{Kind: "monitor", StartedAt: old, ExpiresAt: &now}}
		}, true},
		{"background inferred state", func(c *proto.Session) {
			c.State = proto.StateWorking
			c.BackgroundWorking = true
			c.Background = []proto.BackgroundTask{{Kind: "shell", StartedAt: old}}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task, agents := stoppedFixture(now)
			tc.edit(&agents[0])
			g, ok := allStoppedSignal(task, nil, agents, now)
			failSupervisionIf(t, ok != tc.want, "signal=%+v, holds=%v; want %v", g, ok, tc.want)
			if ok {
				next, holds := allStoppedSignal(task, nil, agents, now.Add(time.Minute))
				failSupervisionIf(t, !holds || g.Key != next.Key, "quiet background changed the key: %q -> %q", g.Key, next.Key)
			}
		})
	}
}

func TestAllStoppedGroupAndRearm(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	root, agents := stoppedFixture(now)
	root.Agents = root.Agents[:1]
	root.Agents[0].Source = sourceLeader
	worker := Todo{ID: "worker", Supervision: &Supervision{Supervisor: "box/first"}, Agents: []TodoAgent{{MachineID: "box", SessionID: "second", Source: sourceWorker, Via: root.ID}}}
	tasks := []Todo{root, worker}
	g, ok := allStoppedSignal(root, tasks, agents, now)
	w, wok := allStoppedSignal(worker, tasks, agents, now)
	failSupervisionIf(t, !ok || !wok || g.Key != w.Key || g.Todo == w.Todo, "group signal root=%+v/%v worker=%+v/%v", g, ok, w, wok)
	agents[1].Status, agents[1].State = proto.StatusWorking, proto.StateWorking
	_, ok = allStoppedSignal(root, tasks, agents, now)
	failSupervisionIf(t, ok, "reported a stopped leader while its worker runs")
	agents[1].Status, agents[1].State = proto.StatusDone, proto.StateIdle
	agents[1].UpdatedAt, agents[1].StateSince = now, now
	_, ok = allStoppedSignal(root, tasks, agents, now.Add(29*time.Minute))
	failSupervisionIf(t, ok, "rearmed before the last participant stopped for thirty minutes")
	resumed, ok := allStoppedSignal(root, tasks, agents, now.Add(30*time.Minute))
	failSupervisionIf(t, !ok || resumed.Key == g.Key, "did not rearm: %+v/%v", resumed, ok)
	reversed := []proto.Session{agents[1], agents[0]}
	order, _ := allStoppedSignal(root, tasks, reversed, now.Add(31*time.Minute))
	failSupervisionIf(t, resumed.Key != order.Key, "list order or elapsed minutes changed the key")
	// Persisted semantic dedup also distinguishes a new stretch with identical words.
	entry := prompts.SuperviseEntry{Detail: g.Detail}
	_, firstHash := digestFingerprint(entry, g)
	_, nextHash := digestFingerprint(entry, resumed)
	failSupervisionIf(t, firstHash == nextHash, "a new stretch was folded into an earlier one with the same words")
	child := proto.Session{MachineID: "box", SessionID: "runtime-child", ParentSessionID: "second", State: proto.StateWorking, UpdatedAt: now.Add(30 * time.Minute)}
	_, ok = allStoppedSignal(root, tasks, append(reversed, child), now.Add(31*time.Minute))
	failSupervisionIf(t, ok, "ignored a running runtime child")
}

func TestAllStoppedCurrentMembers(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	task, agents := stoppedFixture(now)
	task.Agents[0].LinkedAt = now.Add(-2 * time.Hour)
	task.Agents[1].LinkedAt = now.Add(-time.Hour)
	agents[0].State, agents[0].Status = proto.StateOffline, proto.StatusOffline
	g, ok := allStoppedSignal(task, nil, agents, now)
	failSupervisionIf(t, !ok || strings.Contains(g.Key, "first"), "superseded agent remained in group: %+v/%v", g, ok)
	task.Agents[1].ReleasedAt = &now
	_, ok = allStoppedSignal(task, nil, agents, now)
	failSupervisionIf(t, ok, "a released replacement made the lone offline participant appear stopped")
	// An assistant leader is linked as an agent too, but its supervisor references
	// use its conversation ID, not machine/session or source=worker.
	task, agents = stoppedFixture(now)
	task.Agents = task.Agents[:1]
	agents[0].Assistant = true
	child := Todo{ID: "child", Supervision: &Supervision{Supervisor: "first"}, Agents: []TodoAgent{{MachineID: "box", SessionID: "second"}}}
	g, ok = allStoppedSignal(task, []Todo{task, child}, agents, now)
	failSupervisionIf(t, !ok || !strings.Contains(g.Key, "second"), "assistant leader's worker omitted: %+v/%v", g, ok)
	agents[1].State, agents[1].Status = proto.StateWorking, proto.StatusWorking
	_, ok = allStoppedSignal(task, []Todo{task, child}, agents, now)
	failSupervisionIf(t, ok, "assistant leader reported while its worker runs")
}

func TestAllStoppedNeedsUserTaskCard(t *testing.T) {
	s, f, task := newSupervisedService(t)
	now := time.Now()
	_, agents := stoppedFixture(now.Add(-time.Minute))
	agents = agents[:1]
	agents[0].SessionID = task.Agents[0].SessionID
	f.setSessions("box", agents...)
	task.Supervision.State = reviewNeedsUser
	ctx := context.Background()
	view := s.allStoppedGroup(ctx, task, []Todo{task}, machineSessions{})
	_, ok := allStoppedSignal(task, view.tasks, view.sessions, now)
	failSupervisionIf(t, !ok, "needs_user without a card blocked supervision")
	acceptancetest.PutAll(s.accept, map[string]*acceptance.Ask{task.ID: {AskedAt: now, Conclusion: true, Outcome: acceptance.OutcomeDecide, Recommend: "Use the smaller change"}})
	view = s.allStoppedGroup(ctx, task, []Todo{task}, machineSessions{})
	_, ok = allStoppedSignal(task, view.tasks, view.sessions, now)
	failSupervisionIf(t, ok, "an answerable task-decision card was ignored")
}

func stopLeaderMessages(f *fakeHub, lead string) []string {
	out := sendsTo(f, "box", lead)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call.Device == "box" && call.Method == DeviceSessionSendOnce {
			var params map[string]any
			if json.Unmarshal(call.Params, &params) == nil && params["session_id"] == lead {
				out = append(out, fmt.Sprint(params["text"]))
			}
		}
	}
	return out
}

func TestAllStoppedDeliveryAndDedup(t *testing.T) {
	s, f := newQuietService(t)
	presenceTimes(t, 0, 0)
	ownerTurnTimes(t, 0, 0)
	root := startTaskLeader(t, s, f)
	worker := planWorker(t, s, f, nil)
	now := time.Now()
	_, agents := stoppedFixture(now.Add(-time.Minute))
	agents[0].SessionID = root.Agents[0].SessionID
	agents[1].SessionID = worker.Agents[0].SessionID
	f.setSessions("box", agents...)
	ctx := context.Background()
	tasks := []Todo{root, worker}
	f.mu.Lock()
	f.onSend = func(f *fakeHub, p map[string]any) {
		if p["session_id"] == agents[0].SessionID {
			// The first recipient starts working immediately. The supervisor's
			// copy must still carry the inactivity observed before dispatch.
			for i := range f.sessions["box"] {
				if f.sessions["box"][i].SessionID == agents[0].SessionID {
					f.sessions["box"][i].Status = proto.StatusWorking
					f.sessions["box"][i].State = proto.StateWorking
				}
			}
		}
	}
	f.onSendOnce = f.onSend
	f.mu.Unlock()
	for _, task := range tasks {
		view := s.allStoppedGroup(ctx, task, tasks, machineSessions{})
		for _, g := range watchSignals(task, s.taskAgents(ctx, task), now, view) {
			s.signal(g)
		}
	}
	waitFor(t, "the leader agent's supervision message", func() bool { return len(stopLeaderMessages(f, agents[0].SessionID)) > 0 })
	waitFor(t, "the supervisor above the leader", func() bool { return len(f.notices()) > 0 })
	for _, text := range []string{stopLeaderMessages(f, agents[0].SessionID)[0], f.notices()[0]} {
		failSupervisionIf(t, !strings.Contains(text, "all participants") || !strings.Contains(text, "box/"+agents[0].SessionID) || !strings.Contains(text, "box/"+agents[1].SessionID), "recipient did not receive the whole group: %s", text)
	}
	for _, task := range tasks {
		g, _ := allStoppedSignal(task, tasks, agents, now)
		s.signal(g)
	}
	s.supervise.mu.Lock()
	pending := len(s.supervise.pending)
	s.supervise.mu.Unlock()
	failSupervisionIf(t, pending != 0, "same stretch queued again: %d", pending)
}

func TestGoldenAllStopped(t *testing.T) {
	entries := []prompts.SuperviseEntry{{ID: "example", Title: "Example task", Kind: sigAllStopped, Minutes: 30,
		Detail: "box/leader: agent: waiting for the worker\nbox/worker: agent: waiting for the leader"}}
	worker := prompts.RenderWorkerSupervise(entries)
	golden(t, "task_leader.all_stopped", worker)
	// Both recipients keep the same facts and action. Supervisors receive the
	// action in their stable system policy, not on every supervision event.
	_, clause, ok := strings.Cut(worker, ": all participants")
	failSupervisionIf(t, !ok, "missing diagnosis")
	clause, _, _ = strings.Cut(clause, " (box/leader")
	facts, action, ok := strings.Cut(clause, " Verify waits")
	failSupervisionIf(t, !ok, "missing task-leader action")
	action = "verify waits" + action // the policy's sentence follows "`all_stopped`:", so it starts lower-case
	supervisor := prompts.RenderSupervise(prompts.Supervise{Entries: entries})
	failSupervisionIf(t, !strings.Contains(supervisor, "all participants"+facts) || !strings.Contains(supervisor, entries[0].Detail), "supervisor lost the shared diagnosis or member statements: %s", supervisor)
	failSupervisionIf(t, strings.Contains(strings.ToLower(supervisor), strings.ToLower(action)), "supervision event repeated the handling policy")
	failSupervisionIf(t, !strings.Contains(prompts.RenderSupervisionInstructions(), action), "supervisor system policy lost the task-leader action")
}

func TestAllStoppedDigestRechecksAndLedgerWake(t *testing.T) {
	s, f, task := newSupervisedService(t)
	now := time.Now()
	_, agents := stoppedFixture(now.Add(-time.Minute))
	agents = agents[:1]
	agents[0].SessionID = task.Agents[0].SessionID
	f.setSessions("box", agents...)
	ctx := context.Background()
	g, ok := allStoppedSignal(task, nil, agents, now)
	failSupervisionIf(t, !ok, "fixture not stopped")
	_, ok = s.digestEntry(ctx, g, "")
	failSupervisionIf(t, !ok, "current stretch dropped")
	wake := now.Add(time.Hour)
	s.putWork(ctx, db.SessionWork{MachineID: "box", SessionID: agents[0].SessionID, TurnAt: agents[0].UpdatedAt,
		WakeAt: &wake, Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal}})
	_, ok = s.digestEntry(ctx, g, "")
	failSupervisionIf(t, ok, "sent despite a new manager-side wake absent from the node snapshot")
	agents[0].Status = proto.StatusWorking
	f.setSessions("box", agents...)
	_, ok = s.digestEntry(ctx, g, "")
	failSupervisionIf(t, ok, "sent after a participant resumed")
}

// Regression cases from the independent review: elapsed time and a process restart
// do not turn an unchanged group into a new event.
func TestAllStoppedRestartDedup(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	store := &memStore{}
	first, _ := newQuietServiceOn(t, store)
	task, agents := stoppedFixture(now.Add(-31 * time.Minute))
	g, ok := allStoppedSignal(task, nil, agents, now)
	failSupervisionIf(t, !ok, "fixture must be stopped")
	entry := prompts.SuperviseEntry{ID: task.ID, Kind: g.Kind, Detail: g.Detail}
	_, kept, _, err := first.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(-31*time.Minute))
	failSupervisionIf(t, err != nil || len(kept) != 1, "initial checkpoint: %d %v", len(kept), err)
	first.turnsTold(ctx, kept)
	restarted, _ := newQuietServiceOn(t, store)
	entry.Detail = "The same wait, reworded by triage"
	for _, later := range []time.Time{now, now.Add(7 * 24 * time.Hour)} {
		_, kept, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, later)
		failSupervisionIf(t, err != nil || len(kept) != 0, "same group reserved again after restart: %d %v", len(kept), err)
	}
}

func TestAllStoppedFingerprintLifecycle(t *testing.T) {
	for _, gap := range []time.Duration{0, time.Hour} {
		t.Run(gap.String(), func(t *testing.T) {
			ctx, now := context.Background(), time.Now()
			store := &memStore{}
			s, _ := newQuietServiceOn(t, store)
			task, agents := stoppedFixture(now)
			requireSupervisionOK(t, s.ensureTodosLoaded(ctx))
			s.todos.mu.Lock()
			s.todos.todos[task.ID] = &task
			s.todos.mu.Unlock()
			g, _ := allStoppedSignal(task, nil, agents, now)
			entry := prompts.SuperviseEntry{ID: task.ID, Kind: g.Kind}
			for destination, count := range []int{10, 3} {
				if destination != 0 {
					g.To = "another-supervisor"
				}
				for i := range count {
					g.Key = fmt.Sprintf("group-%d-%d", destination, i)
					_, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(time.Duration(i)*gap))
					requireSupervisionOK(t, err)
					failSupervisionIf(t, len(kept) != 1, "new key %s did not rearm", g.Key)
					history := stopTestHistory(t, store)
					failSupervisionIf(t, len(history) != destination+1, "expected one entry per recipient: %d", len(history))
				}
			}
			// A failed delivery must not consume even an indefinitely retained key.
			g.Key = "failed-delivery"
			_, _, rollback, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now)
			requireSupervisionOK(t, err)
			rollback()
			_, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now)
			failSupervisionIf(t, err != nil || len(kept) != 1, "failed delivery could not retry: %d %v", len(kept), err)
			s.todos.mu.Lock()
			s.todos.todos[task.ID].DoneAt = &now
			s.todos.mu.Unlock()
			s.pruneAllStoppedDedup(ctx)
			var history map[string]superviseFingerprint
			_, err = store.Setting(ctx, superviseDedupKey, &history)
			failSupervisionIf(t, err != nil || len(history) != 0, "closed task retained fingerprints: %d %v", len(history), err)
		})
	}
}

func TestAllStoppedRuntimeChildGuards(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		edit func(*proto.Session)
	}{
		{"queued input", func(c *proto.Session) { c.Queued = []string{"Continue"} }},
		{"starting", func(c *proto.Session) { c.Starting = true }},
		{"future wake", func(c *proto.Session) { later := now.Add(time.Hour); c.Work = &proto.WorkState{WakeAt: later} }},
		{"future monitor", func(c *proto.Session) {
			later := now.Add(time.Hour)
			c.Background = []proto.BackgroundTask{{Kind: "monitor", StartedAt: now.Add(-time.Hour), ExpiresAt: &later}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task, agents := stoppedFixture(now.Add(-time.Hour))
			child := proto.Session{MachineID: "box", SessionID: "runtime-child", ParentSessionID: "first", State: proto.StateIdle, Status: proto.StatusDone, UpdatedAt: now.Add(-time.Hour)}
			tc.edit(&child)
			g, ok := allStoppedSignal(task, nil, append(agents, child), now)
			failSupervisionIf(t, ok, "reported while child is not stopped: %+v", g)
		})
	}
}

type allStoppedReadStore struct {
	workMemStore
	failWork, failCards atomic.Bool
}

func (s *allStoppedReadStore) SessionWorks(ctx context.Context, since time.Time) ([]db.SessionWork, error) {
	if s.failWork.Load() {
		return nil, errors.New("work ledger unavailable")
	}
	return s.workMemStore.SessionWorks(ctx, since)
}

func (s *allStoppedReadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == acceptancetest.Key && s.failCards.Load() {
		return false, errors.New("card ledger unavailable")
	}
	return s.memStore.Setting(ctx, key, out)
}

func TestAllStoppedTransientReadMustRetry(t *testing.T) {
	for _, source := range []string{"sessions", "work", "cards"} {
		runBubble(t, source, func(t *testing.T) {
			store := &allStoppedReadStore{}
			f := newFakeHub()
			f.ownModels = true
			s := newQuietServiceOnHub(t, f, store, shortSuperviseTimings, Options{})
			presenceTimes(t, 0, 0)
			ownerTurnTimes(t, 0, 0)
			ctx, now := context.Background(), time.Now()
			task, agents := stoppedFixture(now.Add(-time.Minute))
			task.Origin, task.Supervision.Supervisor = "conv1", "conv1"
			requireSupervisionOK(t, s.ensureTodosLoaded(ctx))
			s.todos.mu.Lock()
			s.todos.todos[task.ID] = &task
			s.todos.mu.Unlock()
			f.setSessions("box", agents...)
			g, ok := allStoppedSignal(task, nil, agents, now)
			failSupervisionIf(t, !ok, "fixture must be stopped")
			s.signal(g)
			switch source {
			case "sessions":
				f.mu.Lock()
				f.sessionsFail["box"] = 1000
				f.mu.Unlock()
			case "work":
				s.work.mu.Lock()
				s.work.loaded = false
				s.work.mu.Unlock()
				store.failWork.Store(true)
			case "cards":
				rereadAsks(s)
				store.failCards.Store(true)
			}
			s.sendDigest(ctx)
			s.supervise.mu.Lock()
			sent := s.supervise.sent[g.id()]
			pending := s.supervise.pending[g.id()]
			scheduled := s.supervise.timer != nil
			s.supervise.mu.Unlock()
			failSupervisionIf(t, sent == g.Key || pending.Key != g.Key || !scheduled, "unknown read consumed the signal: sent=%q pending=%+v retry=%v", sent, pending, scheduled)
			failSupervisionIf(t, len(f.notices()) != 0, "delivered without a complete snapshot")
			f.mu.Lock()
			f.sessionsFail["box"] = 0
			f.mu.Unlock()
			store.failWork.Store(false)
			store.failCards.Store(false)
			<-time.After(s.superviseTimings().urgent)
			synctest.Wait()
			failSupervisionIf(t, len(f.notices()) != 1, "delivery count after recovery: %d", len(f.notices()))
		})
	}
}

// Background work started during the parent's turn, so its age is at least the
// time since that parent stopped even when no background timestamp was reported.
func TestAllStoppedUnknownBackgroundAge(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		edit func(*proto.Session)
	}{
		{"shell", func(c *proto.Session) { c.Background = []proto.BackgroundTask{{Kind: "shell"}} }},
		{"subagent", func(c *proto.Session) { c.Subagents = []proto.Subagent{{Running: true}} }},
		{"workflow", func(c *proto.Session) { c.Workflows = []proto.Workflow{{Running: true}} }},
		{"summary working", func(c *proto.Session) { c.BackgroundWorking = true }},
		{"summary waiting", func(c *proto.Session) { c.BackgroundWaiting = true }},
		{"inferred working state", func(c *proto.Session) { c.State = proto.StateWorking; c.BackgroundWorking = true }},
	} {
		for _, child := range []bool{false, true} {
			for _, minutes := range []int{29, 30} {
				t.Run(fmt.Sprintf("%s/child=%v/minutes=%d", tc.name, child, minutes), func(t *testing.T) {
					task, agents := stoppedFixture(now.Add(-time.Hour))
					stop := now.Add(-time.Duration(minutes) * time.Minute)
					c := proto.Session{MachineID: "box", SessionID: agents[0].SessionID, Status: proto.StatusDone,
						State: proto.StateIdle, UpdatedAt: now.Add(-2 * time.Hour), StateSince: stop,
						Work: &proto.WorkState{TurnAt: stop}}
					tc.edit(&c)
					if child {
						c.SessionID, c.ParentSessionID = "runtime-child", agents[0].SessionID
						agents = append(agents, c)
					} else {
						agents[0] = c
					}
					g, ok := allStoppedSignal(task, nil, agents, now)
					failSupervisionIf(t, ok != (minutes >= 30), "stop-time age bound: signal=%+v holds=%v", g, ok)
					if ok {
						next, holds := allStoppedSignal(task, nil, agents, now.Add(time.Minute))
						failSupervisionIf(t, !holds || next.Key != g.Key, "unknown background changed key on the next tick: %q -> %q", g.Key, next.Key)
					}
				})
			}
		}
	}
}

// The clock only advances at an explicit boundary. Drain every runnable
// callback before inspecting the book or simulating another manager.
func advanceStop(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

func TestAllStoppedBackoff(t *testing.T) {
	for _, scenario := range []string{"transfer-sent", "restart-reassign", "ack-cancelled", "ack-commit", "ack-interrupted", "ack-interleaved", "stale-release-read", "stale-release-write", "stale-doubted", "stale-deferred-same", "stale-deferred-later", "ack-watch", "sibling-slow", "route-queued", "restart", "ack", "ack-write", "reserved", "busy", "sibling", "withdraw", "queued-ack", "doubted", "watch", "disabled", "moved", "handoff"} {
		runBubble(t, scenario, func(t *testing.T) {
			f := newFakeHub()
			f.sessions["box"], f.settings, f.ownModels = nil, &Settings{Timezone: "Asia/Shanghai"}, true
			s, task := newSupervisedServiceOnHub(t, f, newOutagePlanStore(), Options{})
			s.noBackground = false
			presenceTimes(t, 0, 0)
			ownerTurnTimes(t, 0, 0)
			bg := withBackgroundBG1(t, s, f)
			base := time.Now().Add(-time.Hour)
			next := func(step int) superviseSignal {
				at := base.Add(time.Duration(step) * time.Minute)
				agent := proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: at, StateSince: at}
				f.setSessions("box", agent)
				g, ok := allStoppedSignal(task, nil, []proto.Session{agent}, time.Now())
				failSupervisionIf(t, !ok, "invalid step %d", step)
				return g
			}
			ctx, b := context.Background(), &s.supervise
			send := func(g superviseSignal) {
				s.signal(g)
				s.sendDigest(ctx)
				synctest.Wait()
			}
			for step := 1; step <= 3; step++ {
				g := next(step)
				g.To = bg
				send(g)
				if step < 3 {
					s.backgroundRoundTurnEnded(ctx, bg, time.Now())
				}
			}
			g := next(4)
			g.To = bg
			id := g.id()
			check := func(background, main int) {
				t.Helper()
				failSupervisionIf(t, f.sentTo(bg) != background || f.sentTo("conv1") != main, "background/main %d/%d, want %d/%d", f.sentTo(bg), f.sentTo("conv1"), background, main)
			}
			check(2, 1)
			s.signal(g)
			if scenario == "watch" {
				s.superviseWatch(ctx, time.Now())
				failSupervisionIf(t, storedSupervisePending(t, s)[id].To != bg, "watch erased destination")
			}
			s.sendDigest(ctx)
			synctest.Wait()
			first := storedSupervisePending(t, s)[id]
			until := time.Now().Add(background.BreakerBase)
			failSupervisionIf(t, first.Key != g.Key || !first.hold.Pending(until.Add(-1)) || first.hold.Pending(until), "lost suppression: %+v", first)
			var taken, faults atomic.Int32
			s.digestTakenHook = func() {
				b.mu.Lock()
				defer b.mu.Unlock()
				if b.taken[id] != "" && taken.Add(1) > 6 {
					b.stopped = true
				}
			}
			st := s.store()
			delay := s.superviseTimings().urgent
			var fail, draining atomic.Bool
			entered, finish := make(chan struct{}), make(chan struct{})
			fp := func(to string) superviseFingerprint {
				history := stopTestHistory(t, st)
				g.To = to
				slot, _ := digestFingerprint(prompts.SuperviseEntry{}, g)
				return history[slot]
			}
			fault := &storeOver{Store: st, putSetting: func(ctx context.Context, key string, v any) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if key == superviseDedupKey && fail.Load() {
					history := v.(map[string]superviseFingerprint)
					slot, _ := digestFingerprint(prompts.SuperviseEntry{}, g)
					if scenario == "ack-commit" && history[slot].Key == "" || draining.Load() && scenario == "stale-release-write" {
						faults.Add(1)
						return errors.New("fingerprint write")
					}
				}
				if key == relayKey && fail.Load() {
					state := v.(relayState)
					p := state.SupervisePending[id]
					switch scenario {
					case "sibling-slow":
						if len(state.Queue[bg]) > 0 || p.hold.Pending(until) {
							if faults.Add(1) == 3 {
								close(entered)
								<-finish
							}
							return errors.New("slow checkpoint")
						}
					case "busy", "sibling":
						if len(state.Queue[bg]) > 0 || scenario == "sibling" && p.hold.Pending(until) {
							faults.Add(1)
							return errors.New("outbox write")
						}
					case "ack-write":
						if p.Key == "" && faults.Add(1) == 1 {
							return errors.New("retire")
						}
					}
				}
				return st.PutSetting(ctx, key, v)
			}}
			fault.setting = func(c context.Context, key string, out any) (bool, error) {
				if c.Err() != nil {
					return false, c.Err()
				}
				if key == superviseDedupKey && fail.Load() && draining.Load() {
					switch scenario {
					case "ack-interrupted", "stale-release-read":
						faults.Add(1)
						return false, errors.New("fingerprint read")
					case "ack-interleaved":
						if faults.Add(1) == 1 {
							close(entered)
							<-finish
						}
					}
				}
				return st.Setting(c, key, out)
			}
			s.setStore(func() Store { return fault })
			switch scenario {
			case "restart", "restart-reassign":
				first.PendingPredecessors = []string{"prior"}
				first.hold = first.hold.Retry(time.Now(), background.BreakerBase+delay)
				until = until.Add(delay)
				s.updateSupervisePending(func(p map[string]superviseSignal) { p[id] = first })
				s.resetBackgroundBreakerForTodo(task.ID)
				simulateSupervisionRestart(t, s)
				fault.setting = func(ctx context.Context, key string, out any) (bool, error) {
					if key == relayKey && fail.Load() {
						faults.Add(1)
						return false, errors.New("cold relay")
					}
					return st.Setting(ctx, key, out)
				}
				fail.Store(true)
				empty := g
				empty.To = ""
				send(empty)
				fail.Store(false)
				failSupervisionIf(t, faults.Load() < 2 || taken.Load() != 0, "reads=%d taken=%d", faults.Load(), taken.Load())
				if scenario == "restart-reassign" {
					requireSupervisionOK(t, s.retargetPendingAsksLocked(ctx, "old", "conv1", map[string]bool{"other": true}))
				} else {
					advanceStop(delay)
				}
				saved := storedSupervisePending(t, s)[id]
				failSupervisionIf(t, !settingJSONEqual(first.hold.Due(time.Time{}), saved.hold.Due(time.Time{})) || !saved.NotBefore.Equal(first.NotBefore) || saved.To != bg || !slices.Equal(saved.PendingPredecessors, first.PendingPredecessors) || !saved.hold.Pending(until.Add(-1)), "bad recovery: %+v", saved)
				simulateSupervisionRestart(t, s)
				s.restoreSupervisePending(ctx)
				if scenario == "restart-reassign" {
					restored := storedSupervisePending(t, s)[id]
					failSupervisionIf(t, !settingJSONEqual(restored, first), "after handoff %+v, expected %+v", restored, first)
				}
			case "disabled", "moved":
				setSettings(t, s, func(v *Settings) {
					if scenario == "disabled" {
						v.MainSupervisesOwnTasks = new(true)
					} else {
						v.BackgroundSupervisor = "replacement"
					}
				})
			case "handoff":
				s.todos.mu.Lock()
				s.todos.todos[task.ID].Supervision.SupervisorSource = "manual"
				s.todos.mu.Unlock()
			case "stale-doubted":
				queueSupervisionAtNode(f)
			case "ack-cancelled", "ack-interrupted", "ack-interleaved", "stale-release-read", "stale-release-write", "stale-deferred-same", "stale-deferred-later", "sibling-slow", "route-queued", "withdraw", "queued-ack", "doubted", "busy", "sibling":
				listRound(f, bg, proto.StatusWorking, false)
			case "reserved":
				_, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{{Kind: g.Kind}}, []superviseSignal{g}, time.Now())
				failSupervisionIf(t, err != nil || len(kept) != 1, "reservation failed: %v", err)
				simulateSupervisionRestart(t, s)
				s.restoreSupervisePending(ctx)
			}
			sibling := func(name string, at time.Time) superviseSignal {
				other, agents := stoppedFixture(time.Now())
				other.ID, other.Origin, other.Supervision.Supervisor = name, "conv1", "conv1"
				s.todos.mu.Lock()
				s.todos.todos[name] = &other
				s.todos.mu.Unlock()
				f.mu.Lock()
				f.sessions["box"] = append(f.sessions["box"][:1:1], agents...)
				f.mu.Unlock()
				stop, ok := allStoppedSignal(other, nil, agents, time.Now())
				failSupervisionIf(t, !ok, "sibling is inactive")
				stop.To = "conv1"
				stop.hold, stop.NotBefore = stop.hold.DeferUntil(at, time.Time{})
				return stop
			}
			if scenario == "sibling" || scenario == "sibling-slow" {
				healthy := sibling("open", until.Add(2*delay+delay/2))
				s.signal(healthy)
				requireStoredStretch(t, s, healthy)
			}
			advanceStop(time.Until(until) - 1)
			s.sendDigest(ctx)
			failSupervisionIf(t, taken.Load() != 0, "dequeued before deadline")
			fail.Store(true)
			advanceStop(1)
			failSupervisionIf(t, taken.Load() != 1, "taken %d times", taken.Load())
			switch scenario {
			case "sibling-slow":
				advanceStop(delay)
				select {
				case <-entered:
				default:
					t.Fatal("checkpoint did not start")
				}
				advanceStop(delay + delay/2 - 1)
				check(2, 1)
				advanceStop(1)
				check(2, 2)
				advanceStop(delay / 2)
				close(finish)
				synctest.Wait()
				tries := faults.Load()
				advanceStop(delay - 1)
				failSupervisionIf(t, faults.Load() != tries || taken.Load() != 1, "retried before completion + delay")
				listRound(f, bg, proto.StatusIdle, false)
				fail.Store(false)
				advanceStop(1)
				check(3, 2)
				return
			case "ack-commit", "ack-watch", "transfer-sent":
				check(3, 1)
				failSupervisionIf(t, scenario == "ack-commit" && (faults.Load() == 0 || fp(bg).Key == ""), "missed direct ACK failure")
				fail.Store(false)
				s.backgroundRoundTurnEnded(ctx, bg, time.Now())
				s.resetBackgroundBreakerForTodo(task.ID)
				simulateSupervisionRestart(t, s)
				if scenario == "ack-watch" || scenario == "transfer-sent" {
					// Settle the independent half-hour estimate reminder first.
					brief := s.withBrief(task).Brief
					failSupervisionIf(t, brief == nil, "missing estimate brief before watch")
					s.estimateDueTold(ctx, []superviseSignal{{Todo: task.ID, Kind: sigEstimateDue, Key: estimateDueKey(*brief)}})
					s.superviseWatch(ctx, time.Now())
					watched := storedSupervisePending(t, s)[id]
					failSupervisionIf(t, watched.Key != g.Key || watched.To != "", "missing implicit observation")
					s.sendDigest(ctx)
				} else {
					send(g)
				}
				check(3, 1)
				failSupervisionIf(t, fp(bg).Key != "", "ACK still open")
				if scenario == "ack-watch" || scenario == "transfer-sent" {
					s.todos.mu.Lock()
					s.todos.todos[task.ID].Supervision.SupervisorSource = "explicit"
					s.todos.todos[task.ID].Supervision.Supervisor = "conv1"
					s.todos.mu.Unlock()
					requireSupervisionOK(t, s.retargetPendingAsksLocked(ctx, bg, "conv1", map[string]bool{task.ID: true}))
					if scenario == "ack-watch" {
						simulateSupervisionRestart(t, s)
					}
					g.To = ""
					send(g)
					check(3, 2)
					requireSupervisionOK(t, s.retargetPendingAsksLocked(ctx, bg, "conv1", map[string]bool{task.ID: true}))
					failSupervisionIf(t, b.sent[id] != g.Key, "repeat transfer cleared the current receipt")
					send(g)
					check(3, 2)
				}
				return
			case "ack", "ack-write":
				check(3, 1)
				advanceStop(2 * relayWriteBackoff)
				failSupervisionIf(t, scenario == "ack-write" && faults.Load() == 0 || storedSupervisePending(t, s)[id].Key != "", "retirement did not recover")
				if scenario == "ack-write" {
					s.backgroundRoundTurnEnded(ctx, bg, time.Now())
					s.resetBackgroundBreakerForTodo(task.ID)
				}
				simulateSupervisionRestart(t, s)
				send(g)
			case "busy", "sibling":
				failSupervisionIf(t, faults.Load() == 0 || s.queuedFor(bg) != 0, "missed queue fault")
				if scenario == "busy" {
					send(sibling("same", time.Now()))
					failSupervisionIf(t, !storedSupervisePending(t, s)[id].hold.Pending(time.Now().Add(delay-1)), "missing retry floor")
				}
				advanceStop(delay / 2)
				if scenario == "busy" {
					send(sibling("mid", time.Now()))
					check(2, 3)
				} else {
					advanceStop(2*delay - 1)
					check(2, 1)
					advanceStop(1)
					check(2, 2)
					failSupervisionIf(t, faults.Load() < 4, "missed repeated write fault")
				}
				failSupervisionIf(t, taken.Load() != 1, "sibling stole the retry")
				fail.Store(false)
				listRound(f, bg, proto.StatusIdle, false)
				advanceStop(delay / 2)
				failSupervisionIf(t, taken.Load() != 2 || f.sentTo(bg) != 3, "failed to resume")
				return
			case "ack-cancelled", "ack-interrupted", "ack-interleaved", "stale-release-read", "stale-release-write", "stale-deferred-same", "stale-deferred-later", "stale-doubted", "route-queued", "withdraw", "queued-ack", "doubted":
				checkSupervisionQueue(t, s, bg, 1)
				queued, _ := decodeDigestSignals(queuedRelays(s, bg)[0].Signals)
				if strings.HasPrefix(scenario, "stale-deferred") {
					old := queued[0]
					if scenario == "stale-deferred-later" {
						advanceStop(time.Nanosecond)
					}
					// Commit the mixed-head split before the delayed callback takes dedupMu.
					report := superviseSignal{Kind: sigReport, Todo: task.ID, Key: "access", Detail: "waiting for access", To: bg}
					s.relays.mu.Lock()
					head := s.relays.st.Queue[bg][0]
					head.Signals = encodeDigestSignals([]superviseSignal{old, report})
					s.relays.st.Queue[bg][0] = head
					requireSupervisionOK(t, s.saveRelayLocked())
					s.relays.mu.Unlock()
					left := head
					left.Signals = encodeDigestSignals([]superviseSignal{report})
					revision := &digestRevision{s: s, to: bg, msg: head, next: &left, deferred: []superviseSignal{old}}
					failSupervisionIf(t, !s.superviseOutbox().Revise(ctx, bg, true, revision), "rewrite failed")
					requireStoredStretch(t, s, old)
					failSupervisionIf(t, queuedRelays(s, bg)[0].Signals != left.Signals, "lost report")
					_, fresh, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{{Kind: g.Kind}}, []superviseSignal{g}, time.Now())
					requireSupervisionOK(t, err)
					failSupervisionIf(t, len(fresh) != 1 || !fresh[0].Generation.After(old.Generation), "missing renewal")
					s.restoreDrainedWakeSignals(ctx, revision.deferred, "", time.Now())
					failSupervisionIf(t, !fresh[0].ownsStop(fp(bg)) || b.sent[id] != g.Key || b.pending[id].Key != "", "old callback touched renewed stop")
					return
				}
				if scenario == "route-queued" {
					setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor = "new-bg" })
					idle := listRound(f, bg, proto.StatusIdle, false)
					f.mu.Lock()
					f.known["new-bg"] = true
					f.mu.Unlock()
					both := append(idle, proto.Session{MachineID: "server", SessionID: "new-bg", Assistant: true, Status: proto.StatusWorking})
					f.setSessions("server", both...)
					simulateSupervisionRestart(t, s)
					s.drainRelays("server", idle)
					synctest.Wait()
					checkSupervisionQueue(t, s, bg, 0)
					checkSupervisionQueue(t, s, "new-bg", 1)
					failSupervisionIf(t, fp(bg).Key != "" || fp("new-bg").Key != g.Key, "migration did not move reservation")
					both[2].Status = proto.StatusIdle
					f.setSessions("server", both...)
					s.drainRelays("server", both)
					synctest.Wait()
					simulateSupervisionRestart(t, s)
					g.To = ""
					send(g)
					check(2, 1)
					failSupervisionIf(t, fp("new-bg").Key != "" || f.sentTo("new-bg") != 1, "new route sent %d", f.sentTo("new-bg"))
					return
				}
				if strings.HasPrefix(scenario, "ack-") {
					draining.Store(true)
					s.drainRelays("server", listRound(f, bg, proto.StatusIdle, false))
					synctest.Wait()
					checkSupervisionQueue(t, s, bg, 0)
					if scenario == "ack-interleaved" {
						select {
						case <-entered:
						default:
							t.Fatal("not between dequeue and ACK")
						}
						started, done := make(chan struct{}), make(chan struct{})
						go func() { s.signal(g); close(started); s.sendDigest(ctx); close(done) }()
						<-started
						close(finish)
						<-done
						synctest.Wait()
					}
					if scenario == "ack-interrupted" {
						failSupervisionIf(t, faults.Load() == 0 || fp(bg).Key == "", "missing interruption")
					} else {
						seen := fp(bg)
						failSupervisionIf(t, seen.Key != "" || seen.Hash == "" || !seen.At.Equal(queued[0].Generation), "unconfirmed %+v", seen)
					}
					fail.Store(false)
					simulateSupervisionRestart(t, s)
					send(g)
					check(3, 1)
					return
				}
				if scenario == "queued-ack" {
					s.drainRelays("server", listRound(f, bg, proto.StatusIdle, false))
					synctest.Wait()
					checkSupervisionQueue(t, s, bg, 0)
					requireSupervisionOK(t, s.forgetWithdrawnStops(ctx, queued))
					simulateSupervisionRestart(t, s)
					send(g)
					check(3, 1)
					return
				}
				queued[0].Generation = queued[0].Generation.Add(-1)
				requireSupervisionOK(t, s.forgetWithdrawnStops(ctx, queued))
				b.mu.Lock()
				told := b.sent[id]
				b.mu.Unlock()
				failSupervisionIf(t, told != g.Key, "late withdrawal released current generation")
				f.mu.Lock()
				f.sessions["box"][0].PendingInteractions = 1
				f.mu.Unlock()
				if scenario == "stale-doubted" {
					check(3, 1)
					expireQueuedSupervision(s, bg)
					head := queuedRelays(s, bg)[0]
					s.drainRelays("server", listRound(f, bg, proto.StatusIdle, false))
					synctest.Wait()
					checkSupervisionQueue(t, s, bg, 0)
					simulateSupervisionRestart(t, s)
					next(4)
					send(g)
					check(3, 1)
					failSupervisionIf(t, fp(bg).Key != g.Key, "lost unresolved attempt")
					f.setItems(proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: proto.SegmentOnceIDPrefix + relayMsgID(bg, head), Text: head.Text, TS: time.Now()})
					advanceStop(delay)
					simulateSupervisionRestart(t, s)
					send(g)
					check(3, 1)
					failSupervisionIf(t, fp(bg).Key != "", "late receipt ignored")
					return
				}
				draining.Store(true)
				if scenario == "doubted" {
					expireQueuedSupervision(s, bg)
					s.recheckQueuedDigest(ctx, bg, queuedRelays(s, bg)[0])
					b.mu.Lock()
					defer b.mu.Unlock()
					failSupervisionIf(t, b.sent[id] != g.Key, "doubted stop lost its reservation")
					return
				}
				s.drainRelays("server", listRound(f, bg, proto.StatusIdle, false))
				synctest.Wait()
				check(2, 1)
				failSupervisionIf(t, s.queuedFor(bg) != 0, "stale stop still queued")
				if strings.HasPrefix(scenario, "stale-release") {
					failSupervisionIf(t, faults.Load() == 0 || len(supervisequeue.OpenStops(s.relays.st.LegacyBackground)) == 0, "missing release journal")
					fail.Store(false)
					advanceStop(delay)
				}
				next(4)
				send(g)
				send(g)
			case "disabled", "moved", "handoff":
				check(2, 2)
				return
			}
			check(3, 1)
		})
	}
}

func TestAllStoppedReplacement(t *testing.T) {
	for _, scenario := range []string{"pending", "taken", "crossed", "unknown", "side", "route-side", "route-worker", "ordinary"} {
		runBubble(t, scenario, func(t *testing.T) {
			f := newFakeHub()
			f.ownModels, f.sessions["box"] = true, nil
			s := newQuietServiceOnHub(t, f, newOutagePlanStore(), shortSuperviseTimings, Options{})
			ctx := context.Background()
			presenceTimes(t, 0, 0)
			ownerTurnTimes(t, 0, 0)
			requireSupervisionOK(t, s.ensureTodosLoaded(ctx))
			task, agents := stoppedFixture(time.Now().Add(-time.Hour))
			task.Origin, task.Supervision.Supervisor = "conv1", "conv1"
			old, _ := allStoppedSignal(task, nil, agents, time.Now())
			if scenario == "crossed" {
				agents[0].UpdatedAt = agents[0].UpdatedAt.Add(time.Minute)
				agents[1].UpdatedAt = agents[1].UpdatedAt.Add(-time.Minute)
				agents[1].StateSince = agents[1].UpdatedAt
				agents[1].Work.TurnAt = agents[1].UpdatedAt
			} else {
				task.Agents[1].SessionID, agents[1].SessionID = "third", "third"
			}
			f.setSessions("box", agents...)
			s.todos.mu.Lock()
			s.todos.todos[task.ID] = &task
			s.todos.mu.Unlock()
			g, ok := allStoppedSignal(task, nil, agents, time.Now())
			failSupervisionIf(t, !ok || g.Key == old.Key, "invalid keys")
			listRound(f, "side", proto.StatusIdle, false)
			g.To = "side"
			if scenario == "ordinary" {
				g.NotBefore = time.Now().Add(2 * time.Second)
			}
			s.signal(g)
			repeat := func() {
				if scenario == "unknown" {
					f.mu.Lock()
					f.sessionsFail["box"] = 100
					f.mu.Unlock()
				}
				done := make(chan struct{})
				go func() {
					s.signal(old)
					s.signal(g)
					close(done)
				}()
				<-done
				saved := storedSupervisePending(t, s)[g.id()]
				failSupervisionIf(t, saved.Key != g.Key || slices.Contains(saved.PendingPredecessors, g.Key) || slices.Contains(saved.PendingPredecessors, old.Key), "history poisoned: %+v", saved)
			}
			switch scenario {
			case "taken":
				s.digestTakenHook = repeat
			case "ordinary":
				simulateSupervisionRestart(t, s)
				g.NotBefore, g.To = time.Time{}, ""
				s.signal(g)
				advanceStop(2 * time.Second)
			case "side", "route-side", "route-worker":
				var failures atomic.Int32
				if scenario == "route-side" {
					f.beforeNodeCall(DeviceSessionGet, func(_ context.Context, p DeviceCall) error {
						if strings.Contains(string(p.Params), "side") {
							failures.Add(1)
							return errors.New("side unknown")
						}
						return nil
					})
				} else {
					f.mu.Lock()
					f.sessionsFail["box"] = 100
					f.mu.Unlock()
				}
				s.sendDigest(ctx)
				f.beforeNodeCall(DeviceSessionGet, nil)
				failSupervisionIf(t, scenario == "route-side" && failures.Load() == 0 || f.sentTo("conv1")+f.sentTo("side") != 0, "misrouted before recovery")
				failSupervisionIf(t, storedSupervisePending(t, s)[g.id()].To != "side", "lost side conversation")
			default:
				repeat()
			}
			f.mu.Lock()
			f.sessionsFail["box"] = 0
			f.mu.Unlock()
			advanceStop(s.superviseTimings().urgent)
			s.sendDigest(ctx)
			synctest.Wait()
			failSupervisionIf(t, f.sentTo("side") != 1 || f.sentTo("conv1") != 0, "side/main %d/%d", f.sentTo("side"), f.sentTo("conv1"))
		})
	}
}

// Exercise both address orders and both sides of a manager restart in isolated bubbles.
func runStopRecovery(t *testing.T, mode string, run func(*testing.T, bool)) {
	variants := []string{"live", "restart"}
	switch mode {
	case "leader-cut-mixed", "leader-cut-sent", "leader-cut-pending":
		variants = []string{"next", "third"}
	case "move-release-replay":
		variants = []string{"release", "deferred"}
	case "move-committed-prefix", "legacy-cycle-nine", "legacy-cycle-ten", "legacy-cycle-terminal", "legacy-cycle-missing":
		variants = []string{"z-first", "a-first"}
	case "transfer-stale-slot", "transfer-return-checkpoint-retry", "leader-refusal-cleanup", "update-retry":
	case "transfer-cold-inflight-floor":
		variants = []string{"reserved", "queue-only"}
	default:
		runBubble(t, mode, func(t *testing.T) { run(t, false) })
		return
	}
	t.Run(mode, func(t *testing.T) {
		for i, name := range variants {
			runBubble(t, name, func(t *testing.T) { run(t, i == 1) })
		}
	})
}

func TestAllStoppedLeaderRetry(t *testing.T) {
	for _, mode := range []string{"leader-cut-mixed", "leader-cut-sent", "leader-cut-pending", "leader-cut-moved", "leader-cut-control", "leader-cut-stale", "leader-cut-ordinary", "leader-cut-stop", "leader-cut-withdraw", "leader-cut-slow", "leader-cut-drop", "leader-busy", "leader-queued", "leader-direction", "leader-partition", "all", "mixed", "leader-refusal-cleanup", "leader-prewrite", "leader-reject-crash", "leader-late-old-key", "leader-doubt-restart", "leader-bare-timeout", "leader-link-loss", "leader-decode", "leader-ack", "leader-retry-route", "leader-slow", "stale-leader-resend-all", "stale-leader-resend-mixed"} {
		runStopRecovery(t, mode, func(t *testing.T, restart bool) {
			f := newFakeHub()
			f.ownModels, f.sessions["box"] = true, nil
			s := newQuietServiceOnHub(t, f, newOutagePlanStore(), shortSuperviseTimings, Options{})
			root := startTaskLeader(t, s, f)
			worker := planWorker(t, s, f, nil)
			_, agents := stoppedFixture(time.Now().Add(-time.Hour))
			lead := root.Agents[0].SessionID
			agents[0].SessionID, agents[1].SessionID = lead, worker.Agents[0].SessionID
			f.setSessions("box", agents...)
			g, ok := allStoppedSignal(worker, []Todo{root, worker}, agents, time.Now())
			failSupervisionIf(t, !ok, "invalid group")
			ctx := context.Background()
			if strings.HasPrefix(mode, "leader-") || strings.HasPrefix(mode, "stale-leader-resend") {
				run, stop := context.WithCancel(ctx)
				s.running.Store(&run)
				defer stop()
				s.leaderResume = time.Second
				s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
				mixed := strings.HasSuffix(mode, "mixed")
				batch := []superviseSignal{g}
				control := mode == "leader-cut-control"
				legacy := mode == "leader-cut-sent" || mode == "leader-cut-pending" || mode == "leader-cut-moved"
				split := legacy || control || mode == "leader-cut-ordinary" || mode == "leader-cut-stop"
				if mode == "leader-retry-route" || split || mode == "leader-partition" {
					other := planWorker(t, s, f, nil)
					third := agents[1]
					third.SessionID = other.Agents[0].SessionID
					agents = append(agents, third)
					g, ok = allStoppedSignal(worker, []Todo{root, worker, other}, agents, time.Now())
					failSupervisionIf(t, !ok, "missing three-member group")
					batch[0] = g
					batch = append(batch, superviseSignal{Kind: sigReport, Report: upReportBlocked, Todo: other.ID, Key: "second", Detail: "sibling report", Machine: "box", Session: other.Agents[0].SessionID})
					if mode == "leader-cut-stop" {
						batch[1], ok = allStoppedSignal(other, []Todo{root, worker, other}, agents, time.Now())
						failSupervisionIf(t, !ok, "second stop missing")
					}
					f.setSessions("box", agents...)
				}
				if mixed {
					batch = append(batch, superviseSignal{Kind: sigReport, Report: upReportBlocked, Todo: worker.ID, Key: "access", Detail: "waiting for access", Machine: "box", Session: agents[1].SessionID})
				}
				for _, x := range batch {
					s.signal(x)
				}
				setSettings(t, s, func(v *Settings) { v.Main = "" })

				if mode == "leader-partition" || mode == "leader-direction" {
					if mode == "leader-direction" {
						_, err := s.editTodo(ctx, worker.ID, db.TodoEdit{DirectionID: new("old")})
						requireSupervisionOK(t, err)
					}
					setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
					s.superviseTimes = shortSuperviseTimings
					advanceStop(time.Second)
					s.sendDigest(ctx)
					synctest.Wait()
					sent := stopLeaderMessages(f, lead)
					if mode == "leader-partition" {
						failSupervisionIf(t, len(sent) != 2 || strings.Count(strings.Join(sent, ""), "all participants") != 1 || strings.Count(strings.Join(sent, ""), "sibling report") != 1, "independent tasks in %d leader messages", len(sent))
						return
					}
					s.reconcileStops(ctx)
					slot := supervisequeue.AssignmentSlot(worker.ID)
					receipt := supervisequeue.ReceiptSlot(worker.ID, worker.Supervision.SupervisorSource+":"+worker.Supervision.Supervisor)
					before := stopTestHistory(t, s.store())
					failSupervisionIf(t, len(sent) != 1 || before[receipt].Hash == "", "missing initial worker receipt")
					n, err := (directionHandoffHost{s: s}).TransferSupervision(ctx, "old", "next", "server", time.Now())
					requireSupervisionOK(t, err)
					live := todoNow(s, worker.ID)
					failSupervisionIf(t, n != 1 || live.DirectionID != "next" || supervisorOf(live) != worker.Supervision.Supervisor, "metadata move %d to %s", n, live.DirectionID)
					simulateSupervisionRestart(t, s)
					s.signal(g)
					s.sendDigest(ctx)
					advanceStop(time.Second)
					after := stopTestHistory(t, s.store())
					count := len(stopLeaderMessages(f, lead))
					failSupervisionIf(t, after[slot] != before[slot] || after[receipt] != before[receipt] || count != 1, "direction advanced owner=%s sends=%d", after[slot].Key, count)
					return
				}
				if mode == "leader-prewrite" || mode == "leader-reject-crash" || strings.HasPrefix(mode, "leader-cut-") {
					st := s.store()
					rejected := mode == "leader-reject-crash"
					writes, attempts, accepted := 0, 0, 0
					var original, delivered, identity string
					var retired, probed bool
					var queries int
					outcome := mode
					if split {
						f.answerNode(DeviceSessionSendOnce, func(_ string, raw json.RawMessage) (any, error) {
							var p map[string]any
							if err := json.Unmarshal(raw, &p); err != nil {
								return nil, err
							}
							if key, ok := p["retire_client_msg_id"].(string); ok {
								queries++
								if key != original || p["text"] != nil || p["client_msg_id"] != nil {
									return nil, errors.New("invalid control request")
								}
								switch outcome {
								case "leader-cut-sent":
									return map[string]any{"sent_before": true}, nil
								case "leader-cut-pending", "leader-cut-moved":
									return map[string]any{"retired": false}, nil
								case "old-hub":
									return nil, rpc.NotSent(errors.New("missing client_msg_id"))
								}
								retired = key == original
								return map[string]any{"retired": retired}, nil
							}
							return map[string]any{}, nil
						})
					}

					fault := &storeOver{Store: st, putSetting: func(c context.Context, k string, v any) error {
						if k != relayKey || writes == 0 && len(supervisequeue.OpenStops(v.(relayState).LegacyBackground)) == 0 {
							return st.PutSetting(c, k, v)
						}
						writes++
						if writes == 1 {
							if err := st.PutSetting(c, k, v); err != nil || rejected {
								return err
							}
							runtime.Goexit() // the registration reached disk, the caller never ran send
						}
						// The durable image ends at registration. Even the resaver cannot flush a refusal.
						return errors.New("interrupted after journal commit")
					}}
					s.setStore(func() Store { return fault })
					for _, method := range []string{DeviceSessionSend, DeviceSessionSendOnce} {
						f.beforeNodeCall(method, func(_ context.Context, p DeviceCall) error {
							var args map[string]any
							if err := json.Unmarshal(p.Params, &args); err != nil {
								return err
							}
							if args["session_id"] != lead || args["retire_client_msg_id"] != nil {
								return nil
							}
							attempts++
							id := fmt.Sprint(args["client_msg_id"])
							if mode == "leader-cut-drop" && attempts == 1 {
								return rpc.ErrDropped
							}
							if rejected && attempts == 1 {
								original = id
								return &rpc.Error{Code: proto.CodeAgentStopped, Message: "rejected", Data: json.RawMessage(`{"delivered":"none"}`)}
							}
							if !mixed || id == original {
								accepted++
								identity, delivered = id, fmt.Sprint(args["text"])
							}
							return nil
						})
					}
					entries, list, _ := s.selectDigestEntries(ctx, batch, "", time.Now(), time.Time{}, true)
					_, list, _, err := s.reserveSupervision(ctx, entries, list, time.Now())
					requireSupervisionOK(t, err)
					body := prompts.RenderWorkerSupervise(sortEntries(slices.Clone(entries)))
					if mixed || legacy {
						failSupervisionIf(t, !strings.Contains(body, batch[1].Detail), "ordinary report missing from original body")
					}
					exited := make(chan struct{})
					go func() {
						defer close(exited)
						err = s.sendLeaderSupervision(ctx, root.Agents[0], body, list)
					}()
					<-exited
					id := list[0].leaderAttempt
					expected := 1
					if mode == "leader-cut-stop" {
						expected = 2
					}
					failSupervisionIf(t, len(list) != len(batch), "incomplete prewrite")
					readOpen := func() int { return len(supervisequeue.OpenStops(stopTestRelay(t, st).LegacyBackground)) }
					failSupervisionIf(t, (err != nil) != rejected || accepted != 0 || id == "" || writes < 1 || readOpen() != expected || rejected && (original != id || writes < 3) || !rejected && attempts != 0, "invalid cut: writes=%d attempts=%d open=%d err=%v", writes, attempts, readOpen(), err)
					stop()
					synctest.Wait()
					s.setStore(func() Store { return st })
					restarted, cancel := context.WithCancel(ctx)
					defer cancel()
					s.running.Store(&restarted)
					setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
					s.superviseTimes = shortSuperviseTimings
					original = id
					if legacy || control {
						// A saved pre-manifest request contains the signals only in its payload.
						saved := stopTestRelay(t, st)
						for token := range supervisequeue.OpenStops(saved.LegacyBackground) {
							var fields []string
							requireSupervisionOK(t, json.Unmarshal([]byte(strings.TrimPrefix(token, "stop/v1:")), &fields))
							raw, err := json.Marshal(fields[:12])
							requireSupervisionOK(t, err)
							delete(saved.LegacyBackground, token)
							saved.LegacyBackground["stop/v1:"+string(raw)] = false
						}
						requireSupervisionOK(t, st.PutSetting(ctx, relayKey, saved))
					}
					simulateSupervisionRestart(t, s)
					if control {
						s.stopSuperviseTimers()
						s.notePersonaAssignment(ctx, "box", lead, time.Now().Add(-time.Minute))
						s.noteOwnerInstruction(ctx, SessionRef{MachineID: "box", SessionID: lead}, "Verify the result.", assistantwire.OwnerInputApp, "fresh", time.Now())
						work := func() *ownerSessionWork { return todoNow(s, root.ID).Supervision.ownerSessionWork("box", lead) }
						before := work()
						failSupervisionIf(t, before == nil || before.Instruction == nil || !before.Instruction.NeedsReport, "missing owner instruction")
						at := before.AssignedAt
						image := stopTestRelay(t, st)
						for i, response := range []string{"old-hub", "leader-cut-pending", "leader-cut-sent", "retire"} {
							outcome = response
							requireSupervisionOK(t, st.PutSetting(ctx, relayKey, image))
							simulateSupervisionRestart(t, s)
							s.reconcileStops(ctx)
							want := 1
							if i >= 2 {
								want = 0
							}
							if queries != i+1 || readOpen() != want || attempts != 0 || !work().AssignedAt.Equal(at) || !work().Instruction.NeedsReport {
								t.Errorf("%s: queries=%d open=%d sends=%d assigned=%t needs report=%t", response, queries, readOpen(), attempts, !work().AssignedAt.Equal(at), work().Instruction.NeedsReport)
							}
						}
						return
					}
					switch mode {
					case "leader-cut-sent":
						requireSupervisionOK(t, s.call(ctx, "box", DeviceSessionSendOnce, map[string]any{"session_id": lead, "client_msg_id": id, "text": body}, &todoNodeReceipt{}))
					case "leader-cut-moved":
						_, _, err := s.transferTaskLocked(ctx, todoNow(s, g.Todo), "conv1", "")
						requireSupervisionOK(t, err)
					case "leader-cut-stale":
						agents[1].PendingInteractions = 1
						f.setSessions("box", agents...)
					case "leader-cut-ordinary", "leader-cut-stop":
						_, _, err := s.transferTaskLocked(ctx, todoNow(s, batch[1].Todo), "conv1", "")
						requireSupervisionOK(t, err)
					case "leader-cut-withdraw":
						setAutoSupervisionQuietly(t, s, false)
						s.syncAutoSupervision(ctx)
						synctest.Wait()
						failSupervisionIf(t, len(storedSupervisePending(t, s)) != 0, "withdrawal did not finish")
						simulateSupervisionRestart(t, s)
						setAutoSupervisionQuietly(t, s, true)
						s.signal(superviseSignal{Kind: sigReport, Report: upReportBlocked, Todo: root.ID, Key: "new", Detail: "unrelated blocker"})
					case "leader-cut-slow":
						s.stopSuperviseTimers() // Drive both passes explicitly while the probe advances the clock.
						f.beforeNodeCall(DeviceSessionItems, func(call context.Context, _ DeviceCall) error {
							probed = true
							select {
							case <-time.After(1200 * time.Millisecond):
								return nil
							case <-call.Done():
								return call.Err()
							}
						})
					}
					s.superviseTimes.urgent = 10 * time.Second
					for round, response := range queuetest.RecoveryReplies(mode) {
						outcome = response
						simulateSupervisionRestart(t, s)
						s.restoreSupervisePending(ctx)
						if round == 0 && (mixed || mode == "leader-cut-pending" || mode == "leader-cut-sent" || mode == "leader-cut-ordinary") {
							if mode == "leader-cut-ordinary" {
								s.signal(batch[1]) // the same key now belongs to the new assignment
							}
							extra := batch[1]
							extra.Key += "-next"
							extra.Detail = "second distinct blocker"
							s.signal(extra)
							if restart {
								extra.Key, extra.Detail = extra.Key+"-third", "third distinct blocker"
								s.signal(extra)
							}
						}
						s.sendDigest(ctx)
						advanceStop(s.superviseTimings().urgent)
						if mixed || legacy {
							pending := storedSupervisePending(t, s)[batch[1].id()].Key
							queuetest.CheckReports(t, stopLeaderMessages(f, lead), batch[1].Detail, mode, outcome, restart)
							held := legacy && outcome != "retire" && outcome != "leader-cut-sent"
							failSupervisionIf(t, legacy && queries == 0 || (pending == batch[1].Key) != held || round != 2 && (readOpen() != 0) != held || outcome == "retire" && !retired, "round=%d queries=%d pending=%q open=%d retired=%t", round, queries, pending, readOpen(), retired)
						}
						if mode == "leader-cut-ordinary" {
							queuetest.CheckReassigned(t, assistantSendsTo(f, "conv1"), batch[1].Detail)
						}
					}
					if legacy {
						return
					}
					if mode == "leader-cut-stale" || mode == "leader-cut-withdraw" {
						for token := range supervisequeue.OpenStops(stopTestRelay(t, st).LegacyBackground) {
							failSupervisionIf(t, strings.Contains(token, body), "invalid request retains replay authority: calls=%d", attempts)
						}
						failSupervisionIf(t, attempts != 0, "revoked leader request sent %d times", attempts)
						return
					}
					if mode == "leader-cut-drop" {
						failSupervisionIf(t, attempts != 1 || readOpen() != 1, "lost response: calls=%d open=%d", attempts, readOpen())
						f.setItems(proto.Item{Kind: proto.KindText, Role: "user", ClientMsgID: id, Text: body, Seq: 1, TS: time.Now()})
						s.sendDigest(ctx)
						advanceStop(s.superviseTimings().urgent)
					}
					after := stopTestHistory(t, st)
					_, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
					receipt := after[supervisequeue.ReceiptSlot(g.Todo, list[0].Recipient)]
					if split {
						failSupervisionIf(t, !retired || accepted != 1 || identity == id || !strings.Contains(delivered, "all participants") || strings.Contains(delivered, "sibling report") || receipt.Hash != hash || storedSupervisePending(t, s)[g.id()].Key != "", "split retired=%t accepted=%d confirmed=%t", retired, accepted, receipt.Hash == hash)
						return
					}
					if mode == "leader-cut-drop" {
						failSupervisionIf(t, attempts != 1 || readOpen() != 0 || receipt.Hash != hash || storedSupervisePending(t, s)[g.id()].Key != "", "late receipt: calls=%d open=%d confirmed=%t", attempts, readOpen(), receipt.Hash == hash)
						return
					}
					failSupervisionIf(t, mode == "leader-cut-slow" && !probed || accepted != 1 || delivered != body || identity != id || receipt.Hash != hash || readOpen() != 0 || storedSupervisePending(t, s)[g.id()].Key != "", "leader replay delivered=%d original=%t matched=%t open=%d confirmed=%t pending=%t", accepted, delivered == body, identity == id, readOpen(), receipt.Hash == hash, storedSupervisePending(t, s)[g.id()].Key != "")
					return
				}
				if mode == "leader-late-old-key" {
					b := &s.supervise
					b.dedupMu.Lock()
					entries, list, _ := s.selectDigestEntries(ctx, batch, "", time.Now(), time.Time{}, true)
					reserve := func(list []superviseSignal) []superviseSignal {
						_, out, _, err := s.reserveSupervision(ctx, entries, list, time.Now())
						requireSupervisionOK(t, err)
						failSupervisionIf(t, len(out) != 1, "missing leader reservation")
						return out
					}
					first := reserve(list)
					newer := slices.Clone(first)
					newer[0].Key += "-newer"
					second := reserve(newer)
					s.finishLeaderDelivery(ctx, second, second, second)
					s.leaderDelivered(ctx, root.Agents[0], entries, first, first, first)
					b.dedupMu.Unlock()
					s.reconcileStops(ctx)
					simulateSupervisionRestart(t, s)
					b.dedupMu.Lock()
					_, duplicate, _, err := s.reserveSupervision(ctx, entries, second, time.Now())
					slot, hash := digestFingerprint(entries[0], second[0])
					fp := b.dedup[slot]
					receipt := b.dedup[supervisequeue.ReceiptSlot(worker.ID, second[0].Recipient)]
					b.dedupMu.Unlock()
					requireSupervisionOK(t, err)
					failSupervisionIf(t, len(duplicate) != 0 || fp.Hash != hash || fp.Key != "" || receipt.Hash != hash || !receipt.At.Equal(second[0].Generation), "late callback replaced newer receipt, duplicate=%d", len(duplicate))
					return
				}
				probe := mode == "leader-queued" || mode == "leader-doubt-restart" || mode == "leader-bare-timeout" || mode == "leader-link-loss" || mode == "leader-decode"
				if mode == "leader-decode" {
					for _, method := range []string{DeviceSessionSend, DeviceSessionSendOnce} {
						f.answerNode(method, func(string, json.RawMessage) (any, error) { return []string{"accepted"}, nil })
					}
				}
				var clientID string
				var bodies []string
				started := time.Now()
				blocked := atomic.Bool{}
				var failures atomic.Int32
				if mode == "leader-refusal-cleanup" || mode == "leader-busy" {
					s.superviseTimes.urgent = time.Second
				}
				if mode == "leader-refusal-cleanup" {
					st := s.store()
					fault := &storeOver{Store: st, putSetting: func(ctx context.Context, key string, v any) error {
						if key == relayKey && blocked.Load() && len(supervisequeue.OpenStops(v.(relayState).LegacyBackground)) == 0 && blocked.Swap(false) {
							failures.Add(1)
							return errors.New("refused attempt cleanup interrupted")
						}
						return st.PutSetting(ctx, key, v)
					}}
					s.setStore(func() Store { return fault })
				}
				if mode == "leader-ack" {
					st := s.store()
					fault := &storeOver{Store: st, putSetting: func(ctx context.Context, key string, v any) error {
						if key == superviseDedupKey && blocked.Load() {
							failures.Add(1)
							return errors.New("lost leader ACK")
						}
						return st.PutSetting(ctx, key, v)
					}}
					s.setStore(func() Store { return fault })
				}
				for _, method := range []string{DeviceSessionSend, DeviceSessionSendOnce} {
					f.beforeNodeCall(method, func(_ context.Context, p DeviceCall) error {
						var params map[string]any
						if err := json.Unmarshal(p.Params, &params); err != nil {
							return err
						}
						f.mu.Lock()
						bodies = append(bodies, fmt.Sprint(params["text"]))
						f.mu.Unlock()
						if mode == "leader-busy" && len(bodies) == 1 {
							return &rpc.Error{Code: "busy"}
						}
						if mode == "leader-refusal-cleanup" && len(bodies) == 1 {
							blocked.Store(true)
							return &rpc.Error{Code: proto.CodeOrchestratorOverrideUnsupported, Message: "refused", Data: json.RawMessage(`{"delivered":"none"}`)}
						}
						if probe && len(bodies) > 1 {
							return nil
						}
						if mode == "leader-slow" || probe {
							clientID, _ = params["client_msg_id"].(string)
							switch mode {
							case "leader-queued":
								return &rpc.Error{Code: "node_restarting", Data: json.RawMessage(`{"queued":true}`)}
							case "leader-bare-timeout":
								return context.DeadlineExceeded
							case "leader-link-loss":
								return rpc.ErrDropped
							case "leader-decode":
								return nil
							}
							<-time.After(time.Minute)
							return &rpc.Error{Code: "timeout", Message: "uncertain", Data: json.RawMessage("{\"delivered\":\"unknown\"}")}
						}
						if len(bodies) == 1 {
							return &rpc.Error{Code: proto.CodeAgentStopped, Message: "stopped", Data: json.RawMessage("{\"delivered\":\"none\"}")}
						}
						return nil
					})
				}
				s.supervise.mu.Lock()
				for _, x := range batch {
					delete(s.supervise.pending, x.id())
					s.supervise.sent[x.id()] = x.Key
				}
				s.supervise.mu.Unlock()
				s.supervise.dedupMu.Lock()
				s.deliverToLeaderAgent(ctx, root.Agents[0], batch, "", time.Now(), time.Time{})
				s.supervise.dedupMu.Unlock()
				synctest.Wait()
				f.mu.Lock()
				first := slices.Clone(bodies)
				f.mu.Unlock()
				failSupervisionIf(t, len(first) != 1 || strings.Count(first[0], "all participants") != 1 || strings.Contains(first[0], "waiting for access") != mixed, "first: %q", first)
				if mode == "leader-busy" || mode == "leader-refusal-cleanup" {
					failSupervisionIf(t, mode != "leader-busy" && failures.Load() != 1 || storedSupervisePending(t, s)[g.id()].Key != g.Key, "missing failed cleanup or pending retry")
					s.superviseTimes = shortSuperviseTimings
					if restart || mode == "leader-busy" {
						simulateSupervisionRestart(t, s)
						setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
						s.restoreSupervisePending(ctx)
					}
					f.setItems()
					for range 4 {
						advanceStop(time.Second)
						s.sendDigest(ctx)
						synctest.Wait()
					}
					recovered := len(bodies) == 2 && storedSupervisePending(t, s)[g.id()].Key == ""
					simulateSupervisionRestart(t, s)
					s.signal(g)
					s.sendDigest(ctx)
					synctest.Wait()
					state := stopTestRelay(t, s.store())
					history := stopTestHistory(t, s.store())
					_, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
					receipt := history[supervisequeue.ReceiptSlot(worker.ID, worker.Supervision.SupervisorSource+":"+worker.Supervision.Supervisor)]
					open := len(supervisequeue.OpenStops(state.LegacyBackground))
					failSupervisionIf(t, !recovered || len(bodies) != 2 || f.sentTo("conv1") != 0 || open != 0 || receipt.Hash != hash || state.SupervisePending[g.id()].Key != "", "refusal recovery attempts=%d open=%d confirmed=%t", len(bodies), open, receipt.Hash == hash)
					return
				}
				if probe {
					stop()
					synctest.Wait()
					simulateSupervisionRestart(t, s)
					runAgain, cancel := context.WithCancel(ctx)
					defer cancel()
					s.running.Store(&runAgain)
					setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
					s.superviseTimes = shortSuperviseTimings
					s.restoreSupervisePending(ctx)
					s.signal(g)
					s.sendDigest(ctx)
					synctest.Wait()
					state := stopTestRelay(t, s.store())
					open := len(supervisequeue.OpenStops(state.LegacyBackground))
					failSupervisionIf(t, len(bodies) != 1 || open != 1, "before evidence after restart, attempts=%d open=%d", len(bodies), open)
					f.setItems(proto.Item{Kind: proto.KindText, Role: "user", Seq: 1, ClientMsgID: clientID, Text: first[0], TS: started})
					advanceStop(s.superviseTimings().urgent)
					s.sendDigest(ctx)
					synctest.Wait()
					history := stopTestHistory(t, s.store())
					_, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
					receipt := history[supervisequeue.ReceiptSlot(worker.ID, worker.Supervision.SupervisorSource+":"+worker.Supervision.Supervisor)]
					state = stopTestRelay(t, s.store())
					failSupervisionIf(t, len(supervisequeue.OpenStops(state.LegacyBackground)) != 0 || clientID == "" || receipt.Hash != hash || len(bodies) != 1 || storedSupervisePending(t, s)[g.id()].Key != "", "leader restart failed to settle, attempts=%d confirmed=%t", len(bodies), receipt.Hash == hash)
					return
				}
				if mode == "leader-slow" {
					f.setItems(proto.Item{Kind: proto.KindText, Role: "user", Seq: 1, Text: bodies[0], TS: started})
					advanceStop(s.leaderResumeTime())
					history := stopTestHistory(t, s.store())
					_, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
					confirmed := false
					for _, fp := range history {
						confirmed = confirmed || fp.Hash == hash && fp.Key == ""
					}
					failSupervisionIf(t, !confirmed || storedSupervisePending(t, s)[g.id()].Key != "" || len(bodies) != 1, "slow RPC receipt lost, attempts=%d", len(bodies))
					return
				}
				if mode == "leader-retry-route" {
					s.todos.mu.Lock()
					v := s.todos.todos[worker.ID].Supervision
					v.Supervisor, v.SupervisorSource = "conv1", "explicit"
					s.todos.mu.Unlock()
					requireSupervisionOK(t, s.retargetPendingAsksLocked(ctx, leaderRef("box", lead), "conv1", map[string]bool{worker.ID: true}))
					advanceStop(s.leaderResumeTime())
					failSupervisionIf(t, len(bodies) != 2 || !strings.Contains(bodies[1], "sibling report") || strings.Contains(bodies[1], "all participants") || storedSupervisePending(t, s)[batch[1].id()].Key != "" || s.supervise.pending[g.id()].To != "conv1", "old leader retry misrouted: %q", bodies)
					return
				}
				if mode == "leader-ack" {
					blocked.Store(true)
					advanceStop(s.leaderResumeTime())
					failSupervisionIf(t, len(bodies) != 2 || failures.Load() == 0 || storedSupervisePending(t, s)[g.id()].Key != "", "retry or failure missing")
					blocked.Store(false)
					setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
					s.superviseTimes = shortSuperviseTimings
					simulateSupervisionRestart(t, s)
					s.signal(g)
					s.sendDigest(ctx)
					synctest.Wait()
					failSupervisionIf(t, len(bodies) != 2 || storedSupervisePending(t, s)[g.id()].Key != "", "delivered retry repeated after restart: %d", len(bodies))
					return
				}
				agents[1].PendingInteractions = 1
				f.setSessions("box", agents...)
				advanceStop(s.leaderResumeTime())
				failSupervisionIf(t, len(bodies) != 1+map[bool]int{true: 1}[mixed] || storedSupervisePending(t, s)[g.id()].Key != "" || s.supervise.sent[g.id()] == g.Key, "retry: %q", bodies)
				if mixed {
					failSupervisionIf(t, strings.Contains(bodies[1], "all participants") || strings.Contains(bodies[1], g.Detail) || strings.Count(bodies[1], "waiting for access") != 1, "mixed retry: %s", bodies[1])
				}
				for _, x := range batch {
					failSupervisionIf(t, storedSupervisePending(t, s)[x.id()].Key == x.Key, "unsettled %s", x.Kind)
				}
				return
			}
			s.signal(g)
			f.mu.Lock()
			f.sessionsFail["box"] = 100
			f.mu.Unlock()
			s.sendDigest(ctx)
			failSupervisionIf(t, !storedSupervisePending(t, s)[g.id()].hold.Pending(time.Now()), "unknown did not retry")
			f.mu.Lock()
			f.sessionsFail["box"] = 0
			f.sessions["box"][1].PendingInteractions = 1
			f.mu.Unlock()
			if mode == "mixed" {
				report := superviseSignal{Kind: sigReport, Report: upReportBlocked, Todo: worker.ID, Key: "access", Detail: "waiting for access", Machine: "box", Session: agents[1].SessionID}
				report.hold, report.NotBefore = report.hold.DeferUntil(time.Now().Add(s.superviseTimings().urgent), time.Time{})
				s.signal(report)
			}
			advanceStop(s.superviseTimings().urgent)
			before := stopLeaderMessages(f, lead)
			failSupervisionIf(t, len(before) != map[string]int{"mixed": 1, "all": 0}[mode] || storedSupervisePending(t, s)[g.id()].Key != "", "stale batch %v", before)
			agents[1].PendingInteractions = 0
			f.setSessions("box", agents...)
			for range 2 {
				s.signal(g)
				s.sendDigest(ctx)
				synctest.Wait()
			}
			got := stopLeaderMessages(f, lead)
			failSupervisionIf(t, len(got) != len(before)+1 || strings.Count(strings.Join(got, "\n"), "all participants") != 1, "leader sends %v", got)
		})
	}
}

func TestAllStoppedRetirement(t *testing.T) {
	for _, mode := range []string{"cas-ack-same-key-generation", "ack-cas", "ack-lineage", "cas-replace", "cas-delay"} {
		runBubble(t, mode, func(t *testing.T) {
			ctx, st := context.Background(), newCASTestStore()
			f := newFakeHub()
			f.ownModels = true
			s := newQuietServiceOnHub(t, f, st, shortSuperviseTimings, Options{})
			old := superviseSignal{Kind: sigAllStopped, Todo: "task", Key: "old", At: time.Now().UTC()}
			id := old.id()
			newer := old
			newer.Key, newer.To, newer.PendingPredecessors = "new", "side", []string{"old", "other"}
			newer.hold, newer.NotBefore = newer.hold.DeferUntil(time.Now().Add(time.Hour), time.Time{})
			put := func(g superviseSignal) {
				requireSupervisionOK(t, st.PutSetting(ctx, relayKey, relayState{SupervisePending: map[string]superviseSignal{id: g}}))
			}
			conflict := mode == "cas-ack-same-key-generation"
			if conflict {
				old.To, old.Generation = "old-owner", old.At
				newer.Key, newer.Generation = old.Key, old.At.Add(time.Second)
				newer.PendingPredecessors = []string{"other"}
				newer.hold = newer.hold.Retry(time.Now(), 2*time.Hour)
			} else if strings.HasPrefix(mode, "cas-") {
				old.Key = "w@2020-01-01T00:00:00Z"
				local, current := old, old
				if mode == "cas-replace" {
					local.Key, current.Key = "w@2020-01-01T00:01:00Z", "w@2020-01-01T00:02:00Z"
				}
				put(old)
				simulateSupervisionRestart(t, s)
				s.restoreSupervisePending(ctx)
				now := time.Now()
				current.To, current.PendingPredecessors = "side", []string{"prior", old.Key}
				if mode == "cas-delay" {
					current.PendingPredecessors = []string{"prior"}
				}
				current.hold, current.NotBefore = current.hold.DeferUntil(now.Add(time.Hour), time.Time{})
				local.hold = local.hold.Retry(now, 2*time.Hour)
				writes := 0
				st.compare = func(_ context.Context, key string, _ int64, _ any) error {
					if key == relayKey {
						writes++
						if writes == 1 {
							put(current)
						}
					}
					return nil
				}
				s.signal(local)
				if mode == "cas-delay" {
					current.hold = current.hold.Later(local.hold)
				}
				got := storedSupervisePending(t, s)[id]
				failSupervisionIf(t, writes < 2 || !settingJSONEqual(got, current) || !settingJSONEqual(s.supervise.pending[id], current), "conflict writes=%d key=%s target=%s due=%v prior=%v", writes, got.Key, got.To, got.hold.Due(got.NotBefore), got.PendingPredecessors)
				return
			}
			if mode == "ack-cas" || conflict {
				put(old)
			} else {
				put(newer)
			}
			simulateSupervisionRestart(t, s)
			s.restoreSupervisePending(ctx)
			failSupervisionIf(t, s.supervise.pending[id].Key == "", "cold read missed fixture")
			writes := 0
			st.compare = func(_ context.Context, key string, _ int64, _ any) error {
				if key == relayKey {
					writes++
					if writes == 1 {
						return errors.New("retire first write")
					}
					if (mode == "ack-cas" || conflict) && writes == 2 {
						put(newer)
					}
				}
				return nil
			}
			s.ackSupervisePending([]superviseSignal{old})
			advanceStop(s.superviseTimings().urgent)
			if conflict {
				got := storedSupervisePending(t, s)[id]
				failSupervisionIf(t, writes < 3 || !settingJSONEqual(got, newer) || !settingJSONEqual(s.supervise.pending[id], newer), "old ACK removed reassignment, writes=%d target=%q generation=%v", writes, got.To, got.Generation)
				s.ackSupervisePending([]superviseSignal{old})
				failSupervisionIf(t, !settingJSONEqual(storedSupervisePending(t, s)[id], newer), "retry deleted new owner")
			}
			if mode == "ack-lineage" {
				failSupervisionIf(t, !slices.Equal(s.supervise.pending[id].PendingPredecessors, []string{"other"}), "old ancestor still live")
				s.signal(newer) // stale observation and late checkpoint both carry the retired predecessor
				s.supervise.mu.Lock()
				s.checkpointDigestLocked(newer, time.Now())
				s.supervise.mu.Unlock()
			}
			simulateSupervisionRestart(t, s)
			s.restoreSupervisePending(ctx)
			newer.PendingPredecessors = []string{"other"}
			got := storedSupervisePending(t, s)[id]
			failSupervisionIf(t, writes < 3 || !settingJSONEqual(got, newer), "writes=%d pending=%+v want %+v", writes, got, newer)
		})
	}
}

type stopFence func() context.Context

func (f stopFence) Context() context.Context { return f() }

func TestAllStoppedJournal(t *testing.T) {
	t.Run("settlement-lock-revoke", func(t *testing.T) {
		ctx := context.Background()
		s, _ := newQuietServiceOn(t, &memStore{})
		b := &s.supervise
		g := superviseSignal{Kind: sigAllStopped, Todo: "held", Key: "one", Generation: time.Now().UTC()}
		slot, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
		requireSupervisionOK(t, s.store().PutSetting(ctx, superviseDedupKey, map[string]superviseFingerprint{slot: stampStop(g.Todo, g.Key, hash, g.Generation)}))
		requireSupervisionOK(t, s.legacyBackgroundTold().Register(ctx, func(book map[string]bool) bool {
			recordStops(book, supervisequeue.ReleaseStop, []superviseSignal{g}, "", relayMsg{}, "")
			return true
		}))
		lease, revoke := context.WithCancel(ctx)
		defer revoke()
		s.writerLease.SetFence(stopFence(func() context.Context { return lease }))
		b.mu.Lock()
		b.init()
		b.sent[g.id()] = g.Key
		done := make(chan bool, 1)
		go func() { done <- s.reconcileStops(ctx) }()
		// The scheduler stays busy through revocation. A settlement must return independently.
		limit, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		returned := false
		select {
		case <-done:
			returned = true
		case <-limit.Done():
		}
		revoke()
		b.mu.Unlock()
		if !returned {
			<-done
		}
		b.mu.Lock()
		marked := b.sent[g.id()] == g.Key
		b.mu.Unlock()
		state := stopTestRelay(t, s.store())
		failSupervisionIf(t, !returned || !marked || len(supervisequeue.OpenStops(state.LegacyBackground)) != 1, "returned while locked=%t, sent retained=%t", returned, marked)
	})
	for _, mode := range []string{"refusal-direct", "refusal-queued", "doubt-window", "doubt-pages", "blocked-batch", "blocked-resume", "move-committed-prefix", "move-release-replay", "legacy-cycle-nine", "legacy-cycle-ten", "legacy-cycle-terminal", "legacy-cycle-missing", "transfer-return-checkpoint-retry", "update-retry", "direction-intent", "untried-return", "side-snapshot", "transfer-cold-inflight-floor", "transfer-stale-slot", "move-cycle", "settlement-slow-sibling", "transfer-bootstrap-noop", "queued-assignment-roundtrip", "move-chain", "deferred-read", "deferred-write", "settlement-context", "upgrade-history", "upgrade-legacy", "upgrade-cache", "tried-move"} {
		runStopRecovery(t, mode, func(t *testing.T, reverse bool) {
			ctx, now := context.Background(), time.Now().UTC()
			f := newFakeHub()
			f.sessions["box"], f.settings, f.ownModels = nil, &Settings{Timezone: "Asia/Shanghai"}, true
			s, task := newSupervisedServiceOnHub(t, f, newOutagePlanStore(), Options{})
			s.noBackground = false
			presenceTimes(t, 0, 0)
			ownerTurnTimes(t, 0, 0)
			s.superviseTimes.urgent = time.Second
			now = time.Now().UTC()
			to := withBackgroundBG1(t, s, f)
			at := now.Add(-time.Hour)
			agent := proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: at, StateSince: at}
			f.setSessions("box", agent)
			g, ok := allStoppedSignal(task, nil, []proto.Session{agent}, now)
			failSupervisionIf(t, !ok, "missing stop")
			g.To = to
			b, st := &s.supervise, s.store()
			id := g.id()
			slot, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
			read := func(k string) superviseFingerprint {
				book := stopTestHistory(t, st)
				return book[k]
			}
			open := func() int {
				state := stopTestRelay(t, st)
				return len(supervisequeue.OpenStops(state.LegacyBackground))
			}
			send := func() { s.signal(g); s.sendDigest(ctx); synctest.Wait() }
			drain := func() { s.drainRelays("server", listRound(f, to, proto.StatusIdle, false)); synctest.Wait() }
			report := superviseSignal{Kind: sigReport, Todo: task.ID, To: to, Report: upReportBlocked, Key: "access", Detail: "waiting for access", Machine: "box", Session: "s1"}
			update := mode == "update-retry"
			untried := mode == "untried-return"
			double := mode == "transfer-return-checkpoint-retry" || update
			cold := mode == "transfer-cold-inflight-floor"
			if mode == "transfer-bootstrap-noop" || mode == "transfer-stale-slot" || mode == "queued-assignment-roundtrip" || double || cold || untried || mode == "direction-intent" || mode == "side-snapshot" {
				reload := func() {
					live := todoNow(s, task.ID)
					live.Supervision = supervisionFromRow(live.Supervision.row(task.ID))
					simulateSupervisionRestart(t, s)
					s = newQuietServiceOnHub(t, f, st, shortSuperviseTimings, Options{})
					s.noBackground = false
					b = &s.supervise
					installStaleTestTodo(s, live)
				}
				assign := func(target string) {
					_, _, err := s.updateSupervision(ctx, task.ID, func(v *Supervision) bool { v.Supervisor, v.SupervisorSource = target, "explicit"; return true })
					requireSupervisionOK(t, err)
				}
				assign("conv1")
				g.To = "conv1"
				assignment := supervisequeue.AssignmentSlot(task.ID)
				receipt := supervisequeue.ReceiptSlot(task.ID, "explicit:conv1")

				if mode == "direction-intent" || mode == "side-snapshot" {
					_, _, err := s.transferTaskLocked(ctx, task, "side", "")
					requireSupervisionOK(t, err)
					prior := todoNow(s, task.ID)
					old := prior.Supervision.transferID
					var done chan struct{}
					if mode == "direction-intent" {
						n, err := (directionHandoffHost{s: s}).TransferSupervision(ctx, "side", "conv1", "server", now)
						requireSupervisionOK(t, err)
						failSupervisionIf(t, n != 1, "moved %d tasks", n)
					} else {
						b.routingMu.Lock()
						done = make(chan struct{})
						go func() { defer close(done); s.moveHandoverAsks(ctx, prior, "gone", "side") }()
						// Wait for the old handoff to reach the lock before the winning commit.
						for spins := 0; !slices.ContainsFunc(goroutineStacks(), func(stack string) bool {
							return strings.Contains(stack, ".moveHandoverAsks(") && strings.Contains(stack, "sync.(*RWMutex).Lock")
						}); spins++ {
							if spins == 10000 {
								b.routingMu.Unlock()
								t.Fatal("stale handoff did not reach the routing lock")
							}
							runtime.Gosched()
						}
						_, _, err = s.transferTaskLocked(ctx, task, "conv1", "")
						requireSupervisionOK(t, err)
					}
					live := todoNow(s, task.ID)
					epoch := read(assignment)
					g.Recipient = "explicit:conv1"
					if done == nil {
						send()
					} else {
						b.dedupMu.Lock()
						_, first, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{{Kind: g.Kind}}, []superviseSignal{g}, now)
						requireSupervisionOK(t, err)
						s.ackSupervisionDedupLocked(ctx, first)
						b.dedupMu.Unlock()
					}
					marker := read(receipt)
					sent := f.sentTo("conv1")
					failSupervisionIf(t, marker.Hash != hash || done == nil && sent != 1, "missing new supervisor receipt")
					if done != nil {
						b.routingMu.Unlock()
						<-done
					}
					settled := s.reconcileStops(ctx)
					after := read(assignment)
					reload()
					_, _, err = s.transferTaskLocked(ctx, live, "conv1", "")
					requireSupervisionOK(t, err)
					send()
					failSupervisionIf(t, !settled || old == "" || live.Supervision.transferID == old || epoch.Hash != live.Supervision.transferID || epoch.Key != "conv1" || supervisorOf(todoNow(s, task.ID)) != "conv1" || after != epoch || read(assignment) != epoch || read(receipt) != marker || f.sentTo("conv1") != sent || open() != 0, "handoff owner=%s stable=%t fresh=%t repeated=%d", after.Key, read(assignment) == epoch, live.Supervision.transferID != old, f.sentTo("conv1"))
					return
				}
				if mode == "transfer-stale-slot" || double || untried {
					transfer := func(target string) error {
						if update {
							if target == "side" {
								(&todoEventEnv{todoEnv: &todoEnv{t: t, s: s, f: f}}).leaders(target)
								f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true}, proto.Session{SessionID: target, MachineID: "server", Assistant: true})
							}
							out, err := s.toolTodoUpdate(ctx, "server", "conv1", json.RawMessage(fmt.Sprintf(`{"id":%q,"direction_id":%q,"transfer_supervision":true}`, task.ID, target)))
							if strings.Contains(out, "pending card checkpoint failed") {
								return errors.New(out)
							}
							return err
						}
						_, _, err := s.transferTaskLocked(ctx, task, target, "")
						return err
					}
					if untried {
						to = g.To
						listRound(f, to, proto.StatusWorking, false)
						g.Recipient = "explicit:" + to
						_, first, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{{Kind: g.Kind}}, []superviseSignal{g}, now)
						requireSupervisionOK(t, err)
						failSupervisionIf(t, len(first) != 1, "initial reservation missing")
						msg := digestRelayMsg(first, now)
						msg.Text, msg.Signals = "untried stop", encodeDigestSignals(first)
						failSupervisionIf(t, s.queueRelay(to, msg) != 1, "initial queue admission failed")
					} else {
						send()
					}
					_, _, initialErr := s.transferTaskLocked(ctx, task, g.To, "")
					requireSupervisionOK(t, initialErr)
					failSupervisionIf(t, !s.reconcileStops(ctx) || open() != 0, "initial receipt still open")
					before, old := read(receipt), read(assignment)
					if untried {
						checkSupervisionQueue(t, s, to, 1)
						failSupervisionIf(t, !queuedRelays(s, to)[0].TriedAt.IsZero() || f.sentTo(to) != 0, "expected untried stop")
					} else {
						failSupervisionIf(t, old.Key != g.To || before.Hash != hash || f.sentTo(g.To) != 1, "missing original owner or receipt")
					}
					var failed atomic.Int32
					limit := int32(1)
					if double {
						limit++
					}
					fault := &storeOver{Store: st, putSetting: func(ctx context.Context, k string, v any) error {
						if k == relayKey && len(supervisequeue.OpenStops(v.(relayState).LegacyBackground)) > 0 && failed.Load() < limit {
							failed.Add(1)
							return errors.New("outbound checkpoint interrupted")
						}
						return st.PutSetting(ctx, k, v)
					}}
					s.setStore(func() Store { return fault })
					err := transfer("side")
					live, ok := s.todoNow(task.ID)
					failSupervisionIf(t, failed.Load() != 1 || err == nil || !strings.Contains(err.Error(), "pending card checkpoint failed") || !ok || supervisorOf(live) != "side" || read(assignment) != old || open() != 0, "partial transfer owner=%q open=%d error=%v", supervisorOf(live), open(), err)

					if untried {
						reserved, _ := supervisequeue.StopFingerprint(task.ID, to, g.Key)
						before := read(reserved)
						requireSupervisionOK(t, transfer(to))
						drain()
						s.sendDigest(ctx)
						synctest.Wait()
						s.reconcileStops(ctx)
						confirmed := read(receipt)
						reload()
						send()
						failSupervisionIf(t, before.Key != g.Key || confirmed.Hash != hash || !confirmed.At.After(read(assignment).At) || read(receipt) != confirmed || f.sentTo(to) != 1 || s.queuedFor(to) != 0 || open() != 0 || storedSupervisePending(t, s)[id].Key != "", "return reservation=%t sent=%d confirmed=%t open=%d", before.Key == g.Key, f.sentTo(to), confirmed.Hash == hash, open())
						return
					}
					if double {
						err = transfer(g.To)
						failSupervisionIf(t, failed.Load() != 2 || err == nil || !strings.Contains(err.Error(), "pending card checkpoint failed") || supervisorOf(todoNow(s, task.ID)) != g.To || read(assignment) != old || open() != 0, "return checkpoint failure missing: %v", err)
					}
					if double && reverse {
						reload()
					} else if reverse {
						simulateSupervisionRestart(t, s)
					}
					requireSupervisionOK(t, transfer(g.To))
					epoch := read(assignment)
					requireSupervisionOK(t, transfer(g.To))
					if reverse {
						simulateSupervisionRestart(t, s)
					}
					send()
					after := read(receipt)
					failSupervisionIf(t, !epoch.At.After(before.At) || !after.At.After(epoch.At) || after.Hash != hash || f.sentTo(g.To) != 2, "stale assignment suppressed return, sends=%d epoch=%v before=%v", f.sentTo(g.To), epoch.At, before.At)
					simulateSupervisionRestart(t, s)
					requireSupervisionOK(t, transfer(g.To))
					send()
					if update {
						requireSupervisionOK(t, transfer(g.To))
					}
					failSupervisionIf(t, read(assignment) != epoch || read(receipt) != after || f.sentTo(g.To) != 2 || open() != 0, "repeat transfer changed receipt")
					return
				}
				if mode == "transfer-bootstrap-noop" {
					send()
					before := read(receipt)
					failSupervisionIf(t, read(assignment).Key != "" || before.Hash != hash || f.sentTo("conv1") != 1 || b.sent[id] != g.Key, "missing original delivery")
					_, _, err := s.transferTaskLocked(ctx, task, "conv1", "")
					requireSupervisionOK(t, err)
					failSupervisionIf(t, read(assignment).At.After(before.At) || b.sent[id] != g.Key, "same owner advanced epoch or cleared sent")
					simulateSupervisionRestart(t, s)
					send()
					failSupervisionIf(t, read(receipt) != before || f.sentTo("conv1") != 1, "bootstrap repeated delivery")
					return
				}
				g.Recipient = "explicit:conv1"
				if cold {
					now = now.Add(time.Hour)
				}
				b.dedupMu.Lock()
				entries := []prompts.SuperviseEntry{{Kind: g.Kind}}
				_, first, _, err := s.reserveSupervision(ctx, entries, []superviseSignal{g}, now)
				b.dedupMu.Unlock()
				requireSupervisionOK(t, err)
				msg := digestRelayMsg(first, now)
				msg.Text, msg.Signals, msg.OnceID, msg.TriedAt, msg.DoubtedAt = "old stop", encodeDigestSignals(first), "outbound", now, now
				failSupervisionIf(t, s.queueRelay(g.To, msg) != 1, "old admission")
				if cold {
					if reverse {
						requireSupervisionOK(t, st.PutSetting(ctx, superviseDedupKey, map[string]superviseFingerprint{}))
					}
					reload()
					failSupervisionIf(t, !b.lastStopReservation.IsZero() || !time.Now().Before(first[0].Generation), "expected a cold manager with a rolled-back clock")
				}
				for _, target := range []string{"side", "conv1"} {
					if cold {
						_, _, err := s.transferTaskLocked(ctx, task, target, "")
						requireSupervisionOK(t, err)
						continue
					}
					assign(target)
					requireSupervisionOK(t, s.retargetPendingAsksLocked(ctx, "", target, map[string]bool{g.Todo: true}))
				}
				checkSupervisionQueue(t, s, g.To, 1)
				if cold {
					failSupervisionIf(t, !read(assignment).At.After(first[0].Generation), "return assignment %v precedes queued generation %v", read(assignment).At, first[0].Generation)
					now = time.Now().UTC()
				}
				s.signal(g)
				b.dedupMu.Lock()
				_, fresh, undo, err := s.reserveSupervision(ctx, entries, []superviseSignal{g}, now)
				if undo != nil {
					undo()
				}
				b.dedupMu.Unlock()
				requireSupervisionOK(t, err)
				simulateSupervisionRestart(t, s)
				s.restoreSupervisePending(ctx)
				failSupervisionIf(t, len(fresh) != 1 || !fresh[0].Generation.After(first[0].Generation) || b.pending[id].Key != g.Key, "old head absorbed assignment, reserved=%d pending=%q", len(fresh), b.pending[id].Key)
				f.setItems(proto.Item{Kind: proto.KindText, Role: "user", Seq: 1, ClientMsgID: proto.SegmentOnceIDPrefix + "outbound", TS: msg.TriedAt})
				s.drainRelays("server", listRound(f, to, proto.StatusIdle, false))
				synctest.Wait()
				checkSupervisionQueue(t, s, g.To, 0)
				failSupervisionIf(t, read(receipt).Hash != "" || storedSupervisePending(t, s)[id].Key != g.Key, "old confirmation retired fresh stop")
				send()
				failSupervisionIf(t, f.sentTo(g.To) != 1 || !read(receipt).At.After(first[0].Generation) || storedSupervisePending(t, s)[id].Key != "", "new generation not delivered")
				return
			}
			if strings.HasPrefix(mode, "refusal-") {
				refuseSendsTo(f, to, &rpc.Error{Code: proto.CodeOrchestratorOverrideUnsupported, Message: "refused", Data: json.RawMessage("{\"delivered\":\"none\",\"retryable\":false}")})
				tries := relayTries(f, to)
				if mode == "refusal-queued" {
					listRound(f, to, proto.StatusWorking, false)
				}
				send()
				if mode == "refusal-queued" {
					checkSupervisionQueue(t, s, to, 1)
					drain()
				}
				failSupervisionIf(t, len(*tries) != 1 || s.queuedFor(to) != 0 || read(slot).Hash != "" || open() != 0 || read(supervisequeue.ReceiptSlot(g.Todo, "")).Hash != "", "refusal attempts=%d slot=%+v open=%d", len(*tries), read(slot), open())
				return
			}
			if mode == "upgrade-cache" {
				b.dedup = map[string]superviseFingerprint{slot: {Hash: hash, At: now}}
				failSupervisionIf(t, !s.toldTargetLocked(ctx, "old", to, prompts.SuperviseEntry{}, g, now), "local history lost")
				return
			}
			if mode == "upgrade-history" || mode == "upgrade-legacy" {
				legacy, _ := json.Marshal([]string{task.ID, "all_stopped"})
				old := superviseFingerprint{Hash: hash, At: now.Add(-time.Second), Todo: task.ID}
				if mode == "upgrade-legacy" {
					old.Key = g.Key
				}
				requireSupervisionOK(t, st.PutSetting(ctx, superviseDedupKey, map[string]superviseFingerprint{string(legacy): old}))
				if mode == "upgrade-legacy" {
					to = "conv1"
					g.To = ""
					msg := digestRelayMsg([]superviseSignal{g}, now)
					msg.Text = "legacy stop"
					msg.Signals = encodeDigestSignals([]superviseSignal{g})
					failSupervisionIf(t, s.queueRelay(to, msg) != 1, "legacy admission")
					simulateSupervisionRestart(t, s)
					drain()
					checkSupervisionQueue(t, s, to, 0)
					failSupervisionIf(t, f.sentTo(to) != 1 || read(supervisequeue.ReceiptSlot(task.ID, "")).Hash != hash, "legacy head lost confirmation")
				}
				simulateSupervisionRestart(t, s)
				brief := s.withBrief(task).Brief
				failSupervisionIf(t, brief == nil, "missing estimate brief after upgrade")
				s.estimateDueTold(ctx, []superviseSignal{{Todo: task.ID, Kind: sigEstimateDue, Key: estimateDueKey(*brief)}})
				s.superviseWatch(ctx, time.Now())
				requireStoredStretch(t, s, g)
				s.sendDigest(ctx)
				synctest.Wait()
				want := map[bool]int{true: 1}[mode == "upgrade-legacy"]
				failSupervisionIf(t, f.sentTo("bg1")+f.sentTo("conv1") != want || storedSupervisePending(t, s)[id].Key != "", "legacy redelivery %d/%d", f.sentTo("bg1"), f.sentTo("conv1"))
				return
			}
			if strings.HasPrefix(mode, "doubt-") || strings.HasPrefix(mode, "blocked-") || mode == "settlement-context" || mode == "settlement-slow-sibling" {
				g.Generation = now
				msg := relayMsg{OnceID: "late", TriedAt: now, DoubtedAt: now.Add(-time.Minute)}
				requireSupervisionOK(t, st.PutSetting(ctx, superviseDedupKey, map[string]superviseFingerprint{slot: {Hash: hash, Key: g.Key, At: now, Todo: task.ID}}))
				requireSupervisionOK(t, s.legacyBackgroundTold().Register(ctx, func(book map[string]bool) bool {
					recordStops(book, supervisequeue.DoubtedStop, []superviseSignal{g}, to, msg, "")
					return true
				}))
				if mode == "blocked-batch" {
					s.signal(report)
					send()
					failSupervisionIf(t, f.sentTo(to) != 1 || !strings.Contains(strings.Join(f.sentTexts(to), ""), report.Detail) || storedSupervisePending(t, s)[id].Key != g.Key || storedSupervisePending(t, s)[report.id()].Key != "", "isolated report sends=%d", f.sentTo(to))
					return
				}
				if mode == "blocked-resume" {
					_, kept, rollback, err := s.reserveSupervisionDelivery(ctx, []prompts.SuperviseEntry{{Kind: report.Kind}, {Kind: g.Kind}}, []superviseSignal{report, g}, now, leaderResumeDelivery)
					if rollback != nil {
						rollback()
					}
					failSupervisionIf(t, len(b.resuming) != 0 || err != nil || len(kept) != 1 || kept[0].Kind != report.Kind, "resuming=%d kept=%d err=%v", len(b.resuming), len(kept), err)
					return
				}
				if mode == "settlement-slow-sibling" {
					// Keep the next scheduled pass outside the first pass's entire budget.
					s.superviseTimes.urgent = 2 * relayWriteTimeout
					defer s.stopSuperviseTimers()
					sibling := g
					sibling.Todo = "healthy"
					requireSupervisionOK(t, s.settlingOutbox(func(book map[string]bool) {
						recordStops(book, supervisequeue.DeferredStop, []superviseSignal{sibling}, to, msg, "")
					}).Register(ctx, func(p map[string]superviseSignal) bool { p[sibling.id()] = sibling; return true }))
					var budget time.Duration
					var ready bool
					f.beforeNodeCall(DeviceSessionItems, func(call context.Context, _ DeviceCall) error {
						limit, _ := call.Deadline()
						budget = time.Until(limit)
						b.mu.Lock()
						ready = b.pending[sibling.id()].Key == sibling.Key
						b.mu.Unlock()
						ready = ready && open() == 1
						<-call.Done()
						return call.Err()
					})
					s.reconcileStops(ctx)
					synctest.Wait()
					failSupervisionIf(t, !ready || budget <= 0 || budget >= relayWriteTimeout || open() != 1 || read(slot).Key != g.Key, "deferred ready before probe=%t budget=%v open=%d", ready, budget, open())
					return
				}
				if mode == "settlement-context" {
					lease, revoke := context.WithCancel(ctx)
					s.writerLease.SetFence(stopFence(func() context.Context { return lease }))
					seen := make(chan context.Context, 1)
					release := make(chan struct{})
					f.beforeNodeCall(DeviceSessionItems, func(call context.Context, _ DeviceCall) error {
						seen <- call
						select {
						case <-call.Done():
						case <-release:
						}
						return call.Err()
					})
					done := make(chan struct{})
					go func() { s.sendDigest(ctx); close(done) }()
					synctest.Wait()
					call := <-seen
					limit, _ := call.Deadline()
					free := b.dedupMu.TryLock()
					if free {
						b.dedupMu.Unlock()
					}
					revoke()
					synctest.Wait()
					cancelled := call.Err() != nil
					close(release)
					<-done
					failSupervisionIf(t, !free || !cancelled || limit.After(now.Add(5*time.Second)) || open() != 1 || read(slot).Key == "", "lock free=%t cancelled=%t limit=%v", free, cancelled, limit.Sub(now))
					return
				}
				item := proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: proto.SegmentOnceIDPrefix + "late", Seq: 1, TS: msg.DoubtedAt}
				if mode == "doubt-window" {
					f.setItems(item)
				} else {
					item.TS = now
					f.answerNode(DeviceSessionItems, func(_ string, p json.RawMessage) (any, error) {
						var args map[string]int
						_ = json.Unmarshal(p, &args)
						seq := args["before_seq"] - 1
						if seq < 0 {
							seq = 15
						}
						row := proto.Item{Seq: seq, TS: now}
						if seq == 1 {
							row = item
						}
						return map[string]any{"items": []proto.Item{row}, "has_more": seq > 1}, nil
					})
				}
				s.sendDigest(ctx)
				if mode == "doubt-pages" {
					failSupervisionIf(t, open() != 1, "scan skipped page budget")
					s.sendDigest(ctx)
				}
				failSupervisionIf(t, open() != 0 || read(slot).Key != "" || read(slot).Hash != hash, "unsettled receipt count=%d", open())
				return
			}
			originTo, middle := "z", "a"
			if reverse {
				originTo, middle = middle, originTo
			}
			prefix := mode == "move-committed-prefix"
			legacy := strings.HasPrefix(mode, "legacy-cycle-")
			if mode == "move-chain" || mode == "move-cycle" || prefix || legacy {
				to = originTo
				g.To = to
				setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor = to })
				f.mu.Lock()
				f.known[to] = true
				f.mu.Unlock()
			}
			listRound(f, to, proto.StatusWorking, false)
			send()
			checkSupervisionQueue(t, s, to, 1)
			head := queuedRelays(s, to)[0]
			signals, _ := decodeDigestSignals(head.Signals)
			var faults atomic.Int32
			fault := &storeOver{Store: st, putSetting: func(c context.Context, k string, v any) error {
				if (prefix || mode == "move-release-replay") && k == relayKey && len(supervisequeue.OpenStops(v.(relayState).LegacyBackground)) == 0 && faults.CompareAndSwap(0, 1) {
					return errors.New("move committed but journal cleanup interrupted")
				}
				if !prefix && mode != "move-release-replay" && k == superviseDedupKey && mode != "deferred-read" && faults.Add(1) == 1 {
					return errors.New("write interrupted")
				}
				return st.PutSetting(c, k, v)
			}}
			fault.setting = func(c context.Context, k string, v any) (bool, error) {
				if k == superviseDedupKey && (mode == "move-cycle" || prefix) && faults.Load() == 1 && open() == 2 {
					faults.Add(1)
					return false, errors.New("interrupt before replay")
				}
				if k == superviseDedupKey && mode == "deferred-read" && faults.Add(1) == 1 {
					return false, errors.New("read interrupted")
				}
				return st.Setting(c, k, v)
			}
			replace := func() {
				s.relays.mu.Lock()
				s.relays.st.Queue[to][0] = head
				err := s.saveRelayLocked()
				s.relays.mu.Unlock()
				requireSupervisionOK(t, err)
			}
			if legacy || mode == "move-release-replay" {
				state := stopTestRelay(t, st)
				book := map[string]bool{}
				state.LegacyBackground = book
				at := signals[0].Generation
				origin, _ := supervisequeue.StopFingerprint(task.ID, to, g.Key)
				via, _ := supervisequeue.StopFingerprint(task.ID, middle, g.Key)
				recordStops(book, supervisequeue.MoveStop, signals, to, head, middle)
				if legacy {
					recordStops(book, supervisequeue.MoveStop, signals, middle, head, to)
					for _, token := range slices.Collect(maps.Keys(book)) {
						prefix, raw, _ := strings.Cut(token, "[")
						var fields []string
						requireSupervisionOK(t, json.Unmarshal([]byte("["+raw), &fields))
						delete(book, token)
						width := 9
						if mode == "legacy-cycle-ten" {
							width = 10
						}
						wire, err := json.Marshal(fields[:width])
						requireSupervisionOK(t, err)
						book[prefix+string(wire)] = false
					}
					// Only the intermediate owner survived. No progress record exists.
					history := map[string]superviseFingerprint{via: stampStop(task.ID, g.Key, hash, at)}
					if mode == "legacy-cycle-missing" {
						clear(history)
						recordStops(book, supervisequeue.MoveStop, signals, "prior", head, middle)
					}
					terminal := mode == "legacy-cycle-terminal"
					if terminal {
						delete(state.Queue, to)
						recordStops(book, supervisequeue.DeliveredStop, signals, to, head, "")
					}
					requireSupervisionOK(t, st.PutSetting(ctx, superviseDedupKey, history))
					requireSupervisionOK(t, st.PutSetting(ctx, relayKey, state))
					simulateSupervisionRestart(t, s)
					if mode == "legacy-cycle-missing" {
						failSupervisionIf(t, s.reconcileStops(ctx) || open() != 3, "lost predecessor gap")
						prior, _ := supervisequeue.StopFingerprint(task.ID, "prior", g.Key)
						history[prior] = stampStop(task.ID, g.Key, hash, at)
						requireSupervisionOK(t, st.PutSetting(ctx, superviseDedupKey, history))
					}
					settled := s.reconcileStops(ctx)
					if !terminal {
						drain()
					}
					simulateSupervisionRestart(t, s)
					s.reconcileStops(ctx)
					receipt := read(supervisequeue.ReceiptSlot(task.ID, ""))
					failSupervisionIf(t, !settled || open() != 0 || receipt.Key != to || receipt.Hash != hash || read(via).Key != "" || read(origin).Key != "" || (!terminal && f.sentTo(to) != 1), "legacy return open=%d receipt=%q via=%q", open(), receipt.Key, read(via).Key)
					return
				}
				delete(state.Queue, to)
				action := supervisequeue.ReleaseStop
				if reverse {
					action = supervisequeue.DeferredStop
					state.SupervisePending = map[string]superviseSignal{id: signals[0]}
				}
				recordStops(book, action, signals, middle, head, "")
				requireSupervisionOK(t, st.PutSetting(ctx, relayKey, state))
				simulateSupervisionRestart(t, s)
				s.setStore(func() Store { return fault })
				failSupervisionIf(t, s.reconcileStops(ctx) || faults.Load() != 1 || open() != 2 || read(origin).Key != "" || read(via).Key != "", "release interruption missing")
				simulateSupervisionRestart(t, s)
				settled := s.reconcileStops(ctx)
				listRound(f, to, proto.StatusIdle, false)
				advanceStop(supervisequeue.HoldMin + 2*s.superviseTimings().urgent)
				send()
				simulateSupervisionRestart(t, s)
				s.reconcileStops(ctx)
				receipt := read(supervisequeue.ReceiptSlot(task.ID, ""))
				failSupervisionIf(t, !settled || open() != 0 || f.sentTo(to) != 1 || receipt.Hash != hash || receipt.Key != to, "release replay open=%d sends=%d", open(), f.sentTo(to))
				return
			}
			if strings.HasPrefix(mode, "deferred-") {
				head.Signals = encodeDigestSignals(append(signals, report))
				replace()
				f.mu.Lock()
				f.sessionsFail["box"] = 100
				f.mu.Unlock()
				s.setStore(func() Store { return fault })
				s.recheckQueuedDigest(ctx, to, head)
				requireStoredStretch(t, s, g)
				failSupervisionIf(t, faults.Load() == 0 || !strings.Contains(queuedRelays(s, to)[0].Signals, report.Key), "mixed head did not split")
				f.mu.Lock()
				f.sessionsFail["box"] = 0
				f.mu.Unlock()
				advanceStop(s.superviseTimings().urgent)
				failSupervisionIf(t, b.pending[id].Key != g.Key || open() != 0, "no deferred retry: pending=%q open=%d", b.pending[id].Key, open())
				drain()
				advanceStop(supervisequeue.HoldMin + 2*s.superviseTimings().urgent)
				failSupervisionIf(t, strings.Count(strings.Join(f.sentTexts(to), ""), "all participants") != 1, "deferred sends: %v", f.sentTexts(to))
				return
			}
			move := func(target string) {
				setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor = target })
				f.mu.Lock()
				f.known[target] = true
				f.mu.Unlock()
				f.setSessions("server", append(listRound(f, to, proto.StatusIdle, false), proto.Session{MachineID: "server", SessionID: target, Assistant: true, Status: proto.StatusWorking})...)
				s.recheckQueuedDigest(ctx, to, queuedRelays(s, to)[0])
			}
			if mode == "tried-move" {
				head.TriedAt, head.DoubtedAt, head.OnceID = now, now, "first"
				replace()
				move("b")
				checkSupervisionQueue(t, s, to, 1)
				checkSupervisionQueue(t, s, "b", 0)
				failSupervisionIf(t, !sameRelayValue(head, queuedRelays(s, to)[0]), "lost attempted identity")
				f.setItems(proto.Item{Kind: proto.KindText, Role: "user", Seq: 1, ClientMsgID: proto.SegmentOnceIDPrefix + "first", TS: now})
				drain()
				checkSupervisionQueue(t, s, to, 0)
				failSupervisionIf(t, read(slot).Key != "" || f.sentTo("b") != 0, "late receipt did not retire original")
				return
			}
			s.setStore(func() Store { return fault })
			move(middle)
			checkSupervisionQueue(t, s, middle, 1)
			failSupervisionIf(t, faults.Load() != 1 || open() != 1, "first move fault missing")
			to = middle
			if prefix {
				origin, _ := supervisequeue.StopFingerprint(task.ID, originTo, g.Key)
				via, _ := supervisequeue.StopFingerprint(task.ID, middle, g.Key)
				failSupervisionIf(t, read(via).Key != g.Key || read(origin).Key != "", "first fingerprint not committed")
				move(originTo)
				checkSupervisionQueue(t, s, originTo, 1)
				failSupervisionIf(t, open() != 2 || faults.Load() != 2, "return was not staged")
				simulateSupervisionRestart(t, s)
				settled := s.reconcileStops(ctx)
				returned := read(origin).Key == g.Key && read(via).Key == ""
				to = originTo
				drain()
				for range 4 {
					simulateSupervisionRestart(t, s)
					s.reconcileStops(ctx)
				}
				checkSupervisionQueue(t, s, to, 0)
				receipt := read(supervisequeue.ReceiptSlot(task.ID, ""))
				failSupervisionIf(t, !settled || !returned || read(origin).Key != "" || read(origin).Hash != hash || read(via).Key != "" || open() != 0 || receipt.Key != to || receipt.Hash != hash || f.sentTo(to) != 1, "committed move replay returned=%t open=%d sends=%d receipt=%q", returned, open(), f.sentTo(to), receipt.Key)
				send()
				failSupervisionIf(t, f.sentTo(to) != 1 || f.sentTo(middle) != 0, "repeat after committed move")
				return
			}
			if mode == "move-cycle" {
				move("z")
				checkSupervisionQueue(t, s, "z", 1)
				failSupervisionIf(t, open() != 2 || faults.Load() != 2, "missing failed return")
				state := stopTestRelay(t, st)
				history := stopTestHistory(t, st)
				origin, _ := supervisequeue.StopFingerprint(task.ID, "z", g.Key)
				for range 64 {
					requireSupervisionOK(t, st.PutSetting(ctx, relayKey, state))
					requireSupervisionOK(t, st.PutSetting(ctx, superviseDedupKey, history))
					simulateSupervisionRestart(t, s)
					failSupervisionIf(t, !s.reconcileStops(ctx) || read(origin).Key != g.Key || open() != 0, "lost return move after restart")
				}
				to = "z"
				drain()
				failSupervisionIf(t, open() != 0 || f.sentTo(to) != 1 || read(supervisequeue.ReceiptSlot(task.ID, "")).Key != to, "return receipt not settled")
				simulateSupervisionRestart(t, s)
				send()
				failSupervisionIf(t, f.sentTo(to) != 1, "delivered twice")
				return
			}
			move("b")
			checkSupervisionQueue(t, s, "b", 1)
			to = "b"
			drain()
			checkSupervisionQueue(t, s, to, 0)
			failSupervisionIf(t, f.sentTo(to) != 1 || read(supervisequeue.ReceiptSlot(task.ID, "")).Key != "b", "move chain lost delivery")
			simulateSupervisionRestart(t, s)
			g.To = ""
			send()
			failSupervisionIf(t, f.sentTo(to) != 1 || f.sentTo("conv1") != 0, "duplicate after replay")
		})
	}
}

func stopTestRelay(t *testing.T, st Store) relayState {
	t.Helper()
	var state relayState
	_, err := st.Setting(t.Context(), relayKey, &state)
	requireSupervisionOK(t, err)
	return state
}

func stopTestHistory(t *testing.T, st Store) map[string]superviseFingerprint {
	t.Helper()
	history := map[string]superviseFingerprint{}
	_, err := st.Setting(t.Context(), superviseDedupKey, &history)
	requireSupervisionOK(t, err)
	return history
}

func TestAllStoppedReorganize(t *testing.T) {
	for _, mode := range []string{"committed", "interrupted"} {
		t.Run(mode, func(t *testing.T) {
			e, st := topologyPostgres(t)
			ctx := t.Context()
			lead := "lead0001"
			(&todoEventEnv{todoEnv: e}).leaders(lead)
			e.sessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true}, proto.Session{SessionID: lead, MachineID: "server", Assistant: true})
			in := todoReorganizeRequest{DirectionID: &lead, TransferSupervision: true}
			for _, title := range []string{"First transfer", "Second transfer"} {
				task, err := e.s.createTodo(ctx, title, "", "conv1", "")
				requireSupervisionOK(t, err)
				requireSupervisionOK(t, e.s.superviseTodo(ctx, task.ID, "conv1", nil, 0))
				in.IDs = append(in.IDs, task.ID)
			}
			var allow func()
			if mode == "interrupted" {
				allow = rejectTopologyWrite(t, st, "settings", "stop_checkpoint", "value::text NOT LIKE '%stop/v1:%'")
			}
			_, err := e.s.reorganizeTodos(ctx, in)
			if allow != nil {
				allow()
			} else {
				requireSupervisionOK(t, err)
			}
			rows, readErr := st.ListTodoSupervision(ctx)
			requireSupervisionOK(t, readErr)
			failSupervisionIf(t, len(rows) != 2, "expected both task rows")
			intent := map[string]string{}
			for _, row := range rows {
				intent[row.TodoID] = row.TransferIntentFor(lead)
				failSupervisionIf(t, intent[row.TodoID] == "", "database lost handoff")
			}
			failSupervisionIf(t, intent[in.IDs[0]] == intent[in.IDs[1]], "shared handoff across tasks")
			projected := todoNow(e.s, in.IDs[0]).Supervision.transferID
			if allow != nil {
				e = newTodoEnv(t, st)
				requireSupervisionOK(t, e.s.ensureTodosLoaded(ctx))
				_, retryErr := e.s.reorganizeTodos(ctx, in)
				requireSupervisionOK(t, retryErr)
			}
			history := stopTestHistory(t, st)
			for _, id := range in.IDs {
				slot := supervisequeue.AssignmentSlot(id)
				at := history[slot].At
				_, hash := supervisequeue.StopFingerprint(id, lead, "group")
				receipt := supervisequeue.ReceiptSlot(id, "explicit:"+lead)
				history[receipt] = stampStop(id, lead, hash, at.Add(time.Millisecond))
				_, _, writeErr := e.s.updateSupervision(ctx, id, func(v *Supervision) bool { v.ExpectMinutes++; return true })
				requireSupervisionOK(t, writeErr)
			}
			requireSupervisionOK(t, st.PutSetting(ctx, superviseDedupKey, history))
			e = newTodoEnv(t, st)
			requireSupervisionOK(t, e.s.ensureTodosLoaded(ctx))
			for _, id := range in.IDs {
				task := todoNow(e.s, id)
				_, _, retryErr := e.s.transferTaskLocked(ctx, task, lead, "")
				requireSupervisionOK(t, retryErr)
				slot := supervisequeue.AssignmentSlot(id)
				receipt := supervisequeue.ReceiptSlot(id, "explicit:"+lead)
				after := stopTestHistory(t, st)
				failSupervisionIf(t, projected != intent[in.IDs[0]] || task.Supervision.transferID != intent[id] || history[slot].Hash != intent[id] || history[slot].Key != lead || after[slot] != history[slot] || after[receipt] != history[receipt] || allow != nil && err == nil, "split intent: projected=%t stored=%t queued=%t stable=%t surfaced=%t", projected == intent[in.IDs[0]], task.Supervision.transferID == intent[id], history[slot].Hash == intent[id], after[slot] == history[slot], err != nil)
			}
		})
	}
}

func TestAllStoppedN1Return(t *testing.T) {
	ctx := t.Context()
	_, st := topologyPostgres(t)
	s, f, task := newSupervisedServiceOn(t, st)
	presenceTimes(t, 0, 0)
	ownerTurnTimes(t, 0, 0)
	s.stopSuperviseTimers()
	now := time.Now()
	agent := reviewWorker(proto.StatusDone)
	agent.State, agent.UpdatedAt, agent.StateSince = proto.StateUnread, now.Add(-time.Hour), now.Add(-time.Hour)
	f.setSessions("box", agent)
	listRound(f, "conv1", proto.StatusIdle, false)
	g, ok := allStoppedSignal(task, nil, []proto.Session{agent}, now)
	failSupervisionIf(t, !ok, "missing stopped worker")
	g.To = "conv1"
	_, _, err := s.transferTaskLocked(ctx, task, "side", "")
	requireSupervisionOK(t, err)
	_, _, err = s.transferTaskLocked(ctx, task, "conv1", "")
	requireSupervisionOK(t, err)
	send := func() { s.signal(g); s.sendDigest(ctx); s.reconcileStops(ctx) }
	send()
	slot := supervisequeue.AssignmentSlot(task.ID)
	receipt := supervisequeue.ReceiptSlot(task.ID, "explicit:conv1")
	first := stopTestHistory(t, st)
	failSupervisionIf(t, first[slot].Hash == "" || first[receipt].Hash == "" || f.sentTo("conv1") != 1, "missing initial transfer or receipt: intent=%t receipt=%t sends=%d", first[slot].Hash != "", first[receipt].Hash != "", f.sentTo("conv1"))
	for _, target := range []string{"side", "conv1"} {
		requireSupervisionOK(t, st.Transaction(ctx, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE todo_supervision SET supervisor=$2, supervisor_source='explicit',updated_at=clock_timestamp() WHERE todo_id=$1`, task.ID, target)
			if err == nil && tag.RowsAffected() != 1 {
				return errors.New("N-1 transfer missed")
			}
			return err
		}))
	}
	s = newQuietServiceOnHub(t, f, st, shortSuperviseTimings, Options{})
	s.stopSuperviseTimers()
	requireSupervisionOK(t, s.ensureTodosLoaded(ctx))
	live := todoNow(s, task.ID)
	failSupervisionIf(t, supervisorOf(live) != "conv1", "return missing")
	for range 2 {
		_, err := s.toolTodoUpdate(ctx, "server", "conv1", json.RawMessage(fmt.Sprintf(`{"id":%q,"direction_id":"conv1","transfer_supervision":true}`, task.ID)))
		requireSupervisionOK(t, err)
		send()
		simulateSupervisionRestart(t, s)
	}
	next := stopTestHistory(t, st)
	failSupervisionIf(t, f.sentTo("conv1") != 2 || !next[slot].At.After(first[receipt].At) || next[slot].Hash != live.Supervision.transferID || next[slot].Hash == first[slot].Hash || next[receipt].Hash != first[receipt].Hash || !next[receipt].At.After(next[slot].At), "N-1 return: sends=%d reused=%t", f.sentTo("conv1"), next[slot].Hash == first[slot].Hash)
}
