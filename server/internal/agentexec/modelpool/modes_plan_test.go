package modelpool

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type liveModeUpdateFake struct {
	curMode string
	events  []string
}

func (f *liveModeUpdateFake) AwaitStateLoaded(context.Context) error { return nil }
func (f *liveModeUpdateFake) GuestInfo(string) GuestInfo             { return GuestInfo{} }
func (f *liveModeUpdateFake) IsSubagentID(string) bool               { return false }
func (f *liveModeUpdateFake) GuestToolsRefusal(string, []string, bool) error {
	return nil
}
func (f *liveModeUpdateFake) IsAssistantSession(string) bool { return false }
func (f *liveModeUpdateFake) SwitchingRefusal(string) error  { return nil }
func (f *liveModeUpdateFake) TryCodexEffort(context.Context, string, string, string) (bool, bool, error) {
	return false, false, nil
}
func (f *liveModeUpdateFake) ValidAssistantSessionModes(context.Context, string, string, string) error {
	return nil
}
func (f *liveModeUpdateFake) AssistantOrigin(string) string                { return "" }
func (f *liveModeUpdateFake) ConversationAgent(string) string              { return "" }
func (f *liveModeUpdateFake) RuntimeAssistant(string) bool                 { return false }
func (f *liveModeUpdateFake) IsDispatchReadonly(string) bool               { return false }
func (f *liveModeUpdateFake) ValidModes(string, string) error              { return nil }
func (f *liveModeUpdateFake) HasCodexPath(string) bool                     { return false }
func (f *liveModeUpdateFake) HasTraexPath(string) bool                     { return false }
func (f *liveModeUpdateFake) Refuse(string, string, json.RawMessage) error { return nil }
func (f *liveModeUpdateFake) RefuseI18n(context.Context, string, string, json.RawMessage) error {
	return nil
}
func (f *liveModeUpdateFake) PartialErr(err error) error                { return err }
func (f *liveModeUpdateFake) NoPaneForModes(string) error               { return nil }
func (f *liveModeUpdateFake) DialogMessage() string                     { return "" }
func (f *liveModeUpdateFake) GuestAgentError() error                    { return nil }
func (f *liveModeUpdateFake) NoteModes(_ string, mode, _ string)        { f.curMode = mode }
func (f *liveModeUpdateFake) PersistModes(string, string, string, bool) {}
func (f *liveModeUpdateFake) PersistModesWithModelEffort(string, string, string, string, bool) {
}
func (f *liveModeUpdateFake) NotifySessions()                       {}
func (f *liveModeUpdateFake) SetAutoDegraded(string, bool)          {}
func (f *liveModeUpdateFake) SetRuntimeModeAck(string, any, string) {}
func (f *liveModeUpdateFake) SetProcModelEffort(any, string, bool)  {}
func (f *liveModeUpdateFake) RevokeGuest(string, string)            {}
func (f *liveModeUpdateFake) SessionProc(string) any                { return nil }
func (f *liveModeUpdateFake) ProcAlive(any) bool                    { return false }
func (f *liveModeUpdateFake) ProcAgent(any) string                  { return "" }
func (f *liveModeUpdateFake) LockProcSettings(any)                  {}
func (f *liveModeUpdateFake) UnlockProcSettings(any)                {}
func (f *liveModeUpdateFake) ProcEffortRestart(any, string) bool    { return false }
func (f *liveModeUpdateFake) ProcNeedsRestart(any, string) bool     { return false }
func (f *liveModeUpdateFake) ProcTuiOnly(any) bool                  { return false }
func (f *liveModeUpdateFake) StopIdleForModeRestart(string, any) (bool, bool) {
	return false, false
}
func (f *liveModeUpdateFake) ApplyAssistantModes(context.Context, any, string, string) error {
	return nil
}
func (f *liveModeUpdateFake) CcPluginSetSettings(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (f *liveModeUpdateFake) CanBypassKnown(context.Context, string) (bool, bool) {
	return false, false
}
func (f *liveModeUpdateFake) Restartable(context.Context, string) error { return nil }
func (f *liveModeUpdateFake) QueueModeRestart(context.Context, string, string) error {
	return nil
}
func (f *liveModeUpdateFake) IsRestartProcessUnknown(err error) bool          { return false }
func (f *liveModeUpdateFake) PaneFor(context.Context, string) (string, error) { return "w1:p1", nil }
func (f *liveModeUpdateFake) PaneProcessStopped(context.Context, string, string) bool {
	return false
}
func (f *liveModeUpdateFake) SaveStopped(context.Context, string, string, string, string) (bool, bool, error) {
	return false, false, nil
}
func (f *liveModeUpdateFake) DropModeRestart(string, string) bool { return false }
func (f *liveModeUpdateFake) InputTurn(context.Context, string) (func(), error) {
	return func() {}, nil
}
func (f *liveModeUpdateFake) TakeModesInput(string) func() { return func() {} }
func (f *liveModeUpdateFake) DriveModes(string) func()     { return func() {} }
func (f *liveModeUpdateFake) TuiSetMode(_ context.Context, _, _, mode string) (bool, error) {
	f.events = append(f.events, "tui:"+mode)
	f.curMode = mode
	return true, nil
}
func (f *liveModeUpdateFake) ModesOf(string) (string, string) { return f.curMode, "" }
func (f *liveModeUpdateFake) PreservePlanThen(_, prevMode, newMode string) {
	f.events = append(f.events, "preserve:"+prevMode+"->"+newMode)
}
func (f *liveModeUpdateFake) FollowResumeMode(_, mode string) {
	f.events = append(f.events, "follow:"+mode)
}
func (f *liveModeUpdateFake) QueuedModelInputReady(context.Context, string, string, any) error {
	return nil
}
func (f *liveModeUpdateFake) OutsideStatus(string) (string, bool) { return "", false }
func (f *liveModeUpdateFake) SetTerminalEffort(context.Context, string, string, string, *bool, bool) error {
	return nil
}
func (f *liveModeUpdateFake) Belongs(string) (any, string)               { return nil, "" }
func (f *liveModeUpdateFake) RuntimeSessionFields(string) RuntimeSession { return RuntimeSession{} }
func (f *liveModeUpdateFake) OwnerOf(string) any                         { return nil }
func (f *liveModeUpdateFake) RuntimeSessionID(string) bool               { return false }
func (f *liveModeUpdateFake) RuntimeSupportsGuest(any) bool              { return false }
func (f *liveModeUpdateFake) RuntimeSupportsInbox(any) bool              { return false }
func (f *liveModeUpdateFake) ValidateGuestRuntimePolicy(bool, string, []string, string) error {
	return nil
}
func (f *liveModeUpdateFake) GuestRuntimeKind(string) string       { return "" }
func (f *liveModeUpdateFake) RuntimeAssistantCwd(string) string    { return "" }
func (f *liveModeUpdateFake) GuestEnv(any) any                     { return nil }
func (f *liveModeUpdateFake) AssistantEnv(any, string, string) any { return nil }
func (f *liveModeUpdateFake) RuntimeAgent(any) string              { return "" }
func (f *liveModeUpdateFake) ApplyAgySessionParams(context.Context, any, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}
func (f *liveModeUpdateFake) BeginOrigin(any, string, string, string, string, string) any { return nil }
func (f *liveModeUpdateFake) AbortOrigin(any)                                             {}
func (f *liveModeUpdateFake) BeginGuest(any, string, string, []string, string, string, string, string) any {
	return nil
}
func (f *liveModeUpdateFake) AbortGuest(any)                               {}
func (f *liveModeUpdateFake) AbortGuestIfUnattested(any) (string, bool)    { return "", false }
func (f *liveModeUpdateFake) CloseUnattested(context.Context, any, string) {}
func (f *liveModeUpdateFake) CallSessionModes(context.Context, any, json.RawMessage) (string, error) {
	return "", nil
}
func (f *liveModeUpdateFake) IsAgyAutoUnavailable(error) bool { return false }
func (f *liveModeUpdateFake) ClearPendingPlan(any, string)    {}
func (f *liveModeUpdateFake) InboxRuntimePolicy(string) any   { return nil }
func (f *liveModeUpdateFake) GuestPolicy(string, []string, string) any {
	return nil
}
func (f *liveModeUpdateFake) RandHex(int) string                             { return "00" }
func (f *liveModeUpdateFake) RuntimeAwayError(context.Context, string) error { return nil }

func TestUpdateModesLiveAgentCapturesPrePlanBeforeFollow(t *testing.T) {
	f := &liveModeUpdateFake{curMode: proto.ModeBypass}
	if err := UpdateModes(context.Background(), "s1", proto.ModePlan, "", nil, nil, nil, nil, f); err != nil {
		t.Fatalf("UpdateModes(plan): %v", err)
	}
	want := []string{"tui:plan", "preserve:bypassPermissions->plan", "follow:plan"}
	if len(f.events) != len(want) {
		t.Fatalf("events = %v, want %v", f.events, want)
	}
	for i := range want {
		if f.events[i] != want[i] {
			t.Fatalf("events[%d] = %q, want %q (all=%v)", i, f.events[i], want[i], f.events)
		}
	}

	patch := NewStoppedSettingsPatch(proto.ModePlan, "", "", "", 123, "acceptEdits", "", "")
	if patch.PrevMode() != "acceptEdits" {
		t.Fatalf("StoppedSettingsPatch.PrevMode() = %q, want acceptEdits", patch.PrevMode())
	}
}
