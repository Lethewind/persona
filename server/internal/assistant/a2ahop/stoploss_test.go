package a2ahop

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

type stopLossA2AStore struct {
	rapidMemStore
	created []db.A2ARow
}

func (s *stopLossA2AStore) A2ACreate(_ context.Context, row db.A2ARow) (*db.A2ARow, error) {
	s.created = append(s.created, row)
	cp := row
	return &cp, nil
}

type stopLossA2ADeps struct {
	Deps
	targetSess proto.Session
	ctrl       *stoploss.Controller
	seenFrom   Ref
	seenTo     Ref
	seenL      string
	seenM      string
}

func (d *stopLossA2ADeps) Canonical(m string) string     { return m }
func (d *stopLossA2ADeps) Logf(string, ...any)           {}
func (d *stopLossA2ADeps) JustMeNow(string, string) bool { return false }
func (d *stopLossA2ADeps) MachineByName(context.Context, string) (Device, bool) {
	return Device{ID: "box", Name: "box", Online: true, Reachable: true}, true
}
func (d *stopLossA2ADeps) MachineKnown(context.Context, string) bool                     { return true }
func (d *stopLossA2ADeps) MachinePending(context.Context, string) bool                   { return false }
func (d *stopLossA2ADeps) LogicalExecutionMachine(_ context.Context, m, _ string) string { return m }
func (d *stopLossA2ADeps) ComputerState(string) ComputerStateView                        { return ComputerStateView{} }
func (d *stopLossA2ADeps) SelfSpace(context.Context, string) (string, bool)              { return "", false }
func (d *stopLossA2ADeps) TrackPolicy(context.Context, string) TrackPolicyView {
	return TrackPolicyView{}
}
func (d *stopLossA2ADeps) GuestOf(context.Context, string, string) ([]string, bool, error) {
	return nil, false, nil
}
func (d *stopLossA2ADeps) CallerCwd(context.Context, string, string) string { return "/code/app" }
func (d *stopLossA2ADeps) NodeSession(_, sid string) (proto.Session, bool) {
	if sid == d.targetSess.SessionID {
		return d.targetSess, true
	}
	return proto.Session{SessionID: sid, MachineID: "box", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app"}, true
}
func (d *stopLossA2ADeps) Session(_ context.Context, m, sid string) (proto.Session, bool) {
	return d.NodeSession(m, sid)
}
func (d *stopLossA2ADeps) Sessions(context.Context, string) ([]proto.Session, error) {
	return []proto.Session{d.targetSess}, nil
}
func (d *stopLossA2ADeps) FleetOn() bool { return true }
func (d *stopLossA2ADeps) SessionNow(context.Context, string, string) (proto.Session, bool, error) {
	return d.targetSess, true, nil
}
func (d *stopLossA2ADeps) ArchivedRow(context.Context, string, string) (proto.Session, bool, error) {
	return proto.Session{}, false, nil
}
func (d *stopLossA2ADeps) DeletedConversation(context.Context, string, string) (DeletedConvView, bool, error) {
	return DeletedConvView{}, false, nil
}
func (d *stopLossA2ADeps) ConversationAvailable(context.Context, string, string) error { return nil }
func (d *stopLossA2ADeps) HiddenByDirectory(string, proto.Session) bool                { return false }
func (d *stopLossA2ADeps) IsArchived(string) bool                                      { return false }
func (d *stopLossA2ADeps) IsBackground(context.Context, string) bool                   { return false }
func (d *stopLossA2ADeps) IsAside(context.Context, string) bool                        { return false }
func (d *stopLossA2ADeps) OutwardReader(context.Context, string, string) bool          { return false }
func (d *stopLossA2ADeps) AssistantCaller(context.Context, string, string) bool        { return true }
func (d *stopLossA2ADeps) ListedAssistant(string, string) bool                         { return false }
func (d *stopLossA2ADeps) IsShadowedAssistant(context.Context, string, string) bool    { return false }
func (d *stopLossA2ADeps) SessionSpacePolicyBlocked(context.Context, string, string) bool {
	return false
}
func (d *stopLossA2ADeps) IsA2ASubagent(context.Context, Ref) bool { return false }
func (d *stopLossA2ADeps) IsAssistantRow(c proto.Session) bool     { return c.Assistant }
func (d *stopLossA2ADeps) OwnerTurnActive(string, time.Time) bool  { return false }
func (d *stopLossA2ADeps) PendingInteractionsForSession(string, string) []proto.Interaction {
	return nil
}
func (d *stopLossA2ADeps) CheckHop(context.Context, Ref, Ref, time.Time, bool, int, HopVerifier) (int, bool, error) {
	return 1, false, nil
}
func (d *stopLossA2ADeps) ConsumeHopAnswer(context.Context, string)                  {}
func (d *stopLossA2ADeps) DismissAgentSendReplyTarget(string, SessionRef, time.Time) {}
func (d *stopLossA2ADeps) Settings(context.Context) SettingsView                     { return SettingsView{} }
func (d *stopLossA2ADeps) AdmitA2AStopLoss(_ context.Context, from, to Ref, launcher, model string) error {
	d.seenFrom, d.seenTo, d.seenL, d.seenM = from, to, launcher, model
	return d.ctrl.CheckNewStart(stoploss.NewTarget().WithMachine(to.Machine).WithLauncher(launcher).WithModel(model))
}

func TestA2AStartNilLaunchAllowedAndStopLossBlocked(t *testing.T) {
	ctrl := stoploss.NewController(nil)
	deps := &stopLossA2ADeps{
		ctrl: ctrl,
		targetSess: proto.Session{
			SessionID: "target-s1",
			MachineID: "box",
			Launcher:  "claude",
			Model:     "claude-sonnet-4",
			Status:    proto.StatusIdle,
			State:     proto.StateIdle,
		},
	}
	wakes := &a2aWakeBook{NowFn: func() time.Time { return time.Now().UTC() }}
	eng := New(deps, wakes, &inturn.Book[inTurnNote]{})
	st := &stopLossA2AStore{}
	cfg := assistantwire.A2AConfig{}
	caller := Caller{Owner: "session:box/caller-1", Ref: Ref{Machine: "box", Session: "caller-1"}}
	to := Ref{Machine: "box", Session: "target-s1"}

	// 1. launch == nil when unblocked MUST NOT panic (Item #2 SIGSEGV fix) and passes targetSess launcher/model.
	task, err := eng.A2AStart(t.Context(), st, cfg, caller, to, "req-allow-1", "", "hello peer", true, nil)
	if err != nil || task == nil {
		t.Fatalf("nil-launch A2AStart allowed path failed: task=%+v err=%v", task, err)
	}
	if deps.seenFrom != caller.Ref || deps.seenTo != to || deps.seenL != "claude" || deps.seenM != "claude-sonnet-4" {
		t.Fatalf("stop-loss admitter got wrong metadata: from=%+v to=%+v launcher=%q model=%q",
			deps.seenFrom, deps.seenTo, deps.seenL, deps.seenM)
	}

	// 2. Activate stop-loss drain on targetSess's model -> launch == nil A2AStart MUST be blocked cleanly!
	if _, _, err := ctrl.Activate(t.Context(), proto.StopLossDirective{
		ID: "sl-a2a-model", Scope: proto.StopLossScopeModel, Target: "claude-sonnet-4", Action: proto.StopLossActionDrain, Reason: "drain model",
	}, 0); err != nil {
		t.Fatal(err)
	}
	_, err = eng.A2AStart(t.Context(), st, cfg, caller, to, "req-block-1", "", "blocked peer", true, nil)
	if !stoploss.IsBlocked(err) {
		t.Fatalf("expected stop-loss blocked error for nil-launch A2AStart, got %v", err)
	}

	// 3. a2aLaunchEffective prefers Resolved.LegacyLauncher and Resolved.EffectiveModel() over raw fields.
	effL, effM := a2aLaunchEffective(&Launch{
		Launcher: "raw-launcher",
		Model:    "raw-model",
		Resolved: &assistantwire.ResolvedLaunchWire{
			LegacyLauncher: "resolved-codex",
			Model:          "gpt-5.4",
		},
	})
	if effL != "resolved-codex" || effM != "gpt-5.4" {
		t.Fatalf("a2aLaunchEffective = (%q, %q), want (resolved-codex, gpt-5.4)", effL, effM)
	}
	if l, m := a2aLaunchEffective(nil); l != "" || m != "" {
		t.Fatalf("a2aLaunchEffective(nil) = (%q, %q), want empty", l, m)
	}
	if errors.Is(err, errA2AInvalid) {
		t.Fatal("blocked error must remain *stoploss.BlockedError")
	}
}
