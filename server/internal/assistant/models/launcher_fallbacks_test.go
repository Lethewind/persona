package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

func newLauncherBackupTestHub(t *testing.T) (*Component, *serviceHost, *time.Time, *sync.Mutex) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	f.devices = []assistantwire.Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true, ModelConfiguration: true},
		{ID: "box-b", Name: "box-b", Home: "/home/me", Online: true, Reachable: true, ModelConfiguration: true},
	}
	f.sessions["box-b"] = nil
	f.zshrc = map[string][]proto.Launcher{
		"server": {
			{Name: "claude", Agent: "claude", Source: "zshrc", Assistant: true},
			{Name: "claude-b", Agent: "claude", Source: "zshrc", Assistant: true},
			{Name: "codex", Agent: "codex", Source: "zshrc", Assistant: true},
			{Name: "agy", Agent: "agy", Source: "agy", BuiltinCompanion: true, Assistant: true, InboxPolicy: true},
			{Name: "claude-desktop", Agent: "claude", Source: proto.SourceClaudeDesktop},
		},
		"box-b": {
			{Name: "codex", Agent: "codex", Source: "zshrc", Assistant: true},
			{Name: "claude-b", Agent: "claude", Source: "zshrc", Assistant: true},
		},
	}
	f.launcherList = f.zshrc["server"]
	s := newServiceOnM8(t, f, newMemStoreL3())
	// Seed cached launcher snapshots for both machines so providers include all discovered launchers.
	_ = s.ZshrcLaunchers(context.Background(), true)

	now := time.Now().UTC().Truncate(time.Second)
	var clockMu sync.Mutex
	s.PurposeHealthState().Now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	return s, f, &now, &clockMu
}

func TestLauncherFallbacksEditValidationAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := newLauncherBackupTestHub(t)

	// Add managed providers: Messages API (valid for launcher purposes), Chat API (invalid for launcher purposes),
	// and a composite kind="fallback" provider (rejected inside a purpose's backup chain).
	keyMsg, err := s.SealKey("key-msg")
	if err != nil {
		t.Fatal(err)
	}
	keyChat, err := s.SealKey("key-chat")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s,
		StoredLauncher{KeySealed: keyMsg, ManagedLauncher: proto.ManagedLauncher{
			Name: "gw-msg", Kind: "api", API: "messages", BaseURL: "https://msg.example.test", Model: "claude-sonnet-4-5",
		}},
		StoredLauncher{KeySealed: keyChat, ManagedLauncher: proto.ManagedLauncher{
			Name: "gw-chat", Kind: "api", API: "chat", BaseURL: "https://chat.example.test", Model: "gpt-4o",
		}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "combo-fb", Kind: proto.KindFallback,
			Fallbacks: []proto.FallbackTarget{{Provider: "launcher.claude"}},
		}},
	)

	// 1. Empty default: ModelRecord omits "fallbacks", GET omits fallbacks, LauncherCandidates returns [primary].
	pInit := purposeOf(t, s, PurposeAgent)
	if len(pInit.Fallbacks) != 0 {
		t.Fatalf("expected empty default fallbacks, got %+v", pInit.Fallbacks)
	}
	recInit, err := s.ModelRecord(ctx, PurposeAgent)
	if err != nil {
		t.Fatal(err)
	}
	encodedInit, err := json.Marshal(recInit)
	if err != nil || strings.Contains(string(encodedInit), `"fallbacks"`) {
		t.Fatalf("empty fallbacks should omit JSON field: %s (err=%v)", encodedInit, err)
	}
	if cands, err := s.LauncherCandidates(ctx, PurposeAgent); err != nil || len(cands) != 1 {
		t.Fatalf("empty default LauncherCandidates = %+v, err=%v", cands, err)
	}

	// 2. Round-trip on inbox.agent: save primary + ordered backups, verify GET, health, sparse save, ProviderModelUses, clear.
	saveBody := `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","effort":"high","fallbacks":[` +
		`{"provider":"launcher.claude","model":"claude-sonnet-4-5","effort":"medium"},` +
		`{"provider":"launcher.codex","model":"gpt-5.4"},` +
		`{"provider":"launcher.gw-msg","model":"claude-sonnet-4-5"}]}`
	if res := modelRequest(s, http.MethodPut, PurposeAgent, saveBody); res.Code != http.StatusOK {
		t.Fatalf("PUT inbox.agent fallbacks: %d %s", res.Code, res.Body.String())
	}
	pSaved := purposeOf(t, s, PurposeAgent)
	if len(pSaved.Fallbacks) != 3 ||
		pSaved.Fallbacks[0] != (assistantwire.PurposeFallbackBinding{Provider: "launcher.claude", Model: "claude-sonnet-4-5", Effort: "medium"}) ||
		pSaved.Fallbacks[1] != (assistantwire.PurposeFallbackBinding{Provider: "launcher.codex", Model: "gpt-5.4"}) ||
		pSaved.Fallbacks[2] != (assistantwire.PurposeFallbackBinding{Provider: "launcher.gw-msg", Model: "claude-sonnet-4-5"}) {
		t.Fatalf("saved inbox.agent fallbacks = %+v", pSaved.Fallbacks)
	}

	// GET /api/v1/model-config/health exposes launcher fallbacks.
	hRec := httptest.NewRecorder()
	hReq := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose=inbox.agent", nil)
	hReq.Header.Set("X-Persona-Role", "full")
	s.host.(http.Handler).ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("GET health: %d %s", hRec.Code, hRec.Body.String())
	}
	var hResp assistantwire.PurposeHealthResponse
	if err := json.Unmarshal(hRec.Body.Bytes(), &hResp); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if len(hResp.Fallbacks[PurposeAgent]) != 3 {
		t.Fatalf("expected 3 fallbacks in health response, got %+v", hResp.Fallbacks)
	}

	// ProviderModelUses protects managed providers referenced only in launcher fallbacks.
	if uses, err := s.ProviderModelUses(ctx, "launcher.gw-msg"); err != nil || len(uses) == 0 {
		t.Fatalf("ProviderModelUses(launcher.gw-msg) = %v, %v; want non-empty", uses, err)
	}

	// Sparse binding edit (no "fallbacks" key) preserves configured backup chain.
	if res := modelRequest(s, http.MethodPatch, PurposeAgent, `{"revision":1,"effort":"low"}`); res.Code != http.StatusOK {
		t.Fatalf("sparse PATCH: %d %s", res.Code, res.Body.String())
	}
	if pSparse := purposeOf(t, s, PurposeAgent); len(pSparse.Fallbacks) != 3 || pSparse.Effective.Effort != "low" {
		t.Fatalf("sparse edit did not preserve fallbacks: %+v", pSparse)
	}

	// Clear via [] and via null.
	if res := modelRequest(s, http.MethodPatch, PurposeAgent, `{"revision":2,"fallbacks":[]}`); res.Code != http.StatusOK {
		t.Fatalf("clear via []: %d %s", res.Code, res.Body.String())
	}
	if pCleared := purposeOf(t, s, PurposeAgent); len(pCleared.Fallbacks) != 0 {
		t.Fatalf("expected cleared fallbacks via [], got %+v", pCleared.Fallbacks)
	}
	if res := modelRequest(s, http.MethodPatch, PurposeAgent, `{"revision":3,"fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("re-set fallbacks: %d %s", res.Code, res.Body.String())
	}
	if res := modelRequest(s, http.MethodPatch, PurposeAgent, `{"revision":4,"fallbacks":null}`); res.Code != http.StatusOK {
		t.Fatalf("clear via null: %d %s", res.Code, res.Body.String())
	}
	if recCleared, err := s.ModelRecord(ctx, PurposeAgent); err != nil || recCleared.Fallbacks != nil {
		t.Fatalf("expected nil record.Fallbacks after null clear, got %+v, err=%v", recCleared.Fallbacks, err)
	}

	// 3. Editable launcher purposes accept ordered backups (assistant, agent.new, lark.agent, larkx.guest,
	// meeting.room, review.code, assistant.main, assistant.supervise).
	for _, tc := range []struct {
		id   string
		body string
	}{
		{"assistant", `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`},
		{"agent.new", `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`},
		{PurposeLarkAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`},
		{PurposeLarkxGuest, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`},
		{kb.PurposeMeetingRoom, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`},
		{PurposeReviewCode, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`},
		{PurposeMain, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`},
		{PurposeSupervise, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`},
	} {
		if res := modelRequest(s, http.MethodPatch, tc.id, tc.body); res.Code != http.StatusOK {
			t.Fatalf("PATCH %s fallbacks failed: %d %s", tc.id, res.Code, res.Body.String())
		}
		if got := purposeOf(t, s, tc.id); len(got.Fallbacks) != 1 {
			t.Fatalf("GET %s expected 1 fallback, got %+v", tc.id, got.Fallbacks)
		}
	}

	// 4. Fail-closed rejections (400).
	// Create a fresh hub for isolated validation rejections.
	s2, _, _, _ := newLauncherBackupTestHub(t)
	putLaunchers(t, s2,
		StoredLauncher{KeySealed: keyMsg, ManagedLauncher: proto.ManagedLauncher{
			Name: "gw-msg", Kind: "api", API: "messages", BaseURL: "https://msg.example.test", Model: "claude-sonnet-4-5",
		}},
		StoredLauncher{KeySealed: keyChat, ManagedLauncher: proto.ManagedLauncher{
			Name: "gw-chat", Kind: "api", API: "chat", BaseURL: "https://chat.example.test", Model: "gpt-4o",
		}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "combo-fb", Kind: proto.KindFallback,
			Fallbacks: []proto.FallbackTarget{{Provider: "launcher.claude"}},
		}},
	)
	// Hide codex on s2 for hidden-launcher validation test.
	if err := s2.host.Store().PutSetting(ctx, LaunchersHiddenKey, []string{"codex"}); err != nil {
		t.Fatal(err)
	}

	// Build > maxPurposeFallbacks (9 entries) payload.
	nine := make([]assistantwire.PurposeFallbackBinding, maxPurposeFallbacks+1)
	for i := range nine {
		nine[i] = assistantwire.PurposeFallbackBinding{Provider: "launcher.claude-b", Model: fmt.Sprintf("claude-m-%d", i)}
	}
	nineJSON, _ := json.Marshal(nine)

	rejectCases := []struct {
		name string
		id   string
		body string
	}{
		{"non_launcher_api_purpose", "kb", `{"revision":0,"fallbacks":[{"provider":"launcher.claude"}]}`},
		{"shared_readonly_schedule", "schedule", `{"revision":0,"fallbacks":[{"provider":"launcher.claude-b"}]}`},
		{"too_many_fallbacks", PurposeAgent, fmt.Sprintf(`{"revision":0,"provider":"launcher.claude","fallbacks":%s}`, nineJSON)},
		{"unknown_launcher", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.does-not-exist"}]}`},
		{"non_launcher_provider", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"legacy.ai"}]}`},
		{"wrong_kind_chat_api", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.gw-chat","model":"gpt-4o"}]}`},
		{"composite_fallback_provider", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.combo-fb"}]}`},
		{"hidden_launcher_rejected", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`},
		{"desktop_app_incompatible_inbox", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.claude-desktop"}]}`},
		{"meeting_room_non_claude_incompatible", kb.PurposeMeetingRoom, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.agy"}]}`},
		{"duplicate_backup_entry", PurposeAgent, `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"},{"provider":"launcher.claude-b","model":"CLAUDE-SONNET-4-5"}]}`},
		{"backup_duplicates_primary", PurposeAgent, `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","effort":"high","fallbacks":[{"provider":"launcher.claude","model":"claude-opus-4-6","effort":"high"}]}`},
		{"backup_duplicates_default_model_primary", PurposeAgent, `{"revision":0,"provider":"launcher.gw-msg","fallbacks":[{"provider":"launcher.gw-msg","model":"claude-sonnet-4-5"}]}`},
		{"unconfigured_review_code_nonempty_fallbacks", PurposeReviewCode, `{"revision":0,"fallbacks":[{"provider":"launcher.claude"}]}`},
		{"unknown_json_field", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.claude-b","bogus":true}]}`},
		{"untrimmed_provider", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":" launcher.claude-b "}]}`},
		{"invalid_model_id", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.claude-b","model":"bad model id!!"}]}`},
		{"unsupported_effort", PurposeAgent, `{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.claude-b","effort":"turbo-max"}]}`},
	}
	for _, tc := range rejectCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			res := modelRequest(s2, http.MethodPatch, tc.id, tc.body)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("%s: status=%d body=%s, want 400", tc.name, res.Code, res.Body.String())
			}
		})
	}

	// Authorized WithUnhidden context permits validating a hidden launcher backup.
	pAgent, err := s2.ModelPurpose(WithUnhidden(ctx, "codex"), PurposeAgent, s2.ModelProviders(WithUnhidden(ctx, "codex")))
	if err != nil {
		t.Fatal(err)
	}
	eff := assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-4-6"}
	if _, err := s2.patchLauncherFallbacks(
		WithUnhidden(ctx, "codex"),
		pAgent,
		eff,
		s2.ModelProviders(WithUnhidden(ctx, "codex")),
		json.RawMessage(`[{"provider":"launcher.codex","model":"gpt-5.4"}]`),
	); err != nil {
		t.Fatalf("WithUnhidden should authorize hidden backup validation: %v", err)
	}
}

func TestLauncherFallbacksHiddenVisibility(t *testing.T) {
	ctx := context.Background()
	s, _, now, _ := newLauncherBackupTestHub(t)

	body := `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[` +
		`{"provider":"launcher.codex","model":"gpt-5.4"},` +
		`{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`
	if res := modelRequest(s, http.MethodPut, PurposeAgent, body); res.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", res.Code, res.Body.String())
	}

	// Now hide codex after it was saved.
	if err := s.host.Store().PutSetting(ctx, LaunchersHiddenKey, []string{"codex"}); err != nil {
		t.Fatal(err)
	}

	// GET hides codex while keeping claude-b.
	p := purposeOf(t, s, PurposeAgent)
	if len(p.Fallbacks) != 1 || p.Fallbacks[0].Provider != "launcher.claude-b" {
		t.Fatalf("GET must omit hidden launcher from fallbacks, got %+v", p.Fallbacks)
	}

	// LauncherCandidates omits hidden codex by default, but exposes it with WithUnhidden.
	cands, err := s.LauncherCandidates(ctx, PurposeAgent)
	if err != nil || len(cands) != 2 || cands[1].Provider != "launcher.claude-b" {
		t.Fatalf("LauncherCandidates default = %+v, err=%v", cands, err)
	}
	unhiddenCands, err := s.LauncherCandidates(WithUnhidden(ctx, "codex"), PurposeAgent)
	if err != nil || len(unhiddenCands) != 3 || unhiddenCands[1].Provider != "launcher.codex" {
		t.Fatalf("LauncherCandidates WithUnhidden = %+v, err=%v", unhiddenCands, err)
	}

	// Runtime failover skips hidden codex and selects claude-b; WithUnhidden selects codex.
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"},
		assistantwire.PurposeFailureUpstream, "API Error: 503 no_account", "d-hide", *now, nil,
	)
	params := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "claude-b" {
		t.Fatalf("runtime failover must skip hidden codex, got %v", params)
	}

	paramsUnhidden := map[string]any{}
	if err := s.ApplyModel(WithUnhidden(ctx, "codex"), PurposeAgent, paramsUnhidden); err != nil {
		t.Fatal(err)
	}
	if paramsUnhidden["launcher"] != "codex" {
		t.Fatalf("WithUnhidden should allow selecting hidden backup codex, got %v", paramsUnhidden)
	}
}

func TestLauncherFallbacksInheritanceMatrix(t *testing.T) {
	ctx := context.Background()
	s, _, now, _ := newLauncherBackupTestHub(t)

	// Configure assistant with [codex, claude-b] backups, and agent.new with [codex] backup.
	if res := modelRequest(s, http.MethodPut, "assistant",
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"},{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT assistant: %d %s", res.Code, res.Body.String())
	}
	if res := modelRequest(s, http.MethodPut, "agent.new",
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT agent.new: %d %s", res.Code, res.Body.String())
	}

	// 1. Shared read-only schedule inherits assistant's backup chain at runtime.
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: "schedule", Provider: "launcher.claude", Model: "claude-opus-4-6"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "d-sched", *now, nil,
	)
	schedParams := map[string]any{}
	if err := s.ApplyModel(ctx, "schedule", schedParams); err != nil {
		t.Fatal(err)
	}
	if schedParams["launcher"] != "codex" || schedParams["model"] != "gpt-5.4" {
		t.Fatalf("schedule should inherit assistant fallback chain, got %v", schedParams)
	}

	// 2. Unoverridden child inbox.agent inherits agent.new's backup chain.
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "d-inbox-inh", *now, nil,
	)
	inboxParams := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, inboxParams); err != nil {
		t.Fatal(err)
	}
	if inboxParams["launcher"] != "codex" || inboxParams["model"] != "gpt-5.4" {
		t.Fatalf("unoverridden inbox.agent should inherit agent.new fallback, got %v", inboxParams)
	}

	// 3. Unoverridden meeting.room inherits assistant's backup chain, filtering out incompatible codex -> picks claude-b!
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: kb.PurposeMeetingRoom, Provider: "launcher.claude", Model: "claude-opus-4-6"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "d-room-inh", *now, nil,
	)
	roomParams := map[string]any{}
	if err := s.ApplyModel(ctx, kb.PurposeMeetingRoom, roomParams); err != nil {
		t.Fatal(err)
	}
	if roomParams["launcher"] != "claude-b" || roomParams["model"] != "claude-sonnet-4-5" {
		t.Fatalf("meeting.room must filter incompatible codex from inherited backups and pick claude-b, got %v", roomParams)
	}

	// 4. Child lark.agent with explicit primary override and NO fallbacks stays scoped (does NOT inherit assistant's fallbacks).
	if res := modelRequest(s, http.MethodPut, PurposeLarkAgent,
		`{"revision":0,"provider":"launcher.claude","model":"claude-sonnet-4-5"}`); res.Code != http.StatusOK {
		t.Fatalf("PUT lark.agent override: %d %s", res.Code, res.Body.String())
	}
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeLarkAgent, Provider: "launcher.claude", Model: "claude-sonnet-4-5"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "d-lark-scoped", *now, nil,
	)
	larkParams := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeLarkAgent, larkParams); err != nil {
		t.Fatal(err)
	}
	if larkParams["launcher"] != "claude" || larkParams["model"] != "claude-sonnet-4-5" {
		t.Fatalf("overridden child without own fallbacks must stay scoped, got %v", larkParams)
	}

	// 5. Child larkx.guest with explicit own fallbacks uses its own chain instead of parent's.
	if res := modelRequest(s, http.MethodPut, PurposeLarkxGuest,
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT larkx.guest own fallbacks: %d %s", res.Code, res.Body.String())
	}
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeLarkxGuest, Provider: "launcher.claude", Model: "claude-opus-4-6"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "d-guest-own", *now, nil,
	)
	guestParams := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeLarkxGuest, guestParams); err != nil {
		t.Fatal(err)
	}
	if guestParams["launcher"] != "claude-b" || guestParams["model"] != "claude-sonnet-4-5" {
		t.Fatalf("child with own fallbacks must use own chain, got %v", guestParams)
	}
}

func TestLauncherFallbacksShortCooldownAndPerModelIsolation(t *testing.T) {
	ctx := context.Background()
	s, f, now, clockMu := newLauncherBackupTestHub(t)

	// Primary: claude/opus -> Backup 1: claude/sonnet (same launcher!) -> Backup 2: codex/gpt-5.4.
	if res := modelRequest(s, http.MethodPut, PurposeAgent,
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[`+
			`{"provider":"launcher.claude","model":"claude-sonnet-4-5"},`+
			`{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
	}

	// 1. Healthy primary is selected first.
	params := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "claude" || params["model"] != "claude-opus-4-6" {
		t.Fatalf("expected healthy primary, got %v", params)
	}

	// 2. 503 no_account on claude/opus (including LauncherHealth ErrKindUpstream for opus) fails over
	// to claude/sonnet on the SAME launcher without poisoning sonnet!
	sessNoAcc := proto.Session{
		MachineID: "server", SessionID: "s-opus-503", Assistant: true,
		Agent: "claude", Launcher: "claude", Model: "claude-opus-4-6",
		TurnError: `API Error: Request rejected (429): no eligible upstream account`,
		UpdatedAt: *now,
	}
	s.RecordInboxSessionUpstreamFailure(ctx, "server", sessNoAcc, *now)

	// Verify ApplyModel AND PrepareInboxSessionSend both fail over to claude/sonnet (in-place same engine!).
	params = map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "claude" || params["model"] != "claude-sonnet-4-5" {
		t.Fatalf("503 no_account on opus must fail over to healthy sonnet on same launcher, got %v", params)
	}
	f.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "s-live", Assistant: true,
		Agent: "claude", Launcher: "claude", Model: "claude-opus-4-6",
		RequestedModel: strPtr("claude-opus-4-6"),
	})
	sendParams := map[string]any{"session_id": "s-live", "text": "retry"}
	if cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-live", sendParams); err != nil || cross {
		t.Fatalf("PrepareInboxSessionSend to same-launcher backup: cross=%v err=%v", cross, err)
	}
	if sendParams["launcher"] != "claude" || sendParams["model"] != "claude-sonnet-4-5" {
		t.Fatalf("PrepareInboxSessionSend expected sonnet backup, got %v", sendParams)
	}

	// 3. 529 overloaded on claude/sonnet opens short cooldown on sonnet -> fails over to Backup 2 (codex/gpt-5.4)!
	sess529 := proto.Session{
		MachineID: "server", SessionID: "s-sonnet-529", Assistant: true,
		Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
		TurnError: `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		UpdatedAt: *now,
	}
	s.RecordInboxSessionUpstreamFailure(ctx, "server", sess529, *now)
	params = map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "codex" || params["model"] != "gpt-5.4" {
		t.Fatalf("529 overloaded on sonnet must fail over to Backup 2 codex/gpt-5.4, got %v", params)
	}
	// PrepareInboxSessionSend on existing claude session now detects cross-engine switch to codex!
	sendParams2 := map[string]any{"session_id": "s-live", "text": "retry"}
	if cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-live", sendParams2); err != nil || !cross {
		t.Fatalf("expected crossEngine=true when failing over from claude to codex, got cross=%v err=%v", cross, err)
	}

	// 4. Isolated single 429 rate_limit on assistant primary (using healthy claude-b) does NOT prematurely failover;
	// 2nd consecutive 429 opens short cooldown and fails over to backup.
	if res := modelRequest(s, http.MethodPut, "assistant",
		`{"revision":0,"provider":"launcher.claude-b","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT assistant: %d %s", res.Code, res.Body.String())
	}
	keyAsst := PurposeHealthKey{Purpose: "assistant", Provider: "launcher.claude-b", Model: "claude-opus-4-6"}
	s.PurposeHealthState().RecordObservedFailure(keyAsst, assistantwire.PurposeFailureRateLimit, "upstream rate limited (429)", "rl-1", *now, nil)
	params = map[string]any{}
	if err := s.ApplyModel(ctx, "assistant", params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "claude-b" {
		t.Fatalf("single isolated 429 must not prematurely trip primary, got %v", params)
	}
	clockMu.Lock()
	*now = now.Add(5 * time.Second)
	t2 := *now
	clockMu.Unlock()
	s.PurposeHealthState().RecordObservedFailure(keyAsst, assistantwire.PurposeFailureRateLimit, "upstream rate limited (429)", "rl-2", t2, nil)
	params = map[string]any{}
	if err := s.ApplyModel(ctx, "assistant", params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "codex" || params["model"] != "gpt-5.4" {
		t.Fatalf("2nd consecutive 429 must open short cooldown and fail over to codex, got %v", params)
	}

	// 5. Machine-unavailable primary: on box-b (which only has codex & claude-b, NOT claude),
	// agent.new with primary=claude and backup=[codex] automatically fails over to codex!
	if res := modelRequest(s, http.MethodPut, "agent.new",
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT agent.new: %d %s", res.Code, res.Body.String())
	}
	boxParams := map[string]any{"machine_id": "box-b"}
	if err := s.ApplyModel(ctx, "agent.new", boxParams); err != nil {
		t.Fatal(err)
	}
	if boxParams["launcher"] != "codex" || boxParams["model"] != "gpt-5.4" {
		t.Fatalf("machine-unavailable primary on box-b must fail over to codex, got %v", boxParams)
	}
}

func TestLauncherFallbacksHalfOpenSingleProbeAndRecovery(t *testing.T) {
	ctx := context.Background()
	s, _, now, clockMu := newLauncherBackupTestHub(t)

	if res := modelRequest(s, http.MethodPut, PurposeAgent,
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
	}

	primaryKey := PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"}
	// Record 503 no_account (sets BOTH PurposeHealth short cooldown AND LauncherHealth ErrKindUpstream).
	s.RecordInboxSessionUpstreamFailure(ctx, "server", proto.Session{
		MachineID: "server", SessionID: "s-init-503", Assistant: true,
		Agent: "claude", Launcher: "claude", Model: "claude-opus-4-6",
		TurnError: `API Error: 503 no_account`,
		UpdatedAt: *now,
	}, *now)

	// While within 30s cooldown, calls route to Backup 1 (codex).
	clockMu.Lock()
	*now = now.Add(15 * time.Second)
	clockMu.Unlock()
	pMid := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, pMid); err != nil {
		t.Fatal(err)
	}
	if pMid["launcher"] != "codex" {
		t.Fatalf("during cooldown expected codex, got %v", pMid)
	}

	// Advance past initial 30s cooldown (T+31s): primary is due for a single bounded half-open probe.
	clockMu.Lock()
	*now = now.Add(16 * time.Second)
	clockMu.Unlock()

	// Read-only peek (InboxSessionEngineCompatible / Default.resolve) must NOT steal or leak the probe!
	if compat, err := s.InboxSessionEngineCompatible(ctx, "server", proto.Session{
		MachineID: "server", SessionID: "s-check", Assistant: true, Agent: "claude", Launcher: "claude",
	}); err != nil || !compat {
		t.Fatalf("expected closed claude session compatible when primary probe is due: compat=%v err=%v", compat, err)
	}
	if snap := s.PurposeHealthState().PurposeSnapshot(primaryKey.Purpose, primaryKey.Provider, primaryKey.Model); snap == nil || snap.State != assistantwire.PurposeCircuitOpen {
		t.Fatalf("read-only peek must not transition Open->HalfOpen, got %+v", snap)
	}

	// Concurrent thundering-herd test: 16 goroutines call ApplyModel simultaneously when cooldown expires.
	// EXACTLY 1 goroutine probes primary (claude); all other 15 route to Backup 1 (codex)!
	const workers = 16
	start := make(chan struct{})
	results := make([]string, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			params := map[string]any{}
			if err := s.ApplyModel(ctx, PurposeAgent, params); err != nil {
				results[idx] = "ERR:" + err.Error()
				return
			}
			results[idx], _ = params["launcher"].(string)
		}(i)
	}
	close(start)
	wg.Wait()

	primaryCount, backupCount := 0, 0
	for _, r := range results {
		switch r {
		case "claude":
			primaryCount++
		case "codex":
			backupCount++
		default:
			t.Fatalf("unexpected concurrent result: %q", r)
		}
	}
	if primaryCount != 1 || backupCount != workers-1 {
		t.Fatalf("half-open concurrency must admit exactly 1 probe: primary=%d backup=%d (want 1, %d)", primaryCount, backupCount, workers-1)
	}

	// Verify state is half_open while probe is in flight.
	if snap := s.PurposeHealthState().PurposeSnapshot(primaryKey.Purpose, primaryKey.Provider, primaryKey.Model); snap == nil || snap.State != assistantwire.PurposeCircuitHalfOpen {
		t.Fatalf("expected half_open state during in-flight probe, got %+v", snap)
	}

	// Probe failure immediately re-opens cooldown with doubled bounded backoff (30s -> 60s -> 120s -> 240s -> 300s cap).
	wantDelays := []time.Duration{
		60 * time.Second,
		120 * time.Second,
		240 * time.Second,
		LauncherCooldownMax, // 5m cap
		LauncherCooldownMax, // stays capped at 5m
	}
	for i, wantDelay := range wantDelays {
		clockMu.Lock()
		failAt := *now
		clockMu.Unlock()
		s.PurposeHealthState().RecordObservedFailure(primaryKey, assistantwire.PurposeFailureUpstream, "503 no_account probe failed", fmt.Sprintf("probe-fail-%d", i), failAt, nil)
		snap := s.PurposeHealthState().PurposeSnapshot(primaryKey.Purpose, primaryKey.Provider, primaryKey.Model)
		if snap == nil || snap.State != assistantwire.PurposeCircuitOpen {
			t.Fatalf("step %d: expected open after probe failure, got %+v", i, snap)
		}
		gotDelay := snap.OpenUntil.Sub(failAt)
		if gotDelay != wantDelay {
			t.Fatalf("step %d: backoff delay = %v, want %v", i, gotDelay, wantDelay)
		}
		// Still in cooldown 1s before expiry -> routes to backup.
		clockMu.Lock()
		*now = failAt.Add(wantDelay - time.Second)
		clockMu.Unlock()
		pWait := map[string]any{}
		if err := s.ApplyModel(ctx, PurposeAgent, pWait); err != nil {
			t.Fatal(err)
		}
		if pWait["launcher"] != "codex" {
			t.Fatalf("step %d: expected codex before expiry, got %v", i, pWait)
		}
		// Expire and acquire next half-open probe for the next iteration (or abandonment test).
		clockMu.Lock()
		*now = failAt.Add(wantDelay + time.Second)
		clockMu.Unlock()
		if i < len(wantDelays)-1 {
			pProbe := map[string]any{}
			if err := s.ApplyModel(ctx, PurposeAgent, pProbe); err != nil {
				t.Fatal(err)
			}
			if pProbe["launcher"] != "claude" {
				t.Fatalf("step %d: expected half-open probe on claude, got %v", i, pProbe)
			}
		}
	}

	// Abandoned/cancelled probe tests:
	// (a) Default.ReleaseProbe() immediately releases the probe lease so the next caller can probe right away.
	def := s.DefaultOf(PurposeAgent)
	if b, err := def.resolve(ctx); err != nil || b.Provider != "launcher.claude" {
		t.Fatalf("peek probe expected claude, got %+v, err=%v", b, err)
	}
	pDef := map[string]any{}
	if err := def.Apply(ctx, pDef); err != nil || pDef["launcher"] != "claude" {
		t.Fatalf("def.Apply expected claude probe, got %v, err=%v", pDef, err)
	}
	// While held, another caller goes to codex.
	pOther := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, pOther); err != nil || pOther["launcher"] != "codex" {
		t.Fatalf("while probe held expected codex, got %v, err=%v", pOther, err)
	}
	// Release probe -> next caller immediately gets the probe!
	def.ReleaseProbe()
	// Stale second ReleaseProbe is a no-op.
	def.ReleaseProbe()
	pAfterRelease := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, pAfterRelease); err != nil || pAfterRelease["launcher"] != "claude" {
		t.Fatalf("after ReleaseProbe expected immediate re-probe on claude, got %v, err=%v", pAfterRelease, err)
	}

	// (b) Crashed/hung probe expires cleanly after LauncherProbeTimeout (2m) and admits a new probe!
	clockMu.Lock()
	*now = now.Add(launcherProbeTimeoutDefault - time.Second)
	clockMu.Unlock()
	pStillHeld := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, pStillHeld); err != nil || pStillHeld["launcher"] != "codex" {
		t.Fatalf("before probe timeout expected codex, got %v, err=%v", pStillHeld, err)
	}
	clockMu.Lock()
	*now = now.Add(2 * time.Second)
	clockMu.Unlock()
	pAfterTimeout := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, pAfterTimeout); err != nil || pAfterTimeout["launcher"] != "claude" {
		t.Fatalf("after probe timeout expected fresh probe on claude, got %v, err=%v", pAfterTimeout, err)
	}

	// (c) Recovery via clean ObserveSessionTurn closes circuit, clears ActiveFallback,
	// and restores primary traffic even while LauncherHealth still holds earlier ErrKindUpstream!
	clockMu.Lock()
	recovAt := *now
	clockMu.Unlock()
	s.ObserveSessionTurn(ctx, "server", proto.Session{
		MachineID: "server", SessionID: "s-probe-ok", Assistant: true,
		Status: proto.StatusDone, Agent: "claude", Launcher: "claude",
		Model: "claude-opus-4-6", LastText: "All good!", UpdatedAt: recovAt,
	}, "", assistantwire.TriageConfig{}, recovAt)

	snapClosed := s.PurposeHealthState().PurposeSnapshot(primaryKey.Purpose, primaryKey.Provider, primaryKey.Model)
	if snapClosed == nil || snapClosed.State != assistantwire.PurposeCircuitClosed || snapClosed.ActiveFallback != "" {
		t.Fatalf("expected closed circuit with cleared ActiveFallback after recovery, got %+v", snapClosed)
	}
	// Stale failure predating recovery must NOT re-open circuit.
	s.PurposeHealthState().RecordObservedFailure(primaryKey, assistantwire.PurposeFailureUpstream, "503 no_account stale", "stale-after-recov", recovAt.Add(-5*time.Second), nil)
	if s.PurposeHealthState().IsTripped(primaryKey) {
		t.Fatalf("stale failure predating recovery must not re-open circuit")
	}
	// Multiple consecutive calls smoothly return to primary (claude)!
	for i := range 3 {
		pBack := map[string]any{}
		if err := s.ApplyModel(ctx, PurposeAgent, pBack); err != nil {
			t.Fatal(err)
		}
		if pBack["launcher"] != "claude" || pBack["model"] != "claude-opus-4-6" {
			t.Fatalf("call %d after recovery expected claude primary, got %v", i, pBack)
		}
	}

	// (d) Concurrent Default.Apply (direct) routes 1 probe + 15 cross-provider backups;
	// concurrent Default.resolve -> Default.Apply with same-provider backup routes 1 probe + 15 same-provider backups;
	// concurrent Default.resolve -> Default.Apply with cross-provider backup NEVER silently drifts across providers (P1-2).
	clockMu.Lock()
	*now = now.Add(time.Second)
	fail2 := *now
	clockMu.Unlock()
	s.PurposeHealthState().RecordObservedFailure(primaryKey, assistantwire.PurposeFailureUpstream, "503 no_account round2", "d-round2", fail2, nil)
	clockMu.Lock()
	*now = fail2.Add(LauncherCooldownInitial + time.Second)
	clockMu.Unlock()

	// Direct Default.Apply without prior resolve() may route non-probing callers to cross-provider backup.
	startDirect := make(chan struct{})
	resDirect := make([]string, workers)
	var wgDirect sync.WaitGroup
	for i := range workers {
		wgDirect.Add(1)
		go func(idx int) {
			defer wgDirect.Done()
			<-startDirect
			d := s.DefaultOf(PurposeAgent)
			p := map[string]any{}
			if err := d.Apply(ctx, p); err != nil {
				resDirect[idx] = "ERR:" + err.Error()
				return
			}
			resDirect[idx], _ = p["launcher"].(string)
		}(i)
	}
	close(startDirect)
	wgDirect.Wait()
	pD, bD := 0, 0
	for _, r := range resDirect {
		switch r {
		case "claude":
			pD++
		case "codex":
			bD++
		default:
			t.Fatalf("unexpected direct Default.Apply result: %q", r)
		}
	}
	if pD != 1 || bD != workers-1 {
		t.Fatalf("concurrent direct Default.Apply must admit exactly 1 probe: primary=%d backup=%d", pD, bD)
	}

	// Recover via RecordHealth(Ok: true) and verify primary returns cleanly.
	clockMu.Lock()
	*now = now.Add(time.Second)
	okAt := *now
	clockMu.Unlock()
	s.RecordHealth(ctx, "server", "claude", HealthResult{
		Ok: true, Agent: "claude", Model: "claude-opus-4-6", Source: HealthSourceCheck, At: okAt,
	})
	if s.PurposeHealthState().IsTripped(primaryKey) {
		t.Fatalf("RecordHealth(Ok: true) must close launcher short cooldown")
	}
	pRestored := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, pRestored); err != nil || pRestored["launcher"] != "claude" {
		t.Fatalf("expected primary restored after RecordHealth OK, got %v, err=%v", pRestored, err)
	}

	// Concurrent Default.resolve() -> Default.Apply() with cross-provider backup MUST NOT silently drift across providers.
	// Use a two-phase barrier so all 16 goroutines complete resolve() while the probe is unclaimed, then contend on Apply().
	clockMu.Lock()
	*now = okAt.Add(time.Second)
	failCross := *now
	clockMu.Unlock()
	s.PurposeHealthState().RecordObservedFailure(primaryKey, assistantwire.PurposeFailureUpstream, "503 no_account cross", "d-cross", failCross, nil)
	clockMu.Lock()
	*now = failCross.Add(LauncherCooldownInitial + time.Second)
	clockMu.Unlock()
	applyCross := make(chan struct{})
	resCross := make([]string, workers)
	var resolvedCrossWG sync.WaitGroup
	var wgCross sync.WaitGroup
	resolvedCrossWG.Add(workers)
	for i := range workers {
		wgCross.Add(1)
		go func(idx int) {
			defer wgCross.Done()
			d := s.DefaultOf(PurposeAgent)
			b, err := d.resolve(ctx)
			resolvedCrossWG.Done()
			<-applyCross
			if err != nil {
				resCross[idx] = "ERR:" + err.Error()
				return
			}
			p := map[string]any{}
			if err := d.Apply(ctx, p); err != nil {
				resCross[idx] = "ERR:" + err.Error()
				return
			}
			gotL, _ := p["launcher"].(string)
			if LauncherProvider(gotL) != b.Provider {
				resCross[idx] = fmt.Sprintf("DRIFT:%s->%s", b.Provider, gotL)
				return
			}
			resCross[idx] = gotL
		}(i)
	}
	resolvedCrossWG.Wait()
	close(applyCross)
	wgCross.Wait()
	for _, r := range resCross {
		if r != "claude" {
			t.Fatalf("Default.resolve->Apply must never silently drift provider: got %q", r)
		}
	}
	// Recover primary again.
	clockMu.Lock()
	*now = now.Add(time.Second)
	okCross := *now
	clockMu.Unlock()
	s.PurposeHealthState().RecordObservedSuccess(primaryKey, okCross, nil)

	// Concurrent Default.resolve() -> Default.Apply() with same-provider backup routes 1 probe + 15 same-provider backups!
	curRec := modelRecordOf(t, s, PurposeAgent)
	if res := modelRequest(s, http.MethodPatch, PurposeAgent,
		fmt.Sprintf(`{"revision":%d,"fallbacks":[{"provider":"launcher.claude","model":"claude-sonnet-4-5"},{"provider":"launcher.codex","model":"gpt-5.4"}]}`, curRec.Revision)); res.Code != http.StatusOK {
		t.Fatalf("PATCH same-provider backup: %d %s", res.Code, res.Body.String())
	}
	clockMu.Lock()
	*now = okCross.Add(time.Second)
	failSame := *now
	clockMu.Unlock()
	s.PurposeHealthState().RecordObservedFailure(primaryKey, assistantwire.PurposeFailureUpstream, "503 no_account same", "d-same", failSame, nil)
	clockMu.Lock()
	*now = failSame.Add(LauncherCooldownInitial + time.Second)
	clockMu.Unlock()
	applySame := make(chan struct{})
	resSame := make([]string, workers)
	var resolvedSameWG sync.WaitGroup
	var wgSame sync.WaitGroup
	resolvedSameWG.Add(workers)
	for i := range workers {
		wgSame.Add(1)
		go func(idx int) {
			defer wgSame.Done()
			d := s.DefaultOf(PurposeAgent)
			b, err := d.resolve(ctx)
			resolvedSameWG.Done()
			<-applySame
			if err != nil {
				resSame[idx] = "ERR:" + err.Error()
				return
			}
			p := map[string]any{}
			if err := d.Apply(ctx, p); err != nil {
				resSame[idx] = "ERR:" + err.Error()
				return
			}
			gotL, _ := p["launcher"].(string)
			gotM, _ := p["model"].(string)
			if LauncherProvider(gotL) != b.Provider {
				resSame[idx] = fmt.Sprintf("DRIFT:%s->%s", b.Provider, gotL)
				return
			}
			resSame[idx] = gotL + "/" + gotM
		}(i)
	}
	resolvedSameWG.Wait()
	close(applySame)
	wgSame.Wait()
	opusCount, sonnetCount := 0, 0
	for _, r := range resSame {
		switch r {
		case "claude/claude-opus-4-6":
			opusCount++
		case "claude/claude-sonnet-4-5":
			sonnetCount++
		default:
			t.Fatalf("unexpected same-provider Default.resolve->Apply result: %q", r)
		}
	}
	if opusCount != 1 || sonnetCount != workers-1 {
		t.Fatalf("same-provider Default.resolve->Apply must admit 1 probe + %d same-provider backups, got opus=%d sonnet=%d", workers-1, opusCount, sonnetCount)
	}

	// (e) Empty-model default primary (Model: "") is NOT poisoned by a backup explicit model failure on the same provider.
	if res := modelRequest(s, http.MethodPut, PurposeLarkAgent,
		`{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.claude","model":"claude-sonnet-4-5"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT lark.agent default-model primary: %d %s", res.Code, res.Body.String())
	}
	clockMu.Lock()
	*now = now.Add(time.Second)
	tLark := *now
	clockMu.Unlock()
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeLarkAgent, Provider: "launcher.claude", Model: "claude-sonnet-4-5"},
		assistantwire.PurposeFailureUpstream, "503 no_account backup model", "lark-backup-only", tLark, nil,
	)
	pLark := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeLarkAgent, pLark); err != nil {
		t.Fatal(err)
	}
	if pLark["launcher"] != "claude" || pLark["model"] != nil {
		t.Fatalf("backup explicit model failure must not poison empty-model primary on same provider, got %v", pLark)
	}

	// (f) RecordObservedSuccess directly recovers an open launcher cooldown.
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeLarkAgent, Provider: "launcher.claude", Model: ""},
		assistantwire.PurposeFailureUpstream, "503 no_account primary", "lark-primary-down", tLark, nil,
	)
	pLarkDown := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeLarkAgent, pLarkDown); err != nil {
		t.Fatal(err)
	}
	if pLarkDown["launcher"] != "claude" {
		t.Fatalf("unexpected degraded selection: %v", pLarkDown)
	}
	if !s.PurposeHealthState().RecordObservedSuccess(
		PurposeHealthKey{Purpose: PurposeLarkAgent, Provider: "launcher.claude", Model: ""},
		tLark.Add(time.Second), nil,
	) {
		t.Fatalf("RecordObservedSuccess expected recovery=true")
	}
	if s.PurposeHealthState().IsTripped(PurposeHealthKey{Purpose: PurposeLarkAgent, Provider: "launcher.claude", Model: ""}) {
		t.Fatalf("expected circuit closed after RecordObservedSuccess")
	}
}

func TestLauncherFallbacksPreservedAcrossProfileSwitch(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := newLauncherBackupTestHub(t)

	// Save fallbacks on assistant.
	if res := modelRequest(s, http.MethodPut, "assistant",
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT assistant: %d %s", res.Code, res.Body.String())
	}
	// Create a profile changing assistant to claude-sonnet-4-5, apply it, then roll it back.
	if res := request(s, http.MethodPut, "/api/v1/model-profiles/fast",
		`{"revision":0,"name":"Fast","purposes":{"assistant":{"provider":"launcher.claude","model":"claude-sonnet-4-5"}}}`); res.Code != http.StatusOK {
		t.Fatalf("PUT profile: %d %s", res.Code, res.Body.String())
	}
	if res := request(s, http.MethodPost, "/api/v1/model-profiles/fast/apply", ""); res.Code != http.StatusOK {
		t.Fatalf("POST apply profile: %d %s", res.Code, res.Body.String())
	}
	rec, err := s.ModelRecord(ctx, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Binding.Model != "claude-sonnet-4-5" {
		t.Fatalf("profile switch did not update primary model: %+v", rec.Binding)
	}
	fbs := rec.FallbackList()
	if len(fbs) != 1 || fbs[0] != (assistantwire.PurposeFallbackBinding{Provider: "launcher.codex", Model: "gpt-5.4"}) {
		t.Fatalf("profile switch dropped assistant fallbacks: %+v", fbs)
	}
	if res := request(s, http.MethodPost, "/api/v1/model-profiles/rollback", ""); res.Code != http.StatusOK {
		t.Fatalf("POST rollback profile: %d %s", res.Code, res.Body.String())
	}
	recRolled, err := s.ModelRecord(ctx, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	if recRolled.Binding.Model != "claude-opus-4-6" {
		t.Fatalf("profile rollback did not restore primary model: %+v", recRolled.Binding)
	}
	if rolledFbs := recRolled.FallbackList(); len(rolledFbs) != 1 || rolledFbs[0] != fbs[0] {
		t.Fatalf("profile rollback dropped assistant fallbacks: %+v", rolledFbs)
	}
}

func TestLauncherFallbacksAllCooldownSafeDegradation(t *testing.T) {
	ctx := context.Background()
	s, _, now, clockMu := newLauncherBackupTestHub(t)

	if res := modelRequest(s, http.MethodPut, PurposeAgent,
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[`+
			`{"provider":"launcher.codex","model":"gpt-5.4"},`+
			`{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
	}

	// Put all 3 candidates into staggered cooldowns:
	// - claude-b expires soonest (at T+30s, tripped at T+0s)
	// - codex expires next (at T+40s, tripped at T+10s)
	// - claude primary expires latest (at T+50s, tripped at T+20s)
	t0 := *now
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude-b", Model: "claude-sonnet-4-5"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "cd-b", t0, nil,
	)
	clockMu.Lock()
	*now = t0.Add(10 * time.Second)
	t10 := *now
	clockMu.Unlock()
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.codex", Model: "gpt-5.4"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "cd-codex", t10, nil,
	)
	clockMu.Lock()
	*now = t0.Add(20 * time.Second)
	t20 := *now
	clockMu.Unlock()
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "cd-primary", t20, nil,
	)

	// At T+22s, all 3 are cooling down -> must pick claude-b (soonest expiry T+30s), NEVER empty!
	clockMu.Lock()
	*now = t0.Add(22 * time.Second)
	clockMu.Unlock()
	params := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, params); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "claude-b" || params["model"] != "claude-sonnet-4-5" {
		t.Fatalf("all-cooldown exhaustion must pick soonest-expiring candidate claude-b, got %v", params)
	}

	// Hard auth failure on primary vs transient cooldown on backup -> prefer transient-cooling backup!
	s2, _, now2, _ := newLauncherBackupTestHub(t)
	if res := modelRequest(s2, http.MethodPut, PurposeAgent,
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT s2: %d %s", res.Code, res.Body.String())
	}
	s2.RecordHealth(ctx, "server", "claude", HealthResult{
		Err: "401 Unauthorized: invalid token", Agent: "claude", Model: "claude-opus-4-6",
		Source: HealthSourceCheck, Kind: ErrKindAuth, At: *now2,
	})
	s2.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.codex", Model: "gpt-5.4"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "cd-codex-2", *now2, nil,
	)
	params2 := map[string]any{}
	if err := s2.ApplyModel(ctx, PurposeAgent, params2); err != nil {
		t.Fatal(err)
	}
	if params2["launcher"] != "codex" {
		t.Fatalf("hard-broken primary + cooling backup must prefer cooling backup codex, got %v", params2)
	}
}

func TestLauncherFallbacksExplicitModelPickPrecedence(t *testing.T) {
	ctx := context.Background()
	s, f, now, _ := newLauncherBackupTestHub(t)

	if res := modelRequest(s, http.MethodPut, PurposeAgent,
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
	}
	// Trip primary so unpicked calls route to codex.
	s.PurposeHealthState().RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"},
		assistantwire.PurposeFailureUpstream, "503 no_account", "pick-503", *now, nil,
	)
	// Confirm unpicked routes to codex.
	unpicked := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, unpicked); err != nil || unpicked["launcher"] != "codex" {
		t.Fatalf("expected unpicked failover to codex, got %v, err=%v", unpicked, err)
	}

	// 1. ApplyModel with explicit caller launcher MUST NOT be overridden by backup chain.
	explicit := map[string]any{"launcher": "claude", "model": "claude-opus-4-6"}
	if err := s.ApplyModel(ctx, PurposeAgent, explicit); err != nil {
		t.Fatal(err)
	}
	if explicit["launcher"] != "claude" || explicit["model"] != "claude-opus-4-6" {
		t.Fatalf("explicit launcher pick was overridden: %v", explicit)
	}

	// 2. Default.Apply with explicit caller launcher MUST NOT be overridden by backup chain.
	def := s.DefaultOf(PurposeAgent)
	explicitDef := map[string]any{"launcher": "claude", "model": "claude-opus-4-6"}
	if err := def.Apply(ctx, explicitDef); err != nil {
		t.Fatal(err)
	}
	if explicitDef["launcher"] != "claude" || explicitDef["model"] != "claude-opus-4-6" {
		t.Fatalf("Default.Apply overrode explicit pick: %v", explicitDef)
	}

	// 3. PrepareInboxSessionSend with explicit per-session model_pick MUST NOT be overridden by backup chain.
	f.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "s-picked", Assistant: true,
		Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
	})
	if err := s.SetModelPick(ctx, "s-picked", &ModelPick{MachineID: "server", Launcher: "claude", Model: "claude-opus-4-6"}); err != nil {
		t.Fatal(err)
	}
	sendParams := map[string]any{"session_id": "s-picked", "text": "hello"}
	if cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-picked", sendParams); err != nil || cross {
		t.Fatalf("PrepareInboxSessionSend with explicit pick: cross=%v err=%v", cross, err)
	}
	if sendParams["launcher"] != "claude" || sendParams["model"] != "claude-opus-4-6" {
		t.Fatalf("explicit session model_pick was overridden by backup chain: %v", sendParams)
	}
}

func TestLauncherFallbacksDiagnosticsAndSecretHygiene(t *testing.T) {
	ctx := context.Background()
	s, _, now, _ := newLauncherBackupTestHub(t)

	if res := modelRequest(s, http.MethodPut, PurposeAgent,
		`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
	}

	// Trigger 503 no_account carrying a raw secret token, then trigger one failover route.
	s.RecordInboxSessionUpstreamFailure(ctx, "server", proto.Session{
		MachineID: "server", SessionID: "s-diag", Assistant: true,
		Agent: "claude", Launcher: "claude", Model: "claude-opus-4-6",
		TurnError: `API Error: 503 no_account {"api_key":"sk-secret-do-not-leak-999"}`,
		UpdatedAt: *now,
	}, *now)
	params := map[string]any{}
	if err := s.ApplyModel(ctx, PurposeAgent, params); err != nil || params["launcher"] != "codex" {
		t.Fatalf("expected failover to codex, got %v, err=%v", params, err)
	}

	// GET /api/v1/model-config/purposes/inbox.agent surfaces fallbacks, open circuit, active_fallback, status, and zero secrets.
	detailRec := modelRequest(s, http.MethodGet, PurposeAgent, "")
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET detail: %d %s", detailRec.Code, detailRec.Body.String())
	}
	detailRaw := detailRec.Body.String()
	if strings.Contains(detailRaw, "sk-secret-do-not-leak-999") {
		t.Fatalf("purpose detail leaked raw secret: %s", detailRaw)
	}
	var detail struct {
		Purpose ModelPurpose `json:"purpose"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	p := detail.Purpose
	if len(p.Fallbacks) != 1 || p.Fallbacks[0].Provider != "launcher.codex" {
		t.Fatalf("expected fallbacks in purpose detail, got %+v", p.Fallbacks)
	}
	if p.Circuit == nil || p.Circuit.State != assistantwire.PurposeCircuitOpen ||
		p.Circuit.ActiveFallback != "launcher.codex/gpt-5.4" ||
		p.Circuit.FallbackRoutes != 1 || p.Circuit.OpenUntil.IsZero() {
		t.Fatalf("unexpected purpose circuit diagnostics: %+v", p.Circuit)
	}
	if p.Status == ModelUnverified || p.Status == "" {
		t.Fatalf("expected open-fallback diagnostic status on purpose, got %q", p.Status)
	}

	// GET /api/v1/model-config/health?purpose=inbox.agent also surfaces sanitized records + fallbacks.
	hRec := httptest.NewRecorder()
	hReq := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose=inbox.agent", nil)
	hReq.Header.Set("X-Persona-Role", "full")
	s.host.(http.Handler).ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("GET health: %d %s", hRec.Code, hRec.Body.String())
	}
	if strings.Contains(hRec.Body.String(), "sk-secret-do-not-leak-999") {
		t.Fatalf("health endpoint leaked raw secret: %s", hRec.Body.String())
	}
	var hResp assistantwire.PurposeHealthResponse
	if err := json.Unmarshal(hRec.Body.Bytes(), &hResp); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if len(hResp.Records) != 1 || hResp.Records[0].State != assistantwire.PurposeCircuitOpen ||
		hResp.Records[0].ActiveFallback != "launcher.codex/gpt-5.4" || len(hResp.Fallbacks[PurposeAgent]) != 1 {
		t.Fatalf("unexpected health response: %+v", hResp)
	}
}

func TestLauncherFallbacksReviewRegressions(t *testing.T) {
	ctx := context.Background()

	t.Run("P1_1_explicit_model_or_orchestrator_not_overridden_by_backup", func(t *testing.T) {
		s, _, now, _ := newLauncherBackupTestHub(t)
		if res := modelRequest(s, http.MethodPut, PurposeAgent,
			`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}
		s.PurposeHealthState().RecordObservedFailure(
			PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"},
			assistantwire.PurposeFailureUpstream, "503 no_account", "p1-1", *now, nil,
		)

		// Explicit model without launcher must keep primary launcher (claude), NEVER cross-engine to codex!
		pModel := map[string]any{"model": "claude-sonnet-4-5"}
		if err := s.ApplyModel(ctx, PurposeAgent, pModel); err != nil {
			t.Fatal(err)
		}
		if pModel["launcher"] != "claude" || pModel["model"] != "claude-sonnet-4-5" {
			t.Fatalf("explicit model triggered cross-engine failover: %v", pModel)
		}

		// Same on Default.Apply.
		pDefModel := map[string]any{"model": "claude-sonnet-4-5"}
		if err := s.DefaultOf(PurposeAgent).Apply(ctx, pDefModel); err != nil {
			t.Fatal(err)
		}
		if pDefModel["launcher"] != "claude" || pDefModel["model"] != "claude-sonnet-4-5" {
			t.Fatalf("Default.Apply with explicit model triggered failover: %v", pDefModel)
		}

		// Explicit orchestrator without launcher must also keep primary launcher (agy), NEVER failover to codex!
		if res := modelRequest(s, http.MethodPut, "assistant",
			`{"revision":0,"provider":"launcher.agy","model":"gemini-pro-orchestrator-neon","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT assistant agy: %d %s", res.Code, res.Body.String())
		}
		s.PurposeHealthState().RecordObservedFailure(
			PurposeHealthKey{Purpose: "assistant", Provider: "launcher.agy", Model: "gemini-pro-orchestrator-neon"},
			assistantwire.PurposeFailureUpstream, "503 no_account", "p1-1-orch", *now, nil,
		)
		pOrch := map[string]any{"orchestrator": proto.OrchestratorConfig{Planner: "gemini-4-neon-high"}}
		if err := s.ApplyModel(ctx, "assistant", pOrch); err != nil {
			t.Fatal(err)
		}
		if pOrch["launcher"] != "agy" {
			t.Fatalf("explicit orchestrator triggered cross-engine failover: %v", pOrch)
		}
	})

	t.Run("P1_3_multi_machine_poolMachine_and_param_resolution", func(t *testing.T) {
		s, _, _, _ := newLauncherBackupTestHub(t)
		if res := modelRequest(s, http.MethodPut, PurposeAgent,
			`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}
		// ApplyModel with WithPoolMachine(ctx, "box-b") (box-b has codex/claude-b, NOT claude).
		pPool := map[string]any{}
		if err := s.ApplyModel(WithPoolMachine(ctx, "box-b"), PurposeAgent, pPool); err != nil {
			t.Fatal(err)
		}
		if pPool["launcher"] != "codex" {
			t.Fatalf("ApplyModel WithPoolMachine(box-b) expected codex failover, got %v", pPool)
		}
		// Default.Apply with params["machine_id"] = "box-b" on agent.new.
		if res := modelRequest(s, http.MethodPut, "agent.new",
			`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT agent.new: %d %s", res.Code, res.Body.String())
		}
		pDef := map[string]any{"machine_id": "box-b"}
		if err := s.DefaultOf("agent.new").Apply(ctx, pDef); err != nil {
			t.Fatal(err)
		}
		if pDef["launcher"] != "codex" {
			t.Fatalf("Default.Apply with machine_id=box-b expected codex failover, got %v", pDef)
		}
	})

	t.Run("P1_4_healthy_hidden_primary_not_misjudged_unavailable", func(t *testing.T) {
		s, _, _, _ := newLauncherBackupTestHub(t)
		if res := modelRequest(s, http.MethodPut, "assistant",
			`{"revision":0,"provider":"launcher.claude-b","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT assistant: %d %s", res.Code, res.Body.String())
		}
		// Hide primary launcher claude-b (#4659: hiding must NOT break an already-configured healthy primary).
		if err := s.host.Store().PutSetting(ctx, LaunchersHiddenKey, []string{"claude-b"}); err != nil {
			t.Fatal(err)
		}
		params := map[string]any{}
		if err := s.ApplyModel(ctx, "assistant", params); err != nil {
			t.Fatal(err)
		}
		if params["launcher"] != "claude-b" || params["model"] != "claude-opus-4-6" {
			t.Fatalf("healthy hidden primary was misjudged unavailable: %v", params)
		}
	})

	t.Run("P1_5_stale_RecordHealth_probe_and_notInTerminal_never_clear_cooldown", func(t *testing.T) {
		s, _, now, clockMu := newLauncherBackupTestHub(t)
		if res := modelRequest(s, http.MethodPut, PurposeAgent,
			`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}
		// T=0: initial health record (snapshot observed before probe started).
		t0 := *now
		obs := s.RecordHealth(ctx, "server", "claude", HealthResult{
			Ok: true, Agent: "claude", Model: "claude-opus-4-6", Source: HealthSourceCheck, At: t0,
		})
		// T=5s: 503 no_account opens cooldown and updates LauncherHealth.Rev.
		clockMu.Lock()
		*now = t0.Add(5 * time.Second)
		t5 := *now
		clockMu.Unlock()
		s.RecordInboxSessionUpstreamFailure(ctx, "server", proto.Session{
			MachineID: "server", SessionID: "s-t5", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-opus-4-6",
			TurnError: "API Error: 503 no_account", UpdatedAt: t5,
		}, t5)
		key := PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"}
		if !s.PurposeHealthState().IsTripped(key) {
			t.Fatal("expected primary circuit open at T=5s")
		}
		// Stale probe initiated at T=0 arrives with r.Observed == &obs and zero r.At -> MUST NOT clear cooldown!
		s.RecordHealth(ctx, "server", "claude", HealthResult{
			Ok: true, Agent: "claude", Model: "claude-opus-4-6", Source: HealthSourceCheck, Observed: &obs,
		})
		if !s.PurposeHealthState().IsTripped(key) {
			t.Fatal("stale RecordHealth probe cleared active 503 cooldown")
		}

		// notInTerminal early return also MUST NOT clear cooldown on another launcher (claude-b).
		if res := modelRequest(s, http.MethodPut, PurposeLarkAgent,
			`{"revision":0,"provider":"launcher.claude-b","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT lark.agent: %d %s", res.Code, res.Body.String())
		}
		s.RecordHealth(ctx, "server", "claude-b", HealthResult{
			Err: "command not found in terminal", Agent: "claude", Model: "claude-opus-4-6",
			Source: HealthSourceStart, Kind: ErrKindNotInTerminal, At: t5,
		})
		keyB := PurposeHealthKey{Purpose: PurposeLarkAgent, Provider: "launcher.claude-b", Model: "claude-opus-4-6"}
		s.PurposeHealthState().RecordObservedFailure(keyB, assistantwire.PurposeFailureUpstream, "503 no_account", "nit-503", t5, nil)
		s.RecordHealth(ctx, "server", "claude-b", HealthResult{
			Ok: true, Agent: "claude", Model: "claude-opus-4-6", Source: HealthSourceCheck,
		})
		if !s.PurposeHealthState().IsTripped(keyB) {
			t.Fatal("notInTerminal early-return RecordHealth cleared active cooldown")
		}
	})

	t.Run("P1_6_empty_model_and_named_model_strict_isolation", func(t *testing.T) {
		s, _, now, clockMu := newLauncherBackupTestHub(t)
		// (a) Explicit primary (claude/opus) + empty-model backup (claude/""):
		// primary 503 failure must NOT poison empty-model backup on same provider!
		if res := modelRequest(s, http.MethodPut, PurposeAgent,
			`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.claude"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}
		primaryKey := PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"}
		s.PurposeHealthState().RecordObservedFailure(primaryKey, assistantwire.PurposeFailureUpstream, "503 no_account", "p1-6-a", *now, nil)
		params := map[string]any{}
		if err := s.ApplyModel(ctx, PurposeAgent, params); err != nil {
			t.Fatal(err)
		}
		if params["launcher"] != "claude" || params["model"] != nil {
			t.Fatalf("primary failure poisoned empty-model backup: got %v", params)
		}
		// Empty-model success MUST NOT clear explicit-model cooldown!
		clockMu.Lock()
		*now = now.Add(time.Second)
		t1 := *now
		clockMu.Unlock()
		s.PurposeHealthState().RecordObservedProviderSuccess("launcher.claude", "", t1, nil)
		if !s.PurposeHealthState().IsTripped(primaryKey) {
			t.Fatal("empty-model success must not clear explicit-model cooldown")
		}

		// (b) Empty-model primary (claude/"") + explicit backup (claude/sonnet):
		// backup success (claude-sonnet-4-5) MUST NOT clear empty-model primary cooldown (zero ping-pong)!
		if res := modelRequest(s, http.MethodPut, PurposeLarkAgent,
			`{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.claude","model":"claude-sonnet-4-5"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT lark.agent: %d %s", res.Code, res.Body.String())
		}
		emptyPrimaryKey := PurposeHealthKey{Purpose: PurposeLarkAgent, Provider: "launcher.claude", Model: ""}
		s.PurposeHealthState().RecordObservedFailure(emptyPrimaryKey, assistantwire.PurposeFailureUpstream, "503 no_account", "p1-6-b", t1, nil)
		s.PurposeHealthState().RecordObservedProviderSuccess("launcher.claude", "claude-sonnet-4-5", t1.Add(time.Second), nil)
		if !s.PurposeHealthState().IsTripped(emptyPrimaryKey) {
			t.Fatal("named backup model success cleared empty-model primary cooldown (ping-pong regression)")
		}
	})

	t.Run("P1_7_RecordObservedFailure_state_machine_guards", func(t *testing.T) {
		s, _, now, clockMu := newLauncherBackupTestHub(t)
		book := s.PurposeHealthState()
		if res := modelRequest(s, http.MethodPut, PurposeAgent,
			`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}
		key := PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"}
		t0 := *now

		// (a) Non-transient auth/other error with "52900" or "529" must NEVER trip cooldown.
		book.RecordObservedFailure(key, assistantwire.PurposeFailureAuth, "error 52900 unauthorized 529", "auth-529", t0, nil)
		if book.IsTripped(key) {
			t.Fatal("PurposeFailureAuth must never trip launcher cooldown")
		}
		// (b) 429 rate_limit with "52900" in request id must NOT match status token "529" as immediate cooldown.
		book.RecordObservedFailure(key, assistantwire.PurposeFailureRateLimit, "429 rate_limit req_id=52900", "rl-52900", t0, nil)
		if book.IsTripped(key) {
			t.Fatal("429 containing 52900 must not be misclassified as immediate 529")
		}
		// Reset by advancing past streak window and recording an expired historical failure (now - 10m):
		// must NOT inflate observedStreak for a subsequent fresh failure!
		clockMu.Lock()
		*now = t0.Add(20 * time.Minute)
		t20 := *now
		clockMu.Unlock()
		book.RecordObservedFailure(key, assistantwire.PurposeFailureUpstream, "503 no_account old", "hist-old", t20.Add(-10*time.Minute), nil)
		if book.IsTripped(key) {
			t.Fatal("expired historical failure must not open cooldown")
		}
		book.RecordObservedFailure(key, assistantwire.PurposeFailureUpstream, "503 no_account fresh", "fresh-1", t20, nil)
		snap1 := book.PurposeSnapshot(key.Purpose, key.Provider, key.Model)
		if snap1 == nil || snap1.OpenUntil.Sub(t20) != LauncherCooldownInitial {
			t.Fatalf("historical failure inflated fresh backoff: got %v, want %v", snap1.OpenUntil.Sub(t20), LauncherCooldownInitial)
		}

		// (c) Enter HalfOpen probe at T+31s: late failure predating probeStartedAt & auth error must NOT abort probe!
		clockMu.Lock()
		*now = t20.Add(LauncherCooldownInitial + time.Second)
		probeStart := *now
		clockMu.Unlock()
		pProbe := map[string]any{}
		if err := s.ApplyModel(ctx, PurposeAgent, pProbe); err != nil || pProbe["launcher"] != "claude" {
			t.Fatalf("expected half-open probe on claude, got %v, err=%v", pProbe, err)
		}
		book.RecordObservedFailure(key, assistantwire.PurposeFailureUpstream, "503 late pre-probe", "late-pre-probe", probeStart.Add(-5*time.Second), nil)
		book.RecordObservedFailure(key, assistantwire.PurposeFailureAuth, "401 bad key", "probe-auth", probeStart.Add(time.Second), nil)
		if snapP := book.PurposeSnapshot(key.Purpose, key.Provider, key.Model); snapP == nil || snapP.State != assistantwire.PurposeCircuitHalfOpen {
			t.Fatalf("pre-probe failure or auth error aborted active half-open probe: %+v", snapP)
		}

		// (d) After >15m quiet window, first probe enters HalfOpen and fails -> streak resets to 30s (not 60s/5m)!
		// First fail probe now so streak escalates to 2 (60s).
		book.RecordObservedFailure(key, assistantwire.PurposeFailureUpstream, "503 probe fail", "probe-fail-escalate", probeStart.Add(2*time.Second), nil)
		if snapEsc := book.PurposeSnapshot(key.Purpose, key.Provider, key.Model); snapEsc == nil || snapEsc.OpenUntil.Sub(probeStart) != 60*time.Second {
			t.Fatalf("expected escalated 60s cooldown, got %+v", snapEsc)
		}
		// Now stay quiet for 2 hours, then probe (Open -> HalfOpen) and fail -> MUST reset to 30s!
		clockMu.Lock()
		*now = probeStart.Add(2 * time.Hour)
		tQuiet := *now
		clockMu.Unlock()
		pQuiet := map[string]any{}
		if err := s.ApplyModel(ctx, PurposeAgent, pQuiet); err != nil || pQuiet["launcher"] != "claude" {
			t.Fatalf("expected probe after 2h quiet, got %v, err=%v", pQuiet, err)
		}
		book.RecordObservedFailure(key, assistantwire.PurposeFailureUpstream, "503 after quiet", "after-quiet", tQuiet, nil)
		if snapReset := book.PurposeSnapshot(key.Purpose, key.Provider, key.Model); snapReset == nil || snapReset.OpenUntil.Sub(tQuiet) != LauncherCooldownInitial {
			t.Fatalf("expected backoff reset to %v after 2h quiet HalfOpen fail, got %v", LauncherCooldownInitial, snapReset.OpenUntil.Sub(tQuiet))
		}
	})

	t.Run("P2_1_and_P2_2_alias_and_cross_purpose_upstream_recovery", func(t *testing.T) {
		s, _, now, clockMu := newLauncherBackupTestHub(t)
		for _, id := range []string{PurposeAgent, "assistant"} {
			if res := modelRequest(s, http.MethodPut, id,
				`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
				t.Fatalf("PUT %s: %d %s", id, res.Code, res.Body.String())
			}
		}
		t0 := *now
		// inbox.agent records 503 no_account (sets LauncherHealth ErrKindUpstream on claude for claude-opus-4-6).
		s.RecordInboxSessionUpstreamFailure(ctx, "server", proto.Session{
			MachineID: "server", SessionID: "s-xpurp", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-opus-4-6",
			TurnError: "API Error: 503 no_account", UpdatedAt: t0,
		}, t0)
		// Sibling purpose assistant currently fails over to codex because of LauncherHealth ErrKindUpstream.
		pAsst1 := map[string]any{}
		if err := s.ApplyModel(ctx, "assistant", pAsst1); err != nil || pAsst1["launcher"] != "codex" {
			t.Fatalf("assistant expected codex while ErrKindUpstream active, got %v, err=%v", pAsst1, err)
		}
		// T+35s: clean ObserveSessionTurn with vendor-prefixed/context-suffixed model ("anthropic/claude-opus-4-6[1m]")
		// and RequestedModel recovers inbox.agent AND makes recovery visible to sibling assistant!
		clockMu.Lock()
		*now = t0.Add(35 * time.Second)
		t35 := *now
		clockMu.Unlock()
		s.ObserveSessionTurn(ctx, "server", proto.Session{
			MachineID: "server", SessionID: "s-probe-alias", Assistant: true,
			Status: proto.StatusDone, Agent: "claude", Launcher: "claude",
			Model: "claude-opus-4-6[1m]", RequestedModel: strPtr("anthropic/claude-opus-4-6"),
			LastText: "recovered", UpdatedAt: t35,
		}, "", assistantwire.TriageConfig{}, t35)
		if s.PurposeHealthState().IsTripped(PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"}) {
			t.Fatal("alias/variant ObserveSessionTurn failed to recover inbox.agent circuit")
		}
		// Sibling assistant (which had no PurposeHealthEntry of its own) must immediately return to claude!
		pAsst2 := map[string]any{}
		if err := s.ApplyModel(ctx, "assistant", pAsst2); err != nil || pAsst2["launcher"] != "claude" {
			t.Fatalf("sibling purpose assistant remained pinned to backup after cross-purpose recovery: %v (err=%v)", pAsst2, err)
		}
	})

	t.Run("P2_3_ImportHideFacts_tracks_task_backup_provider", func(t *testing.T) {
		s, _, _, _ := newLauncherBackupTestHub(t)
		fbs := []assistantwire.PurposeFallbackBinding{{Provider: "launcher.claude-b", Model: "claude-sonnet-4-5"}}
		if err := s.host.Store().PutSetting(ctx, ModelRecordKey("task.morning"), ModelRecord{
			Revision:  1,
			Binding:   assistantwire.ModelBinding{Provider: "launcher.claude"},
			Fallbacks: &fbs,
		}); err != nil {
			t.Fatal(err)
		}
		facts, err := s.ImportHideFacts(ctx, "server", s.ZshrcLaunchers(ctx, false), s.StoredLaunchers(ctx))
		if err != nil {
			t.Fatal(err)
		}
		foundBackup := false
		for _, tl := range facts.tasks {
			if tl.provider == "launcher.claude-b" {
				foundBackup = true
				break
			}
		}
		if !foundBackup {
			t.Fatalf("ImportHideFacts omitted task backup provider launcher.claude-b: %+v", facts.tasks)
		}
	})

	t.Run("P2_4_sparse_persistence_invariants", func(t *testing.T) {
		s, _, _, _ := newLauncherBackupTestHub(t)
		putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "combo-fb", Kind: proto.KindFallback,
			Fallbacks: []proto.FallbackTarget{{Provider: "launcher.claude"}},
		}})

		// (a) Disabling review.code (provider: null without fallbacks) auto-clears Fallbacks.
		if res := modelRequest(s, http.MethodPut, PurposeReviewCode,
			`{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT review.code: %d %s", res.Code, res.Body.String())
		}
		if res := modelRequest(s, http.MethodPatch, PurposeReviewCode, `{"revision":1,"provider":null}`); res.Code != http.StatusOK {
			t.Fatalf("disable review.code: %d %s", res.Code, res.Body.String())
		}
		if rec, err := s.ModelRecord(ctx, PurposeReviewCode); err != nil || rec.Fallbacks != nil {
			t.Fatalf("disabling review.code must auto-clear fallbacks, got %+v, err=%v", rec.Fallbacks, err)
		}

		// (b) Reject saving non-empty fallbacks when primary is a composite kind="fallback" provider.
		if res := modelRequest(s, http.MethodPut, "assistant",
			`{"revision":0,"provider":"launcher.combo-fb","fallbacks":[{"provider":"launcher.codex"}]}`); res.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 saving fallbacks on KindFallback primary, got %d %s", res.Code, res.Body.String())
		}

		// (c) Sparse PATCH moving primary onto an existing backup auto-deduplicates so GET -> PUT round-trips 200 OK!
		if res := modelRequest(s, http.MethodPut, PurposeAgent,
			`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"},{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}
		if res := modelRequest(s, http.MethodPatch, PurposeAgent,
			`{"revision":1,"provider":"launcher.codex","model":"gpt-5.4"}`); res.Code != http.StatusOK {
			t.Fatalf("sparse PATCH primary to backup: %d %s", res.Code, res.Body.String())
		}
		pAfter := purposeOf(t, s, PurposeAgent)
		if len(pAfter.Fallbacks) != 1 || pAfter.Fallbacks[0].Provider != "launcher.claude-b" {
			t.Fatalf("sparse primary collision must deduplicate fallbacks, got %+v", pAfter.Fallbacks)
		}
		roundTripBody, _ := json.Marshal(map[string]any{
			"revision":  pAfter.Revision,
			"provider":  pAfter.Override.Provider,
			"model":     pAfter.Override.Model,
			"fallbacks": pAfter.Fallbacks,
		})
		if res := modelRequest(s, http.MethodPut, PurposeAgent, string(roundTripBody)); res.Code != http.StatusOK {
			t.Fatalf("GET->PUT round-trip after sparse primary collision failed: %d %s", res.Code, res.Body.String())
		}
	})

	t.Run("P3_1_to_P3_5_polish_invariants", func(t *testing.T) {
		s, _, now, clockMu := newLauncherBackupTestHub(t)

		// P3-5: Empty backup default emits ZERO alerts and keeps GET status == ModelUnverified.
		if res := modelRequest(s, http.MethodPut, PurposeAgent,
			`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6"}`); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent no backups: %d %s", res.Code, res.Body.String())
		}
		s.PurposeHealthState().RecordObservedFailure(
			PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"},
			assistantwire.PurposeFailureUpstream, "503 no_account", "p3-5-no-fb", *now, nil,
		)
		if alerts := s.PurposeHealthState().RecentAlerts(PurposeAgent); len(alerts) != 0 {
			t.Fatalf("empty backup default must emit 0 alerts, got %+v", alerts)
		}
		if pNoFB := purposeOf(t, s, PurposeAgent); pNoFB.Status != ModelUnverified {
			t.Fatalf("empty backup default must keep Status=%q, got %q", ModelUnverified, pNoFB.Status)
		}

		// P3-1: hasProviderModelCooling uses launcher probe timeout (2m) & SameLauncherModel.
		clockMu.Lock()
		*now = now.Add(LauncherCooldownInitial + time.Second)
		clockMu.Unlock()
		_, _, _, _, _, _ = s.PurposeHealthState().AcquireLauncher(PurposeAgent, "launcher.claude", "claude-opus-4-6", nil)
		if !s.PurposeHealthState().hasProviderModelCooling("launcher.claude", "anthropic/claude-opus-4-6") {
			t.Fatal("hasProviderModelCooling should match via SameLauncherModel during 2m launcher probe")
		}
		clockMu.Lock()
		*now = now.Add(launcherProbeTimeoutDefault + time.Second)
		clockMu.Unlock()
		if s.PurposeHealthState().hasProviderModelCooling("launcher.claude", "claude-opus-4-6") {
			t.Fatal("hasProviderModelCooling must honor 2m launcher probe timeout (not 5m API timeout)")
		}

		// P3-2: LauncherPurposeSnapshot excludes configured same-provider backup models when primary has Model == "".
		if res := modelRequest(s, http.MethodPut, PurposeLarkAgent,
			`{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":"launcher.claude","model":"claude-sonnet-4-5"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT lark.agent: %d %s", res.Code, res.Body.String())
		}
		s.PurposeHealthState().RecordObservedFailure(
			PurposeHealthKey{Purpose: PurposeLarkAgent, Provider: "launcher.claude", Model: "claude-sonnet-4-5"},
			assistantwire.PurposeFailureUpstream, "503 backup only", "p3-2-backup", *now, nil,
		)
		if pLark := purposeOf(t, s, PurposeLarkAgent); pLark.Circuit != nil || pLark.Status != ModelUnverified {
			t.Fatalf("backup-only failure must not surface as primary circuit open: circuit=%+v status=%q", pLark.Circuit, pLark.Status)
		}

		// P3-3: LauncherCandidates filters incompatible inherited backups (meeting.room drops codex from assistant).
		if res := modelRequest(s, http.MethodPut, "assistant",
			`{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"},{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`); res.Code != http.StatusOK {
			t.Fatalf("PUT assistant: %d %s", res.Code, res.Body.String())
		}
		roomCands, err := s.LauncherCandidates(ctx, kb.PurposeMeetingRoom)
		if err != nil {
			t.Fatal(err)
		}
		if len(roomCands) != 2 || roomCands[0].Provider != "launcher.claude" || roomCands[1].Provider != "launcher.claude-b" {
			t.Fatalf("LauncherCandidates(meeting.room) must filter incompatible codex, got %+v", roomCands)
		}

		// P3-4: Child with explicit Pool and no own Fallbacks must NOT inherit parent's Fallbacks.
		poolID := proto.ExecutionPoolID("pool-own")
		recSup := modelRecordOf(t, s, PurposeSupervise)
		if err := s.WriteModelRecord(ctx, PurposeSupervise, recSup.Revision, assistantwire.ModelBinding{}, nil, false, &poolID); err != nil {
			t.Fatal(err)
		}
		supCands, err := s.LauncherCandidates(ctx, PurposeSupervise)
		if err != nil {
			t.Fatal(err)
		}
		if len(supCands) != 1 {
			t.Fatalf("child with explicit Pool must not inherit parent fallbacks, got %+v", supCands)
		}
	})
}
