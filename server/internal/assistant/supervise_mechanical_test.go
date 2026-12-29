//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func setMechanicalTodo(s *Service, todo Todo) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	copy := copyTodoLocked(&todo)
	s.todos.todos[todo.ID] = &copy
}

func TestMechanicalSignalTable(t *testing.T) {
	putWake := func(s *Service, c *proto.Session, turnAt, wakeAt time.Time) {
		s.putWork(context.Background(), db.SessionWork{MachineID: c.MachineID, SessionID: c.SessionID, TurnAt: turnAt, WakeAt: &wakeAt,
			Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, WakeAt: wakeAt}})
	}
	for _, tc := range []struct {
		name         string
		setup        func(*testing.T, *Service, *fakeHub, *Todo, *proto.Session, time.Time)
		wantDelivery string
	}{
		{name: "open upstream review stays for supervisor"},
		{name: "merged and passing advances delivery without acceptance", setup: func(_ *testing.T, _ *Service, f *fakeHub, todo *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, todo.PRURL, "MERGED", "passing", true, true, true, []any{})
		}, wantDelivery: deliveryMerged},
		{name: "merged delivery gate stays for supervisor", setup: func(_ *testing.T, _ *Service, f *fakeHub, todo *Todo, _ *proto.Session, _ time.Time) {
			todo.Delivery.State = deliveryMerged
			mechanicalPR(f, todo.PRURL, "MERGED", "passing", true, true, true, []any{})
		}},
		{name: "current future wake defers", setup: func(t *testing.T, s *Service, _ *fakeHub, _ *Todo, c *proto.Session, now time.Time) {
			putWake(s, c, c.UpdatedAt, now.Add(time.Hour))
		}},
		{name: "native scheduled wake defers with triage wake disabled", setup: func(_ *testing.T, s *Service, f *fakeHub, todo *Todo, c *proto.Session, now time.Time) {
			todo.Delivery = nil
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
			f.setSessions("box", *c)
			s.work.mu.Lock()
			s.work.switches = &TriageSwitches{Enabled: true, Wake: false}
			s.work.mu.Unlock()
		}},
		{name: "expired wake does not defer", setup: func(t *testing.T, s *Service, _ *fakeHub, todo *Todo, c *proto.Session, now time.Time) {
			putWake(s, c, c.UpdatedAt, now.Add(-time.Minute))
			todo.Delivery = nil
		}},
		{name: "stale wake does not defer", setup: func(t *testing.T, s *Service, _ *fakeHub, todo *Todo, c *proto.Session, now time.Time) {
			putWake(s, c, c.UpdatedAt.Add(-time.Hour), now.Add(time.Hour))
			todo.Delivery = nil
		}},
		{name: "wake disabled does not defer", setup: func(t *testing.T, s *Service, _ *fakeHub, todo *Todo, c *proto.Session, now time.Time) {
			putWake(s, c, c.UpdatedAt, now.Add(time.Hour))
			s.work.mu.Lock()
			s.work.switches = &TriageSwitches{Enabled: true, Wake: false}
			s.work.mu.Unlock()
			todo.Delivery = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, c, now := mechanicalFixture(t)
			if tc.setup != nil {
				tc.setup(t, s, f, &todo, &c, now)
			}
			setMechanicalTodo(s, todo)
			g := superviseSignal{Todo: todo.ID, Kind: sigIdle, Machine: c.MachineID, Session: c.SessionID, Key: "turn-1"}
			handled, retry := s.mechanicalSignal(context.Background(), g, now)
			got := todoNow(s, todo.ID)
			wantRetry := tc.name == "current future wake defers" || tc.name == "native scheduled wake defers with triage wake disabled"
			failSupervisionIf(t, handled || !retry.IsZero() && !wantRetry, "mechanical signal was handled or unexpectedly retried: handled=%v retry=%v todo=%+v", handled, retry, got)
			if got.Supervision.State != todo.Supervision.State || len(got.Supervision.Reviews) != len(todo.Supervision.Reviews) || got.DoneAt != nil {
				t.Fatalf("mechanical path fabricated a park or changed review state: before=%+v after=%+v", todo.Supervision, got)
			}
			failSupervisionIf(t, tc.wantDelivery != "" && (got.Delivery == nil || got.Delivery.State != tc.wantDelivery || got.DoneAt != nil || got.Supervision.State != ""), "delivery transition accepted/failed: %+v", got)
			failSupervisionIf(t, (tc.name == "current future wake defers" || tc.name == "native scheduled wake defers with triage wake disabled") && (retry.IsZero() || handled || got.Supervision.State != ""), "future wake not deferred: handled=%v retry=%v todo=%+v", handled, retry, got)
			if tc.wantDelivery == "" && tc.name != "current future wake defers" && tc.name != "native scheduled wake defers with triage wake disabled" && got.Supervision.State != "" {
				t.Fatalf("unexpected parking: %+v", got.Supervision)
			}
			if len(f.asked) != 0 {
				t.Fatalf("mechanical path called model %d times", len(f.asked))
			}
		})
	}
}

func TestMechanicalSignalFailsOpen(t *testing.T) {
	cases := []struct {
		name   string
		signal superviseSignal
		mutate func(*testing.T, *Service, *fakeHub, *Todo, *proto.Session, time.Time)
	}{
		{"review signal", superviseSignal{Kind: sigReview}, nil}, {"failed signal", superviseSignal{Kind: sigFailed}, nil},
		{"needs you", superviseSignal{Kind: sigNeedsYou}, nil}, {"interrupted", superviseSignal{Kind: sigInterrupted}, nil},
		{"all agents stopped needs judgment", superviseSignal{Kind: sigAllStopped}, nil},
		{"owner ended parking with a decision", superviseSignal{Kind: sigParkDecided}, nil},
		{"unjudged", superviseSignal{Kind: sigUnjudged}, nil}, {"question report", superviseSignal{Kind: sigReport, Report: upReportQuestion}, nil},
		{"rework", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, _ *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			t.Supervision.State = reviewRework
		}},
		{"pending review", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, _ *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			t.Supervision.State = reviewPending
		}},
		{"owner wait", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, _ *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			t.Supervision.Waits = &OwnerWait{Reason: "choose"}
		}},
		{"durable same-turn user wait without interaction", superviseSignal{Kind: sigIdle}, func(t *testing.T, s *Service, _ *fakeHub, _ *Todo, c *proto.Session, now time.Time) {
			s.putWork(context.Background(), db.SessionWork{MachineID: c.MachineID, SessionID: c.SessionID, TurnAt: c.UpdatedAt,
				Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Wait: "answer needed"}})
		}},
		{"expired native wake does not defer", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, todo *Todo, c *proto.Session, now time.Time) {
			todo.Delivery = nil
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(-time.Minute)}
			f.setSessions("box", *c)
		}},
		{"active agent", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *Todo, c *proto.Session, _ time.Time) {
			c.Status, c.State = proto.StatusWorking, proto.StateWorking
			f.setSessions("box", *c)
		}},
		{"pending interaction", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *Todo, c *proto.Session, _ time.Time) {
			c.PendingInteractions = 1
			f.setSessions("box", *c)
		}},
		{"queued input", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *Todo, c *proto.Session, _ time.Time) {
			c.Queued = []string{"next"}
			f.setSessions("box", *c)
		}},
		{"turn error", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *Todo, c *proto.Session, _ time.Time) {
			c.TurnError = "failed"
			f.setSessions("box", *c)
		}},
		{"PR unknown", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *Todo, _ *proto.Session, _ time.Time) {
			f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return map[string]any{"pr": nil}, nil })
		}},
		{"PR closed", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "CLOSED", "passing", true, true, true, nil)
		}},
		{"PR conflict status", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "pr_conflict", "pending", true, true, true, nil)
		}},
		{"URL mismatch", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, "https://github.com/example/repo/pull/13", "OPEN", "pending", true, true, true, nil)
		}},
		{"draft", superviseSignal{Kind: sigIdle}, func(_ *testing.T, s *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "OPEN", "pending", true, true, true, nil)
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "draft": true, "checks_complete": true, "reviews_complete": true, "threads_complete": true, "threads": []any{}})
		}},
		{"conflict", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "mergeable": "CONFLICTING", "checks_complete": true, "reviews_complete": true, "threads_complete": true, "threads": []any{}})
		}},
		{"dirty merge state", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "mergeable": "MERGEABLE", "merge_state": "DIRTY", "checks_complete": true, "reviews_complete": true, "threads_complete": true, "threads": []any{}})
		}},
		{"unknown mergeability", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "mergeable": "UNKNOWN", "checks_complete": true, "reviews_complete": true, "threads_complete": true, "threads": []any{}})
		}},
		{"failing checks", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "OPEN", "failing", true, true, true, nil)
		}},
		{"incomplete checks", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "OPEN", "pending", false, true, true, nil)
		}},
		{"new review after delivery", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, now time.Time) {
			at := now
			at = t.Delivery.At.Add(time.Minute)
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "checks_complete": true, "reviews_complete": true, "threads_complete": true, "last_review_at": at, "threads": []any{}})
		}},
		{"delivery predates stopped turn", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, c *proto.Session, _ time.Time) {
			t.Delivery.At = c.UpdatedAt.Add(-time.Minute)
			mechanicalPR(f, t.PRURL, "OPEN", "pending", true, true, true, nil)
		}},
		{"unresolved thread", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPR(f, t.PRURL, "OPEN", "pending", true, true, true, []any{map[string]any{"body": "please fix"}})
		}},
		{"missing completeness marker", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, t *Todo, _ *proto.Session, _ time.Time) {
			mechanicalPRSet(f, map[string]any{"url": t.PRURL, "state": "OPEN", "head_oid": "h", "checks_complete": true, "reviews_complete": true, "threads": []any{}})
		}},
		{"PR read error", superviseSignal{Kind: sigIdle}, func(_ *testing.T, _ *Service, f *fakeHub, _ *Todo, _ *proto.Session, _ time.Time) {
			f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return nil, errors.New("read failed") })
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, c, now := mechanicalFixture(t)
			if tc.mutate != nil {
				tc.mutate(t, s, f, &todo, &c, now)
			}
			setMechanicalTodo(s, todo)
			g := tc.signal
			g.Todo = todo.ID
			g.Key = "turn-1"
			g.Machine, g.Session = c.MachineID, c.SessionID
			handled, retry := s.mechanicalSignal(context.Background(), g, now)
			got := todoNow(s, todo.ID)
			failSupervisionIf(t, handled || !retry.IsZero() || got.Supervision.State != todo.Supervision.State || got.DoneAt != nil, "not fail-open: handled=%v retry=%v todo=%+v", handled, retry, got)
		})
	}
}

func mechanicalPR(f *fakeHub, url, state, checks string, checksOK, reviewsOK, threadsOK bool, threads []any) {
	mechanicalPRSet(f, map[string]any{"url": url, "state": state, "head_oid": "head-1", "mergeable": "MERGEABLE", "checks_state": checks,
		"checks_complete": checksOK, "reviews_complete": reviewsOK, "threads_complete": threadsOK, "threads": threads})
}

func mechanicalPRSet(f *fakeHub, pr map[string]any) {
	f.answerNode("git.pr", func(string, json.RawMessage) (any, error) { return map[string]any{"pr": pr}, nil })
}

func TestScreenMechanicalSignalsKeepsMixedInboxAndIdle(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	list := []superviseSignal{{Todo: todo.ID, Kind: sigInbox, Key: "new-comment", Machine: "box", Session: c.SessionID},
		{Todo: todo.ID, Kind: sigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID}}
	got := s.screenMechanicalSignals(context.Background(), list, now, now.Add(-time.Minute))
	if len(got) != 2 || got[0].Kind != sigInbox || got[1].Kind != sigIdle || todoNow(s, todo.ID).Supervision.State != "" {
		t.Fatalf("mixed actionable inbox allowed mechanical parking: signals=%+v todo=%+v", got, todoNow(s, todo.ID))
	}
	for _, call := range f.calls {
		if call.Method == "git.pr" {
			t.Fatalf("screen inspected PR despite actionable sibling: calls=%+v", f.calls)
		}
	}
}

func TestScreenMechanicalSignalsDefersIdleWithReportSiblingAndWake(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	todo.Delivery = nil
	c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(4 * time.Minute)}
	f.setSessions("box", c)
	setMechanicalTodo(s, todo)
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.mu.Unlock()
	idle := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID}
	report := superviseSignal{Todo: todo.ID, Kind: sigReport, Key: "report-1", Machine: "box", Session: c.SessionID}

	got := s.screenMechanicalSignals(context.Background(), []superviseSignal{report, idle}, now, now.Add(-time.Minute))
	failSupervisionIf(t, len(got) != 1 || got[0].Kind != sigReport, "a live wakeup did not defer the report's idle sibling: %+v", got)
	for _, call := range f.calls {
		if call.Method == "git.pr" {
			t.Fatalf("wake-only screening inspected the PR: calls=%+v", f.calls)
		}
	}
	requireSupervisionEqual(t, todoNow(s, todo.ID).Supervision.State, "", "wake-only screening changed supervision state to %q")
	// Put back, it is not due again at once (the digest would spin on it), nor when the watch raises it again.
	for _, raise := range []bool{false, true} {
		if raise {
			s.signalReplacing(nil, idle)
		}
		g, ok := pendingSuperviseSignal(s, todo.ID, sigIdle)
		plain, _ := digestWait(now, time.Time{}, []superviseSignal{g}, superviseTimings{}) // each scheduler branch, and the due filter
		policy, _ := digestWaitForPolicy(now, []superviseSignal{g}, superviseTimings{})
		batch, _ := digestWaitWithBatchEnabled(now, time.Time{}, []superviseSignal{g}, superviseTimings{}, time.Minute, false)
		if !ok || min(plain, policy, batch) < supervisequeue.HoldMin || !signalNotBeforePending(g, now) {
			t.Fatalf("raised again=%v: due in %s, %s (digest policy), %s (batch), want held for at least %s", raise, plain, policy, batch, supervisequeue.HoldMin)
		}
	}
}

func TestScreenMechanicalSignalsDeferredIdleLeavesDigestBatch(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	shortSupervise(t, s)
	setSettings(t, s, func(v *Settings) { v.SupervisionBatchMinutes = ptr(45) })
	sid := todo.Agents[0].SessionID
	now := time.Now()
	sess := proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateUnread, LastText: "waiting for the scheduled wakeup", UpdatedAt: now.Add(-time.Minute),
		Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(10 * time.Minute)}}
	other := Todo{ID: "todo-other", Title: "other work", Agents: []TodoAgent{{MachineID: "box", SessionID: "other-session", Source: "leader"}},
		Supervision: &Supervision{Supervisor: "conv1", DoneWhen: []string{"finished"}, UpdatedAt: now.Add(-time.Hour)}}
	setMechanicalTodo(s, other)
	f.setSessions("box", sess, proto.Session{SessionID: "other-session", MachineID: "box", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now})
	idle := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-wake", Detail: "waiting for the scheduled wakeup",
		At: now.Add(-50 * time.Minute), batchTo: "conv1", batchUntil: now.Add(-time.Second)}
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.batch["conv1"] = now.Add(-time.Second)
	s.supervise.mu.Unlock()

	before := len(assistantSendsTo(f, "conv1"))
	wakeRound(s, idle, superviseSignal{Todo: other.ID, Kind: sigInterrupted, Key: "other-1", At: now.Add(-50 * time.Minute)})
	text := strings.Join(f.noticesTo("conv1")[before:], "\n")
	failSupervisionIf(t, strings.Contains(text, todo.ID+"，signal=idle"), "batch release reclaimed the deferred idle: %s", text)
	failSupervisionIf(t, !strings.Contains(text, "signal=interrupted"), "the other to-do did not release the digest control: %s", text)
	deferred, ok := pendingSuperviseSignal(s, todo.ID, sigIdle)
	failSupervisionIf(t, !ok || deferred.batchTo != "" || !deferred.batchUntil.IsZero(), "deferred idle retained its batch: pending=%v signal=%+v", ok, deferred)
}

func TestScreenMechanicalSignalsDefersIdleDuringWakeupTurn(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	todo.Delivery = nil
	c.Status, c.State = proto.StatusWorking, proto.StateWorking
	c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(-5 * time.Second)}
	f.setSessions("box", c)
	setMechanicalTodo(s, todo)
	s.supervise.mu.Lock()
	s.supervise.init()
	s.supervise.mu.Unlock()
	idle := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID}

	got := s.screenMechanicalSignals(context.Background(), []superviseSignal{idle}, now, now.Add(-time.Minute))
	failSupervisionIf(t, len(got) != 0, "the previous stop's idle was released during its wakeup turn: %+v", got)
	g, deferred := pendingSuperviseSignal(s, todo.ID, sigIdle)
	if wait, _ := digestWait(now, time.Time{}, []superviseSignal{g}, superviseTimings{}); !deferred || wait < supervisequeue.HoldMin {
		t.Fatalf("the wakeup turn's stale idle was not held for rescreening: pending=%v due in %s", deferred, wait)
	}
}

func TestPRConflictIsNeverMechanicalWithoutAgents(t *testing.T) {
	for _, supervisor := range []string{"main", "direction", "background"} {
		t.Run(supervisor, func(t *testing.T) {
			s, f, todo, _, now := mechanicalFixture(t)
			todo.Agents = nil
			todo.Supervision.Supervisor = supervisor
			setMechanicalTodo(s, todo)
			g := superviseSignal{Todo: todo.ID, Kind: sigPRConflict, Key: todo.PRURL + "@head-1"}
			if handled, retry := s.mechanicalSignal(context.Background(), g, now); handled || !retry.IsZero() {
				t.Fatalf("actionable conflict was suppressed: handled=%v, retry=%v", handled, retry)
			}
			if got := s.screenMechanicalSignals(context.Background(), []superviseSignal{g}, now, time.Time{}); len(got) != 1 || got[0].Kind != sigPRConflict {
				t.Fatalf("responsible supervisor lost the conflict: %+v", got)
			}
			failSupervisionIf(t, len(f.asked) != 0 || todoNow(s, todo.ID).Supervision.State != "", "screening changed the task or called a model instead of forwarding the signal")
		})
	}
}

func TestSendDigestRoutesOpenReviewForSupervision(t *testing.T) {
	s, f, todo, c, _ := mechanicalFixture(t)
	shortSupervise(t, s)
	s.noBackground = false
	f.hello.Assistant.MachineID = "server"
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	f.known["conv1"] = true
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID, v.MainMachineID = "conv1", "server", "server" })
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-1", Machine: c.MachineID, Session: c.SessionID})
	if got := todoNow(s, todo.ID); got.Supervision.State != "" || len(got.Supervision.Reviews) != 0 || got.DoneAt != nil {
		t.Fatalf("digest fabricated a park or closed the task: %+v", got)
	}
	if bg := s.settings(context.Background()).BackgroundSupervisor; bg != "" || len(conversationStarts(f)) != 0 {
		t.Fatalf("new work started a legacy background supervisor: %q", bg)
	}
	if notices := f.noticesTo("conv1"); len(notices) != 1 || !strings.Contains(notices[0], "signal=idle") {
		t.Fatalf("open review did not reach main supervision alone: %q", notices)
	}
	if len(f.asked) != 0 {
		t.Fatalf("mechanical screening called a model instead of routing the signal: %d", len(f.asked))
	}
}

func TestMechanicalDeliveryPersistenceFailureFailsOpen(t *testing.T) {
	s, f, todo, c, now := mechanicalFixture(t)
	old := *todo.Delivery
	failSupervisionIf(t, !s.setTaskDelivery(context.Background(), todo.ID, old), "could not seed persisted delivery")
	st := s.store().(*memStore)
	st.FailPuts(errors.New("disk unavailable"))
	mechanicalPR(f, todo.PRURL, "MERGED", "passing", true, true, true, []any{})
	setMechanicalTodo(s, todo)
	handled, retry := s.mechanicalSignal(context.Background(), superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-1", Machine: "box", Session: c.SessionID}, now)
	got := todoNow(s, todo.ID)
	failSupervisionIf(t, handled || !retry.IsZero() || got.Delivery == nil || *got.Delivery != old || got.Supervision.State != "", "failed delivery persistence was consumed: handled=%v retry=%v todo=%+v", handled, retry, got)
}

func TestSupervisionIdleShell(t *testing.T) {
	supervisedBubble(t, func(t *testing.T, s *Service, f *fakeHub, todo Todo) {
		setSettings(t, s, func(v *Settings) { v.AutoSupervisionMode = supervisionModeOutcomes })
		todo.Supervision.State, todo.Supervision.Round = reviewRework, 1
		setMechanicalTodo(s, todo)
		c := reviewWorker(proto.StatusDone)
		c.State = proto.StateUnread
		c.Background = []proto.BackgroundTask{{ID: "job", Kind: proto.BackgroundTaskKindShell, StartedAt: time.Now().Add(-15 * time.Minute)}}
		c.BackgroundStalledSince = proto.UnixTime32Of(time.Now().Add(-12 * time.Minute))
		wake := func(text string) {
			c.LastText, c.UpdatedAt = text, time.Now()
			f.setSessions("box", c)
			s.superviseJudged(t.Context(), todo, c.UpdatedAt, taskDoneCheck{Verdict: verdictNotDone, Reason: text}, nil)
			time.Sleep(time.Second) // sleep-ok: advance the virtual digest clock
		}
		wake("first")
		time.Sleep(148 * time.Second) // sleep-ok: simulated incident interval
		wake("second")
		time.Sleep(149 * time.Second) // sleep-ok: simulated incident interval
		wake("third")
		if n := len(assistantSendsTo(f, "conv1")); n != 1 {
			t.Errorf("same stalled job sent %d wakes, want 1", n)
		}
		c.BackgroundStalledSince = 0
		c.BackgroundWorking, c.BackgroundWaiting, c.State = true, true, proto.StateWorking
		wake("waiting")
		if n := len(assistantSendsTo(f, "conv1")); n != 1 {
			t.Errorf("live wait brought wakes to %d, want 1", n)
		}
		idle, ok := pendingSuperviseSignal(s, todo.ID, sigIdle)
		for _, kind := range []string{sigFailed, sigReview, sigNeedsYou, sigDecide, sigTimedOut, sigStuck, sigInterrupted} {
			kept, held := s.partitionFinalWakeSignals(t.Context(), []superviseSignal{idle, {Todo: todo.ID, Kind: kind}}, time.Now(), "drain")
			failSupervisionIf(t, !ok || len(kept) != 1 || kept[0].Kind != kind || len(held) != 1 || held[0].Kind != sigIdle, "lost %s or released waiting idle", kind)
		}
		c.Background, c.BackgroundWorking, c.BackgroundWaiting, c.State = nil, false, false, proto.StateUnread
		wake("third")
		if n := len(assistantSendsTo(f, "conv1")); n != 2 {
			t.Errorf("real stop brought wakes to %d, want 2", n)
		}
	})
}

// What signalAgain asks of a signal it holds back is what raising that signal would do, and asking leaves the turn
// ledger, the outbox and what was told as they were. The watch's source names the kinds: a new one is looked at here first.
func TestAskingAnswersWhatRaisingDoes(t *testing.T) {
	s, _, todo := newSupervisedServiceOn(t, planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}})
	stopSupervisionTimers(s)
	s.turnOf(t.Context(), todo.ID) // reads the ledger, which a turn's signal is written to
	todo.Supervision.Waits = &OwnerWait{At: time.Now()}
	kinds := map[string]string{"sigStalled": sigStalled, "sigForegroundStalled": sigForegroundStalled, "sigNoProgress": sigNoProgress, "sigOrphaned": sigOrphaned,
		"sigEstimateDue": sigEstimateDue, "sigNeedsYou": sigNeedsYou, "sigReview": sigReview, "sigTimedOut": sigTimedOut, "sigAllStopped": sigAllStopped}
	src, err := os.ReadFile("supervise_signals.go")
	mustDo(t, err)
	_, watch, _ := strings.Cut(string(src), "\nfunc watchSignals(")
	watch, _, _ = strings.Cut(watch, "\n}\n")
	for _, name := range regexp.MustCompile(`\bsig[A-Z]\w+`).FindAllString(watch, -1) {
		failSupervisionIf(t, kinds[name] == "", "watchSignals names %s, which this test does not know", name)
	}
	b, stretch := &s.supervise, rapid.SampledFrom([]string{"", "before", "now"})
	reporters := rapid.SampledFrom([]map[string]reporter{{}, {todo.Origin: {StoppedAt: &todo.CreatedAt}}})
	state := func() string {
		raw, err := json.Marshal([]any{s.tasks.turns.doc, b.pending, b.sent, b.taken, storedSupervisePending(t, s)})
		mustDo(t, err)
		return string(raw)
	}
	for _, kind := range kinds {
		g := superviseSignal{Todo: todo.ID, Kind: kind, Key: "now", Session: "s1"}
		if !s.relays.timings().routineSupervisionSuppressed(todo, g, time.Now()) {
			continue // raised, never held back
		}
		rapid.Check(t, func(r *rapid.T) {
			setSettings(t, s, func(v *Settings) { v.AutoSupervisionMode = rapid.SampledFrom(supervisionModes).Draw(r, "mode") })
			s.reporters.loaded, s.reporters.m = true, reporters.Draw(r, "stopped")
			b.init()
			b.sent, b.taken = map[string]string{g.id(): stretch.Draw(r, "told")}, map[string]string{g.id(): stretch.Draw(r, "being told")}
			b.pending = map[string]superviseSignal{g.id(): {Todo: todo.ID, Kind: kind, Key: rapid.SampledFrom([]string{"", "before"}).Draw(r, "in the outbox")}}
			before, ask := state(), g
			ask.askOnly = true
			answer := s.signalReplacing(nil, ask)
			after := state()
			s.signalReplacing(nil, g)
			if added := b.pending[g.id()].Key == "now"; answer != added || after != before {
				r.Fatalf("%s: asked %v, raised and added %v; asking changed\n%s\nto\n%s", kind, answer, added, before, after)
			}
		})
	}
}

// The queue marks a cue it takes as told. Whatever became of the task since, that changes nothing for the queue's own copy.
func TestAQueuedEstimateCueIsJudgedAsBeforeItsMark(t *testing.T) {
	s, _, todo, brief := startEstimateTask(t, nil, map[string]any{"expect_minutes": 30})
	key, told := estimateDueKey(brief), brief
	told.EstimateDueToldAt = &todo.CreatedAt
	failSupervisionIf(t, !s.estimateDueCurrent(todo, told, key, true), "the queue's own copy is dropped")
	rapid.Check(t, func(r *rapid.T) {
		task, b, v, key := todo, brief, *todo.Supervision, rapid.SampledFrom([]string{key, "of another estimate", ""}).Draw(r, "key")
		task.Supervision, v.State = &v, rapid.SampledFrom([]string{"", reviewPending, reviewNeedsUser, reviewParked, reviewUserCheck}).Draw(r, "state")
		task.DoneAt, b.EstimateSourceNow = rapid.SampledFrom([]*time.Time{nil, &todo.CreatedAt}).Draw(r, "done"), rapid.SampledFrom([]string{brief.EstimateSourceNow, "learned"}).Draw(r, "source")
		before := s.estimateDueCurrent(task, b, key, false)
		b.EstimateDueToldAt = &todo.CreatedAt
		if own, other := s.estimateDueCurrent(task, b, key, true), s.estimateDueCurrent(task, b, key, false); own != before || other {
			r.Fatalf("before the mark %v, after it the queue's copy %v, any other %v", before, own, other)
		}
	})
}
