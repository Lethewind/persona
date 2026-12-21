//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A gateway names when an exhausted account is back; the bare clock form is the next such moment in UTC, the dated
// form is read as written. Other words name no time.
func TestGatewayAvailableAgain(t *testing.T) {
	at := time.Date(2026, 11, 14, 15, 16, 0, 0, time.UTC)
	for _, c := range []struct {
		text string
		want time.Time
		ok   bool
	}{
		{"an account becomes available again at 15:48 UTC (in 32m)", time.Date(2026, 11, 14, 15, 48, 0, 0, time.UTC), true},
		{"an account becomes available again at 09:00 UTC (in 17h44m)", time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC), true},
		{"available again at 2026-11-17 04:03 UTC (in 2d12h)", time.Date(2026, 11, 17, 4, 3, 0, 0, time.UTC), true},
		{"API Error: Rate limit reached", time.Time{}, false},
		{"available again at 25:00 UTC", time.Time{}, false},
	} {
		got, ok := GatewayAvailableAgain(c.text, at)
		if ok != c.ok || !got.Equal(c.want) {
			t.Errorf("%q: %v %v, want %v %v", c.text, got, ok, c.want, c.ok)
		}
	}
}

// recoveryTestNode is a node with conversation id recorded as the main conversation on launcher "claude" asking for
// primary-model, and recovery pinned to an ordered list primary → fallback → last, with sends captured.
func recoveryTestNode(t *testing.T, id string, isMain, followsSetting bool) (*Node, chan modelExecution) {
	t.Helper()
	models, send, probe := assistantRecoveryModels, assistantRecoverySend, assistantModelProbe
	t.Cleanup(func() { assistantRecoveryModels, assistantRecoverySend, assistantModelProbe = models, send, probe })
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}, {ID: "last-model"}}}, nil
	}
	sent := make(chan modelExecution, 8)
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		sent <- execution
		return nil
	}
	assistantModelProbe = func(context.Context, *Node, string, string) bool { return false }
	n := assistantNode(t)
	n.state.put(id, sessionState{Launcher: "claude", Cwd: t.TempDir(), Model: "primary-model", IsMain: isMain, FollowsSetting: followsSetting})
	return n, sent
}

func waitRecoverySend(t *testing.T, sent chan modelExecution) modelExecution {
	t.Helper()
	select {
	case e := <-sent:
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("no recovery send")
	}
	return modelExecution{}
}

// The 23:20 regression: a safeguards refusal on the main conversation's configured model moves it to the next model,
// and the move is recorded where every client reads it, with the configured model, the model now answering and why.
// Before #7824 the node switched silently and the apps said no other model was used.
func TestProtectedConversationsNeverRecoverOnAnotherModel(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, role := range []struct {
		name         string
		main, leader bool
	}{
		{"main", true, false}, {"supervisor", false, true},
	} {
		for _, failure := range []string{
			"API Error: 429 Too many requests",
			"API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 23:59 UTC (in 32m)",
			"API Error: safeguards flagged this message",
			"API Error: 503 unavailable",
		} {
			t.Run(role.name+"/"+failure, func(t *testing.T) {
				n, sent := recoveryTestNode(t, id, role.main, role.leader)
				p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "primary-model"}}
				n.processes.Register(id, "", p)
				// Exercise repeated failures, including the old exhausted same-model budget.
				for attempt := 0; attempt < 3; attempt++ {
					if n.recoverAssistantResult(p, true, failure, proto.TurnErrorTransient, assistantRecordKind) {
						t.Fatal("protected failure entered automatic model recovery")
					}
				}
				if p.model.Model != "primary-model" || n.modelRecovery(id) != nil || n.recoveryReg().Lookup(id) != nil || len(sent) != 0 {
					t.Fatal("protected failure changed model or queued an immediate retry")
				}
			})
		}
	}
}

// An older recovery write must not finish after a newer one and leave the durable store saying the old model.
func TestModelRecoveryPersistenceSerializesConcurrentWriters(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	defer unblock()
	var mu sync.Mutex
	var durable *proto.ModelRecovery
	n.state.persist = func(_ string, v sessionState) {
		if v.ModelRecovery != nil && v.ModelRecovery.To == "first-model" {
			close(firstStarted)
			<-releaseFirst
		}
		mu.Lock()
		durable = v.ModelRecovery
		mu.Unlock()
	}
	firstDone := make(chan struct{})
	go func() {
		n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "first-model"})
		close(firstDone)
	}()
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("the first recovery write did not reach persistence")
	}
	secondDone := make(chan struct{})
	go func() {
		n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "second-model"})
		close(secondDone)
	}()
	waitRecovery(t, "the newer in-memory marker", func() bool {
		r := n.modelRecovery(id)
		return r != nil && r.To == "second-model"
	})
	select {
	case <-secondDone: // the old, unordered implementation can finish before the first
	case <-time.After(100 * time.Millisecond): // the serialized implementation waits here
	}
	unblock()
	for name, done := range map[string]chan struct{}{"first": firstDone, "second": secondDone} {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("the %s recovery write did not finish", name)
		}
	}
	if r := n.modelRecovery(id); r == nil || r.To != "second-model" {
		t.Fatalf("in-memory marker %+v", r)
	}
	if st, _ := n.state.get(id); st.ModelRecovery == nil || st.ModelRecovery.To != "second-model" {
		t.Fatalf("session marker %+v", st.ModelRecovery)
	}
	mu.Lock()
	defer mu.Unlock()
	if durable == nil || durable.To != "second-model" {
		t.Fatalf("durable marker %+v: an older write finished last", durable)
	}
}

// The owner's required round trip: Opus refused → the conversation answers on the next model → Opus is available again
// → the very next request runs on Opus, not on the cheaper model for the rest of the hold window.
func TestRecoveryReturnsToTheConfiguredModelOnTheNextRequest(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	// Compatibility coverage for a switch written by an older node.
	n.recordRecoverySwitch(id, "claude", "primary-model", "", "fallback-model", proto.ModelRecoveryReasonQuota, nil, []string{"primary-model", "fallback-model"})
	n.mu.Lock()
	n.holdFallback(id, "claude", modelExecution{Model: "primary-model"}, modelExecution{Model: "fallback-model"})
	n.mu.Unlock()
	asked := modelExecution{Model: "primary-model"}

	// While the configured model still fails its probe, the next request stays on the fallback.
	var probes atomic.Int32
	var available atomic.Bool
	assistantModelProbe = func(_ context.Context, _ *Node, launcher, model string) bool {
		probes.Add(1)
		if model != "primary-model" {
			t.Errorf("probed %q, want the configured model", model)
		}
		return available.Load()
	}
	if n.returnToConfiguredAt(context.Background(), id, time.Now()) {
		t.Fatal("returned while the configured model still fails")
	}
	// The configured model comes back: the probe loop marks the return, and the next request runs on it.
	available.Store(true)
	n.probeModelRecoveries(context.Background())
	if r := n.modelRecovery(id); r == nil || !r.Returning {
		t.Fatalf("the probe did not mark the return: %+v", r)
	}
	if !n.returnToConfiguredAt(context.Background(), id, time.Now()) {
		t.Fatal("did not return although the configured model answers")
	}
	exec := n.heldFallback(id, "claude", asked)
	if n.recoveryProtected(id) && n.returnToConfiguredAt(context.Background(), id, time.Now()) {
		marker := n.modelRecovery(id)
		n.releaseModelRecovery(id, marker.From)
		exec.Model = marker.From
	}
	if exec.Model != "primary-model" {
		t.Fatalf("the next request runs on %q, want the configured model", exec.Model)
	}
	if n.modelRecovery(id) != nil {
		t.Fatal("the marker outlived the return")
	}
	if got := n.heldFallback(id, "claude", asked); got.Model != "primary-model" {
		t.Fatalf("the hold outlived the return: %q", got.Model)
	}
	if probes.Load() == 0 {
		t.Fatal("never probed")
	}
}

// A launcher default keeps its requested execution (empty or literal "default") while ProbeFrom names the concrete
// configured model. Recovery probes that concrete model, and the next send returns to the unchanged default request.
func TestDefaultModelRecoveryReturnsAfterProbe(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, requested := range []string{"", "default"} {
		name := "empty"
		if requested != "" {
			name = "literal-default"
		}
		t.Run(name, func(t *testing.T) {
			n, _ := recoveryTestNode(t, id, true, false)
			// A pre-upgrade default-model marker still has to render and return correctly.
			n.recordRecoverySwitch(id, "claude", requested, "primary-model", "fallback-model", proto.ModelRecoveryReasonQuota, nil, []string{"primary-model", "fallback-model"})
			n.mu.Lock()
			n.holdFallback(id, "claude", modelExecution{Model: requested}, modelExecution{Model: "fallback-model"})
			n.mu.Unlock()
			var probed string
			assistantModelProbe = func(_ context.Context, _ *Node, _, model string) bool {
				probed = model
				return true
			}
			n.probeModelRecoveries(context.Background())
			if probed != "primary-model" {
				t.Fatalf("probed %q, want the concrete configured default", probed)
			}
			if r := n.modelRecovery(id); r == nil || !r.Returning {
				t.Fatalf("the default did not enter Returning: %+v", r)
			}
			s := proto.Session{SessionID: id}
			n.decorateModelRecovery(&s)
			if s.ModelFallback == nil || s.ModelFallback.OriginalModel != "default" || !s.ModelFallback.RecoveryReturning {
				t.Fatalf("an empty default's returning line would be hidden: %+v", s.ModelFallback)
			}
			n.unavailable = map[string]time.Time{unavailableKey("claude", "primary-model"): time.Now().Add(time.Hour)}
			asked := modelExecution{Model: requested, IsMain: true}
			execution, expired := n.heldFallbackWithExpiry(id, "claude", asked)
			execution = n.applyModelRecoveryReturn(context.Background(), id, asked.Model, execution, expired)
			if execution.Model != requested {
				t.Fatalf("the return pinned execution model %q, want requested default %q", execution.Model, requested)
			}
			if n.modelRecovery(id) != nil {
				t.Fatal("the default marker outlived the confirmed return")
			}
			if got := n.heldFallback(id, "claude", asked); got.Model != requested {
				t.Fatalf("the fallback hold outlived the confirmed return: %q", got.Model)
			}
			n.mu.Lock()
			_, unavailable := n.unavailable[unavailableKey("claude", "primary-model")]
			n.mu.Unlock()
			if unavailable {
				t.Fatal("the concrete default's unavailable record outlived the return")
			}
		})
	}
}

// Later switches and chain exhaustion retain the concrete probe identity of a launcher default.
func TestDefaultModelRecoveryProbeFromSurvivesChainExhaustion(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	n.recordRecoverySwitch(id, "claude", "", "primary-model", "fallback-model", proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model"})
	n.recordRecoverySwitch(id, "claude", "", "changed-model", "last-model", proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model", "last-model"})
	if r := n.modelRecovery(id); r == nil || r.From != "" || r.ProbeFrom != "primary-model" || r.To != "last-model" {
		t.Fatalf("later switch lost the probe identity: %+v", r)
	}
	n.recordRecoveryExhausted(id, proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model", "last-model"})
	r := n.modelRecovery(id)
	if r == nil || !r.ChainExhausted || r.From != "" || r.ProbeFrom != "primary-model" || r.To != "last-model" {
		t.Fatalf("exhaustion lost the probe identity: %+v", r)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var restored proto.ModelRecovery
	if err := json.Unmarshal(b, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.From != "" || restored.ProbeFrom != "primary-model" {
		t.Fatalf("the probe identity did not survive persistence: %+v", restored)
	}
}

// Publishing Returning replaces the marker instead of mutating a snapshot that session decoration may still be reading.
func TestRecoveryProbePublishesReturningWithoutMutatingOldMarker(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	before := n.modelRecovery(id)
	assistantModelProbe = func(context.Context, *Node, string, string) bool { return true }
	n.probeModelRecoveries(context.Background())
	current := n.modelRecovery(id)
	if current == nil || !current.Returning || current == before {
		t.Fatalf("the probe did not publish a returning replacement: before %p, current %+v", before, current)
	}
	if before.Returning {
		t.Fatal("the probe mutated the previously published marker")
	}
	if st, _ := n.state.get(id); st.ModelRecovery == nil || !st.ModelRecovery.Returning {
		t.Fatalf("the returning marker was not persisted: %+v", st.ModelRecovery)
	}
	s := proto.Session{SessionID: id}
	n.decorateModelRecovery(&s)
	if s.ModelFallback == nil || !s.ModelFallback.RecoveryReturning {
		t.Fatalf("the returning marker is not visible: %+v", s.ModelFallback)
	}
}

// Concurrent session decoration and probes are safe under -race: readers keep immutable snapshots throughout replacement.
func TestRecoveryProbeConcurrentDecorate(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	assistantModelProbe = func(context.Context, *Node, string, string) bool { return true }
	stop := make(chan struct{})
	var readers sync.WaitGroup
	readers.Add(1)
	go func() {
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
				s := proto.Session{SessionID: id}
				n.decorateModelRecovery(&s)
			}
		}
	}()
	for i := 0; i < 500; i++ {
		n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
		n.probeModelRecoveries(context.Background())
	}
	close(stop)
	readers.Wait()
}

// A worker Agent's conversation keeps its own fallback behavior: no marker, no forced return.
func TestRecoveryMarkerOnlyForMainAndLeaders(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, c := range []struct {
		name            string
		isMain, follows bool
		want            bool
	}{
		{"main", true, false, true},
		{"leader", false, true, true},
		{"worker", false, false, false},
	} {
		n, sent := recoveryTestNode(t, id, c.isMain, c.follows)
		p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "primary-model"}}
		n.processes.Register(id, "", p)
		if c.want {
			// Legacy records remain visible even though new protected turns cannot switch.
			n.recordRecoverySwitch(id, "claude", "primary-model", "", "fallback-model", proto.ModelRecoveryReasonSafeguards, nil, []string{"primary-model", "fallback-model"})
		} else {
			if !n.recoverAssistantResult(p, true, "API Error: safeguards flagged this message") {
				t.Fatal("worker recovery was disabled")
			}
			if e := waitRecoverySend(t, sent); e.Model != "fallback-model" {
				t.Fatalf("worker recovered on %q", e.Model)
			}
			n.mu.Lock()
			reg := n.recoveryReg()
			done := turnRecoveryDone(reg, reg.Lookup(id))
			n.mu.Unlock()
			if done != nil {
				<-done
			}
		}
		if got := n.modelRecovery(id) != nil; got != c.want {
			t.Errorf("%s: marker %v, want %v", c.name, got, c.want)
		}
	}
}

// Every model of the chain failing ends on an exhausted marker: the failure card's cause, reset time and Retry come
// from it, and it is projected without a fallback model so the apps' fallback card does not claim a switch.
func TestRecoveryChainExhausted(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	// Preserve the failure-card projection of records persisted before the no-switch policy.
	reset := time.Now().Add(time.Hour)
	n.recordRecoveryExhausted(id, proto.ModelRecoveryReasonQuota, &reset, []string{"primary-model"})
	r := n.modelRecovery(id)
	if r.Reason != proto.ModelRecoveryReasonQuota || r.ResetsAt == nil || !r.ResetsAt.Equal(reset) {
		t.Fatalf("exhausted marker %+v", r)
	}
	s := proto.Session{SessionID: id}
	n.decorateModelRecovery(&s)
	if s.ModelFallback == nil || !s.ModelFallback.RecoveryExhausted || s.ModelFallback.FallbackModel != "" || s.ModelFallback.RecoveryReset == nil {
		t.Fatalf("projection %+v", s.ModelFallback)
	}
}

// The runtime's own refusal fallback is first-hand evidence and is never replaced by the node's projection.
func TestRuntimeFallbackWinsOverTheProjection(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonSafeguards})
	own := &proto.ModelRefusal{Subtype: "model_refusal_fallback", OriginalModel: "primary-model", FallbackModel: "runtime-pick"}
	s := proto.Session{SessionID: id, ModelFallback: own}
	n.decorateModelRecovery(&s)
	if s.ModelFallback != own {
		t.Fatalf("the runtime's record was replaced: %+v", s.ModelFallback)
	}
}

// The marker survives a node restart through the session record (state.load), so the apps still say which model
// answers after a redeploy, and the probe loop can still bring the conversation back.
func TestRecoveryMarkerSurvivesARestart(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	st, _ := n.state.get(id)
	b, err := json.Marshal(map[string]sessionState{id: st})
	if err != nil {
		t.Fatal(err)
	}
	restarted := assistantNode(t)
	var loaded map[string]sessionState
	if err := json.Unmarshal(b, &loaded); err != nil {
		t.Fatal(err)
	}
	restarted.state.merge(loaded)
	if r := restarted.modelRecovery(id); r == nil || r.From != "primary-model" || r.To != "fallback-model" {
		t.Fatalf("after a restart: %+v", r)
	}
	if !restarted.recoveryProtected(id) {
		t.Fatal("the main conversation lost its protection")
	}
	// The probe loop must include this state-only marker even before anything hydrates recoveryMarks.
	var probed string
	assistantModelProbe = func(_ context.Context, _ *Node, _, model string) bool {
		probed = model
		return true
	}
	restarted.probeModelRecoveries(context.Background())
	if probed != "primary-model" {
		t.Fatalf("after a restart, probed %q", probed)
	}
	if r := restarted.modelRecovery(id); r == nil || !r.Returning {
		t.Fatalf("the state-only marker did not enter Returning: %+v", r)
	}
	if st, _ := restarted.state.get(id); st.ModelRecovery == nil || !st.ModelRecovery.Returning {
		t.Fatalf("Returning was not persisted after a restart: %+v", st.ModelRecovery)
	}
}

// Compacting a conversation summarizes the refused turns away: the temporary switch ends with them.
func TestCompactionEndsTheRecovery(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model"})
	n.contextCompacted(id)
	if n.modelRecovery(id) != nil {
		t.Fatal("the marker outlived the compaction")
	}
	if st, _ := n.state.get(id); st.ModelRecovery != nil {
		t.Fatal("the persisted marker outlived the compaction")
	}
}

func waitRecovery(t *testing.T, what string, ok func() bool) {
	t.Helper()
	waitWithin(t, 3*time.Second, what, ok)
}

// When the 30-minute fallback hold expires on its own, the next message asks for the configured model again even if no
// availability probe can run: the marker must not linger after the conversation has effectively returned (#7824).
func TestRecoveryMarkerClearsWhenTheHoldExpiresWithoutAProbe(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	// A marker on the fallback, and a hold whose window has already passed.
	n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	n.fallbacks = map[string]*assistantFallback{id: {launcher: "claude",
		from:  modelExecution{Model: "primary-model"},
		to:    modelExecution{Model: "fallback-model"},
		at:    time.Now().Add(-assistantRefusalSticky - time.Minute), // older than both the hold and the sticky window
		until: time.Now().Add(-time.Minute)}}
	// No gateway can be probed in this node (assistantModelProbe is replaced by recoveryTestNode to return false).
	asked := modelExecution{Model: "primary-model"}
	got := n.heldFallback(id, "claude", asked)
	if got.Model != "primary-model" {
		t.Fatalf("the expired hold did not return the asked model: %q", got.Model)
	}
	backViaHold := asked.Model == "primary-model" && got.Model == "primary-model"
	if !backViaHold {
		t.Fatal("the natural-expiry condition should hold")
	}
	// Mirror assistantSend: natural expiry clears only the marker, with no successful probe required.
	if r := n.modelRecovery(id); r != nil {
		n.clearModelRecovery(id)
	}
	if n.modelRecovery(id) != nil {
		t.Fatal("the marker outlived the expired hold")
	}
	if got := n.heldFallback(id, "claude", asked); got.Model != "primary-model" {
		t.Fatalf("a later message is not on the configured model: %q", got.Model)
	}
}

// A reconnect has the same expired hold and persisted marker, but no recoveryMarks map entry yet.
func TestRecoveryStateOnlyMarkerClearsWhenTheHoldExpiresWithoutAProbe(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	n.recoveryMarks = nil
	n.fallbacks = map[string]*assistantFallback{id: {launcher: "claude",
		from: modelExecution{Model: "primary-model"}, to: modelExecution{Model: "fallback-model"},
		at: time.Now().Add(-assistantFallbackHold - time.Minute), until: time.Now().Add(-time.Minute)}}
	if r := n.modelRecovery(id); r == nil {
		t.Fatal("the state-only marker is not visible before assistantSend")
	}
	asked := modelExecution{Model: "primary-model"}
	got := n.heldFallback(id, "claude", asked)
	backViaHold := asked.Model == "primary-model" && got.Model == "primary-model"
	if !backViaHold {
		t.Fatalf("the expired hold did not reach assistantSend's backViaHold branch: %+v", got)
	}
	// Mirror assistantSend's natural-expiry branch: clear the marker but keep the sticky fallback record.
	n.clearModelRecovery(id)
	if n.modelRecovery(id) != nil {
		t.Fatal("the state-only marker outlived the expired hold")
	}
	if st, _ := n.state.get(id); st.ModelRecovery != nil {
		t.Fatal("the state-only marker was not cleared from session state")
	}
}

// Natural hold expiry clears the visible marker, but a new 429 inside the two-hour sticky window goes straight to the
// fallback instead of paying for another same-model retry. This drives the real assistantSend branch and needs no zsh.
func TestRecoveryHoldExpiryKeepsStickyFallback(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, sent := recoveryTestNode(t, id, true, false)
	n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	n.recoveryMarks = nil // reconnect-shaped: the marker exists only in session state
	n.fallbacks = map[string]*assistantFallback{id: {launcher: "claude",
		from: modelExecution{Model: "primary-model"}, to: modelExecution{Model: "fallback-model"},
		at: time.Now().Add(-assistantFallbackHold - time.Minute), until: time.Now().Add(-time.Minute)}}
	n.unavailable = map[string]time.Time{unavailableKey("claude", "primary-model"): time.Now().Add(time.Hour)}
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "primary-model"}}
	n.processes.Register(id, "", p)
	sentinel := errors.New("stop after assistantSend chooses the configured model")
	probeKey := n.home + "\x00claude\x00primary-model"
	modelProbeCache.Lock()
	modelProbeCache.results[probeKey] = modelProbeResult{at: time.Now(), agent: "claude", err: sentinel}
	modelProbeCache.Unlock()
	t.Cleanup(func() {
		modelProbeCache.Lock()
		delete(modelProbeCache.results, probeKey)
		modelProbeCache.Unlock()
	})
	st, _ := n.state.get(id)
	_, err := n.assistantSend(context.Background(), id, st.Cwd, "claude", "next message", nil, "", "", modelExecution{Model: "primary-model", IsMain: true})
	if !errors.Is(err, sentinel) {
		t.Fatalf("assistantSend did not reach the configured-model check: %v", err)
	}
	if n.modelRecovery(id) != nil {
		t.Fatal("the state-only marker outlived natural hold expiry")
	}
	n.mu.Lock()
	from, launcher, sticky := n.recentFallback(id)
	_, unavailableKept := n.unavailable[unavailableKey("claude", "primary-model")]
	n.mu.Unlock()
	if sticky || unavailableKept {
		t.Fatalf("protected send retained legacy fallback: %+v %q %v", from, launcher, sticky)
	}
	if n.recoverAssistantResult(p, true, "API Error: 429 Too many requests", "", assistantRecordKind) {
		t.Fatal("throttling bypassed manager scheduling")
	}
	select {
	case <-sent:
		t.Fatal("throttling sent an immediate recovery")
	default:
	}
}

// A cold restart has the persisted marker but no in-memory hold. That is not natural expiry: keep the fallback until
// the configured model answers a probe, then return to the unchanged requested model.
func TestRecoveryRestartWithoutHoldKeepsFallbackUntilProbe(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, requested := range []string{"primary-model", ""} {
		t.Run("requested="+requested, func(t *testing.T) {
			n, _ := recoveryTestNode(t, id, true, false)
			n.putModelRecovery(id, &proto.ModelRecovery{From: requested, ProbeFrom: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
			n.recoveryMarks = nil
			var available atomic.Bool
			var probes atomic.Int32
			assistantModelProbe = func(_ context.Context, _ *Node, _, model string) bool {
				if model != "primary-model" {
					t.Errorf("probed %q", model)
				}
				probes.Add(1)
				return available.Load()
			}
			asked := modelExecution{Model: requested, IsMain: true}
			execution, expired := n.heldFallbackWithExpiry(id, "claude", asked)
			if expired {
				t.Fatal("a missing hold after restart was mistaken for natural expiry")
			}
			execution = n.applyModelRecoveryReturn(context.Background(), id, asked.Model, execution, expired)
			if execution.Model != "fallback-model" {
				t.Fatalf("an unavailable configured model was retried after restart: %q", execution.Model)
			}
			if n.modelRecovery(id) == nil || probes.Load() == 0 {
				t.Fatal("restart skipped the availability probe or cleared the marker")
			}
			available.Store(true)
			execution, expired = n.heldFallbackWithExpiry(id, "claude", asked)
			execution = n.applyModelRecoveryReturn(context.Background(), id, asked.Model, execution, expired)
			if execution.Model != requested {
				t.Fatalf("the confirmed return used %q, want %q", execution.Model, requested)
			}
			if n.modelRecovery(id) != nil {
				t.Fatal("the confirmed return left the marker")
			}
		})
	}
}

// A newer explicit model choice wins even when the old configured model has already entered Returning.
func TestRecoveryReturnHonorsNewModelChoice(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, requested := range []string{"primary-model", "", "default"} {
		t.Run("requested="+requested, func(t *testing.T) {
			n, _ := recoveryTestNode(t, id, true, false)
			n.putModelRecovery(id, &proto.ModelRecovery{From: requested, ProbeFrom: "primary-model", To: "fallback-model", Returning: true})
			n.fallbacks = map[string]*assistantFallback{id: {launcher: "claude",
				from: modelExecution{Model: requested}, to: modelExecution{Model: "fallback-model"},
				at: time.Now(), until: time.Now().Add(assistantFallbackHold)}}
			other := modelExecution{Model: "other-model", IsMain: true}
			execution, expired := n.heldFallbackWithExpiry(id, "claude", other)
			execution = n.applyModelRecoveryReturn(context.Background(), id, other.Model, execution, expired)
			n.commitModelChoice(id, execution) // the direct helper models the delivery boundary in assistantSend
			if execution.Model != "other-model" {
				t.Fatalf("automatic return overrode the newer model choice with %q", execution.Model)
			}
			if n.modelRecovery(id) != nil {
				t.Fatal("the old recovery marker outlived the newer model choice")
			}
		})
	}
}

// A probe/reset-confirmed return through the real assistantSend path releases the fallback hold, sticky record and
// unavailable entry. Natural expiry above deliberately does less; confusing the two branches leaves either behavior broken.
func TestRecoveryConfirmedReturnReleasesFallbackThroughAssistantSend(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, tc := range []struct {
		name               string
		returning, reset   bool
		probe, expiredHold bool
	}{
		{name: "returning", returning: true},
		{name: "reset", reset: true},
		{name: "probe", probe: true},
		{name: "returning after hold expiry", returning: true, expiredHold: true},
		{name: "reset after hold expiry", reset: true, expiredHold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _ := recoveryTestNode(t, id, true, false)
			marker := &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota, Returning: tc.returning}
			if tc.reset {
				past := time.Now().Add(-time.Minute)
				marker.ResetsAt = &past
			}
			n.putModelRecovery(id, marker)
			n.recoveryMarks = nil // also exercise release when only session state carries the marker
			at, until := time.Now(), time.Now().Add(assistantFallbackHold)
			if tc.expiredHold {
				at, until = time.Now().Add(-assistantFallbackHold-time.Minute), time.Now().Add(-time.Minute)
			}
			n.fallbacks = map[string]*assistantFallback{id: {launcher: "claude",
				from: modelExecution{Model: "primary-model"}, to: modelExecution{Model: "fallback-model"}, at: at, until: until}}
			n.unavailable = map[string]time.Time{unavailableKey("claude", "primary-model"): time.Now().Add(time.Hour)}
			var probes atomic.Int32
			assistantModelProbe = func(_ context.Context, _ *Node, _, model string) bool {
				if model != "primary-model" {
					t.Errorf("probed %q, want primary-model", model)
				}
				probes.Add(1)
				return tc.probe
			}
			sentinel := errors.New("stop after confirmed assistantSend return")
			probeKey := n.home + "\x00claude\x00primary-model"
			modelProbeCache.Lock()
			modelProbeCache.results[probeKey] = modelProbeResult{at: time.Now(), agent: "claude", err: sentinel}
			modelProbeCache.Unlock()
			t.Cleanup(func() {
				modelProbeCache.Lock()
				delete(modelProbeCache.results, probeKey)
				modelProbeCache.Unlock()
			})
			st, _ := n.state.get(id)
			_, err := n.assistantSend(context.Background(), id, st.Cwd, "claude", "next message", nil, "", "", modelExecution{Model: "primary-model", IsMain: true})
			if !errors.Is(err, sentinel) {
				t.Fatalf("assistantSend did not reach the configured-model check: %v", err)
			}
			if n.modelRecovery(id) != nil {
				t.Fatal("the confirmed return left the recovery marker")
			}
			if st, _ := n.state.get(id); st.ModelRecovery != nil {
				t.Fatal("the confirmed return left the persisted marker")
			}
			n.mu.Lock()
			_, _, sticky := n.recentFallback(id)
			_, unavailable := n.unavailable[unavailableKey("claude", "primary-model")]
			n.mu.Unlock()
			if sticky {
				t.Fatal("the confirmed return left the fallback hold or sticky record")
			}
			if unavailable {
				t.Fatal("the confirmed return left the unavailable entry")
			}
			if probes.Load() != 0 {
				t.Fatal("a protected send probed before using its configured model")
			}
		})
	}
}

func TestTaskExecutionSkipsConversationRecoveryAtRPCBoundary(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, strict := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary recovery", true: "strict task"}[strict], func(t *testing.T) {
			n, _ := recoveryTestNode(t, id, false, true)
			// A persisted marker can survive a restart without an in-memory fallback hold.
			n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
			primary, fallback := errors.New("primary model reached"), errors.New("fallback model reached")
			modelProbeCache.Lock()
			for model, err := range map[string]error{"primary-model": primary, "fallback-model": fallback} {
				modelProbeCache.results[n.home+"\x00claude\x00"+model] = modelProbeResult{at: time.Now(), agent: "claude", err: err}
			}
			modelProbeCache.Unlock()
			t.Cleanup(func() {
				modelProbeCache.Lock()
				delete(modelProbeCache.results, n.home+"\x00claude\x00primary-model")
				delete(modelProbeCache.results, n.home+"\x00claude\x00fallback-model")
				modelProbeCache.Unlock()
			})
			st, _ := n.state.get(id)
			_, err := nodeCall(t, n, "assistant.send", map[string]any{
				"session_id": id, "cwd": st.Cwd, "launcher": "claude", "model": "primary-model",
				"text": "next request", "task_execution": strict, "follows_setting": true,
			})
			want := primary
			if !errors.Is(err, want) {
				t.Fatalf("wrong model reached: %v, want %v", err, want)
			}
		})
	}
}

// While the 30-minute hold is still active and the configured model has not answered a probe, the conversation stays
// on its fallback: the natural-expiry release must not fire early (#7824).
func TestActiveHoldIsNotReleasedEarly(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	n.fallbacks = map[string]*assistantFallback{id: {launcher: "claude", from: modelExecution{Model: "primary-model"}, to: modelExecution{Model: "fallback-model"}, at: time.Now(), until: time.Now().Add(assistantFallbackHold)}}
	asked := modelExecution{Model: "primary-model"}
	got := n.heldFallback(id, "claude", asked)
	if got.Model != "fallback-model" {
		t.Fatalf("an active hold should keep the fallback: %q", got.Model)
	}
	backViaHold := asked.Model == "primary-model" && got.Model == "primary-model"
	if backViaHold {
		t.Fatal("natural-expiry must be false while the hold is active")
	}
	// The probe still fails in recoveryTestNode, so returnToConfiguredAt is false and nothing is released.
	if n.returnToConfiguredAt(context.Background(), id, time.Now()) {
		t.Fatal("returned early although the configured model has not answered a probe")
	}
	if n.modelRecovery(id) == nil {
		t.Fatal("the marker was released while the hold is active")
	}
}

// Answering on the configured model after a switch releases the marker from inside clearAssistantRecovery, which holds
// n.mu. That path must not re-lock n.mu (a sync.Mutex is not reentrant): before the fix it deadlocked (#7824).
func TestClearAssistantRecoveryReleasesWithoutDeadlock(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	n.putModelRecovery(id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	// A reconnect keeps session state but starts with no in-memory recovery markers.
	n.recoveryMarks = nil
	if r := n.modelRecovery(id); r == nil {
		t.Fatal("the state-only marker is not visible before the release")
	}
	// A recovery that switched, now answered on the configured model again.
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "primary-model"}}
	n.processes.Register(id, "", p)
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {
		retried: map[string]bool{}, used: map[string]bool{}, launcher: "claude",
		from: modelExecution{Model: "primary-model"}, switched: true}})
	done := make(chan struct{})
	go func() {
		n.clearAssistantRecovery(p, true)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("clearAssistantRecovery deadlocked releasing the marker under n.mu")
	}
	if n.modelRecovery(id) != nil {
		t.Fatal("answering on the configured model did not release the marker")
	}
	if st, _ := n.state.get(id); st.ModelRecovery != nil {
		t.Fatal("the released marker is still persisted")
	}
	n.mu.Lock()
	f := n.fallbacks[id]
	_, _, sticky := n.recentFallback(id)
	n.mu.Unlock()
	if f == nil || f.from.Model != "primary-model" || f.to.Model != "primary-model" || !sticky {
		t.Fatalf("the configured-model answer lost its from→from sticky hold: %+v, sticky %v", f, sticky)
	}
}

// An empty configured model is a valid launcher default, not a reason to skip configured-answer cleanup.
func TestClearAssistantRecoveryAcceptsLauncherDefault(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	n.putModelRecovery(id, &proto.ModelRecovery{From: "", ProbeFrom: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonServer})
	n.unavailable = map[string]time.Time{unavailableKey("claude", "primary-model"): time.Now().Add(time.Hour)}
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: ""}}
	n.processes.Register(id, "", p)
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {
		retried: map[string]bool{}, used: map[string]bool{}, launcher: "claude",
		from: modelExecution{Model: ""}, switched: true}})
	done := make(chan struct{})
	go func() {
		n.clearAssistantRecovery(p, true)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("clearAssistantRecovery deadlocked on a launcher default")
	}
	if n.modelRecovery(id) != nil {
		t.Fatal("the default marker outlived a configured-default answer")
	}
	if st, _ := n.state.get(id); st.ModelRecovery != nil {
		t.Fatal("the default marker remains persisted")
	}
	n.mu.Lock()
	_, unavailable := n.unavailable[unavailableKey("claude", "primary-model")]
	f := n.fallbacks[id]
	n.mu.Unlock()
	if unavailable {
		t.Fatal("the concrete default's unavailable record was not released")
	}
	if f == nil || f.from.Model != "" || f.to.Model != "" {
		t.Fatalf("the default answer did not preserve its sticky hold: %+v", f)
	}
}

// Role flags on a fresh execution protect it before the first session state write.
func TestProtectedExecutionBeforeSessionState(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, execution := range []modelExecution{
		{Model: "primary-model", IsMain: true},
		{Model: "primary-model", FollowsSetting: true},
	} {
		n, sent := recoveryTestNode(t, id, false, false)
		p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: execution}
		n.processes.Register(id, "", p)
		if n.recoverAssistantResult(p, true, "API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 23:59 UTC (in 32m)", proto.TurnErrorTransient, assistantRecordKind) || len(sent) != 0 {
			t.Fatal("an unpersisted protected role entered quota fallback")
		}
	}
}

func TestQueuedProtectedRecoveryCannotSwitch(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, sent := recoveryTestNode(t, id, false, true)
	execution := modelExecution{Model: "primary-model"}
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: execution}
	n.processes.Register(id, "", p)
	r := n.newAssistantRecovery(id, "claude", execution, execution.Model, execution.Model, "")
	n.runAssistantRecovery(p, r, "claude", "", execution, execution.Model, false)
	if p.model.Model != execution.Model || len(sent) != 0 || n.recoveryReg().Lookup(id) != nil {
		t.Fatal("a queued legacy recovery switched the protected model")
	}
}

func TestProtectedClaudeQuotaClassificationRetainsResetWait(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, protected := range []bool{false, true} {
		for _, strict := range []bool{false, true} {
			n, _ := recoveryTestNode(t, id, protected, false)
			st, _ := n.state.get(id)
			st.TaskExecution = strict
			n.state.put(id, st)
			writeRefusalTranscript(t, n, id, `{"type":"assistant","uuid":"quota","timestamp":"2026-11-20T12:00:00Z","isApiErrorMessage":true,"apiErrorStatus":429,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 13:00 UTC (in 60m)"}]}}`)
			kinds := n.claudeResultKinds(id)
			want := proto.TurnErrorTransient
			if protected && !strict {
				want = proto.TurnErrorUsageLimit
			}
			if len(kinds) != 2 || kinds[0] != want || kinds[1] != assistantRecordKind {
				t.Fatalf("protected=%v strict=%v: classification %v, want %s", protected, strict, kinds, want)
			}
		}
	}
}

func TestProtectedSendWithoutLegacyRecoveryKeepsSharedAvailability(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n, _ := recoveryTestNode(t, id, true, false)
	key := unavailableKey("claude", "primary-model")
	n.unavailable = map[string]time.Time{key: time.Now().Add(time.Hour)}
	sentinel := errors.New("configured model selected")
	probeKey := n.home + "\x00claude\x00primary-model"
	modelProbeCache.Lock()
	modelProbeCache.results[probeKey] = modelProbeResult{at: time.Now(), agent: "claude", err: sentinel}
	modelProbeCache.Unlock()
	t.Cleanup(func() {
		modelProbeCache.Lock()
		delete(modelProbeCache.results, probeKey)
		modelProbeCache.Unlock()
	})
	st, _ := n.state.get(id)
	_, err := n.assistantSend(context.Background(), id, st.Cwd, "claude", "next request", nil, "", "", modelExecution{Model: "primary-model", IsMain: true})
	if !errors.Is(err, sentinel) {
		t.Fatalf("configured model not selected: %v", err)
	}
	n.mu.Lock()
	_, kept := n.unavailable[key]
	n.mu.Unlock()
	if !kept {
		t.Fatal("a protected send without a legacy hold changed shared worker availability")
	}
}

func TestProtectedStrictTaskKeepsOneSameModelRetry(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, main := range []bool{false, true} {
		for _, failure := range []string{
			"API Error: 503 unavailable", "API Error: 429 Too many requests",
			"API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 23:59 UTC (in 32m)",
		} {
			n, sent := recoveryTestNode(t, id, main, !main)
			execution := modelExecution{Strict: true, Model: "primary-model", IsMain: main, FollowsSetting: !main}
			p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: execution}
			n.processes.Register(id, "", p)
			if !n.recoverAssistantResult(p, true, failure, proto.TurnErrorTransient, assistantRecordKind) {
				t.Fatalf("strict protected task lost its same-model retry: %s", failure)
			}
			if retry := waitRecoverySend(t, sent); !sameModelChoice(retry, execution) || !retry.Strict {
				t.Fatalf("strict retry changed execution: %+v", retry)
			}
			n.mu.Lock()
			reg := n.recoveryReg()
			r := reg.Lookup(id)
			done := turnRecoveryDone(reg, r)
			n.mu.Unlock()
			if r == nil {
				t.Fatal("strict retry lost its budget")
			}
			if done != nil {
				<-done
			}
			if n.recoverAssistantResult(p, true, failure, proto.TurnErrorTransient, assistantRecordKind) || len(sent) != 0 {
				t.Fatal("strict protected task retried again or changed model")
			}
			n.clearAssistantRecovery(p, false)
		}
	}
}

func TestStrictTaskSkipsLocalNetworkRetry(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, failure := range []string{
		"API Error: Can't reach the API server — check your internet or DNS (ENOTFOUND)",
		"API Error: Connection refused — a firewall or proxy may be blocking it (ECONNREFUSED)",
		"stream disconnected before completion: custom provider connection failed: DNS 解析失败",
	} {
		n, sent := recoveryTestNode(t, id, false, true)
		p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Strict: true, Model: "primary-model", FollowsSetting: true}}
		n.processes.Register(id, "", p)
		if n.recoverAssistantResult(p, true, failure, proto.TurnErrorTransient, assistantRecordKind) || len(sent) != 0 {
			t.Fatalf("strict task retried local network failure %q (sent=%d)", failure, len(sent))
		}
	}
}

func TestProbeModelRecoveriesSkipsAlreadyReturning(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"

	t.Run("in-memory returning marker", func(t *testing.T) {
		n, _ := recoveryTestNode(t, id, true, false)
		n.putModelRecovery(id, &proto.ModelRecovery{
			From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota, Returning: true,
		})
		var probes int
		assistantModelProbe = func(context.Context, *Node, string, string) bool {
			probes++
			return true
		}
		n.probeModelRecoveries(context.Background())
		if probes != 0 {
			t.Fatalf("probed already-returning in-memory marker %d times, want 0", probes)
		}
	})
	t.Run("state-only returning marker after restart", func(t *testing.T) {
		n, _ := recoveryTestNode(t, id, true, false)
		n.state.update(id, func(st *sessionState) bool {
			st.ModelRecovery = &proto.ModelRecovery{
				From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota, Returning: true,
			}
			return true
		})
		var probes int
		assistantModelProbe = func(context.Context, *Node, string, string) bool {
			probes++
			return true
		}
		n.probeModelRecoveries(context.Background())
		if probes != 0 {
			t.Fatalf("probed already-returning state-only marker %d times, want 0", probes)
		}
	})
}

func TestProbeModelRecoveriesIgnoresStaleProbeAfterMarkerChanges(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"

	t.Run("chain exhausted while probe in flight", func(t *testing.T) {
		n, _ := recoveryTestNode(t, id, true, false)
		n.recordRecoverySwitch(id, "claude", "primary-a", "primary-a", "fallback-a", proto.ModelRecoveryReasonQuota, nil, []string{"primary-a", "fallback-a"})
		entered := make(chan struct{})
		release := make(chan struct{})
		assistantModelProbe = func(context.Context, *Node, string, string) bool {
			close(entered)
			<-release
			return true
		}

		done := make(chan struct{})
		go func() {
			n.probeModelRecoveries(context.Background())
			close(done)
		}()
		<-entered
		n.recordRecoveryExhausted(id, proto.ModelRecoveryReasonQuota, nil, []string{"primary-a", "fallback-a"})
		close(release)
		<-done

		got := n.modelRecovery(id)
		if got == nil || !got.ChainExhausted {
			t.Fatalf("expected exhausted marker to remain intact, got %+v", got)
		}
		if got.Returning {
			t.Fatalf("stale probe flipped Returning=true on ChainExhausted marker: %+v", got)
		}
	})
	t.Run("marker replaced for different configured model while probe in flight", func(t *testing.T) {
		n, _ := recoveryTestNode(t, id, true, false)
		n.recordRecoverySwitch(id, "claude", "primary-a", "primary-a", "fallback-a", proto.ModelRecoveryReasonQuota, nil, []string{"primary-a", "fallback-a"})

		entered := make(chan struct{})
		release := make(chan struct{})
		assistantModelProbe = func(_ context.Context, _ *Node, _, model string) bool {
			if model != "primary-a" {
				t.Errorf("probed %q, want primary-a", model)
			}
			close(entered)
			<-release
			return true
		}
		done := make(chan struct{})
		go func() {
			n.probeModelRecoveries(context.Background())
			close(done)
		}()

		<-entered
		n.recordRecoverySwitch(id, "claude", "primary-b", "primary-b", "fallback-b", proto.ModelRecoveryReasonQuota, nil, []string{"primary-b", "fallback-b"})
		close(release)
		<-done
		got := n.modelRecovery(id)
		if got == nil || got.From != "primary-b" || got.To != "fallback-b" {
			t.Fatalf("expected primary-b marker to remain intact, got %+v", got)
		}
		if got.Returning {
			t.Fatalf("stale primary-a probe flipped Returning=true on newer primary-b marker: %+v", got)
		}
	})

	t.Run("marker cleared while probe in flight", func(t *testing.T) {
		n, _ := recoveryTestNode(t, id, true, false)
		n.recordRecoverySwitch(id, "claude", "primary-a", "primary-a", "fallback-a", proto.ModelRecoveryReasonQuota, nil, []string{"primary-a", "fallback-a"})
		entered := make(chan struct{})
		release := make(chan struct{})
		assistantModelProbe = func(context.Context, *Node, string, string) bool {
			close(entered)
			<-release
			return true
		}

		done := make(chan struct{})
		go func() {
			n.probeModelRecoveries(context.Background())
			close(done)
		}()
		<-entered
		n.clearModelRecovery(id)
		close(release)
		<-done

		if got := n.modelRecovery(id); got != nil {
			t.Fatalf("stale probe resurrected cleared marker: %+v", got)
		}
	})
}
