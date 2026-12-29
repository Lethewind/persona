//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type outageTestDevices struct {
	fakeDevices
	hub          *fakeHub
	mu           sync.Mutex
	capacity     proto.CapacitySnapshot
	gatewayRetry func(source, provider string, now time.Time) time.Time
}

func (d *outageTestDevices) Has(string) bool { return false }

func (d *outageTestDevices) List() []devices.Summary {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	seen := map[string]bool{}
	out := make([]devices.Summary, 0, len(d.hub.devices)+len(d.hub.sessions))
	for _, dev := range d.hub.devices {
		seen[dev.ID] = true
		out = append(out, devices.Summary{ID: dev.ID, Name: dev.Name, Home: dev.Home, Online: dev.Online, Reachable: dev.Reachable})
	}
	for id := range d.hub.sessions {
		if !seen[id] {
			out = append(out, devices.Summary{ID: id, Name: id, Home: "/home/u", Online: true, Reachable: true})
		}
	}
	return out
}

func (d *outageTestDevices) Summary(id string) (devices.Summary, bool) {
	for _, s := range d.List() {
		if s.ID == id {
			return s, true
		}
	}
	return devices.Summary{}, false
}

func (d *outageTestDevices) Shown(id string) (devices.Shown, bool) {
	_, ok := d.Summary(id)
	return devices.Shown{Listed: ok}, ok
}

func (d *outageTestDevices) Sessions(id string) ([]proto.Session, bool) {
	return d.AppendSessions(nil, id)
}

func (d *outageTestDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	list, ok := d.hub.sessions[id]
	return append(dst, list...), ok
}

func (d *outageTestDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	return slices.DeleteFunc(list, func(c proto.Session) bool { return !keep(&c) }), ok
}

func (d *outageTestDevices) Session(id, sid string) (proto.Session, bool) {
	list, _ := d.Sessions(id)
	for _, c := range list {
		if c.SessionID == sid {
			return c, true
		}
	}
	return proto.Session{}, false
}

func (d *outageTestDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.capacity
}

func (d *outageTestDevices) setCapacity(snap proto.CapacitySnapshot) {
	d.mu.Lock()
	d.capacity = snap
	d.mu.Unlock()
}

func (d *outageTestDevices) GatewayRetryAt(source, provider string, now time.Time) time.Time {
	d.mu.Lock()
	fn := d.gatewayRetry
	d.mu.Unlock()
	if fn != nil {
		return fn(source, provider, now)
	}
	return time.Time{}
}

func newOutagePlanStore() Store {
	return planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
}

// newOutageSupervisedService returns while the task's started agent may still be naming its tab, which reads the hub's
// hello: change the hello afterwards only through f.setHello / f.setLocale (#22414).
func newOutageSupervisedService(t *testing.T, st Store) (*Service, *fakeHub, *outageTestDevices, Todo) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	f.judge = `{"verdict":"done","reason":"PR merged"}`
	d := &outageTestDevices{hub: f}
	s := newQuietServiceOnHub(t, f, st, shortSuperviseTimings, Options{Devices: d})
	t.Cleanup(func() { todosTold(t, s) })
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "Fix login crash", "prompt": "fix login crash and add tests", "machine": "box", "cwd": "/code/app", "readonly": true,
		"why": "repo is on box", "done_when": []string{"PR merged to main"}, "expect_minutes": 30,
	}}})
	requireSupervisionOK(t, supervisionEditError(s.toolTaskPlan(context.Background(), "conv1", raw)))
	waitFor(t, "supervised task agent linked", func() bool {
		todos := s.todosOf(context.Background(), "*")
		return len(todos) == 1 && len(todos[0].Agents) > 0
	})
	todo := s.todosOf(context.Background(), "*")[0]
	f.setSessions("box", proto.Session{
		MachineID: "box", SessionID: todo.Agents[0].SessionID, Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread,
		TurnError: "503 Service Unavailable: no eligible upstream account", TurnErrorCode: proto.TurnErrorUpstreamUnavailable,
		LastText: "partial work before provider outage", UpdatedAt: time.Now().Add(-time.Second),
	})
	return s, f, d, todo
}

func pendingOutageSignal(s *Service, todoID string) (superviseSignal, bool) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	g, ok := b.pending[todoID+"|"+sigOutageRecovery]
	return g, ok
}

func TestGoldenOutageRecoveryLanguages(t *testing.T) {
	for _, tc := range []struct {
		locale, lang string
	}{
		{"en", "English"},
		{"zh-Hans", ""},
		{"ja", "Japanese"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			got := prompts.RenderOutageRecovery(prompts.OutageRecovery{
				Language: tc.lang, Provider: "claude", Suppressed: 3, Interrupted: 2, Unjudged: 1,
				LatestState:  outageStateLabel(tc.lang, "stopped_error"),
				LatestDetail: "503 Service Unavailable: no eligible upstream account",
			})
			golden(t, "outage_recovery."+tc.locale, got)
		})
	}
}

func TestOutageCoalescesInterruptedAndUnjudgedIntoOneRecoveryDigest(t *testing.T) {
	s, f, d, todo := newOutageSupervisedService(t, newOutagePlanStore())
	ctx := context.Background()
	f.setLocale("en")

	// Outage 1: provider-wide saturation with typed future recovery metadata.
	recovery1 := time.Now().Add(10 * time.Minute)
	d.setCapacity(saturated("claude", recovery1, false))

	s.taskNotice(ctx, todo, "box", "interrupted", "", "503 Service Unavailable: no eligible upstream account")
	s.superviseJudged(ctx, todo, time.Now().Add(-2*time.Minute), taskDoneCheck{}, errors.New("503 Service Unavailable: upstream attempt budget exhausted"))
	s.taskNotice(ctx, todo, "box", "interrupted", "", "529 overloaded: no other eligible account")

	// Send pass during the active outage must NOT wake the supervisor.
	s.sendDigest(ctx)
	if got := len(f.notices()); got != 0 {
		t.Fatalf("expected 0 supervisor wakes during outage, got %d:\n%v", got, f.notices())
	}
	held, ok := pendingOutageSignal(s, todo.ID)
	if !ok || held.Outage == nil {
		t.Fatalf("expected pending sigOutageRecovery for %s", todo.ID)
	}
	if held.Outage.Suppressed != 3 || held.Outage.Interrupted != 2 || held.Outage.Unjudged != 1 {
		t.Fatalf("unexpected coalesced counts: %+v", held.Outage)
	}

	// Reach recovery point and deliver one coalesced recovery digest.
	s.supervise.mu.Lock()
	cur := s.supervise.pending[todo.ID+"|"+sigOutageRecovery]
	cur.NotBefore = time.Now().Add(-time.Millisecond)
	s.supervise.pending[todo.ID+"|"+sigOutageRecovery] = cur
	s.supervise.mu.Unlock()
	d.setCapacity(proto.CapacitySnapshot{CheckedAt: time.Now(), Providers: []proto.ProviderCapacity{{
		Provider: "claude", Accounts: 2, Available: 1,
	}}})

	s.sendDigest(ctx)
	waitFor(t, "one coalesced recovery digest", func() bool { return len(f.notices()) == 1 })
	msg := entryLine(f.notices()[0])
	for _, want := range []string{
		todo.ID,
		todo.Title,
		"signal=" + sigOutageRecovery,
		"coalesced 3 suppressed signal(s)",
		"2 interrupted",
		"1 unjudged",
		"Latest state:",
		"529 overloaded: no other eligible account",
	} {
		failSupervisionIf(t, !strings.Contains(msg, want), "recovery digest missing %q:\n%s", want, msg)
	}

	// Outage 2 (later, distinct outage): handled as a new event with a fresh suppressed count.
	recovery2 := time.Now().Add(10 * time.Minute)
	d.setCapacity(saturated("claude", recovery2, false))
	s.taskNotice(ctx, todo, "box", "interrupted", "", "503 Service Unavailable: no eligible upstream account")
	s.superviseJudged(ctx, todo, time.Now().Add(-time.Minute), taskDoneCheck{}, errors.New("503 Service Unavailable: no eligible upstream account"))
	s.sendDigest(ctx)
	requireSupervisionEqual(t, len(f.notices()), 1, "expected no wake during second outage, got %d notices")
	held2, ok := pendingOutageSignal(s, todo.ID)
	if !ok || held2.Outage == nil || held2.Outage.Suppressed != 2 {
		t.Fatalf("expected fresh second outage hold with suppressed=2, got ok=%v %+v", ok, held2.Outage)
	}
	if held2.Key == held.Key {
		t.Fatalf("distinct outage reused previous key %q", held.Key)
	}

	// Positive early recovery for Outage 2 releases immediately without waiting for recovery2.
	d.setCapacity(proto.CapacitySnapshot{CheckedAt: time.Now(), Providers: []proto.ProviderCapacity{{
		Provider: "claude", Accounts: 2, Available: 2,
	}}})
	s.superviseWatch(ctx, time.Now())
	s.sendDigest(ctx)
	waitFor(t, "second distinct outage recovery digest", func() bool { return len(f.notices()) == 2 })
	msg2 := entryLine(f.notices()[1])
	failSupervisionIf(t, !strings.Contains(msg2, "signal="+sigOutageRecovery) || !strings.Contains(msg2, "coalesced 2 suppressed signal(s)"), "second outage digest unexpected:\n%s", msg2)
}

func secondOutageTask(t *testing.T, s *Service, first Todo, title, prompt, why string) Todo {
	t.Helper()
	ctx := t.Context()
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": title, "prompt": prompt, "machine": "box", "cwd": "/code/app", "readonly": true,
		"why": why, "done_when": []string{"done"},
	}}})
	requireSupervisionOK(t, supervisionEditError(s.toolTaskPlan(ctx, "conv1", raw)))

	for _, item := range s.todosOf(ctx, "*") {
		if item.ID != first.ID {
			return item
		}
	}
	t.Fatal("second task missing")
	return Todo{}
}

func TestOutageHoldPreservesOwnerDecisionAndUnrelatedFailures(t *testing.T) {
	s, f, d, todo := newOutageSupervisedService(t, newOutagePlanStore())
	ctx := context.Background()
	f.setLocale("en")

	// Create a second task on codex to verify provider scoping.
	codexTodo := secondOutageTask(t, s, todo, "Codex task", "run codex task", "codex work")
	f.setSessions("box",
		proto.Session{
			MachineID: "box", SessionID: todo.Agents[0].SessionID, Agent: "claude", Status: proto.StatusDone,
			TurnError: "503 Service Unavailable: no eligible upstream account", TurnErrorCode: proto.TurnErrorUpstreamUnavailable,
			UpdatedAt: time.Now().Add(-time.Second),
		},
		proto.Session{
			MachineID: "box", SessionID: "s2", Agent: "codex", Status: proto.StatusDone,
			TurnError: "503 Service Unavailable", UpdatedAt: time.Now().Add(-time.Second),
		},
	)
	// Its agent links off the plan's goroutine: wait for it, or the task stays claude's, in the claude outage below
	// (superviseJudged reads the task as it is now, #21624).
	waitFor(t, "the codex task's agent", func() bool { return len(todoNow(s, codexTodo.ID).Agents) > 0 })
	s.todos.mu.Lock()
	if cur := s.todos.todos[codexTodo.ID]; cur != nil && len(cur.Agents) > 0 {
		cur.Agents[0].SessionID = "s2"
		cur.Agents[0].Agent = "codex"
		codexTodo = *cur
	}
	s.todos.mu.Unlock()

	// Only claude is in a provider-wide outage.
	d.setCapacity(saturated("claude", time.Now().Add(10*time.Minute), false))

	// Hold an outage-caused signal on todo (claude).
	s.taskNotice(ctx, todo, "box", "interrupted", "", "503 Service Unavailable: no eligible upstream account")
	if _, ok := pendingOutageSignal(s, todo.ID); !ok {
		t.Fatal("expected claude outage signal to be held")
	}

	// 1. Unrelated auth failure on claude must NOT be held.
	s.taskNotice(ctx, todo, "box", "interrupted", "", "401 Unauthorized: invalid api key")
	waitFor(t, "unrelated auth failure delivered immediately", func() bool { return len(f.notices()) >= 1 })
	if !strings.Contains(f.notices()[0], "401 Unauthorized") {
		t.Fatalf("expected immediate auth failure notice, got:\n%s", f.notices()[0])
	}
	// The held outage signal must still remain held (not leaked into the unrelated digest).
	if _, ok := pendingOutageSignal(s, todo.ID); !ok {
		t.Fatal("outage hold was prematurely released by unrelated failure")
	}

	// 2. Judge model not configured must NOT be held.
	_, notConfiguredErr := ai.New(ai.Config{}).Chat(ctx, ai.Request{})
	s.superviseJudged(ctx, todo, time.Now().Add(-3*time.Minute), taskDoneCheck{}, notConfiguredErr)
	// 3. Valid unsure verdict on a non-outage task must NOT be held.
	s.superviseJudged(ctx, codexTodo, time.Now().Add(-2*time.Minute), taskDoneCheck{Verdict: verdictUnsure, Reason: "ambiguous result"}, nil)
	// 4. Codex outage symptom while only claude is saturated must NOT be held.
	s.taskNotice(ctx, codexTodo, "box", "interrupted", "", "503 Service Unavailable: no eligible upstream account")

	waitFor(t, "unrelated signals delivered while the tasks are active", func() bool {
		joined := strings.Join(f.notices(), "\n")
		return strings.Contains(joined, "判定模型未配置") && strings.Contains(joined, "ambiguous result")
	})

	// 5. Explicit owner decision (verdictNeedsUser even with model error) must NOT be held.
	s.superviseJudged(ctx, codexTodo, time.Now().Add(-time.Minute), taskDoneCheck{
		Verdict: verdictNeedsUser, Reason: "confirm production cutover",
	}, errors.New("503 Service Unavailable"))

	waitFor(t, "owner decision and unrelated failures delivered", func() bool {
		joined := strings.Join(f.notices(), "\n")
		return strings.Contains(joined, "判定模型未配置") &&
			strings.Contains(joined, "ambiguous result") &&
			strings.Contains(joined, "confirm production cutover") &&
			strings.Contains(joined, codexTodo.ID)
	})
	// Still must NOT have delivered the held claude outage recovery digest.
	for _, n := range f.notices() {
		failSupervisionIf(t, strings.Contains(n, "signal="+sigOutageRecovery), "outage recovery digest leaked before recovery:\n%s", n)
	}
}

func TestOutageHoldDropsStaleOrClosedTask(t *testing.T) {
	for _, state := range []string{"closed", "resumed working", "clean turn completed", "parked"} {
		t.Run(state+" during hold", func(t *testing.T) {
			s, f, d, todo := newOutageSupervisedService(t, newOutagePlanStore())
			ctx := context.Background()
			d.setCapacity(saturated("claude", time.Now().Add(10*time.Minute), false))
			s.taskNotice(ctx, todo, "box", "interrupted", "", "503 Service Unavailable: no eligible upstream account")
			if _, ok := pendingOutageSignal(s, todo.ID); !ok {
				t.Fatal("expected outage hold")
			}
			switch state {
			case "closed":
				done := true
				requireSupervisionOK(t, supervisionEditError(s.editTodo(ctx, todo.ID, db.TodoEdit{Done: &done})))
			case "resumed working":
				s.supervisedWorking(ctx, todo)
				if _, ok := pendingOutageSignal(s, todo.ID); ok {
					t.Fatal("supervisedWorking did not clear pending outage hold")
				}
			case "clean turn completed":
				// Session finished a clean turn after the outage symptom without calling supervisedWorking.
				f.setSessions("box", proto.Session{
					MachineID: "box", SessionID: todo.Agents[0].SessionID, Agent: "claude", Status: proto.StatusDone,
					TurnError: "", LastText: "completed cleanly", UpdatedAt: time.Now().Add(time.Second),
				})
			case "parked":
				if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
					v.State = reviewParked
					v.Reviews = append(v.Reviews, TaskReview{
						At: time.Now().UTC(), Verdict: reviewParked, Reason: "waiting on external check", Until: time.Now().Add(time.Hour).UTC(),
						WaitingOn: "external_event",
					})
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			d.setCapacity(proto.CapacitySnapshot{CheckedAt: time.Now(), Providers: []proto.ProviderCapacity{{Provider: "claude", Accounts: 2, Available: 1}}})
			s.sendDigest(ctx)
			if _, ok := pendingOutageSignal(s, todo.ID); state == "closed" && ok {
				t.Fatal("closed task hold was not dropped")
			}
			if got := f.notices(); len(got) != 0 {
				t.Fatalf("obsolete recovery notice: %v", got)
			}
		})
	}
}

func TestOutageWithoutRecoveryMetadataFallsBackToBoundedPath(t *testing.T) {
	for name, capacity := range map[string]proto.CapacitySnapshot{
		"saturated without EarliestRecovery": {CheckedAt: time.Now(), Providers: []proto.ProviderCapacity{{Provider: "claude", Accounts: 2}}},
		"stale saturation is not held":       saturated("claude", time.Now().Add(10*time.Minute), true),
	} {
		t.Run(name, func(t *testing.T) {
			s, f, d, todo := newOutageSupervisedService(t, newOutagePlanStore())
			d.setCapacity(capacity)
			s.taskNotice(t.Context(), todo, "box", "interrupted", "", "503 Service Unavailable: no eligible upstream account")
			if _, ok := pendingOutageSignal(s, todo.ID); ok {
				t.Fatal("unexpected outage hold")
			}
			waitFor(t, "fallback interrupted delivery", func() bool { return len(f.notices()) == 1 })
			if !strings.Contains(f.notices()[0], "signal="+sigInterrupted) {
				t.Fatalf("expected normal interrupted fallback, got:\n%s", f.notices()[0])
			}
		})
	}

	t.Run("ai PausedError with future Until holds and delivers at recovery", func(t *testing.T) {
		s, f, _, todo := newOutageSupervisedService(t, newOutagePlanStore())
		ctx := context.Background()
		f.setLocale("en")
		until := time.Now().Add(80 * time.Millisecond)
		pausedErr := &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: until}}
		s.superviseJudged(ctx, todo, time.Now().Add(-time.Minute), taskDoneCheck{}, pausedErr)
		if _, ok := pendingOutageSignal(s, todo.ID); !ok {
			t.Fatal("expected ai.PausedError with future Until to hold sigUnjudged")
		}
		requireSupervisionEqual(t, len(f.notices()), 0, "expected 0 immediate notices while paused, got %d")
		waitFor(t, "paused recovery digest delivered once Until passes", func() bool { return len(f.notices()) == 1 })
		msg := entryLine(f.notices()[0])
		failSupervisionIf(t, !strings.Contains(msg, "signal="+sigOutageRecovery) || !strings.Contains(msg, "coalesced 1 suppressed signal(s)"), "unexpected paused recovery digest:\n%s", msg)
	})

	t.Run("ai PausedError with past Until falls back immediately", func(t *testing.T) {
		s, f, _, todo := newOutageSupervisedService(t, newOutagePlanStore())
		ctx := context.Background()
		pausedErr := &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: time.Now().Add(-time.Second)}}
		s.superviseJudged(ctx, todo, time.Now().Add(-time.Minute), taskDoneCheck{}, pausedErr)
		if _, ok := pendingOutageSignal(s, todo.ID); ok {
			t.Fatal("past PausedError.Until must not hold signal")
		}
		waitFor(t, "immediate unjudged fallback", func() bool { return len(f.notices()) == 1 })
		if !strings.Contains(f.notices()[0], "signal="+sigUnjudged) {
			t.Fatalf("expected sigUnjudged fallback, got:\n%s", f.notices()[0])
		}
	})
}

func TestOutageHoldUsesGatewayRetryAtRecoveryMetadata(t *testing.T) {
	s, f, d, todo := newOutageSupervisedService(t, newOutagePlanStore())
	ctx := context.Background()
	f.setLocale("en")
	group := testPool
	group.Launchers = []string{"gw-claude"}
	group.QuotaPool = &models.GatewayQuotaPool{Source: "gw1", Provider: "claude"}
	withLauncherGroups(s, group)
	f.setSessions("box", proto.Session{
		MachineID: "box", SessionID: todo.Agents[0].SessionID, Agent: "claude", Launcher: "gw-claude", Status: proto.StatusDone,
		State: proto.StateUnread, TurnError: "503 Service Unavailable: no eligible upstream account",
		TurnErrorCode: proto.TurnErrorUpstreamUnavailable, UpdatedAt: time.Now().Add(-time.Second),
	})
	recovery := time.Now().Add(80 * time.Millisecond)
	d.mu.Lock()
	d.gatewayRetry = func(source, provider string, now time.Time) time.Time {
		if source == "gw1" && provider == "claude" && recovery.After(now) {
			return recovery
		}
		return time.Time{}
	}
	d.mu.Unlock()

	s.taskNotice(ctx, todo, "box", "interrupted", "", "503 Service Unavailable: no eligible upstream account")
	s.superviseJudged(ctx, todo, time.Now().Add(-time.Minute), taskDoneCheck{Verdict: verdictUnsure, Reason: "no reply", reasonKey: checkReasonNoReply}, nil)
	held, ok := pendingOutageSignal(s, todo.ID)
	if !ok || held.Outage == nil || held.Outage.Source != outageSourceGateway || held.Outage.Suppressed != 2 {
		t.Fatalf("expected gateway-backed outage hold with suppressed=2, got ok=%v %+v", ok, held.Outage)
	}
	waitFor(t, "gateway outage recovery digest", func() bool { return len(f.notices()) == 1 })
	msg := entryLine(f.notices()[0])
	failSupervisionIf(t, !strings.Contains(msg, "signal="+sigOutageRecovery) || !strings.Contains(msg, "coalesced 2 suppressed signal(s)"), "unexpected gateway recovery digest:\n%s", msg)
}

func TestOutageHoldPersistsAcrossRestartAndSeparatesPerTaskDigests(t *testing.T) {
	st := newOutagePlanStore()
	s1, f1, d1, todo1 := newOutageSupervisedService(t, st)
	ctx := context.Background()
	f1.setLocale("en")

	todo2 := secondOutageTask(t, s1, todo1, "Second supervised task", "fix second bug", "second task")
	recovery := time.Now().Add(10 * time.Minute)
	d1.setCapacity(saturated("claude", recovery, false))

	s1.taskNotice(ctx, todo1, "box", "interrupted", "", "503 Service Unavailable: no eligible upstream account")
	s1.superviseJudged(ctx, todo1, time.Now().Add(-time.Minute), taskDoneCheck{}, errors.New("503 Service Unavailable: no eligible upstream account"))
	s1.taskNotice(ctx, todo2, "box", "interrupted", "", "503 Service Unavailable: no eligible upstream account")

	// Restart manager on the same store before recovery, carrying over the persisted todos.
	s2, f2 := newQuietServiceOn(t, st)
	f2.setLocale("en")
	d2 := &outageTestDevices{hub: f2}
	d2.setCapacity(proto.CapacitySnapshot{CheckedAt: time.Now(), Providers: []proto.ProviderCapacity{{
		Provider: "claude", Accounts: 2, Available: 1,
	}}})
	s2.devs = d2
	s1.todos.mu.RLock()
	s2.todos.mu.Lock()
	s2.todos.todos = map[string]*Todo{}
	for id, item := range s1.todos.todos {
		cp := *item
		s2.todos.todos[id] = &cp
	}
	s2.todos.loaded = true
	s2.todos.mu.Unlock()
	s1.todos.mu.RUnlock()
	f2.setSessions("box", proto.Session{
		MachineID: "box", SessionID: todo1.Agents[0].SessionID, Agent: "claude", Status: proto.StatusDone,
		TurnError: "503 Service Unavailable: no eligible upstream account", UpdatedAt: time.Now().Add(-time.Second),
	})
	requireSupervisionOK(t, s2.ensureTodosLoaded(ctx))
	s2.restoreSupervisePending(ctx)
	s2.recheckOutageHolds(ctx, time.Now())
	s2.sendDigest(ctx)

	waitFor(t, "restarted coalesced per-task recovery digests", func() bool { return len(f2.notices()) == 1 })
	body := f2.notices()[0]
	failSupervisionIf(t, !strings.Contains(body, todo1.ID) || !strings.Contains(body, "coalesced 2 suppressed signal(s)"), "missing coalesced task 1 entry after restart:\n%s", body)
	failSupervisionIf(t, !strings.Contains(body, todo2.ID) || !strings.Contains(body, "coalesced 1 suppressed signal(s)"), "missing coalesced task 2 entry after restart:\n%s", body)
}

func TestTaskInterruptedNotice(t *testing.T) {
	for name, machine := range map[string]string{"two machines": "mac", "skew across machines": "mac", "skew on one machine": "box"} {
		runTurnBubble(t, name, func(t *testing.T, s *Service, f *fakeHub, todo Todo) {
			ctx := t.Context()
			f.listSession(machine, "s2")
			requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, machine, "s2", todo.Title, "/code/app", "claude"))
			a, b := reviewWorker(proto.StatusWorking), reviewWorker(proto.StatusWorking)
			b.MachineID, b.SessionID = machine, "s2"
			list := func() {
				if machine == "box" {
					f.setSessions("box", a, b)
				} else {
					f.setSessions("box", a)
					f.setSessions(machine, b)
				}
			}
			list()
			s.taskWorking(ctx, "box", "s1", startRow{})
			s.taskWorking(ctx, machine, "s2", startRow{})
			a.Status, a.TurnError, a.UpdatedAt = proto.StatusDone, "connection reset", turnStamp()
			list()
			s.taskTurnEnded(ctx, "box", "s1")
			failSupervisionIf(t, len(recoveryReceipts(t, s, todo.ID)) != 0, "settled while the second agent was running")
			b.Status, b.LastText, b.UpdatedAt = proto.StatusDone, "partial answer", turnStamp()
			list()
			f.setItems(turnPage("first", b.LastText, true)...)
			sweeps(t, s, todo.ID, 2) // The second sweep replays the untold interruption from the ledger.
			time.Sleep(time.Second)  // sleep-ok: drain digest timers on the bubble clock
			if got := f.notices(); len(got) != 1 || !strings.Contains(got[0], "box session_id=s1") {
				t.Fatalf("sweep notices: %v", got)
			}
			a.TurnError = ""
			if name != "two machines" {
				a.UpdatedAt = time.Now().Add(time.Hour)
			}
			for i, turn := range []string{"second", "third"} {
				b.Status, b.TurnError, b.UpdatedAt = proto.StatusWorking, "", turnStamp()
				list()
				s.taskWorking(ctx, machine, "s2", startRow{})
				b.Status, b.TurnError, b.UpdatedAt = proto.StatusDone, "connection reset", turnStamp()
				list()
				f.setItems(turnPage(turn, b.LastText, true)...)
				s.taskTurnEnded(ctx, machine, "s2")
				time.Sleep(time.Second) // sleep-ok: drain digest timers on the bubble clock
				got, receipts := f.notices(), recoveryReceipts(t, s, todo.ID)
				failSupervisionIf(t, len(receipts) != i+2 || len(got) != 2 || !strings.Contains(got[1], machine+" session_id=s2"), "receipts: %v, notices: %v", receipts, got)
			}
		})
	}
}

func TestTaskInterruptedNoticeMissingAgent(t *testing.T) {
	s, f, _, todo := newOutageSupervisedService(t, newOutagePlanStore())
	ctx := t.Context()
	g := superviseSignal{Todo: todo.ID, Kind: sigInterrupted, Machine: "mac", Session: todo.Agents[0].SessionID, At: time.Now()}
	f.mu.Lock()
	f.devices = append(f.devices, Device{ID: "mac", Name: "Studio", Online: true, Reachable: true})
	f.mu.Unlock()
	requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "mac", g.Session, todo.Title, "/code/app", "claude"))
	f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: g.Session, LastText: "local answer", Status: proto.StatusDone, UpdatedAt: time.Now()})
	for _, tc := range []struct {
		machine, session, name, last string
		outage                       bool
	}{
		{"box", g.Session, "box", "partial work before provider outage", true},
		{"mac", g.Session, "Studio", "local answer", false},
		{"mac", "archived-session", "Studio", "", false},
	} {
		g.Machine, g.Session = tc.machine, tc.session
		e, ok := s.digestEntry(ctx, g, "")
		if !ok || e.AgentID != g.Session || e.Session != short(g.Session) || e.Machine != tc.name || e.Last != tc.last || s.isOutageCausedInterrupted(ctx, onlyTodo(s), g) != tc.outage {
			t.Fatalf("interrupted %s/%s: entry=%+v, ok=%v", g.Machine, g.Session, e, ok)
		}
	}
}
