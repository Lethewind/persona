package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// newSentinelService builds a supervised service backed by an in-memory store that also keeps task plans, so the
// fixture's task plan and the durable recovery budget document both persist across the classify → watch steps.
func newSentinelService(t *testing.T) (*Service, *fakeHub, Todo) {
	t.Helper()
	st := &sentinelPlanStore{planMemStore: &planMemStore{memStore: memStoreOf(map[string][]byte{}), plans: map[string]db.TaskPlanRow{}}}
	s, f, todo := newSupervisedServiceOn(t, st)
	// The R6 offload runs nudge deliveries on worker goroutines; every sentinel test must let those settle before the
	// fixture (and its fake hub) is torn down.
	t.Cleanup(func() { waitSentinelNudgeWorkers(t, s) })
	return s, f, todo
}

// waitSentinelNudgeWorkers waits for all off-sweep sentinel nudge deliveries to finish their accounting.
func waitSentinelNudgeWorkers(t *testing.T, s *Service) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.supervise.sentinelWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("sentinel recovery nudge worker outlived the test")
	}
}

// lastAgentSentParams returns the most recent session.send params recorded by the fake, under the fake's lock: the
// nudge delivery now runs on a worker goroutine (#19627 ARK R6 P2), so reading f.agentSent directly races.
func lastAgentSentParams(f *fakeHub) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.agentSent) == 0 {
		return nil
	}
	return f.agentSent[len(f.agentSent)-1]
}

// sentinelPlanStore fills the plan-state update that the shared planMemStore test double leaves to noPlans.
type sentinelPlanStore struct {
	*planMemStore
}

func (m *sentinelPlanStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	p, ok := m.plans[id]
	if !ok {
		return false, db.ErrTaskPlanNotFound
	}
	p.State = to
	if len(tasks) > 0 {
		p.Tasks = tasks
	}
	p.UpdatedAt = at
	m.plans[id] = p
	return true, nil
}

// withSentinelGap makes the inter-nudge spacing deterministic (0) for a test.
func withSentinelGap(t *testing.T, d time.Duration) {
	t.Helper()
	old := sentinelRecoveryGap
	sentinelRecoveryGap = d
	t.Cleanup(func() { sentinelRecoveryGap = old })
}

// withSentinelNotReadyBound makes the consecutive-unreadable-sweep bound deterministic for a test.
func withSentinelNotReadyBound(t *testing.T, n int) {
	t.Helper()
	old := sentinelNotReadyMost
	sentinelNotReadyMost = n
	t.Cleanup(func() { sentinelNotReadyMost = old })
}

// sentinelTestAgents is the stopped, reachable task agent the planner expects.
func sentinelTestAgents() []proto.Session {
	return []proto.Session{{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread}}
}

func sentinelBudget(t *testing.T, s *Service) sentinelRecoveryDoc {
	t.Helper()
	return s.loadSentinelRecovery(context.Background())
}

// countSentinelEscalationNotices counts rendered interrupted-escalation notices in the fake hub's main conversation.
// The cap branch emits the escalation synchronously and the caller has already awaited its rendered notice; a repeat
// sweep with the durable Escalated flag set returns before queueing anything, so the exactly-once count is observed
// directly from the append-only fake without a fixed sleep (the Go test sleep ratchet refuses new time.Sleep calls).
func countSentinelEscalationNotices(f *fakeHub) int {
	count := 0
	for _, n := range f.notices() {
		if strings.Contains(n, "signal=interrupted") && strings.Contains(n, "No response requested.") {
			count++
		}
	}
	return count
}

// waitSentinelEscalation waits for what: a rendered interrupted escalation notice whose text has want. It returns it.
func waitSentinelEscalation(t *testing.T, f *fakeHub, what, want string) (esc string) {
	t.Helper()
	waitFor(t, what, func() bool {
		for _, esc = range f.notices() {
			if strings.Contains(esc, "signal=interrupted") && strings.Contains(esc, want) {
				return true
			}
		}
		return false
	})
	return esc
}

// The classifier hook records a pending episode and the watch planner sends the first bounded nudge through the
// supervised-task send path, with the stable marker and a durable attempt count.
func TestSentinelRecoverySendsBoundedNudge(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	// The supervised task's agent s1 is registered on machine box in the fake hub session list, as a settled
	// (done, not working) agent; sendToTask resolves agents through the hub.
	f.setSessions("box", sentinelTestAgents()[0])

	failSupervisionIf(t, !s.noteSentinelTurn(ctx, todo, time.Now()), "noteSentinelTurn should own the sentinel turn for an open supervised task")
	doc := sentinelBudget(t, s)
	ep := doc[todo.ID]
	failSupervisionIf(t, !ep.Pending || ep.Attempts != 0, "episode after classify = %+v, want pending attempts 0", ep)

	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())

	var sent []string
	waitFor(t, "the resume nudge to the agent", func() bool {
		sent = sentToAgent(f)
		return len(sent) == 1
	})
	if !strings.Contains(sent[0], sentinelRecoveryPromptMarker) || !strings.Contains(sent[0], "No response requested.") {
		t.Fatalf("nudge prompt missing marker/sentinel: %q", sent[0])
	}
	// The delivery runs on an off-sweep worker (#19627 ARK R6 P2); wait for its durable accounting.
	waitFor(t, "the nudge episode accounting", func() bool {
		return sentinelBudget(t, s)[todo.ID].Attempts == 1 && !sentinelBudget(t, s)[todo.ID].Pending
	})
	ep = sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, ep.Attempts != 1 || ep.Pending, "episode after nudge = %+v, want attempts 1 pending false", ep)
	for _, n := range f.notices() {
		failSupervisionIf(t, strings.Contains(n, "signal=interrupted"), "escalation before budget exhausted: %s", n)
	}
}

// At the cap, another pending sentinel produces exactly one user-level interrupted escalation and no further nudge.
func TestSentinelRecoveryEscalatesOnceAtCap(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	cap := sentinelRecoveryCap(s.settings(ctx))

	doc := sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "orig-work", WorkKey: "orig-work", Attempts: cap, Pending: true,
	}}
	s.saveSentinelRecovery(ctx, doc)

	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())

	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("at cap the planner must not send another nudge, got %d", len(sent))
	}
	esc := waitSentinelEscalation(t, f, "the interrupted escalation notice", "")
	failSupervisionIf(t, !strings.Contains(esc, "No response requested."), "escalation detail lacks the sanitized sentinel cause: %s", esc)
	// A repeated sweep with the escalated flag must not re-emit: the doc was persisted with Escalated by the cap
	// branch above and the repeat entry returns before queueing a signal, so the already-rendered notice count is
	// observed directly (no fixed sleep; the sleep ratchet counts new time.Sleep calls in test files).
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())
	if escCount := countSentinelEscalationNotices(f); escCount != 1 {
		t.Fatalf("escalation emitted %d times across repeated sweeps, want 1; notices=%v", escCount, f.notices())
	}
	failSupervisionIf(t, !sentinelBudget(t, s)[todo.ID].Escalated, "episode should be marked escalated durably")
}

// Eligibility negatives: a task already waiting for review clears the episode; a working agent is not nudged.
func TestSentinelRecoveryEligibility(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()

	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.State = reviewPending
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{EpisodeKey: "w", Pending: true}})
	current := todoNow(s, todo.ID)
	s.maybeSentinelRecovery(ctx, current, sentinelTestAgents(), machineSessions{}, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("pending-review task must not be nudged: %v", sent)
	}
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("pending-review episode should be cleared, got %+v", got)
	}

	s2, f2, todo2 := newSentinelService(t)
	s2.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo2.ID: sentinelEpisode{EpisodeKey: "w", Pending: true}})
	working := []proto.Session{{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking}}
	s2.maybeSentinelRecovery(ctx, todo2, working, machineSessions{}, time.Now())
	if sent := sentToAgent(f2); len(sent) != 0 {
		t.Fatalf("working agent must not be nudged: %v", sent)
	}
}

// With the feature explicitly switched off, the classifier hook declines and the planner no-ops (historical behavior).
func TestSentinelRecoveryDisabled(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	off := false
	setSettings(t, s, func(v *Settings) { v.SentinelRecovery = &off })
	failSupervisionIf(t, s.sentinelRecoveryEnabled(ctx), "sentinel recovery should be disabled by the setting")
	failSupervisionIf(t, s.noteSentinelTurn(ctx, todo, time.Now()), "noteSentinelTurn must decline when the feature is off")
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{EpisodeKey: "w", Pending: true}})
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("disabled planner must not send nudges: %v", sent)
	}
}

// A delayed first nudge whose originating turn has been superseded by a newer, non-sentinel judged turn is dropped
// (the stale prompt must not be sent) and the episode is cleared (review P3).
func TestSentinelRecoveryDropsStaleArmedNudge(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	oldWork := time.Now().Add(-time.Hour).UTC()
	newWork := time.Now().UTC()
	// Seed the turn ledger with a newer turn that was judged as a normal (non-sentinel) outcome. Mark the ledger
	// loaded so turnOf reads this in-memory seed instead of reloading the (empty) store document.
	b := &s.tasks.turns
	b.mu.Lock()
	b.loaded = true
	if b.doc.Turns == nil {
		b.doc.Turns = map[string]taskTurn{}
	}
	b.doc.Turns[todo.ID] = taskTurn{
		State:  turnDone,
		Work:   newWork,
		Judged: &turnJudged{Check: taskDoneCheck{Verdict: verdictNotDone}},
	}
	b.mu.Unlock()
	doc := sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: oldWork.Format(time.RFC3339Nano), WorkKey: oldWork.Format(time.RFC3339Nano), Pending: true,
	}}
	s.saveSentinelRecovery(ctx, doc)

	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())

	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("stale armed nudge must not be sent after a newer non-sentinel turn, got %v", sent)
	}
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("stale episode should be cleared, got %+v", got)
	}
}

// Round-2 ARK P2: with multiple agents, a busy sibling (working / needs-you) must block the nudge entirely rather
// than let pickTaskAgent route the automatic instruction into the active/owner-waiting session; when all are settled
// the nudge is sent directly to the most recently updated idle target.
func TestSentinelRecoveryMultiAgentTargeting(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	old := time.Now().Add(-time.Minute)
	newer := time.Now()

	// One working sibling + one idle: the guard waits, no send.
	busy := []proto.Session{
		{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: old},
		{SessionID: "s2", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: newer},
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{EpisodeKey: "ep", WorkKey: "w", Pending: true}})
	s.maybeSentinelRecovery(ctx, todo, busy, machineSessions{}, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("busy sibling must block the nudge, got %d sends", len(sent))
	}
	if ep := sentinelBudget(t, s)[todo.ID]; !ep.Pending || ep.Attempts != 0 {
		t.Fatalf("episode should stay armed at 0 attempts, got %+v", ep)
	}

	// All settled: target is the most recently updated idle session s2, and the send carries its session id.
	f.mu.Lock()
	f.agentSent = nil
	f.mu.Unlock()
	idle := []proto.Session{
		{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: old},
		{SessionID: "s2", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: newer},
	}
	s.maybeSentinelRecovery(ctx, todo, idle, machineSessions{}, time.Now())
	waitFor(t, "the nudge to the idle target", func() bool { return len(sentToAgent(f)) == 1 })
	params := lastAgentSentParams(f)
	if sid, _ := params["session_id"].(string); sid != "s2" {
		t.Fatalf("nudge target session = %v, want s2 (most recent settled)", params["session_id"])
	}
	if mid, _ := params["client_msg_id"].(string); !strings.Contains(mid, "sentinel-recovery:"+todo.ID+":ep:1") {
		t.Fatalf("client_msg_id = %q", mid)
	}
	waitFor(t, "the idle-target episode accounting", func() bool {
		return sentinelBudget(t, s)[todo.ID].Attempts == 1
	})
	if ep := sentinelBudget(t, s)[todo.ID]; ep.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", ep.Attempts)
	}
}

// Round-3 P1: when the target session is a read-only stopped agent (OOM/self-exit/restart), a plain session.send is
// refused; the planner must route through the guarded resume path (session.start) and count the attempt, instead of
// leaving Pending stuck and spinning. In the unit harness resumeAllowed refuses because the fake session carries no
// stop cause (an old node); the planner logs that refusal and, per the r5 correction, keeps the episode armed so the
// cap escalation remains reachable on later sweeps.
func TestSentinelRecoveryResumesStoppedTarget(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	stopped := proto.Session{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusInterrupted, State: proto.StateUnknown}
	f.setSessions("box", stopped)
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep", WorkKey: "w", Pending: true, ReopenedAt: "",
	}})

	s.maybeSentinelRecovery(ctx, todo, []proto.Session{stopped}, machineSessions{}, time.Now())

	// The resume path is attempted (the fake records the session.start route; the guard's refusal is logged).
	waitFor(t, "the resume session.start", func() bool { return len(startCalls(f)) >= 1 })
	waitFor(t, "the stopped-resume attempt accounting", func() bool {
		return sentinelBudget(t, s)[todo.ID].Attempts == 1
	})
	ep := sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, ep.Attempts != 1, "episode after stopped resume refusal = %+v, want attempts 1", ep)
	failSupervisionIf(t, !ep.Pending || ep.Escalated, "a refused resume below the cap must keep the episode armed (Pending=true, Escalated=false), got %+v", ep)
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("a stopped target must not receive a bare DeviceSessionSend, got %v", sent)
	}
}

// r5 self-review regression (found by an adversarial two-sweep probe): a refused stopped-resume used to write
// Pending=false with Attempts advanced. The sweep entry guard drops exactly Pending=false/Escalated=false episodes
// before the cap branch, so with cap=1 the one-time escalation was unreachable and the task was stranded after the
// normal stop signal had been suppressed. A refused attempt must stay armed; the next fresh-doc sweep then reaches
// the cap branch and emits the single interrupted escalation.
func TestSentinelRecoveryRefusedResumeConvergesToEscalation(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	capOne := 1
	setSettings(t, s, func(v *Settings) { v.SentinelRecoveryMaxNudges = &capOne })
	stopped := proto.Session{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusInterrupted, State: proto.StateUnknown}
	f.setSessions("box", stopped)
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep1", WorkKey: "w1", Pending: true,
	}})
	agents := []proto.Session{stopped}

	// Sweep 1: resume guard refuses (fake session has no stop cause); attempt counted, episode stays armed at cap.
	s.maybeSentinelRecovery(ctx, todo, agents, machineSessions{}, time.Now())
	waitFor(t, "the refused-resume attempt accounting", func() bool {
		return sentinelBudget(t, s)[todo.ID].Attempts == 1
	})
	ep := sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, ep.Attempts != 1 || !ep.Pending || ep.Escalated, "after refused attempt = %+v, want attempts 1 pending true escalated false", ep)

	// Sweep 2 with a freshly loaded document, exactly as production superviseWatch does each tick: the cap branch
	// must now fire the escalation instead of the entry guard parking the episode. The escalation is queued as a
	// supervision signal and rendered into the main conversation's digest (the same notice path the cap test pins).
	// The sweep is now, as production's is: a sweep time ahead of the clock held the escalation's digest until then.
	doc2 := s.loadSentinelRecovery(ctx)
	s.maybeSentinelRecoveryDoc(ctx, todo, agents, machineSessions{}, time.Now(), doc2)
	escNotice := waitSentinelEscalation(t, f, "the exhausted escalation notice", "No response requested.")
	failSupervisionIf(t, !strings.Contains(escNotice, strconv.Itoa(capOne)), "escalation notice should carry the attempt count %d: %q", capOne, escNotice)
	ep = sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, !ep.Escalated || ep.Pending, "after cap sweep = %+v, want escalated true pending false", ep)

	// Sweep 3: the durable Escalated flag suppresses a duplicate emission; the repeat entry returns before queueing
	// another signal, so the rendered interrupted-notice count stays exactly one. Poll with the shared helper (the
	// digest pump renders asynchronously) and assert the count directly — no fixed sleep.
	s.maybeSentinelRecovery(ctx, todo, agents, machineSessions{}, time.Now().Add(2*time.Second))
	waitFor(t, "the escalation notice count after the repeat sweep", func() bool {
		return countSentinelEscalationNotices(f) == 1
	})
	if count := countSentinelEscalationNotices(f); count != 1 {
		t.Fatalf("escalation notice count after a repeat sweep = %d, want exactly 1; notices=%v", count, f.notices())
	}
}

// Round-5 P2 (ARK inline 4812064610): the normal (non-stopped) direct-send branch must count a persistent
// DeviceSessionSend failure against the budget exactly like the stopped-resume branch, so the episode reaches the
// cap and emits the one-time escalation instead of retrying forever with Pending=true and no Attempts growth.
func TestSentinelRecoveryDirectSendFailureConvergesToEscalation(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	capOne := 1
	setSettings(t, s, func(v *Settings) { v.SentinelRecoveryMaxNudges = &capOne })
	// The settled target is the ordinary done/unread agent (NOT classified stoppedAgent), so the planner takes the
	// direct DeviceSessionSend branch. The node lists the session but every send fails (e.g. a read-only /
	// agent_stopped shape stoppedAgent does not recognize).
	agent := sentinelTestAgents()[0]
	f.setSessions("box", agent)
	f.failSend = errors.New("session send refused: agent is read-only")
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep1", WorkKey: "w1", Pending: true,
	}})
	agents := []proto.Session{agent}

	// Sweep 1: direct send fails; the failed attempt must be counted and the episode stay armed at the cap.
	s.maybeSentinelRecovery(ctx, todo, agents, machineSessions{}, time.Now())
	waitFor(t, "the failed direct-send attempt accounting", func() bool {
		return sentinelBudget(t, s)[todo.ID].Attempts == 1
	})
	ep := sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, ep.Attempts != 1 || !ep.Pending || ep.Escalated, "after failed direct send = %+v, want attempts 1 pending true escalated false", ep)
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("a failed send must not record a delivered nudge, got %d", len(sent))
	}

	// Sweep 2 with a freshly loaded document (production watch reloads each tick): cap reached -> escalation once.
	// It is now, not ahead of the clock, so the escalation's digest is due at once (see the refused-resume test).
	doc2 := s.loadSentinelRecovery(ctx)
	s.maybeSentinelRecoveryDoc(ctx, todo, agents, machineSessions{}, time.Now(), doc2)
	escNotice := waitSentinelEscalation(t, f, "the exhausted escalation notice after direct-send failures", "No response requested.")
	failSupervisionIf(t, !strings.Contains(escNotice, strconv.Itoa(capOne)), "escalation notice should carry the attempt count %d: %q", capOne, escNotice)
	ep = sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, !ep.Escalated || ep.Pending, "after cap sweep = %+v, want escalated true pending false", ep)
}

// Round-6 P2 (ARK inline 4812289758, confidence 0.62): the nudge RPC — a stopped-agent resume that can block for
// minutes plus compaction, or a direct send up to its timeout — must not run inline on the single superviseLoop
// goroutine, where one slow restart would stall every supervised task's signals, digest and relay sweeps. The
// planner must dispatch the delivery to a worker and return; while that delivery is in flight, a later sweep with a
// freshly loaded document must not dispatch a duplicate for the same task.
func TestSentinelRecoveryNudgeDeliveryOffLoopAndDedupedInFlight(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	agent := sentinelTestAgents()[0] // settled done/unread -> direct DeviceSessionSend branch
	f.setSessions("box", agent)

	entered := make(chan struct{})
	release := make(chan struct{})
	var hookOnce sync.Once
	var acceptedSends atomic.Int32
	// Block the session.send call inside the fake (no fake lock held) until the test releases it, so the delivery is
	// observably in flight. The gate hook is one-shot in the fake; the accepted-send counter below is the duplicate
	// RPC proof (a second worker's send would reach deviceCall and count while the first is still blocked).
	f.beforeSend = func() {
		hookOnce.Do(func() { close(entered) })
		<-release
	}
	f.onSend = func(*fakeHub, map[string]any) { acceptedSends.Add(1) }
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep", WorkKey: "w", Pending: true,
	}})
	agents := []proto.Session{agent}

	plannerReturned := make(chan struct{})
	go func() {
		s.maybeSentinelRecovery(ctx, todo, agents, machineSessions{}, time.Now())
		close(plannerReturned)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the nudge send never reached the fake hub")
	}
	// The planner call must already be back: the RPC runs on a worker, not on the sweep goroutine. Against the old
	// inline implementation this select times out.
	select {
	case <-plannerReturned:
	case <-time.After(2 * time.Second):
		close(release) // unblock the worker so the test cleanup can drain it
		t.Fatal("maybeSentinelRecovery blocked on the nudge RPC: delivery is not off the supervision loop (#19627 ARK R6 P2)")
	}

	// A second sweep (freshly loaded durable doc, as production superviseWatch does each 30 s tick) while the first
	// delivery is still blocked must skip dispatch via the process-local in-flight set: no second accepted send.
	s.maybeSentinelRecovery(ctx, todo, agents, machineSessions{}, time.Now().Add(time.Second))
	s.supervise.sentinelInflightMu.Lock()
	_, busy := s.supervise.sentinelInflight[todo.ID]
	s.supervise.sentinelInflightMu.Unlock()
	failSupervisionIf(t, !busy, "the in-flight set should track the task's running nudge delivery")
	requireSupervisionEqual(t, acceptedSends.Load(), 0, "accepted sends while the first delivery is blocked = %d, want 0 (a duplicate dispatch reached the hub)")

	close(release)
	s.supervise.sentinelWg.Wait() // the worker saves its accounting before it releases the marker
	if ep := sentinelBudget(t, s)[todo.ID]; ep.Attempts != 1 || ep.Pending {
		t.Fatalf("after the off-loop nudge = %+v, want attempts 1 pending false", ep)
	}
	requireSupervisionEqual(t, acceptedSends.Load(), 1, "accepted sends after settlement = %d, want exactly 1")
	s.supervise.sentinelInflightMu.Lock()
	_, busy = s.supervise.sentinelInflight[todo.ID]
	s.supervise.sentinelInflightMu.Unlock()
	failSupervisionIf(t, busy, "the in-flight marker was not released after the delivery settled")
}

// Round-6 offload race: while a worker's nudge RPC is out (a stopped resume can take minutes), a later sweep can
// clear the episode (task reached review/closed, reopen generation changed) or a newer sentinel stretch can replace
// it. The worker's settlement must key its accounting to the dispatch's EpisodeKey and must not resurrect a cleared
// episode or mis-account the new one.
func TestSentinelRecoveryInFlightSettlementDoesNotResurrectClearedEpisode(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	agent := sentinelTestAgents()[0]
	f.setSessions("box", agent)

	entered := make(chan struct{})
	release := make(chan struct{})
	var hookOnce sync.Once
	f.beforeSend = func() {
		hookOnce.Do(func() { close(entered) })
		<-release
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep1", WorkKey: "w1", Pending: true,
	}})

	s.maybeSentinelRecovery(ctx, todo, []proto.Session{agent}, machineSessions{}, time.Now())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the nudge send never reached the fake hub")
	}

	// While the delivery is blocked in the RPC, a later sweep clears the episode (e.g. the task reached review).
	s.clearSentinelRecovery(ctx, todo.ID)
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("episode should be cleared while the delivery is in flight, got %+v", got)
	}

	close(release)
	// Wait for the worker to finish settlement and release its in-flight marker.
	waitFor(t, "the in-flight worker to settle", func() bool {
		s.supervise.sentinelInflightMu.Lock()
		_, busy := s.supervise.sentinelInflight[todo.ID]
		s.supervise.sentinelInflightMu.Unlock()
		return !busy
	})
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("a late settlement must not resurrect the cleared episode, got %+v", got)
	}
	if sent := sentToAgent(f); len(sent) != 1 {
		t.Fatalf("the blocked nudge should still have been delivered once, got %d sends", len(sent))
	}
}

// Round-3 P2: an episode armed before the task was closed and reopened carries the old ReopenedAt generation; after
// reopen the planner must discard it instead of nudging the new stretch.
func TestSentinelRecoveryDropsEpisodeAfterReopen(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	oldGen := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	// Simulate the task having been reopened with a newer ReopenedAt.
	reopened := time.Now().UTC()
	todo.ReopenedAt = &reopened
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "old", WorkKey: "old-w", Pending: true, ReopenedAt: oldGen,
	}})

	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now())

	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("stale episode after reopen must not send a nudge, got %v", sent)
	}
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("stale episode should be cleared on reopen generation change, got %+v", got)
	}
}

// r4 P2 regression: the sweep-level prune drops episodes for tasks that finished or were deleted (absent from the
// tick's openIDs set) while keeping episodes for still-open tasks. Without it the shared settings document grows one
// object per sentinel-hit task for the hub's lifetime, since finished tasks never reach the per-task planner's clear.
func TestSentinelRecoveryPrunesClosedTaskEpisodes(t *testing.T) {
	s, _, todo := newSentinelService(t)
	ctx := context.Background()
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{
		todo.ID:     sentinelEpisode{EpisodeKey: "open", Pending: true},
		"done-task": sentinelEpisode{EpisodeKey: "done", Attempts: 2, Escalated: true},
		"deleted":   sentinelEpisode{EpisodeKey: "deleted", Pending: true},
	})

	s.pruneSentinelRecovery(ctx, map[string]bool{todo.ID: true})

	got := sentinelBudget(t, s)
	if _, ok := got[todo.ID]; !ok {
		t.Fatalf("episode for open task %q must be retained, doc = %+v", todo.ID, got)
	}
	for _, closed := range []string{"done-task", "deleted"} {
		if _, ok := got[closed]; ok {
			t.Fatalf("episode for closed task %q must be pruned, doc = %+v", closed, got)
		}
	}

	// A nil open set means "no sweep membership data": prune must be a no-op rather than wipe the document.
	s.pruneSentinelRecovery(ctx, nil)
	if got := sentinelBudget(t, s); len(got) != 1 {
		t.Fatalf("nil openIDs must not delete episodes, doc = %+v", got)
	}
}

// The cap is clamped to [1,3] and defaults to 2.
func TestSentinelRecoveryCapClamp(t *testing.T) {
	if got := sentinelRecoveryCap(Settings{}); got != sentinelRecoveryMaxNudgesDefault {
		t.Fatalf("default cap = %d, want %d", got, sentinelRecoveryMaxNudgesDefault)
	}
	for _, tc := range []struct{ in, want int }{
		{0, 1}, {-5, 1}, {1, 1}, {2, 2}, {3, 3}, {99, 3},
	} {
		n := tc.in
		if got := sentinelRecoveryCap(Settings{SentinelRecoveryMaxNudges: &n}); got != tc.want {
			t.Fatalf("cap(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// R8 P2 (inline 4813565442): when the armed worker is unreadable (machine session-list error / no live sessions),
// every sweep used to return before advancing any budget, so the cap escalation was unreachable for the offline/OOM
// case the feature targets. Consecutive unreadable sweeps now count and converge to the one-time interrupted
// escalation at sentinelNotReadyMost, with no nudge dispatched.
func TestSentinelRecoveryUnreadableWorkerEscalatesAtNotReadyBound(t *testing.T) {
	withSentinelGap(t, 0)
	withSentinelNotReadyBound(t, 3)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	// The task's agent is registered on "box"; the watch's machine session list reports a read failure (offline node).
	lists := machineSessions{"box": {err: errors.New("session list unavailable: node offline")}}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-offline", WorkKey: "w-offline", Pending: true,
	}})

	// A second apart, the last one now: an escalation signalled ahead of the clock waits that long for its digest.
	for sweep := 1; sweep <= sentinelNotReadyMost; sweep++ {
		s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), lists, time.Now().Add(time.Duration(sweep-sentinelNotReadyMost)*time.Second))
	}
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("an unreadable worker must never receive a nudge, got %v", sent)
	}
	esc := waitSentinelEscalation(t, f, "the unreadable-worker escalation notice", "could not be read or reached")
	failSupervisionIf(t, !strings.Contains(esc, "3 consecutive supervision sweeps"), "escalation detail should carry the bound count: %q", esc)
	ep := sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, !ep.Escalated || ep.Pending, "episode after the not-ready bound = %+v, want escalated true pending false", ep)
	if ep.NotReady != sentinelNotReadyMost {
		t.Fatalf("NotReady = %d, want %d (count retained on the escalated episode)", ep.NotReady, sentinelNotReadyMost)
	}
	// A further sweep with the durable Escalated flag must not re-emit.
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), lists, time.Now().Add(10*time.Second))
	if count := countSentinelEscalationNotices(f); count != 1 {
		t.Fatalf("unreadable escalation emitted %d times, want exactly 1; notices=%v", count, f.notices())
	}
}

// A reachable but busy/unsettled worker (a working session) is an active-turn wait, not an outage: it must not
// advance the unreadable bound or escalate, and no nudge is sent while the agent works.
func TestSentinelRecoveryBusyReachableWorkerDoesNotCountNotReady(t *testing.T) {
	withSentinelGap(t, 0)
	withSentinelNotReadyBound(t, 2)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	working := []proto.Session{{SessionID: "s1", MachineID: "box", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking}}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-busy", WorkKey: "w-busy", Pending: true,
	}})
	for sweep := 0; sweep < 5; sweep++ {
		s.maybeSentinelRecovery(ctx, todo, working, machineSessions{}, time.Now().Add(time.Duration(sweep)*time.Second))
	}
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("a working agent must not be nudged: %v", sent)
	}
	if count := countSentinelEscalationNotices(f); count != 0 {
		t.Fatalf("busy reachable worker must not escalate the outage bound, got %d notices: %v", count, f.notices())
	}
	ep := sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, ep.Escalated || ep.NotReady != 0, "busy reachable sweeps must leave the episode unarmed by the outage bound: %+v", ep)
}

// Once the worker becomes readable and settled again after unreadable sweeps, the consecutive count resets; the
// next ready sweep dispatches the bounded nudge instead of carrying the old streak toward escalation.
func TestSentinelRecoveryNotReadyCountResetsWhenTargetBecomesReady(t *testing.T) {
	withSentinelGap(t, 0)
	withSentinelNotReadyBound(t, 3)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	listsOffline := machineSessions{"box": {err: errors.New("node offline")}}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-reset", WorkKey: "w-reset", Pending: true,
	}})
	// Two unreadable sweeps (bound is 3): count = 2, no escalation.
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), listsOffline, time.Now())
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), listsOffline, time.Now().Add(time.Second))
	if ep := sentinelBudget(t, s)[todo.ID]; ep.NotReady != 2 || ep.Escalated {
		t.Fatalf("after two offline sweeps = %+v, want NotReady 2 escalated false", ep)
	}
	// The node returns with a settled agent: the count clears and the nudge dispatches.
	f.setSessions("box", sentinelTestAgents()[0])
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), machineSessions{}, time.Now().Add(2*time.Second))
	waitFor(t, "the nudge after recovery", func() bool { return len(sentToAgent(f)) == 1 })
	ep := sentinelBudget(t, s)[todo.ID]
	if ep.NotReady != 0 {
		t.Fatalf("NotReady should reset on a ready sweep, got %d", ep.NotReady)
	}
}

// R9 P2 (inline 4813780361): the stopped-agent resume path must thread the stable sentinel client_msg_id into
// session.start, exactly like the direct-send branch and resumeStoppedPlaceholderTarget, so an in-doubt start that
// actually resumed the agent cannot be retried without the node-side idempotency key.
func TestSentinelRecoveryStoppedResumeThreadsStableClientMsgID(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	stopped := proto.Session{
		SessionID: "s1", MachineID: "box", Agent: "claude",
		Status: proto.StatusInterrupted, State: proto.StateUnknown,
		Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true, Send: false, StopCause: proto.StopRestart},
	}
	f.setSessions("box", stopped)
	f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
		return map[string]any{"session": proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusWorking}}, nil
	})
	const episodeKey = "ep-msgid"
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: episodeKey, WorkKey: "w-msgid", Pending: true,
	}})

	s.maybeSentinelRecovery(ctx, todo, []proto.Session{stopped}, machineSessions{}, time.Now())

	wantMsgID := sentinelRecoveryMsgID(todo.ID, episodeKey, 1)
	var startParams map[string]any
	waitFor(t, "the stopped resume session.start with the stable msg id", func() bool {
		for _, p := range startCalls(f) {
			if p["client_msg_id"] == wantMsgID {
				startParams = p
				return true
			}
		}
		return false
	})
	failSupervisionIf(t, startParams["resume_session_id"] != "s1", "resume start params = %+v, want resume_session_id s1", startParams)
	waitFor(t, "the stopped-resume successful accounting", func() bool {
		ep := sentinelBudget(t, s)[todo.ID]
		return ep.Attempts == 1 && !ep.Pending && ep.LastMsgID == wantMsgID
	})
}

// R9 P2 (inline 4813780363): while a previous nudge delivery is still in flight (a stopped resume can take
// minutes), the not-ready outage bound must not advance: the session list may fail across the bound window while the
// healthy slow resume is still running, and a premature escalation would wake the owner for a false outage.
func TestSentinelRecoveryNotReadyCountHeldWhileNudgeInFlight(t *testing.T) {
	withSentinelGap(t, 0)
	withSentinelNotReadyBound(t, 2)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	listsOffline := machineSessions{"box": {err: errors.New("session list unavailable: node offline")}}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-inflight", WorkKey: "w-inflight", Pending: true,
	}})
	// Simulate the marker held by a long-running delivery worker.
	b := &s.supervise
	b.sentinelInflightMu.Lock()
	if b.sentinelInflight == nil {
		b.sentinelInflight = map[string]struct{}{}
	}
	b.sentinelInflight[todo.ID] = struct{}{}
	b.sentinelInflightMu.Unlock()
	t.Cleanup(func() {
		b.sentinelInflightMu.Lock()
		delete(b.sentinelInflight, todo.ID)
		b.sentinelInflightMu.Unlock()
	})

	for sweep := 1; sweep <= 5; sweep++ {
		s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), listsOffline, time.Now().Add(time.Duration(sweep)*time.Second))
	}
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("no nudge should be dispatched while the marker is held externally: %v", sent)
	}
	if count := countSentinelEscalationNotices(f); count != 0 {
		t.Fatalf("in-flight delivery must hold the outage bound, got %d escalations: %v", count, f.notices())
	}
	ep := sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, ep.NotReady != 0 || ep.Escalated, "NotReady must not advance while a delivery is in flight: %+v", ep)
}

// R9 P2 (inline 4813780357): on a storeless hub (Service with no Store), the sentinel budget must keep an
// in-memory document instead of no-op saves while noteSentinelTurn still claims the turn (which suppresses the
// legacy stop signal). The armed episode must remain visible to the planner and reach the outage escalation.
func TestSentinelRecoveryStorelessKeepsInMemoryBudgetAndEscalates(t *testing.T) {
	withSentinelGap(t, 0)
	withSentinelNotReadyBound(t, 2)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	// Install a nil store accessor: load/save take the process-memory fallback.
	s.setStore(func() Store { return nil })

	work := time.Now().Add(-2 * time.Second) // the last sweep below is now: its escalation's digest is due at once
	failSupervisionIf(t, !s.noteSentinelTurn(ctx, todo, work), "noteSentinelTurn should own the sentinel turn even on a storeless hub")
	ep := sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, ep.EpisodeKey == "" || !ep.Pending, "storeless budget did not retain the armed episode in memory: %+v", ep)

	listsOffline := machineSessions{"box": {err: errors.New("node offline")}}
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), listsOffline, work.Add(time.Second))
	s.maybeSentinelRecovery(ctx, todo, sentinelTestAgents(), listsOffline, work.Add(2*time.Second))

	waitSentinelEscalation(t, f, "the storeless unreadable-worker escalation", "could not be read or reached")
	got := sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, !got.Escalated || got.Pending, "storeless episode should converge to escalation in memory: %+v", got)
	requireSupervisionEqual(t, countSentinelEscalationNotices(f), 1, "storeless escalation count = %d, want 1")
}

// R10 P2 (inline 4813936924): on a storeless hub the in-memory budget read in loadSentinelRecovery used to touch
// the sentinelMem map field without sentinelMu while an off-loop nudge worker's settlement published a new map via
// saveSentinelRecovery — a data race under `go test -race`. The map is now published through atomic.Pointer and
// copied on read. This test hammers concurrent sweep reads against a real blocked nudge delivery settling, and is
// meant to be run with -race (it also passes in normal mode).
func TestSentinelRecoveryStorelessConcurrentReadAndSettleRace(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	s.setStore(func() Store { return nil })

	agent := sentinelTestAgents()[0]
	f.setSessions("box", agent)
	entered := make(chan struct{})
	release := make(chan struct{})
	var hookOnce sync.Once
	f.beforeSend = func() {
		hookOnce.Do(func() { close(entered) })
		<-release
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-race", WorkKey: "w-race", Pending: true,
	}})

	// Dispatch one nudge; its worker blocks inside the send RPC.
	s.maybeSentinelRecovery(ctx, todo, []proto.Session{agent}, machineSessions{}, time.Now())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("nudge delivery never entered the fake send")
	}

	// Concurrent sweep-shaped reads of the storeless budget while the worker is in flight and then settling.
	var readers sync.WaitGroup
	for i := 0; i < 8; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for j := 0; j < 200; j++ {
				doc := s.loadSentinelRecovery(ctx)
				_ = doc[todo.ID]
			}
		}()
	}
	// A few planner sweeps on the ready target hit the in-flight dedupe path and only read the doc.
	for j := 0; j < 20; j++ {
		s.maybeSentinelRecovery(ctx, todo, []proto.Session{agent}, machineSessions{}, time.Now().Add(time.Duration(j)*time.Millisecond))
	}

	close(release)
	readers.Wait()
	waitFor(t, "the nudge settlement", func() bool {
		ep := sentinelBudget(t, s)[todo.ID]
		return ep.Attempts == 1 && !ep.Pending
	})
	if sent := sentToAgent(f); len(sent) != 1 {
		t.Fatalf("exactly one nudge should be delivered, got %d", len(sent))
	}
}

// R11 P2 (inline 4814060758): reviewClosing (timeout_closing) is the state closeStalledTask enters after
// deliberately stopping the terminal agent with stop_cause=timeout. The sentinel planner must hold/clear the
// armed episode exactly like reviewTimedOut and must not auto-resume that agent.
func TestSentinelRecoveryClosingStateClearsEpisodeWithoutNudge(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.State = reviewClosing
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-closing", WorkKey: "w-closing", Pending: true,
	}})
	current := todoNow(s, todo.ID)
	s.maybeSentinelRecovery(ctx, current, sentinelTestAgents(), machineSessions{}, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("reviewClosing task must not receive a nudge: %v", sent)
	}
	// startCalls includes the fixture's original task-launch start; only a sentinel resume carries
	// resume_session_id / the sentinel client_msg_id.
	for _, p := range startCalls(f) {
		if _, isResume := p["resume_session_id"]; isResume {
			t.Fatalf("reviewClosing task must not resume via session.start: %+v", p)
		}
	}
	if got := sentinelBudget(t, s); len(got) != 0 {
		t.Fatalf("episode should be cleared for reviewClosing, got %+v", got)
	}
}

// R11 P2 defense in depth: even if a StopTimeout-stopped target reaches the stopped-resume delivery branch
// (e.g. the state transitioned after dispatch), the worker must refuse the resume — mirroring
// resumeStoppedPlaceholderTarget — and account the refusal so the episode converges to escalation instead of
// restarting the agent the supervision timeout deliberately stopped.
func TestSentinelRecoveryStopTimeoutTargetIsNotResumed(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	timeoutStopped := proto.Session{
		SessionID: "s1", MachineID: "box", Agent: "claude",
		Status: proto.StatusInterrupted, State: proto.StateUnknown,
		Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true, Send: false, StopCause: proto.StopTimeout},
	}
	f.setSessions("box", timeoutStopped)
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-timeout", WorkKey: "w-timeout", Pending: true,
	}})
	s.maybeSentinelRecovery(ctx, todo, []proto.Session{timeoutStopped}, machineSessions{}, time.Now())

	waitFor(t, "the StopTimeout refusal accounting", func() bool {
		return sentinelBudget(t, s)[todo.ID].Attempts == 1
	})
	// Filter the fixture's original task-launch start; the sentinel resume would carry resume_session_id.
	for _, p := range startCalls(f) {
		if _, isResume := p["resume_session_id"]; isResume {
			t.Fatalf("a supervision-timeout-stopped agent must not be resumed via session.start: %+v", p)
		}
	}
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("no raw send is expected for a stopped target: %v", sent)
	}
	ep := sentinelBudget(t, s)[todo.ID]
	failSupervisionIf(t, !ep.Pending || ep.Escalated, "a refused StopTimeout attempt should keep the episode armed for cap convergence: %+v", ep)
}

// R11 P3 (inline 4814060761): once shutdown drain has set stopping, a late sweep must not dispatch a nudge or
// touch the WaitGroup/in-flight marker, avoiding Add-concurrent-with-Wait panic in drainInflight.
func TestSentinelRecoveryNoDispatchAfterShutdownStopping(t *testing.T) {
	withSentinelGap(t, 0)
	s, f, todo := newSentinelService(t)
	ctx := context.Background()
	agent := sentinelTestAgents()[0]
	f.setSessions("box", agent)
	s.saveSentinelRecovery(ctx, sentinelRecoveryDoc{todo.ID: sentinelEpisode{
		EpisodeKey: "ep-stop", WorkKey: "w-stop", Pending: true,
	}})
	s.stopping.Store(true)
	t.Cleanup(func() { s.stopping.Store(false) })

	s.maybeSentinelRecovery(ctx, todo, []proto.Session{agent}, machineSessions{}, time.Now())
	if sent := sentToAgent(f); len(sent) != 0 {
		t.Fatalf("no nudge may be dispatched after stopping: %v", sent)
	}
	b := &s.supervise
	b.sentinelInflightMu.Lock()
	_, busy := b.sentinelInflight[todo.ID]
	b.sentinelInflightMu.Unlock()
	failSupervisionIf(t, busy, "a stopping sweep must not mark the task in flight or Add to sentinelWg")
}
