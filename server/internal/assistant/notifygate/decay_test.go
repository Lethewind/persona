package notifygate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attentiondecay"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

var decayTestNow = time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

func decayTestConfig(t *testing.T, raw string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func seedDecayStats(t *testing.T, h *fakeHost, configFile string, source w.AttentionDecaySourceKey, kind w.NotificationKind) {
	t.Helper()
	recorder, err := attentiondecay.Open(configFile, attentiondecay.NewSettingsStore(h.Store()), func() time.Time { return decayTestNow })
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if err := recorder.Record(t.Context(), source, kind, w.AttentionDecayDismissed); err != nil {
			t.Fatal(err)
		}
	}
}

func ringP1(h *fakeHost) {
	cfg := w.DefaultPushGradingEffective()
	cfg.Actions.P1 = w.PushGradingActionPush
	h.SetHello(w.Hello{QuietPush: true, PushGrading: &w.PushGradingSnapshot{Effective: cfg, Base: cfg}})
}

func evaluateDecay(ctx context.Context, g *Component) (bool, string, Decision) {
	return g.EvaluatePhoneNotify(ctx, "box", "side-chat", "", w.LevelP1, "", decayTestNow)
}

func TestAttentionDecayDisabledMatchesBaselineAndWritesNothing(t *testing.T) {
	h := newFakeHost(t)
	ringP1(h)
	off := decayTestConfig(t, `{"assistant":{"attention_decay":true,"attention_decay_apply":false}}`)
	seedDecayStats(t, h, off, w.AttentionDecaySourceAssistant, w.NotificationKindNotifyUser)
	g := h.gate()
	writes := h.MemStore().Puts()

	allowOff, heldOff, decisionOff := evaluateDecay(withDecayConfigFile(t.Context(), off), g)
	allowMissing, heldMissing, decisionMissing := evaluateDecay(withDecayConfigFile(t.Context(), decayTestConfig(t, `{}`)), g)
	if !allowOff || heldOff != "" || allowOff != allowMissing || heldOff != heldMissing || !reflect.DeepEqual(decisionOff, decisionMissing) {
		t.Fatalf("off differs from missing baseline: off=(%v %q %+v) missing=(%v %q %+v)",
			allowOff, heldOff, decisionOff, allowMissing, heldMissing, decisionMissing)
	}
	offJSON, err := json.Marshal(decisionOff)
	if err != nil {
		t.Fatal(err)
	}
	missingJSON, err := json.Marshal(decisionMissing)
	if err != nil || string(offJSON) != string(missingJSON) {
		t.Fatalf("decision JSON differs: %s vs %s, %v", offJSON, missingJSON, err)
	}
	if decisionOff.Decay != nil || h.MemStore().Puts() != writes {
		t.Fatalf("disabled policy produced decay data or writes: %+v, writes %d -> %d", decisionOff.Decay, writes, h.MemStore().Puts())
	}

	// Disabled evaluation does not even read the statistics store.
	h.MemStore().FailSettings(errors.New("statistics must not be read"))
	if allow, held, decision := evaluateDecay(withDecayConfigFile(t.Context(), off), g); !allow || held != "" || !reflect.DeepEqual(decision, decisionOff) {
		t.Fatalf("disabled policy touched the store or changed baseline: %v %q %+v", allow, held, decision)
	}
}

func TestAttentionDecaySuggestKeepsDeliveryAndWritesNothing(t *testing.T) {
	h := newFakeHost(t)
	ringP1(h)
	config := decayTestConfig(t, `{"assistant":{"attention_decay":true,"attention_decay_apply":true}}`)
	seedDecayStats(t, h, config, w.AttentionDecaySourceAssistant, w.NotificationKindNotifyUser)
	g := h.gate()
	allowBaseline, heldBaseline, decisionBaseline := evaluateDecay(withDecayConfigFile(t.Context(), decayTestConfig(t, `{}`)), g)
	writes := h.MemStore().Puts()

	allow, held, decision := evaluateDecay(withDecayConfigFile(t.Context(), config), g)
	withoutDecay := decision
	withoutDecay.Decay = nil
	if !allow || held != "" || allow != allowBaseline || held != heldBaseline || !reflect.DeepEqual(withoutDecay, decisionBaseline) {
		t.Fatalf("suggest changed delivery: baseline=(%v %q %+v) got=(%v %q %+v)",
			allowBaseline, heldBaseline, decisionBaseline, allow, held, decision)
	}
	if decision.Decay == nil || decision.Decay.Action != w.AttentionDecayPolicyActionSuggest || decision.Decay.Suggestion == nil ||
		decision.Decay.Suggestion.RecommendedAction != w.AttentionDecayPolicyHeld || decision.Decay.Audit != nil {
		t.Fatalf("suggestion = %+v, want advice only", decision.Decay)
	}
	if h.MemStore().Puts() != writes {
		t.Fatalf("suggest wrote %d records", h.MemStore().Puts()-writes)
	}
}

func TestAttentionDecayApplyAuditsAndRestoresInOneCall(t *testing.T) {
	h := newFakeHost(t)
	ringP1(h)
	config := decayTestConfig(t, `{"assistant":{"attention_decay":true,"attention_decay_apply":true,"attention_decay_mode":"apply"}}`)
	seedDecayStats(t, h, config, w.AttentionDecaySourceAssistant, w.NotificationKindNotifyUser)
	g := h.gate()
	writes := h.MemStore().Puts()

	allow, held, decision := evaluateDecay(withDecayConfigFile(t.Context(), config), g)
	if allow || held != w.AttentionDecayHeldReason || decision.HeldReason != held || decision.CappedLevel != w.LevelP1 ||
		decision.Decay == nil || decision.Decay.Audit == nil || decision.Decay.Audit.OriginalLevel != w.LevelP1 {
		t.Fatalf("apply = %v %q %+v, want an audited P1 hold", allow, held, decision)
	}
	if h.MemStore().Puts() != writes+1 {
		t.Fatalf("apply audit writes = %d, want 1", h.MemStore().Puts()-writes)
	}
	auditID := decision.Decay.Audit.ID

	// Restore remains available with the policy switch off.
	disabledCtx := withDecayConfigFile(t.Context(), decayTestConfig(t, `{}`))
	restoreAt := decayTestNow.Add(time.Minute)
	restore, err := g.RestoreAttentionDecay(disabledCtx, auditID, restoreAt)
	if err != nil || restore.AuditID != auditID || restore.OriginalLevel != w.LevelP1 || !restore.RestoredAt.Equal(restoreAt) {
		t.Fatalf("RestoreAttentionDecay = %+v, %v", restore, err)
	}
	writes = h.MemStore().Puts()
	allow, held, decision = evaluateDecay(withDecayConfigFile(t.Context(), config), g)
	if !allow || held != "" || decision.Decay != nil || h.MemStore().Puts() != writes {
		t.Fatalf("restored category = %v %q %+v, writes %d -> %d; want baseline and no new audit",
			allow, held, decision, writes, h.MemStore().Puts())
	}
	if _, err := g.RestoreAttentionDecay(disabledCtx, "missing", restoreAt); err == nil {
		t.Fatal("unknown audit restored")
	}
}

func TestAttentionDecayApplyCanSilenceWithAudit(t *testing.T) {
	h := newFakeHost(t)
	ringP1(h)
	config := decayTestConfig(t, `{"assistant":{"attention_decay":true,"attention_decay_apply":"apply","attention_decay_delivery":"silent"}}`)
	seedDecayStats(t, h, config, w.AttentionDecaySourceAssistant, w.NotificationKindNotifyUser)
	allow, held, decision := evaluateDecay(withDecayConfigFile(t.Context(), config), h.gate())
	if allow || held != w.AttentionReasonSilent || decision.HeldReason != held || decision.CappedLevel != w.LevelP2 || !decision.Hush ||
		decision.Decay == nil || decision.Decay.Audit == nil || decision.Decay.Audit.Action != w.AttentionDecayPolicySilent {
		t.Fatalf("silent apply = %v %q %+v", allow, held, decision)
	}
}

func TestAttentionDecayP0IsByteForByteBaselineEvenAfterTrackCap(t *testing.T) {
	h := newFakeHost(t)
	ringP1(h)
	h.track("quiet", w.LevelP1, false, "side-chat")
	config := decayTestConfig(t, `{"assistant":{"attention_decay":true,"attention_decay_apply":"apply"}}`)
	seedDecayStats(t, h, config, w.AttentionDecaySourceAssistant, w.NotificationKindNotifyUser)
	g := h.gate()
	ctx := withDecayConfigFile(t.Context(), config)
	writes := h.MemStore().Puts()

	allow, held, decision := g.EvaluatePhoneNotify(ctx, "box", "side-chat", "", w.LevelP0, "", decayTestNow)
	if allow || held != w.PushHeldDecisionGate || decision.CappedLevel != w.LevelP1 || !decision.UnverifiedP0 || decision.Decay != nil {
		t.Fatalf("capped unverified P0 = %v %q %+v, want hard-held decision gate at P1 without decay", allow, held, decision)
	}
	allowOff, heldOff, decisionOff := g.EvaluatePhoneNotify(withDecayConfigFile(t.Context(), decayTestConfig(t, `{}`)),
		"box", "side-chat", "", w.LevelP0, "", decayTestNow)
	gotJSON, _ := json.Marshal(decision)
	wantJSON, _ := json.Marshal(decisionOff)
	if allow != allowOff || held != heldOff || string(gotJSON) != string(wantJSON) || !reflect.DeepEqual(decision, decisionOff) {
		t.Fatalf("P0 changed with policy: %s vs %s", gotJSON, wantJSON)
	}
	if h.MemStore().Puts() != writes {
		t.Fatal("P0 policy evaluation wrote state")
	}
}

func TestAttentionDecayLevelLessSubscriptionStaysExempt(t *testing.T) {
	h := newFakeHost(t)
	h.setTasks(t, []schedule.Task{{ID: "rt_lunch", Title: "Lunch", Repeat: schedule.RepeatDaily, Enabled: true, RunSessionID: "side-chat"}}, nil)
	config := decayTestConfig(t, `{"assistant":{"attention_decay":true,"attention_decay_apply":"apply"}}`)
	seedDecayStats(t, h, config, w.AttentionDecaySourceSchedule, w.NotificationKindRoutinePush)
	allow, held, decision := h.gate().EvaluatePhoneNotify(withDecayConfigFile(t.Context(), config),
		"box", "side-chat", "", "", "", decayTestNow)
	if !allow || held != "" || decision.Decay != nil || decision.GateClass != w.PushGateSubscribed {
		t.Fatalf("level-less subscription = %v %q %+v, want unchanged", allow, held, decision)
	}
}

func TestAttentionDecayAuditFailureLeavesBaselineDelivery(t *testing.T) {
	h := newFakeHost(t)
	ringP1(h)
	config := decayTestConfig(t, `{"assistant":{"attention_decay":true,"attention_decay_apply":"apply"}}`)
	seedDecayStats(t, h, config, w.AttentionDecaySourceAssistant, w.NotificationKindNotifyUser)
	h.MemStore().FailPuts(errors.New("audit store unavailable"))
	allow, held, decision := evaluateDecay(withDecayConfigFile(t.Context(), config), h.gate())
	if !allow || held != "" || decision.Decay != nil {
		t.Fatalf("audit failure changed delivery: %v %q %+v", allow, held, decision)
	}
	if logs := strings.Join(h.Logs(), "\n"); !strings.Contains(logs, "evaluate attention decay policy") {
		t.Fatalf("audit failure was not logged: %q", logs)
	}
}

type retryDecayStore struct {
	platform.Store
	snapshots  []json.RawMessage
	commitErr  error
	editResult []json.RawMessage
}

func (s *retryDecayStore) UpdateSetting(_ context.Context, _ string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	var last json.RawMessage
	for _, snap := range s.snapshots {
		next, err := edit(snap)
		if err != nil {
			return nil, err
		}
		s.editResult = append(s.editResult, next)
		last = next
	}
	if s.commitErr != nil {
		return nil, s.commitErr
	}
	return last, nil
}

func TestDecayEventStoreDeleteBeforeRetryAndCommitError(t *testing.T) {
	cutoff := decayTestNow
	expired1 := w.AttentionDecayEvent{SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser, Outcome: w.AttentionDecayDismissed, At: cutoff.Add(-2 * time.Hour)}
	expired2 := w.AttentionDecayEvent{SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser, Outcome: w.AttentionDecayDismissed, At: cutoff.Add(-time.Hour)}
	fresh := w.AttentionDecayEvent{SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser, Outcome: w.AttentionDecayActed, At: cutoff.Add(time.Minute)}

	rawTwoExpired, err := json.Marshal([]w.AttentionDecayEvent{expired1, expired2, fresh})
	if err != nil {
		t.Fatal(err)
	}
	rawNoneExpired, err := json.Marshal([]w.AttentionDecayEvent{fresh})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("retry sees same two expired events without double counting", func(t *testing.T) {
		st := &retryDecayStore{snapshots: []json.RawMessage{rawTwoExpired, rawTwoExpired}}
		got, err := attentiondecay.NewSettingsStore(st).DeleteBefore(t.Context(), cutoff)
		if err != nil {
			t.Fatalf("DeleteBefore err = %v", err)
		}
		if got != 2 {
			t.Fatalf("DeleteBefore removed = %d across retry, want 2", got)
		}
	})

	t.Run("retry after concurrent prune reports zero and skips write", func(t *testing.T) {
		st := &retryDecayStore{snapshots: []json.RawMessage{rawTwoExpired, rawNoneExpired}}
		got, err := attentiondecay.NewSettingsStore(st).DeleteBefore(t.Context(), cutoff)
		if err != nil {
			t.Fatalf("DeleteBefore err = %v", err)
		}
		if got != 0 {
			t.Fatalf("DeleteBefore removed = %d after concurrent prune, want 0", got)
		}
		if len(st.editResult) != 2 || st.editResult[1] != nil {
			t.Fatalf("second attempt returned %s, want nil no-op", string(st.editResult[1]))
		}
	})

	t.Run("commit failure returns zero removed with error", func(t *testing.T) {
		commitErr := errors.New("tx commit failed")
		st := &retryDecayStore{snapshots: []json.RawMessage{rawTwoExpired}, commitErr: commitErr}
		got, err := attentiondecay.NewSettingsStore(st).DeleteBefore(t.Context(), cutoff)
		if !errors.Is(err, commitErr) {
			t.Fatalf("DeleteBefore err = %v, want %v", err, commitErr)
		}
		if got != 0 {
			t.Fatalf("DeleteBefore removed = %d on commit error, want 0", got)
		}
	})
}
