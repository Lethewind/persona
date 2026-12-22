//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol/waitcheck"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type waitDeploymentVerifier struct {
	*guestExt
	state wire.DeployState
}

func (*waitDeploymentVerifier) DeploymentVerifiers() []extwire.DeploymentVerifierInfo { return nil }

func (*waitDeploymentVerifier) DeploymentVerifierFor(env, repo string) (extwire.DeploymentVerifierInfo, bool) {
	return extwire.DeploymentVerifierInfo{ID: "ext:deploy/check", On: true, Available: true}, env == "production" && repo == "forge.example/team/app"
}

func (v *waitDeploymentVerifier) CheckDeployment(context.Context, extwire.DeployCheckRequest) extwire.DeployCheckOutcome {
	return extwire.DeployCheckOutcome{Verifier: "ext:deploy/check", State: v.state, RunningVersion: "build-42"}
}

func TestWaitUntilExternalDeploymentWakesExactWorker(t *testing.T) {
	s, hub, task := newSupervisedService(t)
	holdDigest(s)
	enableWaitUntilForTest(t, s)
	hub.setSessions("box", reviewWorker(proto.StatusIdle))
	s.deploy.hubBuild = func(context.Context) (string, string, error) { return "", "", errors.New("local health unavailable") }
	ext := &waitDeploymentVerifier{state: wire.DeployStateOut}
	s.SetExtensions(ext)
	args := json.RawMessage(`{"reason":"Production serves the merge","deploy_contains":{"environment":"production","repository":"forge.example/team/app","commit":"0123456789abcdef0123456789abcdef01234567"}}`)
	if r := s.agentTool(t.Context(), "box", "s1", "wait_until", args); !r.IsError || !strings.Contains(resultText(r), "local_hub, nwverse/persona") {
		t.Fatalf("external deployment did not get the default local-only refusal: %+v", r)
	}
	setSettings(t, s, func(v *Settings) { v.ExternalDeployVerifiers = ptr(true) })
	if r := s.agentTool(t.Context(), "box", "s1", "wait_until", args); r.IsError {
		t.Fatalf("external wait: %s", resultText(r))
	}
	now := time.Now()
	s.sweepDeploys(now)
	s.sweepAgentWaits(t.Context(), now)
	if p := todoNow(s, task.ID).Supervision.parking(); p == nil || p.AgentWait.Outcome != "" {
		t.Fatalf("out ended the wait: %+v", p)
	}
	mustUpdateSup(t, s, task.ID, func(v *Supervision) bool { v.parking().Until = time.Time{}; return true })
	ext.state = wire.DeployStateIn
	s.sweepDeploys(now.Add(2 * time.Minute))
	s.sweepAgentWaits(t.Context(), time.Now())
	got := todoNow(s, task.ID)
	r := latestAgentWaitReview(got)
	if r == nil || r.AgentWait.Outcome != agentWaitOutcomeHit || r.AgentWait.WakeSentAt.IsZero() || len(sentWakes(hub, "wait_until")) != 1 {
		t.Fatalf("deployment was not delivered to the exact waiting worker: %+v", r)
	}
}

func newWaitUntilFixture(t *testing.T, devs Devices) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f, task := newSupervisedServiceWithOpts(t, nil, Options{Devices: devs})
	holdDigest(s)
	enableWaitUntilForTest(t, s)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	if res := s.agentTool(context.Background(), "box", "s1", "wait_until", waitUntilTestArgs("1h")); res.IsError {
		t.Fatalf("wait: %+v", res)
	}
	return s, f, task
}

func mustUpdateSup(t *testing.T, s *Service, id string, fn func(*Supervision) bool) {
	t.Helper()
	if _, _, err := s.updateSupervision(context.Background(), id, fn); err != nil {
		t.Fatal(err)
	}
}

func expireWaitUntil(t *testing.T, s *Service, id string) {
	t.Helper()
	p := todoNow(s, id).Supervision.parking()
	if _, _, err := s.updateAgentWait(context.Background(), id, p.At, func(r *TaskReview) bool { r.Until = time.Now().Add(-time.Minute); return true }); err != nil {
		t.Fatal(err)
	}
}

func sentWakes(f *fakeHub, substr string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, a := range f.agentSent {
		if text, _ := a["text"].(string); a["session_id"] == "s1" && strings.Contains(text, substr) {
			out = append(out, a)
		}
	}
	return out
}

func enableWaitUntilForTest(t *testing.T, s *Service) {
	t.Helper()
	on := true
	if _, err := s.updateSettings(context.Background(), func(v *Settings) error { v.WaitUntil = &on; return nil }); err != nil {
		t.Fatal(err)
	}
}
func waitUntilTestArgs(until string) json.RawMessage {
	b, _ := json.Marshal(until)
	return json.RawMessage(`{"reason":"PR 12 merges","until":` + string(b) + `,"url":"` + externalPRSource + `","pr_event":"merged"}`)
}
func TestWaitUntilDisabledAndCallerBound(t *testing.T) {
	s, _, task := newSupervisedService(t)
	ctx := context.Background()
	raw := waitUntilTestArgs("1h")
	if res := s.agentTool(ctx, "box", "s1", "wait_until", raw); !res.IsError || !strings.Contains(resultText(res), "disabled") {
		t.Fatalf("disabled wait = %+v", res)
	}
	enableWaitUntilForTest(t, s)
	if res := s.agentTool(ctx, "box", "other-session", "wait_until", raw); !res.IsError || !strings.Contains(resultText(res), "own open") {
		t.Fatalf("unbound wait = %+v", res)
	}
	if res := s.agentTool(ctx, "box", "s1", "wait_until", raw); res.IsError {
		t.Fatalf("own wait: %+v", res)
	}
	got := todoNow(s, task.ID)
	p := got.Supervision.parking()
	if p == nil || p.AgentWait == nil || p.AgentWait.Session != "s1" || got.WaitingKind != db.WaitingKindExternal {
		t.Fatalf("wait was not persisted: %+v", got)
	}
	if res := s.agentTool(ctx, "box", "s1", "wait_until", raw); res.IsError || !strings.Contains(resultText(res), "already_waiting") {
		t.Fatalf("repeated wait = %+v", res)
	}
}

func TestWaitUntilResolvesWatchMachineAndDefaultsToCaller(t *testing.T) {
	s, _, _ := newSupervisedService(t)
	d := newFleetDevs()
	d.add("cfg-box", "Dev Box")
	d.add("other-box", "Other Box")
	s.devs = d
	ctx := context.Background()
	for input, want := range map[string]string{"": "cfg-box", "cfg-box": "cfg-box", "Dev Box": "cfg-box"} {
		got, err := s.resolveWaitMachine(ctx, "cfg-box", input)
		if err != nil || got != want {
			t.Fatalf("resolve %q = %q, %v; want %q", input, got, err, want)
		}
	}
	_, err := s.resolveWaitMachine(ctx, "cfg-box", "missing-box")
	if err == nil || !strings.Contains(err.Error(), "cfg-box") || !strings.Contains(err.Error(), "Dev Box") {
		t.Fatalf("unknown machine did not list usable values: %v", err)
	}
}

func waitSubmit(t *testing.T, s *Service) func(json.RawMessage) proto.ToolResult {
	enableWaitUntilForTest(t, s)
	return func(args json.RawMessage) proto.ToolResult {
		return s.agentTool(t.Context(), "box", "s1", "wait_until", args)
	}
}

func TestWaitUntilRejectsAmbiguousCondition(t *testing.T) {
	s, _, _ := newSupervisedService(t)
	waitcheck.Ambiguous(t, waitSubmit(t, s))
}

func TestWaitUntilDefaultsTimeoutAndExplainsRegistrationErrors(t *testing.T) {
	s, _, task := newSupervisedService(t)
	waitcheck.Defaults(t, waitSubmit(t, s), resultText, func() time.Time {
		if park := todoNow(s, task.ID).Supervision.parking(); park != nil {
			return park.Until
		}
		return time.Time{}
	})
}

func TestDispatchBackgroundRealProbePollToAgentSend(t *testing.T) {
	database := taskRecoveryDatabase(t)
	waitcheck.WriterLease(t, database)
	s, f, task := newSupervisedServiceOn(t, database)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv1"
		v.MachineID = "server"
		v.MainMachineID = "server"
	})
	reg := seam.NewRegistry(seamRoutes{s}, seamAccess{}, seamBodies{}, seamDefects{s})
	history := waitcheck.NewHistory()
	reg.Register(bgjob.New(s, history))
	reg.Seal()
	waitcheck.Probe(t, database, task.ID, reg, history, withToolCaller(t.Context(), "server", "conv1"),
		waitSubmit(t, s), s.agentWaitWg.Wait, waitFor, func() bool {
			r := todoNow(s, task.ID).Supervision
			return r == nil || r.parking() == nil
		}, func() []map[string]any {
			return sentWakes(f, "ended (hit)")
		}, func() int {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.modelRequests
		})
}

func TestWaitUntilDialogRetryKeepsOriginalWake(t *testing.T) {
	for _, outcome := range []string{agentWaitOutcomeHit, agentWaitOutcomeTimeout} {
		t.Run(outcome, func(t *testing.T) {
			s, f, task := newWaitUntilFixture(t, nil)
			f.setSessions("box", reviewWorker(proto.StatusDone))
			if outcome == agentWaitOutcomeHit {
				mustUpdateSup(t, s, task.ID, func(v *Supervision) bool {
					p := &v.Reviews[len(v.Reviews)-1]
					p.ExternalPR = &externalPRObservation{URL: p.Evidence.URL, State: "merged", CheckedAt: time.Now()}
					v.State = reviewPending
					return true
				})
				if !s.interceptAgentWaitReview(superviseSignal{Todo: task.ID, Kind: sigReview}) {
					t.Fatal("provider wake not intercepted")
				}
			} else {
				expireWaitUntil(t, s, task.ID)
				s.sweepAgentWaits(t.Context(), time.Now())
			}
			original := waitUntilMessageID(task.ID, latestAgentWaitReview(todoNow(s, task.ID)))
			f.mu.Lock()
			f.failSend = &rpc.Error{Code: "dialog_open", Message: "picker", Data: json.RawMessage(`{"delivered":"none","dialog":"Approaching rate limits"}`)}
			f.mu.Unlock()
			for i := 0; i < 2; i++ {
				s.sweepAgentWaits(t.Context(), time.Now().Add(time.Duration(i)*2*time.Minute))
			}
			wait := latestAgentWaitReview(todoNow(s, task.ID)).AgentWait
			if !wait.DialogNotified || !wait.WakeSentAt.IsZero() || len(sentWakes(f, "")) != 0 {
				t.Fatalf("pending wake: %+v", wait)
			}
			s.supervise.mu.Lock()
			var notice superviseSignal
			count := 0
			for _, g := range s.supervise.pending {
				if strings.HasPrefix(g.Key, "wait-until-dialog@") {
					notice = g
					count++
				}
			}
			s.supervise.mu.Unlock()
			if count != 1 || !strings.Contains(notice.Detail, "Approaching rate limits") || !strings.Contains(notice.Detail, "s1") {
				t.Fatalf("pending notices: %d %+v", count, notice)
			}
			if _, ok := s.digestEntry(t.Context(), notice, ""); !ok {
				t.Fatal("pending notice invisible to supervisor")
			}
			f.mu.Lock()
			f.failSend = nil
			f.mu.Unlock()
			s.sweepAgentWaits(t.Context(), time.Now().Add(4*time.Minute))
			s.sweepAgentWaits(t.Context(), time.Now().Add(6*time.Minute))
			sent := sentWakes(f, "wait_until")
			if len(sent) != 1 || sent[0]["client_msg_id"] != original {
				t.Fatalf("confirmed wakes: %v", sent)
			}
			got := todoNow(s, task.ID)
			if _, ok := s.digestEntry(t.Context(), notice, ""); ok {
				t.Fatal("settled wake left a stale pending notice")
			}
			if latestAgentWaitReview(got).AgentWait.WakeSentAt.IsZero() {
				t.Fatal("receipt did not settle wake")
			}
			if outcome == agentWaitOutcomeHit && (got.WaitingKind != "" || got.Supervision.State == reviewPending) {
				t.Fatal("hit left waiting state")
			}
			if outcome == agentWaitOutcomeTimeout {
				if _, ok := parkedDueSignal(got, time.Now()); !ok {
					t.Fatal("timeout lost parked_due")
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, call := range f.calls {
				if call.Method != DeviceSessionSend {
					continue
				}
				var p map[string]any
				if json.Unmarshal(call.Params, &p) != nil || p["client_msg_id"] != original || p["session_id"] != "s1" {
					t.Fatalf("retry identity: %s", call.Params)
				}
			}
		})
	}
}

func TestAgentWaitSuppressesFollowUpNudges(t *testing.T) {
	s, _, task := newWaitUntilFixture(t, nil)
	got := todoNow(s, task.ID)
	agent := proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().Add(-time.Hour)}
	if signals := supervisorFollowUpSignals(got, []proto.Session{agent}, time.Now()); len(signals) != 0 {
		t.Fatalf("follow-up nudges during wait: %+v", signals)
	}
	if signals := parkFollowUpSignals(got, time.Now().Add(100*time.Hour)); len(signals) != 0 {
		t.Fatalf("park follow-ups during wait: %+v", signals)
	}
}

func TestWaitUntilDiscoveryIsOptInAndSessionBound(t *testing.T) {
	s, _, _ := newSupervisedService(t)
	ctx := context.Background()
	check := func(m, sid string, asst, want bool) string {
		t.Helper()
		tools, err := s.sessionMCPToolsVisible(ctx, m, sid, asst, false, s.toolVisibilityDecision(ctx, m, sid, true), "en")
		if err != nil || toolListed(tools, "wait_until") != want {
			t.Fatalf("wait_until visible(%s,%s)=%v err=%v want %v", m, sid, toolListed(tools, "wait_until"), err, want)
		}
		for _, tool := range tools {
			if tool.Name == "wait_until" {
				return string(tool.InputSchema)
			}
		}
		return ""
	}
	check("box", "s1", false, false)
	enableWaitUntilForTest(t, s)
	if !strings.Contains(check("box", "s1", false, true), `"const":"local_hub"`) {
		t.Fatal("default discovery lost the local-only deployment schema")
	}
	setSettings(t, s, func(v *Settings) { v.ExternalDeployVerifiers = ptr(true) })
	if !strings.Contains(check("box", "s1", false, true), `"pattern":"^[a-z][a-z0-9_-]{0,63}$"`) {
		t.Fatal("external deployment setting did not expose external wait targets")
	}
	check("box", "other-session", false, false)
	check("server", "conv1", true, false)
}

func TestWaitUntilRealMCPDispatchAndSecondWorkerRefused(t *testing.T) {
	s, _, task := newSupervisedService(t)
	enableWaitUntilForTest(t, s)
	ctx, raw := context.Background(), waitUntilTestArgs("1h")
	if res := s.mcpCall(ctx, "box", "s1", "wait_until", raw, false); res.IsError {
		t.Fatalf("real mcp dispatch: %s", resultText(res))
	}
	if err := s.linkTodoAgent(ctx, task.ID, "box", "s2", "Second worker", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	if res := s.mcpCall(ctx, "box", "s2", "wait_until", raw, false); !res.IsError || !strings.Contains(resultText(res), "supervisor-owned wait or review") {
		t.Fatalf("second worker result = %+v", res)
	}
}

func TestAgentWaitCancelledByOtherWork(t *testing.T) {
	s, _, task := newWaitUntilFixture(t, nil)
	s.cancelAgentWaitOnWork(context.Background(), todoNow(s, task.ID))
	got := todoNow(s, task.ID)
	if r := latestAgentWaitReview(got); r != nil {
		t.Fatalf("cancelled wait still scannable: %+v", r.AgentWait)
	}
	if p := got.Supervision.parking(); p == nil || p.AgentWait.Outcome != agentWaitOutcomeCancelled || !p.WatchStopped {
		t.Fatalf("cancelled park = %+v", p)
	}
}

func TestAgentWaitExpiredBelowNewerReviewStillWakes(t *testing.T) {
	s, f, task := newWaitUntilFixture(t, nil)
	expireWaitUntil(t, s, task.ID)
	mustUpdateSup(t, s, task.ID, func(v *Supervision) bool {
		v.State = reviewRework
		v.Reviews = append(v.Reviews, TaskReview{At: time.Now(), Verdict: reviewRework})
		return true
	})
	now := time.Now()
	if pendingAgentWaitReview(todoNow(s, task.ID), now) == nil {
		t.Fatal("expired wait below a newer review was not scan-selected")
	}
	s.sweepAgentWaits(context.Background(), now)
	s.sweepAgentWaits(context.Background(), time.Now())
	if got := len(sentWakes(f, "ended (timeout)")); got != 1 {
		t.Fatalf("timeout wakes = %d, want 1", got)
	}
}

func TestAgentWaitCancelledByOtherWorkStillWakesOriginalSession(t *testing.T) {
	s, f, task := newWaitUntilFixture(t, nil)
	s.cancelAgentWaitOnWork(context.Background(), todoNow(s, task.ID))
	mustUpdateSup(t, s, task.ID, func(v *Supervision) bool {
		v.State = reviewRework
		v.Reviews = append(v.Reviews, TaskReview{At: time.Now(), Verdict: reviewRework})
		return true
	})
	s.sweepAgentWaits(context.Background(), time.Now())
	s.agentWaitWg.Wait()
	sent := sentWakes(f, "ended (cancelled)")
	if len(sent) != 1 || !strings.Contains(sent[0]["text"].(string), "superseded by newer work") {
		t.Fatalf("cancellation notices = %d: %v", len(sent), sent)
	}
	reviews := todoNow(s, task.ID).Supervision.Reviews
	if r := reviews[len(reviews)-2]; r.AgentWait.Outcome != agentWaitOutcomeCancelled || r.AgentWait.WakeSentAt.IsZero() {
		t.Fatalf("cancelled wake not committed on older review: %+v", r.AgentWait)
	}
}

func TestAgentWaitSkipsGenericPRRouter(t *testing.T) {
	s, _, task := newWaitUntilFixture(t, nil)
	cur := todoNow(s, task.ID)
	routes, err := s.routePREvents(context.Background(), cur, todoStage{}, cur.Supervision.parking(), TodoPRStatus{URL: "https://github.com/acme/widgets/pull/42", State: "closed", Conflicts: true})
	if err != nil {
		t.Fatal(err)
	}
	if routes.terminal || routes.conflict || routes.review || routes.terminalFallback != (todoruntime.Key{}) || routes.conflictFallback != (todoruntime.Key{}) || routes.reviewFallback != (todoruntime.Key{}) {
		t.Fatalf("generic PR route handled Agent wait: %+v", routes)
	}
}

func TestSweepAgentWaitsReleasesWakeMutexOnStoreError(t *testing.T) {
	for _, tc := range []struct {
		name string
		hit  bool
	}{{"hit", true}, {"timeout", false}} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task := newWaitUntilFixture(t, nil)
			ctx := context.Background()
			if tc.hit {
				mustUpdateSup(t, s, task.ID, func(v *Supervision) bool {
					p := &v.Reviews[len(v.Reviews)-1]
					p.ExternalPR = &externalPRObservation{URL: p.Evidence.URL, State: "merged", CheckedAt: time.Now()}
					p.AgentWait.Outcome = agentWaitOutcomeHit
					v.State = reviewPending
					return true
				})
			} else {
				expireWaitUntil(t, s, task.ID)
				s.sweepAgentWaits(ctx, time.Now())
			}
			f.beforeSend = func() { s.setStore(func() Store { return overrideDB(new(db.DB), platformtest.WaitErrStore{}) }) }
			s.sweepAgentWaits(ctx, time.Now())
			s.setStore(nil)
			s.sweepAgentWaits(ctx, time.Now())
			if r := latestAgentWaitReview(todoNow(s, task.ID)); r == nil || r.AgentWait.WakeSentAt.IsZero() {
				t.Fatalf("wake mutex leaked after store error: review=%+v", r)
			}
		})
	}
}

// A wake refused for a permanent cause is reported once and not replayed (#32334): the same request cannot get past it,
// so the wait records the cause and stops instead of looping on it.
func TestAgentWaitPermanentWakeRefusalIsNotReplayed(t *testing.T) {
	s, f, task := newWaitUntilFixture(t, nil)
	expireWaitUntil(t, s, task.ID)
	sends := 0
	f.beforeNodeCall("session.send", func(context.Context, DeviceCall) error {
		sends++
		return errors.New("400 INVALID_ARGUMENT: messages: text content blocks must be non-empty")
	})
	s.sweepAgentWaits(context.Background(), time.Now()) // records the timeout outcome
	s.agentWaitWg.Wait()
	s.sweepAgentWaits(context.Background(), time.Now()) // the wake itself
	s.agentWaitWg.Wait()
	park := todoNow(s, task.ID).Supervision.parking()
	if park == nil || park.AgentWait == nil {
		t.Fatalf("wait gone: %+v", park)
	}
	if !park.AgentWait.Fallback || !park.AgentWait.NextAttemptAt.IsZero() {
		t.Fatalf("a permanent refusal still retries: %+v", park.AgentWait)
	}
	if !strings.Contains(park.AgentWait.LastError, "INVALID_ARGUMENT") {
		t.Fatalf("last error = %q", park.AgentWait.LastError)
	}
	s.sweepAgentWaits(context.Background(), time.Now().Add(2*time.Minute))
	s.agentWaitWg.Wait()
	if sends != 1 {
		t.Fatalf("replayed a permanent refusal: %d sends", sends)
	}
}

// The ordinary retry stays: a transient upstream refusal keeps its one-minute retry (#32334).
func TestAgentWaitTransientWakeRefusalKeepsRetrying(t *testing.T) {
	s, f, task := newWaitUntilFixture(t, nil)
	expireWaitUntil(t, s, task.ID)
	sends := 0
	f.beforeNodeCall("session.send", func(context.Context, DeviceCall) error {
		sends++
		return errors.New("429 rate limit exceeded")
	})
	s.sweepAgentWaits(context.Background(), time.Now()) // records the timeout outcome
	s.agentWaitWg.Wait()
	s.sweepAgentWaits(context.Background(), time.Now()) // the wake itself
	s.agentWaitWg.Wait()
	park := todoNow(s, task.ID).Supervision.parking()
	if park == nil || park.AgentWait == nil || park.AgentWait.Fallback || park.AgentWait.NextAttemptAt.IsZero() {
		t.Fatalf("a transient refusal stopped retrying: %+v", park.AgentWait)
	}
	s.sweepAgentWaits(context.Background(), time.Now().Add(2*time.Minute))
	s.agentWaitWg.Wait()
	if sends != 2 {
		t.Fatalf("transient wake attempts = %d, want 2", sends)
	}
}

func TestWaitUntilAfterTimeoutRegistersANewRound(t *testing.T) {
	s, _, task := newWaitUntilFixture(t, nil)
	ctx := context.Background()
	first := todoNow(s, task.ID).Supervision.parking()
	expireWaitUntil(t, s, task.ID)
	s.sweepAgentWaits(ctx, time.Now())
	s.sweepAgentWaits(ctx, time.Now())
	if got := todoNow(s, task.ID).Supervision.parking(); got.AgentWait.WakeSentAt.IsZero() {
		t.Fatalf("timeout wake was not committed: %+v", got.AgentWait)
	}
	s.deploy.forge = &externalPRForge{terminal: "closed"} // re-registering the wait on the now closed PR is not refused (#30524)
	if res := s.agentTool(ctx, "box", "s1", "wait_until", waitUntilTestArgs("2h")); res.IsError {
		t.Fatalf("new wait after timeout: %s", resultText(res))
	}
	second := todoNow(s, task.ID).Supervision.parking()
	if second.At.Equal(first.At) || second.AgentWait.ID == first.AgentWait.ID || second.AgentWait.Outcome != "" {
		t.Fatalf("new wait did not start a fresh round: first=%+v second=%+v", first.AgentWait, second.AgentWait)
	}
}

func TestWaitUntilSupersedingDecidedWaitFencesOldWake(t *testing.T) {
	s, f, task := newWaitUntilFixture(t, nil)
	ctx := context.Background()
	expireWaitUntil(t, s, task.ID)
	s.sweepAgentWaits(ctx, time.Now()) // outcome=timeout, wake not committed yet
	if got := todoNow(s, task.ID).Supervision.parking(); got.AgentWait.Outcome != agentWaitOutcomeTimeout || !got.AgentWait.WakeSentAt.IsZero() {
		t.Fatalf("test setup did not stop between outcome and wake: %+v", got.AgentWait)
	}
	if res := s.agentTool(ctx, "box", "s1", "wait_until", waitUntilTestArgs("2h")); res.IsError {
		t.Fatalf("replacement wait: %s", resultText(res))
	}
	s.sweepAgentWaits(ctx, time.Now())
	s.sweepAgentWaits(ctx, time.Now())
	if wakes := sentWakes(f, "ended (timeout)"); len(wakes) != 0 {
		t.Fatalf("superseded timeout still woke the worker: %d", len(wakes))
	}
	cur := todoNow(s, task.ID)
	if p := cur.Supervision.parking(); p.AgentWait.Outcome != "" || !p.AgentWait.WakeSentAt.IsZero() {
		t.Fatalf("new round was fenced instead of old round: %+v", p.AgentWait)
	}
}

func TestWaitUntilWorkerAdoptsSupervisorPark(t *testing.T) {
	s, _, task := newSupervisedService(t)
	enableWaitUntilForTest(t, s)
	ctx := context.Background()
	supervisorAt := time.Now().UTC().Add(-time.Minute)
	mustUpdateSup(t, s, task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = []TaskReview{{At: supervisorAt, Verdict: reviewParked, Until: time.Now().Add(-time.Minute), Reason: "deployment"}}
		return true
	})
	if res := s.agentTool(ctx, "box", "s2", "wait_until", waitUntilTestArgs("1h")); !res.IsError {
		t.Fatalf("unbound worker adopted supervisor park: %s", resultText(res))
	}
	if res := s.agentTool(ctx, "box", "s1", "wait_until", waitUntilTestArgs("1h")); res.IsError {
		t.Fatalf("bound worker could not adopt supervisor park: %s", resultText(res))
	}
	cur := todoNow(s, task.ID)
	var old *TaskReview
	for i := range cur.Supervision.Reviews {
		if cur.Supervision.Reviews[i].At.Equal(supervisorAt) {
			old = &cur.Supervision.Reviews[i]
		}
	}
	if old == nil || old.ParkEndedAt.IsZero() {
		t.Fatalf("supervisor park was not closed: %+v", old)
	}
	if p := cur.Supervision.parking(); p == nil || p.AgentWait == nil || p.AgentWait.Session != "s1" || !p.AgentWait.NotifySupervisor {
		t.Fatalf("adopted wait = %+v", p)
	}
}

func TestLinkedAgentWaitNotifiesSupervisorOnce(t *testing.T) {
	s, f, task := newWaitUntilFixture(t, nil)
	mustUpdateSup(t, s, task.ID, func(v *Supervision) bool {
		p := v.parking()
		p.AgentWait.NotifySupervisor = true
		p.ExternalPR = &externalPRObservation{URL: p.Evidence.URL, State: "merged", CheckedAt: time.Now()}
		return true
	})
	ctx := context.Background()
	s.sweepAgentWaits(ctx, time.Now())
	s.sweepAgentWaits(ctx, time.Now())
	s.sweepAgentWaits(ctx, time.Now())
	countLinked := func(svc *Service) int {
		svc.supervise.mu.Lock()
		defer svc.supervise.mu.Unlock()
		n := 0
		for _, g := range svc.supervise.pending {
			if g.Kind == sigReport && strings.HasPrefix(g.Key, "agent-wait-linked@") {
				n++
			}
		}
		return n
	}
	if notices := countLinked(s); notices != 1 {
		t.Fatalf("linked supervisor notices = %d, want 1", notices)
	}

	// An ordinary worker-owned wait keeps the existing silent-on-hit behavior.
	s2, _, task2 := newWaitUntilFixture(t, nil)
	mustUpdateSup(t, s2, task2.ID, func(v *Supervision) bool {
		p := v.parking()
		p.ExternalPR = &externalPRObservation{URL: p.Evidence.URL, State: "merged", CheckedAt: time.Now()}
		return true
	})
	s2.sweepAgentWaits(ctx, time.Now())
	s2.sweepAgentWaits(ctx, time.Now())
	if notices := countLinked(s2); notices != 0 {
		t.Fatalf("ordinary Agent wait copied the supervisor: %d", notices)
	}
	_ = f
}

func TestWaitUntilCanonicalMachineAndConcurrentSupervisorGuard(t *testing.T) {
	ctx := context.Background()
	d := newOwnerDeliveryDevs()
	d.add("box2", "Box 2")
	s, _, task := newWaitUntilFixture(t, &aliasDevs{fleetDevs: d, alias: map[string]string{"old-box": "box"}})
	if err := s.linkTodoAgentWithSource(ctx, task.ID, "box", "leader-1", "Leader", "/code/app", "claude", "", sourceLeader, ""); err != nil {
		t.Fatal(err)
	}
	if s.waitUntilAvailable(ctx, "old-box", "leader-1") {
		t.Error("aliased sourceLeader must not access wait_until")
	}
	if err := s.linkTodoAgent(ctx, task.ID, "box2", "s1", "Other", "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	if res := s.agentTool(ctx, "box2", "s1", "wait_until", waitUntilTestArgs("1h")); !res.IsError {
		t.Errorf("cross-machine s1 got non-error: %s", resultText(res))
	}
	p, err := s.waitUntilPark(t.Context(), waitUntilArgs{Reason: "pr", Until: "1h", URL: "https://github.com/acme/widgets/pull/42", PREvent: "merged"}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	for name, next := range map[string]Supervision{
		"supervisor_park":   {State: reviewParked, Reviews: []TaskReview{{At: time.Now(), Verdict: reviewParked, Until: time.Now().Add(time.Hour)}}},
		"review_pending":    {State: reviewPending},
		"review_needs_user": {State: reviewNeedsUser},
	} {
		t.Run(name, func(t *testing.T) {
			mustUpdateSup(t, s, task.ID, func(v *Supervision) bool { v.State, v.Reviews = next.State, next.Reviews; return true })
			if err := s.admitAgentWait(ctx, todoNow(s, task.ID), p, &agentWaitState{ID: "w-" + name, Machine: "box", Session: "s1"}, time.Now().UTC(), time.Time{}); err == nil {
				t.Fatalf("admitAgentWait clobbered %s", name)
			}
		})
	}
}
