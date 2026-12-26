package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxAgentAgyProfile(t *testing.T) {
	s, f, _ := modelService(t)
	backup := proto.Launcher{
		Name: "agy@backup", Agent: "agy", Source: proto.AgyProfileSource,
		ProfileID: "backup", QuotaScope: "agy-profile:backup", IsolationMode: "file",
		Assistant: true, ModelRun: true, BuiltinCompanion: true, InboxPolicy: true,
	}
	unverified := backup
	unverified.Name, unverified.ProfileID, unverified.QuotaScope = "agy@other", "other", "agy-profile:other"
	unverified.InboxPolicy = false
	external := backup
	external.Name, external.ProfileID, external.QuotaScope = "agy@external", "external", "agy-profile:external"
	external.BuiltinCompanion = false
	mismatched := backup
	mismatched.Name = "agy@mismatch"
	f.launcherList = []proto.Launcher{
		backup, unverified, external, mismatched,
		{Name: "agy-script", Source: "path", Agent: "agy", Assistant: true},
		{Name: "agy@shell", Source: "zshrc", Agent: "claude"},
	}
	f.answerNode(assistantwire.DeviceLaunchersModelCheck, func(string, json.RawMessage) (any, error) {
		return map[string]string{"agent": "agy"}, nil
	})
	want := assistantwire.ModelBinding{Provider: "launcher.agy@backup", Model: "gemini-4-neon-medium"}
	setModel(t, s, "agent.new", want)
	p := purposeOf(t, s, PurposeAgent)
	if !slices.Contains(p.ProviderIDs, want.Provider) {
		t.Fatalf("missing backup profile in %v", p.ProviderIDs)
	}
	for _, bad := range []string{"launcher.agy@other", "launcher.agy@external", "launcher.agy@mismatch", "launcher.agy-script", "launcher.agy@shell"} {
		if slices.Contains(p.ProviderIDs, bad) {
			t.Errorf("offered %s", bad)
		}
		w := modelRequest(s, http.MethodPatch, PurposeAgent, `{"revision":0,"provider":"`+bad+`"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("accepted %s: %d %s", bad, w.Code, w.Body.String())
		}
	}
	for _, body := range []string{
		`{"revision":0,"provider":"launcher.agy@backup","model":"gemini-4-neon-medium"}`,
		`{"revision":1,"provider":null}`,
	} {
		w := modelRequest(s, http.MethodPatch, PurposeAgent, body)
		if w.Code != http.StatusOK {
			t.Fatalf("patch %s: %d %s", body, w.Code, w.Body.String())
		}
		got := purposeOf(t, s, PurposeAgent)
		if got.ProviderIncompatible || got.Effective.Provider != want.Provider || got.Effective.Model != want.Model {
			t.Fatalf("patch %s: effective %+v, status %s", body, got.Effective, got.Status)
		}
	}
	if got := modelRecordOf(t, s, PurposeAgent).Binding; got != (assistantwire.ModelBinding{}) {
		t.Fatalf("clearing the provider retained an override: %+v", got)
	}
}

func TestLaunchersRouteInboxAgentPurpose(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := t.Context()

	extLauncher := proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef"
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "builtin", Assistant: true, InboxPolicy: true},
		{Name: "codex", Agent: "codex", Source: "zshrc", Assistant: true, InboxPolicy: true},
		{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true, InboxPolicy: true},
		{Name: "agy-no-policy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true, InboxPolicy: false},
		{Name: "cursor", Agent: "cursor", Source: "zshrc"},
		{Name: extLauncher, Source: proto.ExternalLauncherSource, External: &proto.ExternalLauncher{ID: "0123456789abcdef0123456789abcdef", Name: "External Bot"}},
	}

	// Mark codex unhealthy so it moves to unavailable with a health reason.
	resets := time.Now().Add(time.Hour)
	s.RecordHealth(ctx, "server", "codex", HealthResult{
		Err: "usage limit reached", Source: HealthSourceSession, Kind: ErrKindUsageLimit, ResetsAt: &resets,
	})

	// Configure a profile with tiers referencing valid inbox launchers and one non-inbox launcher.
	if err := s.host.Store().PutSetting(ctx, ModelProfilesKey, ModelProfiles{
		Revision: 1,
		Profiles: []ModelProfile{{
			ID: "p-inbox", Name: "Work",
			Tiers: map[string]ModelTier{
				"core":   {Launcher: "claude", Model: "claude-sonnet-4-6", Effort: "medium"},
				"agy":    {Launcher: "agy", Model: "claude-opus-4-6", Effort: "high"},
				"unsafe": {Launcher: "agy-no-policy", Model: "claude-sonnet-4-6"},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.host.Store().PutSetting(ctx, ModelProfileStateKey, ModelProfileState{Active: "p-inbox"}); err != nil {
		t.Fatal(err)
	}
	setModel(t, s, PurposeAgent, assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-4-6"})

	r := request(s, http.MethodGet, "/api/v1/machines/server/launchers?purpose="+PurposeAgent, "")
	if r.Code != http.StatusOK {
		t.Fatalf("GET launchers?purpose=inbox.agent = %d: %s", r.Code, r.Body.String())
	}

	var body struct {
		Launchers []struct {
			Name string `json:"name"`
		} `json:"launchers"`
		Unavailable []struct {
			Name   string `json:"name"`
			Code   string `json:"code"`
			Reason string `json:"reason"`
		} `json:"unavailable"`
		Default      map[string]any `json:"default"`
		DefaultOpens map[string]any `json:"default_opens"`
		Tiers        []struct {
			Name     string `json:"name"`
			Launcher string `json:"launcher"`
		} `json:"tiers"`
		TiersProfile map[string]string `json:"tiers_profile"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v\n%s", err, r.Body.String())
	}

	// Only claude and agy (InboxPolicy=true) should be in usable launchers; codex is unhealthy;
	// agy-no-policy, trae_cli, and external:bot are incompatible with OriginInbox.
	gotUsable := map[string]bool{}
	for _, l := range body.Launchers {
		gotUsable[l.Name] = true
	}
	if !gotUsable["claude"] || !gotUsable["agy"] || gotUsable["codex"] || gotUsable["agy-no-policy"] || gotUsable["cursor"] || gotUsable[extLauncher] {
		t.Fatalf("unexpected usable launchers: %+v", body.Launchers)
	}

	// Unavailable must include both inbox-incompatible launchers AND unhealthy codex.
	unavailByName := map[string]struct{ code, reason string }{}
	for _, u := range body.Unavailable {
		unavailByName[u.Name] = struct{ code, reason string }{u.Code, u.Reason}
	}
	if _, ok := unavailByName["codex"]; !ok {
		t.Fatalf("expected unhealthy codex in unavailable, got %+v", body.Unavailable)
	}
	if u, ok := unavailByName["agy-no-policy"]; !ok || u.code != proto.CodeLauncherIncompatible || u.reason == "" {
		t.Fatalf("expected agy-no-policy in unavailable with launcher_incompatible, got %+v", body.Unavailable)
	}
	if u, ok := unavailByName["cursor"]; !ok || u.code != proto.CodeLauncherIncompatible {
		t.Fatalf("expected cursor in unavailable with launcher_incompatible, got %+v", body.Unavailable)
	}

	// Tiers must include core and agy, and must NOT leak agy-no-policy.
	tierNames := map[string]bool{}
	for _, tier := range body.Tiers {
		tierNames[tier.Name] = true
	}
	if !tierNames["core"] || !tierNames["agy"] || tierNames["unsafe"] {
		t.Fatalf("unexpected tiers: %+v", body.Tiers)
	}
	if body.TiersProfile["id"] != "p-inbox" {
		t.Fatalf("tiers_profile = %+v", body.TiersProfile)
	}
	if body.Default["provider"] != "claude" || body.Default["model"] != "claude-sonnet-4-6" {
		t.Fatalf("default = %+v", body.Default)
	}
	if body.DefaultOpens != nil {
		t.Fatalf("inbox.agent picker must not emit default_opens, got %+v", body.DefaultOpens)
	}
}

func TestModelPickRefusalEnforcesInboxPolicy(t *testing.T) {
	s, f, _ := modelService(t)
	extLauncher := proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef"
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "builtin", Assistant: true, InboxPolicy: true},
		{Name: "agy-no-policy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true, InboxPolicy: false},
		{Name: "cursor", Agent: "cursor", Source: "zshrc"},
		{Name: extLauncher, Source: proto.ExternalLauncherSource, External: &proto.ExternalLauncher{ID: "0123456789abcdef0123456789abcdef", Name: "External Bot"}},
	}

	inboxCtx := context.WithValue(t.Context(), InboxAssistantFitKey{}, true)

	if err := s.ModelPickRefusal(inboxCtx, "server", "claude", i18n.En, false); err != nil {
		t.Fatalf("claude should be allowed for inbox drafting: %v", err)
	}
	for _, bad := range []string{"agy-no-policy", "cursor", extLauncher} {
		err := s.ModelPickRefusal(inboxCtx, "server", bad, i18n.En, false)
		var pe *PickError
		if !errors.As(err, &pe) || pe.Status != http.StatusBadRequest {
			t.Fatalf("ModelPickRefusal(%q) = %v, want 400 *PickError", bad, err)
		}
	}
}
