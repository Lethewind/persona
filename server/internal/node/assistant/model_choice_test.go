package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
	"github.com/nwverse/persona/server/internal/proto"
)

// Each case owns its probe and store. A blocked probe can run concurrently
// with a second turn without replacing any process-wide state.
type recoveryCase struct {
	owner   Owner
	records ModelRecords
	chains  *Recoveries
	probe   ModelProbe
}

func modelCase(t *testing.T, id string, main, leader bool) *recoveryCase {
	t.Helper()
	rows := recordtest.New(map[string]recordtest.Row{id: {Launcher: "claude", Cwd: t.TempDir(), Model: "primary-model", IsMain: main, FollowsSetting: leader}})
	return &recoveryCase{records: NewModelRecords(rows, func() {}), chains: NewRecoveries(), probe: func(context.Context, string, string) bool { return false }}
}

// Recreate a switch saved by a previous release.
func (c *recoveryCase) recordRecoverySwitch(id, launcher, from, probeFrom, to, reason string, resets *time.Time, tried []string) {
	c.owner.PutMark(c.records, id, assistantrecovery.BuildSwitch(c.owner.MarkOf(c.records, id), from, probeFrom, to, reason, resets, tried, nil, launcher, time.Now().UTC()))
}
func (c *recoveryCase) holdFallback(id, launcher string, from, to modelswitch.Execution) {
	c.owner.Hold(id, launcher, from, to, nil, time.Now())
}
func (c *recoveryCase) heldFallbackWithExpiry(id, launcher string, asked modelswitch.Execution) (modelswitch.Execution, bool) {
	h := c.owner.FallbackFor(c.records, id, launcher, asked)
	e, _, _ := h.Execution()
	return e, h.Expired()
}
func (c *recoveryCase) heldFallback(id, launcher string, asked modelswitch.Execution) modelswitch.Execution {
	e, _ := c.heldFallbackWithExpiry(id, launcher, asked)
	return e
}
func (c *recoveryCase) returnsTo(ctx context.Context, id, asked string, e modelswitch.Execution, expired bool) modelswitch.Execution {
	if c.owner.ReturnFor(ctx, c.records, id, asked, &e, expired, c.probe) {
		c.release(id, e.Model)
	}
	return e
}
func (c *recoveryCase) release(id, model string) {
	if c.owner.ReleaseMark(c.records, id, model) {
		c.owner.RecordMark(c.records, id)
	}
}
func (c *recoveryCase) W122Protected(id string) bool { return c.records.Protected(id) }
func (c *recoveryCase) W122NoteToolSearchRefused(string, string, string) bool {
	panic("unexpected tool search failure")
}

func (c *recoveryCase) failure(p *Process, text string, kinds ...string) (*Attempt, bool) {
	start := p.StartedWith()
	asked, e, _ := p.TurnAsked()
	unavailable := assistantrecovery.ModelRouteUnavailable(text) && c.chains.Switched(p.ID(), nil)
	v, stop, _ := W122FailureVerdict(c, p.ID(), start.Launcher, p.RunningModel(), start.Endpoint, text, true, unavailable, ProtectedExecution(e), e.Strict, start.ToolSearchOff, start.Agent, asked.ReplyModel, asked.RepliedAt, kinds)
	if stop {
		return nil, false
	}
	return c.chains.Next(&c.owner, p, nil, NewFailure(text, kinds), v)
}
func (c *recoveryCase) holdsTurn(p *Process, text string, kinds ...string) bool {
	_, held := c.failure(p, text, kinds...)
	return held
}
func (c *recoveryCase) finish(p *Process, answered bool) {
	r, save := c.chains.FinishModel(&c.owner, c.records, p, answered)
	p.LeaveRecovery(r)
	if save {
		c.owner.RecordMark(c.records, p.ID())
	}
}
func (c *recoveryCase) kinds(t *testing.T, id, path string) []string {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f := transcripttail.ReadQuickMeta(path, st).TurnErr
	return c.records.ResultKinds(id, f.Resumes, f.Text, f.Kind)
}
func modelProcess(start agentexec.ProcessStart, run agentexec.ProcessRun, e modelswitch.Execution) *Process {
	return NewProcess(start, run, e, nil)
}
func (n *recoveryCase) retried(p *Process, models ...string) *Recovery {
	attempt := nextFailure(&n.owner, n.chains, p)
	for _, model := range models {
		attempt.Sent()
		attempt.Ended()
		attempt = nextFailure(&n.owner, n.chains, p)
		attempt.Switch(&n.owner, proto.LauncherModels{Models: []proto.AgentModel{{ID: model}}}, assistantrecovery.Fit{})
	}
	attempt.Sent()
	attempt.Ended()
	return attempt.Recovery()
}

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
				n := modelCase(t, id, role.main, role.leader)
				p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{Model: "primary-model"})
				n.owner.Register(id, "", p)
				// Exercise repeated failures, including the old exhausted same-model budget.
				for attempt := 0; attempt < 3; attempt++ {
					if n.holdsTurn(p, failure, proto.TurnErrorTransient, assistantrecovery.RecordKind) {
						t.Fatal("protected failure entered automatic model recovery")
					}
				}
				if p.Runs().Model != "primary-model" || n.owner.MarkOf(n.records, id) != nil || n.chains.Of(id) != nil {
					t.Fatal("protected failure changed model or queued an immediate retry")
				}
			})
		}
	}
}

func TestRecoveryReturnsToTheConfiguredModelOnTheNextRequest(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	// Compatibility coverage for a switch written by an older node.
	n.recordRecoverySwitch(id, "claude", "primary-model", "", "fallback-model", proto.ModelRecoveryReasonQuota, nil, []string{"primary-model", "fallback-model"})

	n.holdFallback(id, "claude", modelswitch.Execution{Model: "primary-model"}, modelswitch.Execution{Model: "fallback-model"})

	asked := modelswitch.Execution{Model: "primary-model"}

	// While the configured model still fails its probe, the next request stays on the fallback.
	var probes atomic.Int32
	var available atomic.Bool
	n.probe = func(_ context.Context, launcher, model string) bool {
		probes.Add(1)
		if model != "primary-model" {
			t.Errorf("probed %q, want the configured model", model)
		}
		return available.Load()
	}
	if n.owner.ReturnDue(context.Background(), n.records, id, time.Now(), n.probe) {
		t.Fatal("returned while the configured model still fails")
	}
	// The configured model comes back: the probe loop marks the return, and the next request runs on it.
	available.Store(true)
	n.owner.ProbeMarks(context.Background(), n.records, n.probe)
	if r := n.owner.MarkOf(n.records, id); r == nil || !r.Returning {
		t.Fatalf("the probe did not mark the return: %+v", r)
	}
	if !n.owner.ReturnDue(context.Background(), n.records, id, time.Now(), n.probe) {
		t.Fatal("did not return although the configured model answers")
	}
	exec := n.heldFallback(id, "claude", asked)
	if n.records.Protected(id) && n.owner.ReturnDue(context.Background(), n.records, id, time.Now(), n.probe) {
		marker := n.owner.MarkOf(n.records, id)
		n.release(id, marker.From)
		exec.Model = marker.From
	}
	if exec.Model != "primary-model" {
		t.Fatalf("the next request runs on %q, want the configured model", exec.Model)
	}
	if n.owner.MarkOf(n.records, id) != nil {
		t.Fatal("the marker outlived the return")
	}
	if got := n.heldFallback(id, "claude", asked); got.Model != "primary-model" {
		t.Fatalf("the hold outlived the return: %q", got.Model)
	}
	if probes.Load() == 0 {
		t.Fatal("never probed")
	}
}

func TestDefaultModelRecoveryReturnsAfterProbe(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, requested := range []string{"", "default"} {
		name := "empty"
		if requested != "" {
			name = "literal-default"
		}
		t.Run(name, func(t *testing.T) {
			n := modelCase(t, id, true, false)
			// A pre-upgrade default-model marker still has to render and return correctly.
			n.recordRecoverySwitch(id, "claude", requested, "primary-model", "fallback-model", proto.ModelRecoveryReasonQuota, nil, []string{"primary-model", "fallback-model"})

			n.holdFallback(id, "claude", modelswitch.Execution{Model: requested}, modelswitch.Execution{Model: "fallback-model"})

			var probed string
			n.probe = func(_ context.Context, _, model string) bool {
				probed = model
				return true
			}
			n.owner.ProbeMarks(context.Background(), n.records, n.probe)
			if probed != "primary-model" {
				t.Fatalf("probed %q, want the concrete configured default", probed)
			}
			if r := n.owner.MarkOf(n.records, id); r == nil || !r.Returning {
				t.Fatalf("the default did not enter Returning: %+v", r)
			}
			s := proto.Session{SessionID: id}
			n.owner.ShowMark(n.records, &s)
			if s.ModelFallback == nil || s.ModelFallback.OriginalModel != "default" || !s.ModelFallback.RecoveryReturning {
				t.Fatalf("an empty default's returning line would be hidden: %+v", s.ModelFallback)
			}
			n.owner.ModelUnavailable("claude", time.Now(), "primary-model")
			asked := modelswitch.Execution{Model: requested, IsMain: true}
			execution, expired := n.heldFallbackWithExpiry(id, "claude", asked)
			execution = n.returnsTo(context.Background(), id, asked.Model, execution, expired)
			if execution.Model != requested {
				t.Fatalf("the return pinned execution model %q, want requested default %q", execution.Model, requested)
			}
			if n.owner.MarkOf(n.records, id) != nil {
				t.Fatal("the default marker outlived the confirmed return")
			}
			if got := n.heldFallback(id, "claude", asked); got.Model != requested {
				t.Fatalf("the fallback hold outlived the confirmed return: %q", got.Model)
			}
			if n.owner.Unavailable("claude", "primary-model", "") {
				t.Fatal("the concrete default's unavailable record outlived the return")
			}
		})
	}
}

func TestDefaultModelRecoveryProbeFromSurvivesChainExhaustion(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.recordRecoverySwitch(id, "claude", "", "primary-model", "fallback-model", proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model"})
	n.recordRecoverySwitch(id, "claude", "", "changed-model", "last-model", proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model", "last-model"})
	if r := n.owner.MarkOf(n.records, id); r == nil || r.From != "" || r.ProbeFrom != "primary-model" || r.To != "last-model" {
		t.Fatalf("later switch lost the probe identity: %+v", r)
	}
	n.owner.MarkExhausted(n.records, id, proto.ModelRecoveryReasonServer, nil, []string{"primary-model", "fallback-model", "last-model"})
	r := n.owner.MarkOf(n.records, id)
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

func TestRecoveryProbePublishesReturningWithoutMutatingOldMarker(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	before := n.owner.MarkOf(n.records, id)
	n.probe = func(context.Context, string, string) bool { return true }
	n.owner.ProbeMarks(context.Background(), n.records, n.probe)
	current := n.owner.MarkOf(n.records, id)
	if current == nil || !current.Returning || current == before {
		t.Fatalf("the probe did not publish a returning replacement: before %p, current %+v", before, current)
	}
	if before.Returning {
		t.Fatal("the probe mutated the previously published marker")
	}
	if st, _ := recordtest.Get(n.records.rows, id); st.ModelRecovery == nil || !st.ModelRecovery.Returning {
		t.Fatalf("the returning marker was not persisted: %+v", st.ModelRecovery)
	}
	s := proto.Session{SessionID: id}
	n.owner.ShowMark(n.records, &s)
	if s.ModelFallback == nil || !s.ModelFallback.RecoveryReturning {
		t.Fatalf("the returning marker is not visible: %+v", s.ModelFallback)
	}
}

func TestRecoveryProbeConcurrentDecorate(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.probe = func(context.Context, string, string) bool { return true }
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
				n.owner.ShowMark(n.records, &s)
			}
		}
	}()
	for i := 0; i < 500; i++ {
		n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
		n.owner.ProbeMarks(context.Background(), n.records, n.probe)
	}
	close(stop)
	readers.Wait()
}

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
		n := modelCase(t, id, c.isMain, c.follows)
		p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{Model: "primary-model"})
		n.owner.Register(id, "", p)
		if c.want {
			// Legacy records remain visible even though new protected turns cannot switch.
			n.recordRecoverySwitch(id, "claude", "primary-model", "", "fallback-model", proto.ModelRecoveryReasonSafeguards, nil, []string{"primary-model", "fallback-model"})
		} else {
			n.retried(p)
			p.MessageStarted(0, "primary-model", true)
			a, held := n.failure(p, "There is an issue with the selected model (primary-model). It may not exist or you may not have access to it.")
			if !held || a == nil || !a.Switches() {
				t.Fatal("worker did not enter recovery")
			}
			list := proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}, {ID: "last-model"}}}
			moved, ok := a.Switch(&n.owner, list, assistantrecovery.Fit{})
			n.owner.MarkSwitch(n.records, id, "claude", moved)
			a.Sent()
			a.Ended()
			if e := a.Execution(); !ok || e.Model != "fallback-model" {
				t.Fatalf("worker recovered %v on %q", ok, e.Model)
			}
		}
		if got := n.owner.MarkOf(n.records, id) != nil; got != c.want {
			t.Errorf("%s: marker %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRecoveryChainExhausted(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	// Preserve the failure-card projection of records persisted before the no-switch policy.
	reset := time.Now().Add(time.Hour)
	n.owner.MarkExhausted(n.records, id, proto.ModelRecoveryReasonQuota, &reset, []string{"primary-model"})
	r := n.owner.MarkOf(n.records, id)
	if r.Reason != proto.ModelRecoveryReasonQuota || r.ResetsAt == nil || !r.ResetsAt.Equal(reset) {
		t.Fatalf("exhausted marker %+v", r)
	}
	s := proto.Session{SessionID: id}
	n.owner.ShowMark(n.records, &s)
	if s.ModelFallback == nil || !s.ModelFallback.RecoveryExhausted || s.ModelFallback.FallbackModel != "" || s.ModelFallback.RecoveryReset == nil {
		t.Fatalf("projection %+v", s.ModelFallback)
	}
}

func TestRuntimeFallbackWinsOverTheProjection(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonSafeguards})
	own := &proto.ModelRefusal{Subtype: "model_refusal_fallback", OriginalModel: "primary-model", FallbackModel: "runtime-pick"}
	s := proto.Session{SessionID: id, ModelFallback: own}
	n.owner.ShowMark(n.records, &s)
	if s.ModelFallback != own {
		t.Fatalf("the runtime's record was replaced: %+v", s.ModelFallback)
	}
}

func TestRecoveryMarkerSurvivesARestart(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	st, _ := recordtest.Get(n.records.rows, id)
	b, err := json.Marshal(map[string]recordtest.Row{id: st})
	if err != nil {
		t.Fatal(err)
	}
	restarted := &recoveryCase{records: NewModelRecords(recordtest.New(nil), func() {})}
	var loaded map[string]recordtest.Row
	if err := json.Unmarshal(b, &loaded); err != nil {
		t.Fatal(err)
	}
	recordtest.Load(restarted.records.rows, loaded)
	if r := restarted.owner.MarkOf(restarted.records, id); r == nil || r.From != "primary-model" || r.To != "fallback-model" {
		t.Fatalf("after a restart: %+v", r)
	}
	if !restarted.records.Protected(id) {
		t.Fatal("the main conversation lost its protection")
	}
	// The probe loop must include this state-only marker even before anything hydrates the live marks.
	var probed string
	restarted.probe = func(_ context.Context, _, model string) bool {
		probed = model
		return true
	}
	restarted.owner.ProbeMarks(context.Background(), restarted.records, restarted.probe)
	if probed != "primary-model" {
		t.Fatalf("after a restart, probed %q", probed)
	}
	if r := restarted.owner.MarkOf(restarted.records, id); r == nil || !r.Returning {
		t.Fatalf("the state-only marker did not enter Returning: %+v", r)
	}
	if st, _ := recordtest.Get(restarted.records.rows, id); st.ModelRecovery == nil || !st.ModelRecovery.Returning {
		t.Fatalf("Returning was not persisted after a restart: %+v", st.ModelRecovery)
	}
}

func TestCompactionEndsTheRecovery(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model"})
	n.records.rows.ContextCompacted(id, func() string { return "new-opening" })
	n.owner.ContextReplaced(n.records, id)
	if n.owner.MarkOf(n.records, id) != nil {
		t.Fatal("the marker outlived the compaction")
	}
	if st, _ := recordtest.Get(n.records.rows, id); st.ModelRecovery != nil {
		t.Fatal("the persisted marker outlived the compaction")
	}
}

func TestRecoveryMarkerClearsWhenTheHoldExpiresWithoutAProbe(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, reconnect := range []bool{false, true} {
		n := modelCase(t, id, true, false)
		n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
		age := RefusalSticky + time.Minute
		if reconnect {
			n.owner.TakeHolds(n.owner.LeaveHolds())
			age = HoldDuration + time.Minute
		}
		asked := modelswitch.Execution{Model: "primary-model"}
		n.owner.Hold(id, "claude", asked, modelswitch.Execution{Model: "fallback-model"}, nil, time.Now().Add(-age))
		if n.owner.MarkOf(n.records, id) == nil {
			t.Fatalf("reconnect=%t: missing preexisting marker", reconnect)
		}
		execution, expired := n.heldFallbackWithExpiry(id, "claude", asked)
		if got := n.returnsTo(t.Context(), id, asked.Model, execution, expired); got.Model != asked.Model {
			t.Fatalf("reconnect=%t: expired hold kept %q", reconnect, got.Model)
		}
		if st, _ := recordtest.Get(n.records.rows, id); st.ModelRecovery != nil || n.owner.MarkOf(n.records, id) != nil || n.heldFallback(id, "claude", asked).Model != asked.Model {
			t.Fatalf("reconnect=%t: marker or fallback survived expiry", reconnect)
		}
	}
}

func TestRecoveryHoldExpiryKeepsStickyFallback(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	n.owner.TakeHolds(n.owner.LeaveHolds()) // reconnect-shaped: the marker exists only in session state
	n.owner.Hold(id, "claude", modelswitch.Execution{Model: "primary-model"}, modelswitch.Execution{Model: "fallback-model"}, nil, time.Now().Add(-HoldDuration-time.Minute))
	n.owner.ModelUnavailable("claude", time.Now(), "primary-model")
	p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{Model: "primary-model"})
	n.owner.Register(id, "", p)
	next, _, _ := n.owner.ModelForInput(t.Context(), n.records, id, "claude", modelswitch.Execution{Model: "primary-model", IsMain: true}, n.probe).Execution()
	if next.Model != "primary-model" {
		t.Fatalf("expected the configured model at preflight, got %q", next.Model)
	}
	if n.owner.MarkOf(n.records, id) != nil {
		t.Fatal("the state-only marker outlived natural hold expiry")
	}
	if held, unavailable := n.owner.Holding(id), n.owner.Unavailable("claude", "primary-model", ""); held || unavailable {
		t.Fatalf("protected send retained legacy fallback: held %v, unavailable %v", held, unavailable)
	}
	if n.holdsTurn(p, "API Error: 429 Too many requests", "", assistantrecovery.RecordKind) {
		t.Fatal("throttling bypassed manager scheduling")
	}
}

func TestRecoveryRestartWithoutHoldKeepsFallbackUntilProbe(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, requested := range []string{"primary-model", ""} {
		t.Run("requested="+requested, func(t *testing.T) {
			n := modelCase(t, id, true, false)
			n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: requested, ProbeFrom: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
			n.owner.TakeHolds(n.owner.LeaveHolds())
			var available atomic.Bool
			var probes atomic.Int32
			n.probe = func(_ context.Context, _, model string) bool {
				if model != "primary-model" {
					t.Errorf("probed %q", model)
				}
				probes.Add(1)
				return available.Load()
			}
			asked := modelswitch.Execution{Model: requested, IsMain: true}
			execution, expired := n.heldFallbackWithExpiry(id, "claude", asked)
			if expired {
				t.Fatal("a missing hold after restart was mistaken for natural expiry")
			}
			execution = n.returnsTo(context.Background(), id, asked.Model, execution, expired)
			if execution.Model != "fallback-model" {
				t.Fatalf("an unavailable configured model was retried after restart: %q", execution.Model)
			}
			if n.owner.MarkOf(n.records, id) == nil || probes.Load() == 0 {
				t.Fatal("restart skipped the availability probe or cleared the marker")
			}
			available.Store(true)
			execution, expired = n.heldFallbackWithExpiry(id, "claude", asked)
			execution = n.returnsTo(context.Background(), id, asked.Model, execution, expired)
			if execution.Model != requested {
				t.Fatalf("the confirmed return used %q, want %q", execution.Model, requested)
			}
			if n.owner.MarkOf(n.records, id) != nil {
				t.Fatal("the confirmed return left the marker")
			}
		})
	}
}

func TestRecoveryReturnHonorsNewModelChoice(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, requested := range []string{"primary-model", "", "default"} {
		t.Run("requested="+requested, func(t *testing.T) {
			n := modelCase(t, id, true, false)
			n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: requested, ProbeFrom: "primary-model", To: "fallback-model", Returning: true})
			n.holdFallback(id, "claude", modelswitch.Execution{Model: requested}, modelswitch.Execution{Model: "fallback-model"})
			other := modelswitch.Execution{Model: "other-model", IsMain: true}
			execution, expired := n.heldFallbackWithExpiry(id, "claude", other)
			execution = n.returnsTo(context.Background(), id, other.Model, execution, expired)
			n.owner.CommitModelChoice(n.records, id, execution) // the direct helper models the delivery boundary in admitAssistant
			if execution.Model != "other-model" {
				t.Fatalf("automatic return overrode the newer model choice with %q", execution.Model)
			}
			if n.owner.MarkOf(n.records, id) != nil {
				t.Fatal("the old recovery marker outlived the newer model choice")
			}
		})
	}
}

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
			n := modelCase(t, id, true, false)
			marker := &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota, Returning: tc.returning}
			if tc.reset {
				past := time.Now().Add(-time.Minute)
				marker.ResetsAt = &past
			}
			n.owner.PutMark(n.records, id, marker)
			n.owner.TakeHolds(n.owner.LeaveHolds()) // also exercise release when only session state carries the marker
			at := time.Now()
			if tc.expiredHold {
				at = at.Add(-HoldDuration - time.Minute)
			}
			n.owner.Hold(id, "claude", modelswitch.Execution{Model: "primary-model"}, modelswitch.Execution{Model: "fallback-model"}, nil, at)
			n.owner.ModelUnavailable("claude", time.Now(), "primary-model")
			var probes atomic.Int32
			n.probe = func(_ context.Context, _, model string) bool {
				if model != "primary-model" {
					t.Errorf("probed %q, want primary-model", model)
				}
				probes.Add(1)
				return tc.probe
			}
			next, _, _ := n.owner.ModelForInput(t.Context(), n.records, id, "claude", modelswitch.Execution{Model: "primary-model", IsMain: true}, n.probe).Execution()
			if next.Model != "primary-model" {
				t.Fatalf("expected the configured model at preflight, got %q", next.Model)
			}
			if n.owner.MarkOf(n.records, id) != nil {
				t.Fatal("the confirmed return left the recovery marker")
			}
			if st, _ := recordtest.Get(n.records.rows, id); st.ModelRecovery != nil {
				t.Fatal("the confirmed return left the persisted marker")
			}
			if n.owner.Holding(id) {
				t.Fatal("the confirmed return left the fallback hold or sticky record")
			}
			if n.owner.Unavailable("claude", "primary-model", "") {
				t.Fatal("the confirmed return left the unavailable entry")
			}
			if probes.Load() != 0 {
				t.Fatal("a protected send probed before using its configured model")
			}
		})
	}
}

func TestActiveHoldIsNotReleasedEarly(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	n.holdFallback(id, "claude", modelswitch.Execution{Model: "primary-model"}, modelswitch.Execution{Model: "fallback-model"})
	asked := modelswitch.Execution{Model: "primary-model"}
	got := n.heldFallback(id, "claude", asked)
	if got.Model != "fallback-model" {
		t.Fatalf("an active hold should keep the fallback: %q", got.Model)
	}
	backViaHold := asked.Model == "primary-model" && got.Model == "primary-model"
	if backViaHold {
		t.Fatal("natural-expiry must be false while the hold is active")
	}
	// The probe still fails in recoveryTestNode, so returnToConfiguredAt is false and nothing is released.
	if n.owner.ReturnDue(context.Background(), n.records, id, time.Now(), n.probe) {
		t.Fatal("returned early although the configured model has not answered a probe")
	}
	if n.owner.MarkOf(n.records, id) == nil {
		t.Fatal("the marker was released while the hold is active")
	}
}

func TestClearAssistantRecoveryReleasesWithoutDeadlock(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota})
	// A reconnect keeps session state but starts with no in-memory recovery markers.
	n.owner.TakeHolds(n.owner.LeaveHolds())
	if r := n.owner.MarkOf(n.records, id); r == nil {
		t.Fatal("the state-only marker is not visible before the release")
	}
	// A recovery that switched, now answered on the configured model again.
	p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{Model: "primary-model"})
	n.owner.Register(id, "", p)
	n.retried(p, "fallback-model")
	done := make(chan struct{})
	go func() {
		n.finish(p, true)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("clearAssistantRecovery deadlocked releasing the marker under n.mu")
	}
	if n.owner.MarkOf(n.records, id) != nil {
		t.Fatal("answering on the configured model did not release the marker")
	}
	if st, _ := recordtest.Get(n.records.rows, id); st.ModelRecovery != nil {
		t.Fatal("the released marker is still persisted")
	}
	from, sticky := n.owner.Refused(id, "claude", modelswitch.Execution{Model: "primary-model"})
	to, _, held := n.owner.Held(id, "claude", modelswitch.Execution{Model: "primary-model"}).Execution()
	if _, other := n.owner.Refused(id, "claude", modelswitch.Execution{Model: "fallback-model"}); !sticky || from.Model != "primary-model" || other || !held || to.Model != "primary-model" {
		t.Fatalf("the configured-model answer lost its from→from sticky hold: from %q, sticky %v, on the fallback %v, to %q, held %v", from.Model, sticky, other, to.Model, held)
	}
}

func TestClearAssistantRecoveryAcceptsLauncherDefault(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.owner.PutMark(n.records, id, &proto.ModelRecovery{From: "", ProbeFrom: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonServer})
	n.owner.ModelUnavailable("claude", time.Now(), "primary-model")
	p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{Model: ""})
	n.owner.Register(id, "", p)
	n.retried(p, "fallback-model")
	done := make(chan struct{})
	go func() {
		n.finish(p, true)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("clearAssistantRecovery deadlocked on a launcher default")
	}
	if n.owner.MarkOf(n.records, id) != nil {
		t.Fatal("the default marker outlived a configured-default answer")
	}
	if st, _ := recordtest.Get(n.records.rows, id); st.ModelRecovery != nil {
		t.Fatal("the default marker remains persisted")
	}
	if n.owner.Unavailable("claude", "primary-model", "") {
		t.Fatal("the concrete default's unavailable record was not released")
	}
	from, sticky := n.owner.Refused(id, "claude", modelswitch.Execution{})
	if to, _, held := n.owner.Held(id, "claude", modelswitch.Execution{}).Execution(); !sticky || from.Model != "" || !held || to.Model != "" {
		t.Fatalf("the default answer did not preserve its sticky hold: from %q, sticky %v, to %q, held %v", from.Model, sticky, to.Model, held)
	}
}

func TestProtectedExecutionBeforeSessionState(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, execution := range []modelswitch.Execution{
		{Model: "primary-model", IsMain: true},
		{Model: "primary-model", FollowsSetting: true},
		{Model: "primary-model", Source: modelhttp.Source{Role: "main"}},
		{Model: "primary-model", Supervision: true},
	} {
		n := modelCase(t, id, false, false)
		p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, execution)
		n.owner.Register(id, "", p)
		for _, failure := range []string{"API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 23:59 UTC (in 32m)", "API Error: safeguards flagged this message"} {
			if n.holdsTurn(p, failure, proto.TurnErrorTransient, assistantrecovery.RecordKind) {
				t.Fatalf("an unpersisted protected role entered fallback after %s", failure)
			}
		}
	}
}

func TestQueuedProtectedRecoveryCannotSwitch(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, false, true)
	execution := modelswitch.Execution{Model: "primary-model"}
	p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, execution)
	n.owner.Register(id, "", p)
	n.retried(p)
	a := nextFailure(&n.owner, n.chains, p)
	defer a.Ended()
	if !a.Switches() || !n.records.ModelSession(id).ProtectedTurn(a.Execution()) {
		t.Fatal("queued switch was not protected")
	}
	if _, ok := a.End(p); !ok {
		t.Fatal("could not end recovery")
	}
	if p.Runs().Model != execution.Model || n.chains.Of(id) != nil {
		t.Fatal("a queued legacy recovery switched the protected model")
	}
}

func TestProtectedClaudeQuotaClassificationRetainsResetWait(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, protected := range []bool{false, true} {
		for _, strict := range []bool{false, true} {
			n := modelCase(t, id, protected, false)
			st, _ := recordtest.Get(n.records.rows, id)
			st.TaskExecution = strict
			recordtest.Put(n.records.rows, id, st)
			path := filepath.Join(st.Cwd, id+".jsonl")
			if err := os.WriteFile(path, []byte(`{"type":"assistant","uuid":"quota","timestamp":"2026-11-20T12:00:00Z","isApiErrorMessage":true,"apiErrorStatus":429,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 13:00 UTC (in 60m)"}]}}`+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			kinds := n.kinds(t, id, path)
			want := proto.TurnErrorTransient
			if !strict {
				want = proto.TurnErrorUsageLimit
			}
			if len(kinds) != 2 || kinds[0] != want || kinds[1] != assistantrecovery.RecordKind {
				t.Fatalf("protected=%v strict=%v: classification %v, want %s", protected, strict, kinds, want)
			}
		}
	}
}

func TestProtectedSendWithoutLegacyRecoveryKeepsSharedAvailability(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	n.owner.ModelUnavailable("claude", time.Now(), "primary-model")
	next, _, _ := n.owner.ModelForInput(t.Context(), n.records, id, "claude", modelswitch.Execution{Model: "primary-model", IsMain: true}, n.probe).Execution()
	if next.Model != "primary-model" {
		t.Fatalf("expected the configured model at preflight, got %q", next.Model)
	}
	if !n.owner.Unavailable("claude", "primary-model", "") {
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
			n := modelCase(t, id, main, !main)
			execution := modelswitch.Execution{Strict: true, Model: "primary-model", IsMain: main, FollowsSetting: !main}
			p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, execution)
			n.owner.Register(id, "", p)
			a, ok := n.failure(p, failure, proto.TurnErrorTransient, assistantrecovery.RecordKind)
			if a == nil || a.Switches() {
				t.Fatal("no same-model retry")
			}
			retry := a.Execution()
			a.Sent()
			a.Ended()
			if !ok || !SameChoice(retry, execution) || !retry.Strict {
				t.Fatalf("strict protected task lost its same-model retry (%v) or changed execution: %s: %+v", ok, failure, retry)
			}
			if n.chains.Of(id) == nil {
				t.Fatal("strict retry lost its budget")
			}
			if n.holdsTurn(p, failure, proto.TurnErrorTransient, assistantrecovery.RecordKind) {
				t.Fatal("strict protected task retried again or changed model")
			}
			n.finish(p, false)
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
		n := modelCase(t, id, false, true)
		p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{Strict: true, Model: "primary-model", FollowsSetting: true})
		n.owner.Register(id, "", p)
		if n.holdsTurn(p, failure, proto.TurnErrorTransient, assistantrecovery.RecordKind) {
			t.Fatalf("strict task retried local network failure %q", failure)
		}
	}
}

func TestProbeModelRecoveriesSkipsAlreadyReturning(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"

	t.Run("in-memory returning marker", func(t *testing.T) {
		n := modelCase(t, id, true, false)
		n.owner.PutMark(n.records, id, &proto.ModelRecovery{
			From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota, Returning: true,
		})
		var probes int
		n.probe = func(context.Context, string, string) bool {
			probes++
			return true
		}
		n.owner.ProbeMarks(context.Background(), n.records, n.probe)
		if probes != 0 {
			t.Fatalf("probed already-returning in-memory marker %d times, want 0", probes)
		}
	})
	t.Run("state-only returning marker after restart", func(t *testing.T) {
		n := modelCase(t, id, true, false)
		recordtest.Edit(n.records.rows, id, func(st *recordtest.Row) bool {
			st.ModelRecovery = &proto.ModelRecovery{
				From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota, Returning: true,
			}
			return true
		})
		var probes int
		n.probe = func(context.Context, string, string) bool {
			probes++
			return true
		}
		n.owner.ProbeMarks(context.Background(), n.records, n.probe)
		if probes != 0 {
			t.Fatalf("probed already-returning state-only marker %d times, want 0", probes)
		}
	})
}

func TestProbeModelRecoveriesIgnoresStaleProbeAfterMarkerChanges(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"

	t.Run("chain exhausted while probe in flight", func(t *testing.T) {
		n := modelCase(t, id, true, false)
		n.recordRecoverySwitch(id, "claude", "primary-a", "primary-a", "fallback-a", proto.ModelRecoveryReasonQuota, nil, []string{"primary-a", "fallback-a"})
		entered := make(chan struct{})
		release := make(chan struct{})
		n.probe = func(context.Context, string, string) bool {
			close(entered)
			<-release
			return true
		}

		done := make(chan struct{})
		go func() {
			n.owner.ProbeMarks(context.Background(), n.records, n.probe)
			close(done)
		}()
		<-entered
		n.owner.MarkExhausted(n.records, id, proto.ModelRecoveryReasonQuota, nil, []string{"primary-a", "fallback-a"})
		close(release)
		<-done

		got := n.owner.MarkOf(n.records, id)
		if got == nil || !got.ChainExhausted {
			t.Fatalf("expected exhausted marker to remain intact, got %+v", got)
		}
		if got.Returning {
			t.Fatalf("stale probe flipped Returning=true on ChainExhausted marker: %+v", got)
		}
	})
	t.Run("marker replaced for different configured model while probe in flight", func(t *testing.T) {
		n := modelCase(t, id, true, false)
		n.recordRecoverySwitch(id, "claude", "primary-a", "primary-a", "fallback-a", proto.ModelRecoveryReasonQuota, nil, []string{"primary-a", "fallback-a"})

		entered := make(chan struct{})
		release := make(chan struct{})
		n.probe = func(_ context.Context, _, model string) bool {
			if model != "primary-a" {
				t.Errorf("probed %q, want primary-a", model)
			}
			close(entered)
			<-release
			return true
		}
		done := make(chan struct{})
		go func() {
			n.owner.ProbeMarks(context.Background(), n.records, n.probe)
			close(done)
		}()

		<-entered
		n.recordRecoverySwitch(id, "claude", "primary-b", "primary-b", "fallback-b", proto.ModelRecoveryReasonQuota, nil, []string{"primary-b", "fallback-b"})
		close(release)
		<-done
		got := n.owner.MarkOf(n.records, id)
		if got == nil || got.From != "primary-b" || got.To != "fallback-b" {
			t.Fatalf("expected primary-b marker to remain intact, got %+v", got)
		}
		if got.Returning {
			t.Fatalf("stale primary-a probe flipped Returning=true on newer primary-b marker: %+v", got)
		}
	})

	t.Run("marker cleared while probe in flight", func(t *testing.T) {
		n := modelCase(t, id, true, false)
		n.recordRecoverySwitch(id, "claude", "primary-a", "primary-a", "fallback-a", proto.ModelRecoveryReasonQuota, nil, []string{"primary-a", "fallback-a"})
		entered := make(chan struct{})
		release := make(chan struct{})
		n.probe = func(context.Context, string, string) bool {
			close(entered)
			<-release
			return true
		}

		done := make(chan struct{})
		go func() {
			n.owner.ProbeMarks(context.Background(), n.records, n.probe)
			close(done)
		}()
		<-entered
		n.owner.ClearMark(n.records, id)
		close(release)
		<-done

		if got := n.owner.MarkOf(n.records, id); got != nil {
			t.Fatalf("stale probe resurrected cleared marker: %+v", got)
		}
	})
}

func TestSupervisionWithOwnerExecutionLeavesTheOwnerModel(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, true, false)
	st, _ := recordtest.Get(n.records.rows, id)
	st.ModelEffort, st.ModelFingerprint, st.FollowsSetting = "high", "owner", true
	recordtest.Put(n.records.rows, id, st)
	n.records.rows.RememberSend(id, st.Launcher, st.Cwd, recordwire.SendExecution{Supervision: true, Model: st.Model, Effort: "high", Fingerprint: "owner", IsMain: true, FollowsSetting: true}, modelhttp.Source{}, nil, false, true, true)
	if got, _ := recordtest.Get(n.records.rows, id); got.Launcher != st.Launcher || got.Model != st.Model || got.ModelEffort != st.ModelEffort || got.ModelFingerprint != st.ModelFingerprint || got.FollowsSetting != st.FollowsSetting {
		t.Fatal("a converged supervision turn changed the owner's next model")
	}
}

func TestHeldFallbackDoesNotMakeTheOwnersMessageASupervisionOne(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, false, false)
	configured := modelswitch.Execution{Model: "primary-model", Fingerprint: "fp-main"}
	fallback := modelswitch.Execution{Model: "fallback-model", Supervision: true}
	n.holdFallback(id, "claude", configured, fallback)
	model, _, _ := n.owner.ModelForInput(t.Context(), n.records, id, "claude", configured, n.probe).Execution()
	p := modelProcess(agentexec.ProcessStart{ID: id, Launcher: "claude"}, agentexec.ProcessRun{}, model)
	if model := p.Runs(); model.Model != fallback.Model || model.Supervision {
		t.Fatalf("the owner's message runs on %q, marked as the manager's: %v", model.Model, model.Supervision)
	}
}

func TestProtectedConversationDoesNotSwitchToTheFallback(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, role := range []struct {
		name         string
		main, leader bool
	}{{"main", true, false}, {"supervisor", false, true}} {
		t.Run(role.name, func(t *testing.T) {
			n := modelCase(t, id, role.main, role.leader)
			p := modelProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{Model: "primary-model"})
			n.owner.Register(id, "", p)
			for attempt := 0; attempt < 3; attempt++ {
				if n.holdsTurn(p, "API Error: 429 Too many requests", proto.TurnErrorTransient, assistantrecovery.RecordKind) {
					t.Fatal("protected failure entered automatic model recovery")
				}
			}
			if p.Runs().Model != "primary-model" || n.owner.MarkOf(n.records, id) != nil || n.chains.Of(id) != nil {
				t.Fatal("protected failure changed model or queued an immediate retry")
			}
		})
	}
}

func TestAssistantFallbackHoldBounds(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	from := modelswitch.Execution{Model: "primary-model", Fingerprint: "fp"}
	to := modelswitch.Execution{Model: "fallback-model", Fingerprint: "fp"}
	hold := func() *recoveryCase {
		n := modelCase(t, id, false, false)

		n.holdFallback(id, "claude", from, to)

		return n
	}
	if got := hold().heldFallback(id, "claude", modelswitch.Execution{Model: "primary-model", Fingerprint: "fp", IsMain: true}); got.Model != "fallback-model" || !got.IsMain {
		t.Fatalf("the configured model was not held on the fallback: %+v", got)
	}
	if got := hold().heldFallback(id, "codex", from); got.Model != "primary-model" {
		t.Fatalf("another launcher was held: %+v", got)
	}
	failed := func(n *recoveryCase) bool { // the first failure on the configured model goes to another one at once
		p := modelProcess(agentexec.ProcessStart{ID: id, Launcher: "claude"}, agentexec.ProcessRun{}, from)
		n.owner.Register(id, "", p)
		return nextFailure(&n.owner, n.chains, p).Switches()
	}
	n := hold()
	other := modelswitch.Execution{Model: "other-model", Fingerprint: "fp2"}
	got := n.heldFallback(id, "claude", other)
	if got.Model != "other-model" {
		t.Fatalf("a model the user picked was overridden: %+v", got)
	}
	n.owner.CommitModelChoice(n.records, id, got)
	if got := n.heldFallback(id, "claude", from); got.Model != "primary-model" {
		t.Fatalf("the hold outlived another pick: %+v", got)
	}
	n = hold()
	n.owner.Hold(id, "claude", from, to, nil, time.Now().Add(-HoldDuration-time.Second))
	if got := n.heldFallback(id, "claude", from); got.Model != "primary-model" {
		t.Fatalf("the hold outlived its time: %+v", got)
	}
	if !failed(n) {
		t.Fatal("a refusal soon after a fallback answered still retries on the same model")
	}
	n = hold()
	n.records.rows.ContextCompacted(id, func() string { return "new-opening" })
	n.owner.ContextReplaced(n.records, id)
	if failed(n) || n.heldFallback(id, "claude", from).Model != "primary-model" {
		t.Fatal("a compaction left the hold or its sticky window")
	}
	n = hold()
	n.owner.Hold(id, "claude", from, to, nil, time.Now().Add(-RefusalSticky-time.Minute))
	if failed(n) {
		t.Fatal("a refusal long after the last fallback skipped the same-model retry")
	}
}

func TestAssistantFallbackKeepsPublicMessage(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	n := modelCase(t, id, false, false)
	from := modelswitch.Execution{Model: "primary-model", Fingerprint: "fp"}

	n.holdFallback(id, "claude", from, modelswitch.Execution{Model: "fallback-model", Fingerprint: "fp"})

	got := n.heldFallback(id, "claude", modelswitch.Execution{Model: "primary-model", Fingerprint: "fp", Public: true})
	if got.Model != "fallback-model" || !got.Public {
		t.Fatalf("the fallback lost the public marker: %+v", got)
	}
}

func TestAssistantHoldStartsOnlyWhenTheSwitchAnswered(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, c := range []struct {
		name               string
		switched, answered bool
		want               bool
	}{
		{"switched and answered", true, true, true},
		{"switched, failed for good", true, false, false},
		{"same-model retry answered", false, true, false},
	} {
		n := modelCase(t, id, false, false)
		p := modelProcess(agentexec.ProcessStart{ID: id, Launcher: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{Model: "fallback-model"})
		n.owner.Register(id, "", p)
		first := modelProcess(agentexec.ProcessStart{ID: id, Launcher: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{Model: "primary-model"})
		n.owner.Register(id, "", first)
		n.retried(first, []string{"fallback-model"}[:map[bool]int{true: 1}[c.switched]]...)
		n.owner.Register(id, "", p)
		n.finish(p, c.answered)
		got := n.heldFallback(id, "claude", modelswitch.Execution{Model: "primary-model"})
		if n.owner.Holding(id) != c.want || (got.Model == "fallback-model") != c.want {
			t.Errorf("%s: runs on %q, held: %v, want: %v", c.name, got.Model, n.owner.Holding(id), c.want)
		}
	}
}

func TestAssistantHandoverKeepsTheFallbackHold(t *testing.T) {
	r := newTestResident()
	a, b := seatAt(r, "first"), seatAt(r, "second")
	const id = "11111111-2222-3333-4444-555555555555"
	p := newProcess(agentexec.ProcessStart{ID: id, Agent: "claude", Launcher: "claude"})
	if !a.Publish(p) {
		t.Fatal("first connection did not publish the worker")
	}
	a.owner.Hold(id, "claude", modelswitch.Execution{Model: "primary-model"}, modelswitch.Execution{Model: "fallback-model"}, nil, time.Now())
	a.HandOver()
	b.TakeOver()
	if got, _, _ := b.owner.Held(id, "claude", modelswitch.Execution{Model: "primary-model"}).Execution(); got.Model != "fallback-model" {
		t.Fatalf("the hold was lost over the handover: %+v", got)
	}
}

func TestAssistantGatewayQuotaKeepsTheResetWait(t *testing.T) {
	const gateway = "API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 13:30 UTC (in 23h45m)"
	// The pure kinds table moved to assistantrecovery/golden_test.go (TestGoldenGatewayQuotaRecordKinds).

	const id = "11111111-2222-3333-4444-555555555555"
	path := filepath.Join(t.TempDir(), id+".jsonl")
	line := `{"type":"assistant","uuid":"e","timestamp":"2026-01-01T12:00:00Z","isSidechain":false,"isApiErrorMessage":true,"error":"rate_limit","apiErrorStatus":429,` +
		`"message":{"id":"m-e","model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"` + gateway + `"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	n := modelCase(t, id, false, false)
	if kinds := n.kinds(t, id, path); assistantrecovery.Recoverable(true, gateway, kinds) {
		t.Fatalf("the gateway quota started local recovery: kinds %v", kinds)
	}
}
