package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type drTestStore struct {
	drQ            db.DRQuarantine
	drErr          error
	claimSendCalls atomic.Int64
	claimSched     atomic.Int64
	listSched      atomic.Int64
}

func (s *drTestStore) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (s *drTestStore) PutSetting(context.Context, string, any) error      { return nil }
func (s *drTestStore) GetManagerDRQuarantine(_ context.Context) (db.DRQuarantine, error) {
	return s.drQ, s.drErr
}
func (s *drTestStore) ClaimSend(context.Context, string, string, string) (string, error) {
	s.claimSendCalls.Add(1)
	return "", nil
}
func (s *drTestStore) SettleSend(context.Context, string, string) error { return nil }
func (s *drTestStore) ExtensionSchedules(context.Context, string) ([]db.ExtensionScheduleRow, error) {
	s.listSched.Add(1)
	return []db.ExtensionScheduleRow{{
		ExtensionScheduleKey: db.ExtensionScheduleKey{Extension: "ext1", Contribution: "job1"},
		NextDue:              time.Now().Add(-time.Minute),
	}}, nil
}
func (s *drTestStore) ArmExtensionSchedule(context.Context, db.ExtensionScheduleRow) error {
	return nil
}
func (s *drTestStore) PauseExtensionSchedule(context.Context, db.ExtensionScheduleKey, time.Time) error {
	return nil
}
func (s *drTestStore) DeleteExtensionSchedules(context.Context, string) error { return nil }
func (s *drTestStore) ClaimExtensionSchedule(context.Context, db.ExtensionScheduleKey, string, time.Duration,
	func(time.Time, db.ExtensionScheduleRow) (db.ExtensionScheduleClaim, bool)) (db.ExtensionScheduleRow, bool, error) {
	s.claimSched.Add(1)
	return db.ExtensionScheduleRow{}, false, nil
}
func (s *drTestStore) StartExtensionScheduleRun(context.Context, db.ExtensionScheduleKey, string, time.Time) (time.Duration, bool, error) {
	return 0, false, nil
}
func (s *drTestStore) FinishExtensionScheduleRun(context.Context, db.ExtensionScheduleKey, string, json.RawMessage, time.Time) (bool, error) {
	return false, nil
}

func TestExtMgrDRQuarantinePreClaimGatesAndHotRecovery(t *testing.T) {
	st := &drTestStore{
		drQ: db.DRQuarantine{Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-1"},
	}
	m := New(Options{Dir: t.TempDir(), Store: st})
	m.refreshLocalDRQuarantine(t.Context())
	if !m.drQuarantined() {
		t.Fatal("expected manager to enter DR quarantine from manager_dr_quarantine")
	}
	if !m.isMember() {
		t.Fatal("isMember() must be true during startup manager_dr_quarantine before first Hub Hello")
	}

	// 1. sendInboxOnce refuses BEFORE calling ClaimSend or send func.
	sendCalls := 0
	already, err := m.sendInboxOnce(t.Context(), "send-1", "mail", func(context.Context) error {
		sendCalls++
		return nil
	})
	var re *rpc.Error
	if already || !errors.As(err, &re) || re.Code != assistantwire.CodeDRQuarantined {
		t.Fatalf("sendInboxOnce: already=%t err=%v, want rpc %s", already, err, assistantwire.CodeDRQuarantined)
	}
	if sendCalls != 0 || st.claimSendCalls.Load() != 0 {
		t.Fatalf("sendInboxOnce must not claim or send while quarantined: sendCalls=%d claimCalls=%d", sendCalls, st.claimSendCalls.Load())
	}

	// 2. serveMessagingOutbound refuses with 503 dr_quarantined BEFORE ClaimSend.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/messaging/larkcli/chat1/outbound", bytes.NewBufferString(`{"selected_sender":"larkcli:bot","text":"hi","client_id":"c1"}`))
	rec := httptest.NewRecorder()
	m.serveMessagingOutbound(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), assistantwire.CodeDRQuarantined) {
		t.Fatalf("serveMessagingOutbound: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if st.claimSendCalls.Load() != 0 {
		t.Fatalf("serveMessagingOutbound consumed ClaimSend while quarantined: calls=%d", st.claimSendCalls.Load())
	}

	// 3. outboundSend refuses cleanly.
	outRes, err := m.outboundSend(t.Context(), assistantwire.InboxOutboundSendParams{
		Connector: "larkcli", OptionKey: "bot", RequestKey: "req1", Channel: "lark", Target: "chat1", Text: "hello",
	})
	if err != nil || outRes.Outcome != connectorwire.OutboundOutcomeRefused || outRes.Reason != assistantwire.CodeDRQuarantined {
		t.Fatalf("outboundSend: res=%+v err=%v", outRes, err)
	}

	// 4. ExecuteDurableApproval refuses without applying.
	dur, err := approval.NewDurable(approval.FamilyExtConnector, "mail_send", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := m.ExecuteDurableApproval(t.Context(), dur, proto.Resolution{Allow: &yes}); !errors.Is(err, approval.ErrNotApplied) || !strings.Contains(err.Error(), assistantwire.CodeDRQuarantined) {
		t.Fatalf("ExecuteDurableApproval: err=%v, want ErrNotApplied + dr_quarantined", err)
	}

	// 5. callConnector refuses without invoking connector.
	toolRes := m.callConnector(t.Context(), asker{machine: "m1", session: "s1"}, "mail_send", json.RawMessage(`{}`))
	if !toolRes.IsError || len(toolRes.Content) == 0 || !strings.Contains(toolRes.Content[0].Text, assistantwire.CodeDRQuarantined) {
		t.Fatalf("callConnector: got %+v", toolRes)
	}

	// 6. schedules.runDue returns BEFORE listing or calling ClaimExtensionSchedule.
	m.schedules.runDue(t.Context())
	if st.listSched.Load() != 0 || st.claimSched.Load() != 0 {
		t.Fatalf("runDue must not list or claim schedules while quarantined: list=%d claim=%d", st.listSched.Load(), st.claimSched.Load())
	}

	// 7. Fail-closed on DB read error.
	st.drQ.Active = false
	st.drErr = errors.New("db error")
	m.refreshLocalDRQuarantine(t.Context())
	if !m.drQuarantined() {
		t.Fatal("DB read error must keep extmgr fail-closed in quarantine")
	}

	// 8. Hot-resume: once DB row is cleared and Hub sends Hello with DRQuarantine=false, normal sends proceed.
	st.drErr = nil
	st.drQ.Active = false
	helloRaw, _ := json.Marshal(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: false, DRQuarantine: false}})
	m.Hello(helloRaw)
	if m.drQuarantined() || m.isMember() {
		t.Fatalf("expected extmgr to clear quarantine & standby after DB cleared and Hub Hello DRQuarantine=false: dr=%t member=%t", m.drQuarantined(), m.isMember())
	}
	already, err = m.sendInboxOnce(t.Context(), "send-after-unquarantine", "mail", func(context.Context) error {
		sendCalls++
		return nil
	})
	if already || err != nil || sendCalls != 1 || st.claimSendCalls.Load() != 1 {
		t.Fatalf("post-unquarantine sendInboxOnce failed: already=%t err=%v sendCalls=%d claimCalls=%d", already, err, sendCalls, st.claimSendCalls.Load())
	}

	// 9. Dynamic hub self-fence: Hub Hello DRQuarantine=true immediately re-quarantines extmgr and flips isMember().
	fencedRaw, _ := json.Marshal(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: false, DRQuarantine: true}})
	m.Hello(fencedRaw)
	if !m.drQuarantined() || !m.isMember() {
		t.Fatalf("expected Hub Hello DRQuarantine=true to immediately activate quarantine and standby: dr=%t member=%t", m.drQuarantined(), m.isMember())
	}

	// 10. Pre-mutated Options.DRQuarantine callback (matching BusHub.mergeHello -> e.Hello order):
	// roleMemberApplied must still detect the false -> true transition on live STONITH self-fence
	// and true -> false transition on hot unquarantine.
	var sharedDR atomic.Bool
	mLive := New(Options{Dir: t.TempDir(), DRQuarantine: sharedDR.Load})
	mLive.roleMemberApplied.Store(mLive.isMember())
	if mLive.roleMemberApplied.Load() {
		t.Fatal("expected initial roleMemberApplied=false")
	}
	// Simulate BusHub.mergeHello flipping b.dr.hub BEFORE calling extmgr.Hello.
	sharedDR.Store(true)
	if !mLive.isMember() {
		t.Fatal("expected isMember()=true once sharedDR flipped")
	}
	if mLive.roleMemberApplied.Load() {
		t.Fatal("roleMemberApplied must still be false prior to Hello so the transition is detected")
	}
	mLive.Hello(fencedRaw)
	if !mLive.roleMemberApplied.Load() {
		t.Fatal("expected roleMemberApplied to transition false -> true on live self-fence Hello")
	}
	// Now simulate hot unquarantine flipping sharedDR=false BEFORE calling extmgr.Hello.
	sharedDR.Store(false)
	mLive.Hello(helloRaw)
	if mLive.roleMemberApplied.Load() || mLive.isMember() {
		t.Fatalf("expected roleMemberApplied to transition true -> false on unquarantine Hello: applied=%t member=%t",
			mLive.roleMemberApplied.Load(), mLive.isMember())
	}
}
