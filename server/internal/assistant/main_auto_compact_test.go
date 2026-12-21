//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newMainAutoCompactTestFixture(t *testing.T, mainID string) (*Service, *fakeHub, *time.Time, func(time.Duration)) {
	t.Helper()
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	s.mainAutoCompact.SetNow(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	setSettings(t, s, func(v *Settings) {
		v.MachineID = "server"
		v.Main = mainID
		v.MainMachineID = "server"
	})
	return s, f, &now, advance
}

func wireCompactAndSendRecorder(f *fakeHub, onCompact func() error) (events func() []string, sends *atomic.Int32, compacts *atomic.Int32) {
	var mu sync.Mutex
	var order []string
	var sentItems []proto.Item
	var sendCount, compactCount atomic.Int32
	f.answerNode(DeviceAssistantCompact, func(_ string, _ json.RawMessage) (any, error) {
		compactCount.Add(1)
		mu.Lock()
		order = append(order, "compact")
		mu.Unlock()
		if onCompact != nil {
			if err := onCompact(); err != nil {
				return nil, err
			}
		}
		return map[string]any{"ok": true}, nil
	})
	f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		order = append(order, "send")
		sentItems = append(sentItems, proto.Item{Seq: len(sentItems) + 1, Role: "user", Kind: proto.KindText, Text: p.Text})
		mu.Unlock()
		sendCount.Add(1)
		return map[string]any{"ok": true}, nil
	})
	f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		mu.Lock()
		cp := append([]proto.Item(nil), sentItems...)
		mu.Unlock()
		return map[string]any{"items": cp}, nil
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), order...)
	}, &sendCount, &compactCount
}

type compactHookHub struct {
	Hub           Hub
	mu            sync.Mutex
	beforeCompact func()
}

func (h *compactHookHub) setBeforeCompact(fn func()) {
	h.mu.Lock()
	h.beforeCompact = fn
	h.mu.Unlock()
}

func (h *compactHookHub) deviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == DeviceAssistantCompact {
		h.mu.Lock()
		fn := h.beforeCompact
		h.mu.Unlock()
		if fn != nil {
			fn()
		}
	}
	return h.Hub.DeviceCall(ctx, p)
}

func TestMainAutoCompactTriggersOnIdleTurnEndForAgyAndHonorsSettings(t *testing.T) {
	ctx := context.Background()
	mainID := "agy-11111111-2222-3333-4444-555555555555"
	s, f, _, advance := newMainAutoCompactTestFixture(t, mainID)

	var compactCalls []map[string]any
	var callsMu sync.Mutex
	f.answerNode(DeviceAssistantCompact, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		callsMu.Lock()
		compactCalls = append(compactCalls, p)
		callsMu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	countCompacts := func() int {
		callsMu.Lock()
		defer callsMu.Unlock()
		return len(compactCalls)
	}

	// Below default 300k threshold (75% of 400k): no compaction.
	f.setSessions("server", proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusDone, Rev: 20, ContextTokens: 250_000, ContextWindow: 1_048_576,
	})
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if countCompacts() != 0 {
		t.Fatalf("compacted below threshold: %d", countCompacts())
	}

	// Side chat above threshold: never auto-compacted.
	sideID := "agy-99999999-2222-3333-4444-555555555555"
	f.setSessions("server",
		proto.Session{SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy", Status: proto.StatusDone, Rev: 20, ContextTokens: 250_000, ContextWindow: 1_048_576},
		proto.Session{SessionID: sideID, Assistant: true, Agent: "agy", Launcher: "agy", Status: proto.StatusDone, Rev: 40, ContextTokens: 350_000, ContextWindow: 1_048_576},
	)
	s.mainAutoCompactTurnSettled(ctx, "server", sideID)
	if countCompacts() != 0 {
		t.Fatalf("side conversation was compacted: %d", countCompacts())
	}

	// Explicit opt-out via assistant.idle_auto_compact = false skips compaction even over threshold.
	f.setSessions("server", proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusDone, Rev: 25, ContextTokens: 320_000, ContextWindow: 1_048_576,
	})
	setSettings(t, s, func(v *Settings) { v.IdleAutoCompact = ptr(false) })
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if countCompacts() != 0 {
		t.Fatalf("compacted while idle_auto_compact=false: %d", countCompacts())
	}

	// Re-enable and cross 300k threshold through the real TurnEnded -> afterSettle path.
	setSettings(t, s, func(v *Settings) { v.IdleAutoCompact = nil })
	s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: mainID})
	waitFor(t, "main agy session auto-compacted", func() bool { return countCompacts() == 1 })
	callsMu.Lock()
	gotParams := compactCalls[0]
	callsMu.Unlock()
	if gotParams["session_id"] != mainID {
		t.Fatalf("compact session_id = %v, want %s", gotParams["session_id"], mainID)
	}
	if _, hasOnlyRunning := gotParams["only_running"]; hasOnlyRunning {
		t.Fatalf("runtime-compatible auto-compact must not pass only_running: %v", gotParams)
	}

	// Complete the compaction and advance past cooldown.
	started := s.mainAutoCompact.Now()
	s.SessionsChanged(ctx, DeviceSessions{
		MachineID: "server",
		Sessions: []proto.Session{{
			SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
			Status: proto.StatusDone, Rev: 26, ContextTokens: 0, ContextWindow: 1_048_576,
			Compaction: &proto.Compaction{State: proto.CompactionDone, StartedAt: started},
		}},
	})
	advance(maincompact.DefaultCooldown + time.Minute)

	// With main_compact_window = 0 (follow 1M model window -> 786,432 threshold), 350k does not trigger; 800k does.
	setSettings(t, s, func(v *Settings) { v.MainCompactWindow = ptr(0) })
	f.setSessions("server", proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusDone, Rev: 30, ContextTokens: 350_000, ContextWindow: 1_048_576,
	})
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if countCompacts() != 1 {
		t.Fatalf("compacted at 350k with main_compact_window=0 on 1M model: %d", countCompacts())
	}
	f.setSessions("server", proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusDone, Rev: 35, ContextTokens: 800_000, ContextWindow: 1_048_576,
	})
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if countCompacts() != 2 {
		t.Fatalf("did not compact at 800k on 1M model: %d", countCompacts())
	}
}

func TestMainAutoCompactDelayedExportAfterTurnEnd(t *testing.T) {
	ctx := context.Background()
	mainID := "agy-66666666-2222-3333-4444-555555555555"
	s, f, _, _ := newMainAutoCompactTestFixture(t, mainID)
	var compacts atomic.Int32
	f.answerNode(DeviceAssistantCompact, func(string, json.RawMessage) (any, error) {
		compacts.Add(1)
		return map[string]any{"ok": true}, nil
	})

	stale := proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusDone, Rev: 40, ContextTokens: 260_000, ContextWindow: 1_048_576,
	}
	f.setSessions("server", stale)
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if compacts.Load() != 0 {
		t.Fatalf("compacted before delayed usage arrived: %d", compacts.Load())
	}

	flushed := stale
	flushed.Rev = 44
	flushed.ContextTokens = 325_000
	f.setSessions("server", flushed)
	s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{flushed}})
	waitFor(t, "delayed export triggered auto-compaction", func() bool { return compacts.Load() == 1 })
}

func TestMainAutoCompactBusyAndActiveGuards(t *testing.T) {
	ctx := context.Background()
	mainID := "agy-77777777-2222-3333-4444-555555555555"
	base := proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusDone, Rev: 40, ContextTokens: 360_000, ContextWindow: 1_048_576,
	}
	undelivered := []proto.UndeliveredMessage{{ID: "u1", Text: "pending"}}

	for _, tc := range []struct {
		name   string
		mutate func(*Service, *proto.Session)
	}{
		{"working", func(_ *Service, s *proto.Session) { s.Status = proto.StatusWorking }},
		{"blocked", func(_ *Service, s *proto.Session) { s.Status = proto.StatusBlocked }},
		{"offline", func(_ *Service, s *proto.Session) { s.Status = proto.StatusOffline }},
		{"starting", func(_ *Service, s *proto.Session) { s.Starting = true }},
		{"background working", func(_ *Service, s *proto.Session) { s.BackgroundWorking = true }},
		{"background waiting", func(_ *Service, s *proto.Session) { s.BackgroundWaiting = true }},
		{"background task", func(_ *Service, s *proto.Session) { s.Background = []proto.BackgroundTask{{Kind: "shell"}} }},
		{"queued on node", func(_ *Service, s *proto.Session) { s.Queued = []string{"next"} }},
		{"undelivered owner message", func(_ *Service, s *proto.Session) { s.Undelivered = &undelivered }},
		{"already compacting", func(_ *Service, s *proto.Session) {
			s.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: time.Now().UTC()}
		}},
		{"needs you state", func(_ *Service, s *proto.Session) { s.State = proto.StateNeedsYou }},
		{"pending interaction count", func(_ *Service, s *proto.Session) { s.PendingInteractions = 1 }},
		{"usage limit error", func(_ *Service, s *proto.Session) { s.TurnErrorKind = proto.TurnErrorUsageLimit }},
		{"terminal pane session", func(_ *Service, s *proto.Session) { s.PaneID = "pane-1" }},
		{"queued hub relay", func(svc *Service, _ *proto.Session) {
			svc.queueRelay(mainID, relayMsg{From: "conv2", Tool: "conversation_send", Text: "waiting", At: time.Now().UTC()})
		}},
		{"recent user input after turn end", func(svc *Service, _ *proto.Session) {
			svc.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
			svc.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: mainID})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _, _ := newMainAutoCompactTestFixture(t, mainID)
			var compacts atomic.Int32
			f.answerNode(DeviceAssistantCompact, func(string, json.RawMessage) (any, error) {
				compacts.Add(1)
				return map[string]any{"ok": true}, nil
			})
			row := base
			tc.mutate(s, &row)
			f.setSessions("server", row)
			s.mainAutoCompactTurnSettled(ctx, "server", mainID)
			if compacts.Load() != 0 {
				t.Fatalf("case %q triggered compaction %d times, want 0", tc.name, compacts.Load())
			}
		})
	}
}

func TestMainAutoCompactThresholdDecoupledFromIdleTokens(t *testing.T) {
	ctx := context.Background()
	mainID := "claude-decouple-1111-2222-3333-444455555555"
	s, f, _, advance := newMainAutoCompactTestFixture(t, mainID)

	var compacts atomic.Int32
	f.answerNode(DeviceAssistantCompact, func(string, json.RawMessage) (any, error) {
		compacts.Add(1)
		return map[string]any{"ok": true}, nil
	})

	setSettings(t, s, func(v *Settings) { v.IdleAutoCompactTokens = ptr(200_000) })
	if got := s.idleAutoCompactTokens(ctx); got != 200_000 {
		t.Fatalf("idleAutoCompactTokens = %d, want 200000", got)
	}
	if policy := s.idleCompactionPolicy(ctx); policy.ContextTokens != 200_000 || policy.ReleaseTokens != 200_000 {
		t.Fatalf("idleCompactionPolicy = %+v, want ContextTokens=200000 ReleaseTokens=200000", policy)
	}
	if agyPolicy := s.agyIdleCompactionPolicy(ctx, s.settings(ctx)); agyPolicy.AssistantContextTokens != 200_000 {
		t.Fatalf("agyIdleCompactionPolicy = %+v, want AssistantContextTokens=200000", agyPolicy)
	}

	f.setSessions("server", proto.Session{
		SessionID: mainID, Assistant: true, Agent: "claude", Launcher: "claude",
		Status: proto.StatusDone, Rev: 10, ContextTokens: 250_000, ContextWindow: 1_048_576,
	})
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if compacts.Load() != 0 {
		t.Fatalf("post-turn check compacted at 250k using idle_auto_compact_tokens=200k instead of 75%% default (300k): %d", compacts.Load())
	}

	f.setSessions("server", proto.Session{
		SessionID: mainID, Assistant: true, Agent: "claude", Launcher: "claude",
		Status: proto.StatusDone, Rev: 20, ContextTokens: 310_000, ContextWindow: 1_048_576,
	})
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if compacts.Load() != 1 {
		t.Fatalf("post-turn check did not compact at 310k (75%% default 300k): %d", compacts.Load())
	}

	started := s.mainAutoCompact.Now()
	s.SessionsChanged(ctx, DeviceSessions{
		MachineID: "server",
		Sessions: []proto.Session{{
			SessionID: mainID, Assistant: true, Agent: "claude", Launcher: "claude",
			Status: proto.StatusDone, Rev: 21, ContextTokens: 0, ContextWindow: 1_048_576,
			Compaction: &proto.Compaction{State: proto.CompactionDone, StartedAt: started},
		}},
	})
	advance(maincompact.DefaultCooldown + time.Minute)

	setSettings(t, s, func(v *Settings) { v.MainAutoCompactTokens = ptr(240_000) })
	if policy := s.idleCompactionPolicy(ctx); policy.ContextTokens != 200_000 || policy.ReleaseTokens != 200_000 {
		t.Fatalf("idleCompactionPolicy changed when main_auto_compact_tokens was set: %+v", policy)
	}
	if agyPolicy := s.agyIdleCompactionPolicy(ctx, s.settings(ctx)); agyPolicy.AssistantContextTokens != 200_000 {
		t.Fatalf("agyIdleCompactionPolicy changed when main_auto_compact_tokens was set: %+v", agyPolicy)
	}

	f.setSessions("server", proto.Session{
		SessionID: mainID, Assistant: true, Agent: "claude", Launcher: "claude",
		Status: proto.StatusDone, Rev: 30, ContextTokens: 230_000, ContextWindow: 1_048_576,
	})
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if compacts.Load() != 1 {
		t.Fatalf("post-turn check compacted at 230k below explicit 240k threshold: %d", compacts.Load())
	}

	f.setSessions("server", proto.Session{
		SessionID: mainID, Assistant: true, Agent: "claude", Launcher: "claude",
		Status: proto.StatusDone, Rev: 35, ContextTokens: 245_000, ContextWindow: 1_048_576,
	})
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if compacts.Load() != 2 {
		t.Fatalf("post-turn check did not compact at 245k above explicit 240k threshold: %d", compacts.Load())
	}
}

func TestMainAutoCompactTokensSettingToolAndAPI(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	tool := settingsToolAs(ctx, s, "c1")
	approve := func(wantCard string) {
		testGo(t, func() {
			q, ok := awaitCard(s)
			if !ok {
				return
			}
			if wantCard != "" && cardChange(q.Summary) != wantCard {
				t.Errorf("approval card: %q want %q", q.Summary, wantCard)
			}
			allowed := true
			answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
				t.Errorf("approve: %v", err)
			}
		})
	}

	if settingTitles["assistant.main_auto_compact_tokens"] != "title_main_auto_compact_tokens" {
		t.Fatal("missing approval-card title for assistant.main_auto_compact_tokens")
	}
	if isSensitiveSettingKey("assistant.main_auto_compact_tokens") {
		t.Fatal("assistant.main_auto_compact_tokens must not be classified as sensitive")
	}

	if got, isErr := tool(`{"action":"get","key":"assistant.main_auto_compact_tokens"}`); isErr || got != "0" {
		t.Fatalf("default get: %q error=%v", got, isErr)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != http.StatusOK || view["main_auto_compact_tokens"] != float64(0) {
		t.Fatalf("default API view: code=%d err=%v val=%v", rec.Code, err, view["main_auto_compact_tokens"])
	}

	for _, bad := range []string{"-1", "1", "9999", "10000001", `"250000"`, "2.5", "null"} {
		if out, isErr := tool(fmt.Sprintf(`{"action":"set","key":"assistant.main_auto_compact_tokens","value":%s}`, bad)); !isErr {
			t.Fatalf("invalid value %s accepted: %q", bad, out)
		}
	}
	if len(s.pendingQuestions()) != 0 {
		t.Fatal("invalid values created approval cards")
	}

	if out, isErr := tool(`{"action":"set","key":"assistant.main_auto_compact_tokens","value":0}`); isErr || len(s.pendingQuestions()) != 0 {
		t.Fatalf("setting 0 while already default should be a no-op: %q error=%v", out, isErr)
	}

	change, err := s.setMainAutoCompactTokens(ctx, json.RawMessage(`250000`))
	if err != nil || change.apply == nil {
		t.Fatalf("prepare set 250000: %+v %v", change, err)
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		want := i18n.T(l, "assistant-settings_tool.change_main_auto_compact_tokens", i18n.Args{
			"before": i18n.T(l, "assistant-settings_tool.main_auto_compact_tokens_default"),
			"after":  i18n.T(l, "assistant-settings_tool.main_auto_compact_tokens_value", i18n.Args{"tokens": i18n.TokenCount(250_000)}),
		})
		if got := change.card(l); got != want || strings.Contains(got, "{") || !strings.Contains(got, "250K") {
			t.Fatalf("%s card = %q, want %q", l, got, want)
		}
	}

	approve(change.card(i18n.Default))
	if out, isErr := tool(`{"action":"set","key":"assistant.main_auto_compact_tokens","value":250000}`); isErr {
		t.Fatalf("approved set 250000 failed: %q", out)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.main_auto_compact_tokens"}`); got != "250000" {
		t.Fatalf("after set 250000: get=%q", got)
	}
	if got := s.idleAutoCompactTokens(ctx); got != assistantwire.DefaultAssistantIdleAutoCompactTokens {
		t.Fatalf("idle_auto_compact_tokens mutated to %d", got)
	}
	if policy := s.idleCompactionPolicy(ctx); policy.ReleaseTokens != 0 {
		t.Fatalf("setting main_auto_compact_tokens must not set ReleaseTokens: %+v", policy)
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.main_auto_compact_tokens","value":250000}`); isErr || len(s.pendingQuestions()) != 0 {
		t.Fatalf("setting same value should be a no-op: %q error=%v", out, isErr)
	}

	wantResetCard := i18n.T(i18n.Default, "assistant-settings_tool.change_main_auto_compact_tokens", i18n.Args{
		"before": i18n.T(i18n.Default, "assistant-settings_tool.main_auto_compact_tokens_value", i18n.Args{"tokens": i18n.TokenCount(250_000)}),
		"after":  i18n.T(i18n.Default, "assistant-settings_tool.main_auto_compact_tokens_default"),
	})
	approve(wantResetCard)
	if out, isErr := tool(`{"action":"set","key":"assistant.main_auto_compact_tokens","value":0}`); isErr {
		t.Fatalf("approved reset to 0 failed: %q", out)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.main_auto_compact_tokens"}`); got != "0" || s.settings(ctx).MainAutoCompactTokens != nil {
		t.Fatalf("after reset to 0: get=%q saved=%v", got, s.settings(ctx).MainAutoCompactTokens)
	}

	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRecorder()
		s.ServeHTTP(r, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		return r
	}
	for _, body := range []string{
		`{"main_auto_compact_tokens":-1}`,
		`{"main_auto_compact_tokens":9999}`,
		`{"main_auto_compact_tokens":10000001}`,
		`{"main_auto_compact_tokens":"250000"}`,
		`{"main_auto_compact_tokens":2.5}`,
	} {
		if r := put(body); r.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: %d %s", body, r.Code, r.Body.String())
		}
	}
	if r := put(`{"main_auto_compact_tokens":220000}`); r.Code != http.StatusOK || s.mainAutoCompactTokens(ctx) != 220_000 {
		t.Fatalf("valid PUT 220000: code=%d got=%d body=%s", r.Code, s.mainAutoCompactTokens(ctx), r.Body.String())
	}
	if r := put(`{"notes":"unrelated setting"}`); r.Code != http.StatusOK || s.mainAutoCompactTokens(ctx) != 220_000 {
		t.Fatalf("partial PUT reset main_auto_compact_tokens: code=%d got=%d", r.Code, s.mainAutoCompactTokens(ctx))
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	view = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view["main_auto_compact_tokens"] != float64(220_000) {
		t.Fatalf("API view after PUT: err=%v val=%v", err, view["main_auto_compact_tokens"])
	}
	if r := put(`{"main_auto_compact_tokens":0}`); r.Code != http.StatusOK || s.mainAutoCompactTokens(ctx) != 0 || s.settings(ctx).MainAutoCompactTokens != nil {
		t.Fatalf("PUT 0 did not restore default: code=%d got=%d saved=%v", r.Code, s.mainAutoCompactTokens(ctx), s.settings(ctx).MainAutoCompactTokens)
	}
}

func TestMainAutoCompactRPCPreservesAutomaticOrigin(t *testing.T) {
	ctx := context.Background()
	id := "claude-automatic-origin"
	s, f, _, _ := newMainAutoCompactTestFixture(t, id)
	var called bool
	f.answerNode(DeviceAssistantCompact, func(_ string, raw json.RawMessage) (any, error) {
		var args map[string]any
		if err := json.Unmarshal(raw, &args); err != nil {
			t.Fatal(err)
		}
		if args["compact_origin"] != "auto" {
			t.Errorf("origin = %v, want auto", args["compact_origin"])
		}
		called = true
		return map[string]any{"ok": true}, nil
	})
	f.setSessions("server", proto.Session{SessionID: id, Assistant: true, Agent: "claude", Status: proto.StatusDone, Rev: 10, ContextTokens: 350000, ContextWindow: 1000000})
	s.noteMainAutoCompactTurnEnded(ctx, "server", id)
	s.mainAutoCompactTurnSettled(ctx, "server", id)
	if !called {
		t.Fatal("automatic compaction not called")
	}
}

func TestMainAutoCompactTurnEndDefaultOffPreservesExistingBehavior(t *testing.T) {
	ctx := context.Background()
	mainID := "agy-turnend-disabled-1111"
	s, f, _, _ := newMainAutoCompactTestFixture(t, mainID)
	f.hello.DoneDelayMS = 60_000
	s.mainAutoCompact.SetTurnEndDelay(5 * time.Second)
	s.mainAutoCompact.SetRelayWait(50 * time.Millisecond)

	var delayMu sync.Mutex
	var scheduledDelays []time.Duration
	s.mainAutoCompact.SetAfterFunc(func(d time.Duration, _ func()) *time.Timer {
		delayMu.Lock()
		scheduledDelays = append(scheduledDelays, d)
		delayMu.Unlock()
		return nil
	})
	_, sends, compacts := wireCompactAndSendRecorder(f, nil)

	row := proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusDone, Rev: 10, ContextTokens: 350_000, ContextWindow: 1_048_576,
	}
	f.setSessions("server", row)

	// Default off uses the full 60s DoneDelayMS rather than turnEndDelay.
	s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: mainID})
	delayMu.Lock()
	gotDelays := append([]time.Duration(nil), scheduledDelays...)
	delayMu.Unlock()
	if len(gotDelays) != 1 || gotDelays[0] != 60*time.Second || compacts.Load() != 0 {
		t.Fatalf("default-off settle delays=%v compacts=%d, want [1m0s] and 0", gotDelays, compacts.Load())
	}

	// Default off: queued supervision blocks post-turn compaction and drains directly without compacting.
	s.queueRelay(mainID, relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, Text: "pending supervise", At: time.Now().UTC()})
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if compacts.Load() != 0 {
		t.Fatalf("default-off compacted while supervision relay was queued: %d", compacts.Load())
	}
	s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{row}})
	waitFor(t, "queued supervision drained without compaction when switch off", func() bool { return sends.Load() == 1 })
	if compacts.Load() != 0 {
		t.Fatalf("default-off compacted ahead of queued supervision relay: %d", compacts.Load())
	}

	// Direct supervision relay also sends directly when switch is off.
	direct := relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, Text: "direct supervise", At: time.Now().UTC()}
	if err := s.tryDirectRelay(ctx, "server", mainID, &direct); err != nil {
		t.Fatalf("default-off tryDirectRelay failed: %v", err)
	}
	if compacts.Load() != 0 || sends.Load() != 2 {
		t.Fatalf("default-off direct relay: compacts=%d sends=%d, want 0 and 2", compacts.Load(), sends.Load())
	}
}

func TestMainAutoCompactTurnEndShortSettleAndLowThreshold(t *testing.T) {
	ctx := context.Background()
	mainID := "agy-turnend-short-2222"
	s, f, _, _ := newMainAutoCompactTestFixture(t, mainID)
	f.hello.DoneDelayMS = 60_000

	var delayMu sync.Mutex
	var capturedDelay time.Duration
	var capturedFn func()
	s.mainAutoCompact.SetAfterFunc(func(d time.Duration, fn func()) *time.Timer {
		delayMu.Lock()
		capturedDelay, capturedFn = d, fn
		delayMu.Unlock()
		return nil
	})
	_, _, compacts := wireCompactAndSendRecorder(f, nil)

	f.setSessions("server", proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusDone, Rev: 12, ContextTokens: 65_000, ContextWindow: 1_048_576,
	})

	// Low threshold (60K) with opt-in turn-end ON while idle_auto_compact=false must not compact.
	setSettings(t, s, func(v *Settings) {
		v.MainAutoCompactTokens = ptr(60_000)
		v.MainAutoCompactTurnEnd = ptr(true)
		v.IdleAutoCompact = ptr(false)
	})
	s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: mainID})
	delayMu.Lock()
	d, fn := capturedDelay, capturedFn
	delayMu.Unlock()
	if d != maincompact.DefaultTurnEndDelay || fn == nil {
		t.Fatalf("turn-end settle delay = %v (fn=%v), want %v", d, fn != nil, maincompact.DefaultTurnEndDelay)
	}
	fn()
	if compacts.Load() != 0 {
		t.Fatalf("compacted while idle_auto_compact=false: %d", compacts.Load())
	}

	// Re-enabling idle_auto_compact triggers promptly through real time.AfterFunc via turnEndDelay.
	s.mainAutoCompact.SetAfterFunc(nil)
	s.mainAutoCompact.SetTurnEndDelay(time.Millisecond)
	setSettings(t, s, func(v *Settings) { v.IdleAutoCompact = nil })
	s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: mainID})
	waitFor(t, "opt-in turn-end compaction triggered at low threshold", func() bool { return compacts.Load() == 1 })
}

func TestMainAutoCompactTurnEndPreemptsQueuedSupervisionAndDrainsAfterDone(t *testing.T) {
	ctx := context.Background()
	mainID := "agy-turnend-queue-3333"
	s, f, _, advance := newMainAutoCompactTestFixture(t, mainID)
	s.mainAutoCompact.SetRelayWait(5 * time.Second)
	setSettings(t, s, func(v *Settings) {
		v.MainAutoCompactTokens = ptr(60_000)
		v.MainAutoCompactTurnEnd = ptr(true)
	})
	events, _, _ := wireCompactAndSendRecorder(f, nil)

	// Fast (<5s inputQuiet) prior supervision turn whose SessionsChanged(StatusDone) arrives before TurnEnded.
	s.noteMainAutoCompactInput("server", mainID)
	workingRow := proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusWorking, Rev: 19, ContextTokens: 65_000, ContextWindow: 1_048_576,
	}
	f.setSessions("server", workingRow)
	s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{workingRow}})

	advance(2 * time.Second)
	overRow := workingRow
	overRow.Status, overRow.Rev, overRow.ContextTokens = proto.StatusDone, 20, 70_000
	f.setSessions("server", overRow)
	s.queueRelay(mainID, relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, Text: "supervise after compact", At: time.Now().UTC()})

	s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{overRow}})
	waitFor(t, "pre-relay compaction started", func() bool {
		got := events()
		return len(got) == 1 && got[0] == "compact"
	})
	waitFor(t, "drain goroutine finished deferring", func() bool { return drainFinished(s, mainID) })
	if s.queuedFor(mainID) != 1 {
		t.Fatalf("queued relays during compaction = %d, want 1", s.queuedFor(mainID))
	}
	s.relays.mu.Lock()
	_, isStuck := s.relays.stuck[mainID]
	_, hasFailed := s.relays.failedAt[mainID]
	s.relays.mu.Unlock()
	if isStuck || hasFailed {
		t.Fatalf("compaction-deferred relay must not record stuck=%v or failedAt=%v", isStuck, hasFailed)
	}

	// Running compaction neither sends nor re-compacts.
	started := s.mainAutoCompact.Now()
	runningRow := overRow
	runningRow.Rev = 21
	runningRow.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: started}
	f.setSessions("server", runningRow)
	s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{runningRow}})
	waitFor(t, "running compaction drain settled", func() bool { return drainFinished(s, mainID) })
	if got := events(); len(got) != 1 || got[0] != "compact" {
		t.Fatalf("unexpected RPCs while compaction running: %v", got)
	}

	// Compaction finishes: SessionsChanged clears inFlight BEFORE drainRelays, so supervision drains immediately.
	doneRow := overRow
	doneRow.Rev, doneRow.ContextTokens = 22, 20_000
	doneRow.Compaction = &proto.Compaction{State: proto.CompactionDone, StartedAt: started}
	f.setSessions("server", doneRow)
	s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{doneRow}})
	waitFor(t, "supervision drained immediately after CompactionDone", func() bool {
		got := events()
		return len(got) == 2 && got[0] == "compact" && got[1] == "send"
	})
	waitFor(t, "queue empty after supervision delivered", func() bool { return s.queuedFor(mainID) == 0 })
}

func TestMainAutoCompactTurnEndPreemptsDirectSupervisionAndSparesNonPreemptible(t *testing.T) {
	ctx := context.Background()
	mainID := "agy-turnend-direct-4444"
	s, f, _, advance := newMainAutoCompactTestFixture(t, mainID)
	setSettings(t, s, func(v *Settings) {
		v.MainAutoCompactTokens = ptr(60_000)
		v.MainAutoCompactTurnEnd = ptr(true)
	})
	_, sends, compacts := wireCompactAndSendRecorder(f, nil)

	overRow := proto.Session{
		SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
		Status: proto.StatusDone, Rev: 30, ContextTokens: 75_000, ContextWindow: 1_048_576,
	}
	f.setSessions("server", overRow)

	// Owner input within inputQuiet is never interrupted by turn-end compaction.
	s.noteMainAutoCompactTurnEnded(ctx, "server", mainID)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: mainID})
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if compacts.Load() != 0 {
		t.Fatalf("recent owner input interrupted by turn-end compaction: %d", compacts.Load())
	}
	advance(maincompact.DefaultInputQuiet + time.Second)

	nonPreemptible := []struct {
		name    string
		msg     relayMsg
		wantErr error
	}{
		{"ask_answer", relayMsg{From: "card1", FromTitle: "Owner", Tool: askAnswerTool, Text: "yes", At: time.Now().UTC()}, nil},
		{"owner_flag", relayMsg{From: "card2", FromTitle: "Owner", Tool: noticeTool, Owner: true, Text: "owner action", At: time.Now().UTC()}, nil},
		{"interject", relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, Interject: true, Text: "decision reply", At: time.Now().UTC()}, nil},
		{"continuation", relayMsg{From: "approval", FromTitle: "Approval", Tool: noticeTool, Continuation: true, Text: "continue", At: time.Now().UTC()}, nil},
		{"standalone_permission", relayMsg{From: "perm", FromTitle: "Perm", Tool: "agent_permission", Card: "ix-1", Text: "approve?", At: time.Now().UTC()}, errStandalonePermissionStale},
		{"already_tried", relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, TriedAt: time.Now().UTC(), Text: "retried", At: time.Now().UTC()}, nil},
		{"in_doubt", relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, DoubtedAt: time.Now().UTC(), Text: "doubted", At: time.Now().UTC()}, nil},
		{"direct_conversation_send", relayMsg{From: "conv-other", FromTitle: "Other", Tool: "conversation_send", Text: "hello", At: time.Now().UTC()}, nil},
		{"direct_conversation_new", relayMsg{From: "conv-other", FromTitle: "Other", Tool: "conversation_new", Text: "spawned", At: time.Now().UTC()}, nil},
	}
	var wantSends int32
	for _, tc := range nonPreemptible {
		msg := tc.msg
		err := s.tryDirectRelay(ctx, "server", mainID, &msg)
		if tc.wantErr != nil {
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("non-preemptible case %q err = %v, want %v", tc.name, err, tc.wantErr)
			}
		} else {
			if err != nil {
				t.Fatalf("non-preemptible case %q failed: %v", tc.name, err)
			}
			wantSends++
		}
		if compacts.Load() != 0 || sends.Load() != wantSends {
			t.Fatalf("non-preemptible case %q: compacts=%d sends=%d want 0 and %d", tc.name, compacts.Load(), sends.Load(), wantSends)
		}
	}
	advance(maincompact.DefaultInputQuiet + time.Second)

	// Direct supervision and routine notice wakes are preempted with CodeConversationCompacting.
	sup := relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, Text: "direct supervise wake", At: time.Now().UTC()}
	var re *rpc.Error
	if err := s.tryDirectRelay(ctx, "server", mainID, &sup); !errors.As(err, &re) || re.Code != assistantwire.CodeConversationCompacting {
		t.Fatalf("direct supervision err = %v, want rpc.Error{%s}", err, assistantwire.CodeConversationCompacting)
	}
	if compacts.Load() != 1 || sends.Load() != wantSends {
		t.Fatalf("after direct supervision preemption: compacts=%d sends=%d", compacts.Load(), sends.Load())
	}

	finishCompact := func(rev int64, nextRev int64, nextTokens int32) {
		doneRow := overRow
		doneRow.Rev, doneRow.ContextTokens = rev, 18_000
		doneRow.Compaction = &proto.Compaction{State: proto.CompactionDone, StartedAt: s.mainAutoCompact.Now()}
		f.setSessions("server", doneRow)
		s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{doneRow}})
		advance(maincompact.DefaultCooldown + time.Minute)
		next := overRow
		next.Rev, next.ContextTokens = nextRev, nextTokens
		f.setSessions("server", next)
	}

	finishCompact(31, 35, 80_000)
	notice := relayMsg{From: "todo-1", FromTitle: "Task", Tool: noticeTool, State: "done", Text: "routine notice", At: time.Now().UTC()}
	if err := s.tryDirectRelay(ctx, "server", mainID, &notice); !errors.As(err, &re) || re.Code != assistantwire.CodeConversationCompacting || compacts.Load() != 2 {
		t.Fatalf("direct routine notice err=%v compacts=%d", err, compacts.Load())
	}

	// Post-turn settled skips when a non-preemptible relay is queued, and proceeds when only preemptible relays wait.
	finishCompact(36, 40, 82_000)
	s.queueRelay(mainID, relayMsg{From: "card-q", FromTitle: "Owner", Tool: askAnswerTool, Owner: true, Text: "answer", At: time.Now().UTC()})
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if compacts.Load() != 2 {
		t.Fatalf("post-turn settled compacted with queued ask_answer relay: %d", compacts.Load())
	}
	s.relays.mu.Lock()
	delete(s.relays.st.Queue, mainID)
	s.relays.mu.Unlock()
	s.queueRelay(mainID, relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, Text: "queued routine", At: time.Now().UTC()})
	s.mainAutoCompactTurnSettled(ctx, "server", mainID)
	if compacts.Load() != 3 {
		t.Fatalf("post-turn settled did not compact with only preemptible relay queued: %d", compacts.Load())
	}
}

func TestMainAutoCompactTurnEndFailOpenAndFastCompletionRace(t *testing.T) {
	ctx := context.Background()

	t.Run("compaction RPC failure fails open without deadlocking supervision", func(t *testing.T) {
		mainID := "agy-turnend-failopen-5555"
		s, f, _, _ := newMainAutoCompactTestFixture(t, mainID)
		setSettings(t, s, func(v *Settings) {
			v.MainAutoCompactTokens = ptr(60_000)
			v.MainAutoCompactTurnEnd = ptr(true)
		})
		_, sends, compacts := wireCompactAndSendRecorder(f, func() error {
			return &rpc.Error{Code: "internal", Message: "compact failed"}
		})
		row := proto.Session{
			SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
			Status: proto.StatusDone, Rev: 40, ContextTokens: 70_000, ContextWindow: 1_048_576,
		}
		f.setSessions("server", row)
		s.queueRelay(mainID, relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, Text: "must still deliver", At: time.Now().UTC()})
		s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{row}})
		waitFor(t, "supervision delivered after compaction error", func() bool { return sends.Load() == 1 })
		if compacts.Load() != 1 {
			t.Fatalf("compacts = %d, want 1", compacts.Load())
		}
	})

	t.Run("synchronous compaction completion delivers queued supervision without waiting relayWait", func(t *testing.T) {
		mainID := "agy-turnend-fastsync-6666"
		f := newFakeHub().withMachine()
		hub := &compactHookHub{Hub: f}
		st := &memStore{}
		s := withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, deviceCall: hub.deviceCall}, Store: func() Store { return st }, Logf: testLogf(t)}))
		now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
		s.mainAutoCompact.SetNow(func() time.Time { return now })
		s.mainAutoCompact.SetRelayWait(10 * time.Second)
		setSettings(t, s, func(v *Settings) {
			v.MachineID, v.Main, v.MainMachineID = "server", mainID, "server"
			v.MainAutoCompactTokens = ptr(60_000)
			v.MainAutoCompactTurnEnd = ptr(true)
		})
		overRow := proto.Session{
			SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
			Status: proto.StatusDone, Rev: 50, ContextTokens: 75_000, ContextWindow: 1_048_576,
		}
		f.setSessions("server", overRow)
		hub.setBeforeCompact(func() {
			doneRow := overRow
			doneRow.Rev, doneRow.ContextTokens = 51, 18_000
			doneRow.Compaction = &proto.Compaction{State: proto.CompactionDone, StartedAt: s.mainAutoCompact.Now()}
			f.setSessions("server", doneRow)
			s.mainAutoCompactSessions(ctx, "server", []proto.Session{doneRow})
		})
		events, _, _ := wireCompactAndSendRecorder(f, nil)
		s.queueRelay(mainID, relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, Text: "fast complete supervise", At: time.Now().UTC()})
		s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{overRow}})
		waitFor(t, "supervision sent immediately after fast compaction", func() bool {
			got := events()
			return len(got) == 2 && got[0] == "compact" && got[1] == "send"
		})
	})

	t.Run("concurrent pre-relay checks start only one compaction", func(t *testing.T) {
		mainID := "agy-turnend-race-7777"
		f := newFakeHub().withMachine()
		hub := &compactHookHub{Hub: f}
		st := &memStore{}
		s := withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, deviceCall: hub.deviceCall}, Store: func() Store { return st }, Logf: testLogf(t)}))
		now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
		s.mainAutoCompact.SetNow(func() time.Time { return now })
		setSettings(t, s, func(v *Settings) {
			v.MachineID, v.Main, v.MainMachineID = "server", mainID, "server"
			v.MainAutoCompactTokens = ptr(60_000)
			v.MainAutoCompactTurnEnd = ptr(true)
		})
		inRPC := make(chan struct{}, 1)
		release := make(chan struct{})
		var once sync.Once
		hub.setBeforeCompact(func() {
			once.Do(func() {
				inRPC <- struct{}{}
				<-release
			})
		})
		_, _, compacts := wireCompactAndSendRecorder(f, nil)
		f.setSessions("server", proto.Session{
			SessionID: mainID, Assistant: true, Agent: "agy", Launcher: "agy",
			Status: proto.StatusDone, Rev: 60, ContextTokens: 80_000, ContextWindow: 1_048_576,
		})
		msg := relayMsg{From: superviseTool, FromTitle: "Supervision", Tool: superviseTool, Text: "wake", At: now}
		done1 := make(chan bool, 1)
		go func() {
			_, hold, tracked := s.maybeCompactMainBeforeRelay(ctx, "server", mainID, msg, true)
			done1 <- hold && tracked
		}()
		<-inRPC
		if _, hold2, tracked2 := s.maybeCompactMainBeforeRelay(ctx, "server", mainID, msg, true); !hold2 || !tracked2 {
			t.Fatalf("second concurrent check: hold=%v tracked=%v, want true true", hold2, tracked2)
		}
		close(release)
		if !<-done1 || compacts.Load() != 1 {
			t.Fatalf("concurrent pre-relay checks sent %d compacts, want 1", compacts.Load())
		}
	})
}

func TestMainAutoCompactTurnEndSettingToolAndAPI(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	tool := settingsToolAs(ctx, s, "c1")
	approve := func(wantCard string) {
		testGo(t, func() {
			q, ok := awaitCard(s)
			if !ok {
				return
			}
			if wantCard != "" && cardChange(q.Summary) != wantCard {
				t.Errorf("approval card: %q want %q", q.Summary, wantCard)
			}
			allowed := true
			answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
				t.Errorf("approve: %v", err)
			}
		})
	}

	if settingTitles["assistant.main_auto_compact_turn_end"] != "title_main_auto_compact_turn_end" || isSensitiveSettingKey("assistant.main_auto_compact_turn_end") {
		t.Fatal("unexpected metadata for assistant.main_auto_compact_turn_end")
	}
	if got, isErr := tool(`{"action":"get","key":"assistant.main_auto_compact_turn_end"}`); isErr || got != "false" {
		t.Fatalf("default get: %q error=%v", got, isErr)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != http.StatusOK || view["main_auto_compact_turn_end"] != false {
		t.Fatalf("default API view: code=%d err=%v val=%v", rec.Code, err, view["main_auto_compact_turn_end"])
	}

	for _, bad := range []string{"null", `"true"`, "1", "0"} {
		if out, isErr := tool(fmt.Sprintf(`{"action":"set","key":"assistant.main_auto_compact_turn_end","value":%s}`, bad)); !isErr {
			t.Fatalf("invalid value %s accepted: %q", bad, out)
		}
	}
	if len(s.pendingQuestions()) != 0 {
		t.Fatal("invalid values created approval cards")
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.main_auto_compact_turn_end","value":false}`); isErr || len(s.pendingQuestions()) != 0 {
		t.Fatalf("setting false while off should be a no-op: %q error=%v", out, isErr)
	}

	change, err := s.setMainAutoCompactTurnEnd(ctx, json.RawMessage(`true`))
	if err != nil || change.apply == nil {
		t.Fatalf("prepare set true: %+v %v", change, err)
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		want := i18n.T(l, "assistant-settings_tool.change_main_auto_compact_turn_end", i18n.Args{
			"before": i18n.T(l, "assistant-settings_tool.off"),
			"after":  i18n.T(l, "assistant-settings_tool.on"),
		})
		if got := change.card(l); got != want || strings.Contains(got, "{") {
			t.Fatalf("%s card = %q, want %q", l, got, want)
		}
	}

	approve(change.card(i18n.Default))
	if out, isErr := tool(`{"action":"set","key":"assistant.main_auto_compact_turn_end","value":true}`); isErr || strings.Contains(out, "%!") {
		t.Fatalf("approved set true failed: out=%q err=%v", out, isErr)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.main_auto_compact_turn_end"}`); got != "true" {
		t.Fatalf("after set true: get=%q", got)
	}

	offChange, err := s.setMainAutoCompactTurnEnd(ctx, json.RawMessage(`false`))
	if err != nil || offChange.apply == nil {
		t.Fatalf("prepare set false: %+v %v", offChange, err)
	}
	approve(offChange.card(i18n.Default))
	if out, isErr := tool(`{"action":"set","key":"assistant.main_auto_compact_turn_end","value":false}`); isErr || strings.Contains(out, "%!") {
		t.Fatalf("approved set false failed: out=%q err=%v", out, isErr)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.main_auto_compact_turn_end"}`); got != "false" {
		t.Fatalf("after set false: get=%q", got)
	}

	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRecorder()
		s.ServeHTTP(r, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		return r
	}
	if r := put(`{"main_auto_compact_turn_end":"true"}`); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid PUT string: %d %s", r.Code, r.Body.String())
	}
	if r := put(`{"main_auto_compact_turn_end":true}`); r.Code != http.StatusOK || !s.mainAutoCompactTurnEnd(ctx) {
		t.Fatalf("valid PUT true: code=%d got=%v body=%s", r.Code, s.mainAutoCompactTurnEnd(ctx), r.Body.String())
	}
	if r := put(`{"notes":"unrelated setting"}`); r.Code != http.StatusOK || !s.mainAutoCompactTurnEnd(ctx) {
		t.Fatalf("partial PUT reset main_auto_compact_turn_end: code=%d got=%v", r.Code, s.mainAutoCompactTurnEnd(ctx))
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	view = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view["main_auto_compact_turn_end"] != true {
		t.Fatalf("API view after PUT: err=%v val=%v", err, view["main_auto_compact_turn_end"])
	}
	if r := put(`{"main_auto_compact_turn_end":false}`); r.Code != http.StatusOK || s.mainAutoCompactTurnEnd(ctx) {
		t.Fatalf("PUT false did not disable: code=%d got=%v", r.Code, s.mainAutoCompactTurnEnd(ctx))
	}
}
