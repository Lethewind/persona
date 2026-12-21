package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func seedDiscoveredLaunchers(t *testing.T, ctx context.Context, store assistant.Store, launchers map[string][]proto.Launcher) {
	t.Helper()
	if err := store.PutSetting(ctx, models.LaunchersZshrcKey, launchers); err != nil {
		t.Fatalf("seed %s: %v", models.LaunchersZshrcKey, err)
	}
}

func getDiscoveredHTTP(t *testing.T, s *assistant.Service) proto.DiscoveredToolsResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/execution/discovered", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/execution/discovered status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out proto.DiscoveredToolsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode discovered tools response: %v", err)
	}
	return out
}

func toolResultText(r proto.ToolResult) string {
	var parts []string
	for _, c := range r.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestPersonaSettingsDiscoveredOptInPhoneApprovalLifecycle(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	seedDiscoveredLaunchers(t, ctx, store, map[string][]proto.Launcher{
		"server": {
			{Name: "claude", Agent: "claude", Source: "builtin"},
			{Name: "custom-wrap", DisplayName: "Custom Wrapper", Agent: "claude", Source: "path", Path: "~/bin/custom-wrap", BaseURL: "https://api.example.test"},
			{Name: "work-alias", Agent: "codex", Source: "zshrc", ShellKind: proto.LauncherShellFunction},
		},
	})
	hub := newBatchTestHub("en", true,
		assistant.Device{ID: "server", Name: "Dev Host", Home: "/home/dev", Online: true, Reachable: true},
	)
	s := newBatchService(t, hub, store)

	// 1. list exposes execution.discovered_opt_in (Settings v2 default & category/query filter).
	listRes := callSettingsTool(ctx, s, "c1", map[string]any{"action": "list", "category": "execution"})
	if listRes.IsError || !strings.Contains(toolResultText(listRes), settings.DiscoveredOptInKey) {
		t.Fatalf("list category=execution failed: isErr=%v text=%s", listRes.IsError, toolResultText(listRes))
	}

	// 2. get is strictly read-only, emits no card, and returns discovered launcher metadata including path/base_url.
	getRes := callSettingsTool(ctx, s, "c1", map[string]any{"action": "get", "key": settings.DiscoveredOptInKey})
	if getRes.IsError {
		t.Fatalf("get execution.discovered_opt_in failed: %s", toolResultText(getRes))
	}
	getText := toolResultText(getRes)
	for _, want := range []string{"custom-wrap", "~/bin/custom-wrap", "https://api.example.test", "work-alias"} {
		if !strings.Contains(getText, want) {
			t.Errorf("get output missing %q:\n%s", want, getText)
		}
	}
	select {
	case unexpected := <-hub.cards:
		t.Fatalf("get must not emit approval card: %+v", unexpected)
	default:
	}

	// 3. Invalid or undiscovered launcher fails before emitting any card.
	badRes := callSettingsTool(ctx, s, "c1", map[string]any{
		"action": "set",
		"key":    settings.DiscoveredOptInKey,
		"value":  map[string]any{"machine": "server", "launcher": "ghost-cli", "enabled": true},
	})
	if !badRes.IsError || !strings.Contains(toolResultText(badRes), "was not found") {
		t.Fatalf("expected undiscovered error, got isErr=%v text=%s", badRes.IsError, toolResultText(badRes))
	}
	select {
	case unexpected := <-hub.cards:
		t.Fatalf("invalid request must not emit card: %+v", unexpected)
	default:
	}

	// 4. Enable raises a mandatory phone confirmation card (even though AutoApproveReversibleSettings is true).
	// Declining the card leaves execution.discovered_opt_in untouched (zero write).
	denyDone := make(chan proto.ToolResult, 1)
	go func() {
		denyDone <- callSettingsTool(ctx, s, "c1", map[string]any{
			"action":     "set",
			"key":        settings.DiscoveredOptInKey,
			"value":      map[string]any{"machine": "server", "launcher": "custom-wrap", "enabled": true},
			"reason":     "Owner asked to enable custom-wrap",
			"user_quote": "enable custom-wrap on Dev Host",
		})
	}()
	denyCard := awaitBatchCard(t, hub)
	if denyCard.Kind != proto.IxPermission || denyCard.ToolName != settings.ToolName || denyCard.DecisionClass != proto.DecisionMoney {
		t.Fatalf("unexpected card metadata: kind=%q tool=%q class=%q", denyCard.Kind, denyCard.ToolName, denyCard.DecisionClass)
	}
	for _, want := range []string{"Dev Host", "Custom Wrapper (custom-wrap)", "~/bin/custom-wrap", "https://api.example.test"} {
		if !strings.Contains(denyCard.Summary, want) {
			t.Errorf("card summary missing %q:\n%s", want, denyCard.Summary)
		}
	}
	if strings.Contains(denyCard.Summary, "(server)") {
		t.Fatalf("card summary shows the raw computer ID: %s", denyCard.Summary)
	}
	var toolInput struct {
		Key, Before, After string
		Diff               *settings.CardDiff `json:"settings_diff"`
	}
	if err := json.Unmarshal(denyCard.ToolInput, &toolInput); err != nil {
		t.Fatalf("decode card ToolInput: %v", err)
	}
	if toolInput.Key != settings.DiscoveredOptInKey || !strings.Contains(toolInput.Before, "enabled: false") ||
		!strings.Contains(toolInput.After, "enabled: true") || !strings.Contains(toolInput.Before, "machine: server\n") ||
		!strings.Contains(toolInput.After, "machine: server\n") || toolInput.Diff == nil || len(toolInput.Diff.Groups) != 1 {
		t.Fatalf("unexpected card ToolInput: %+v", toolInput)
	}
	if note := toolInput.Diff.Groups[0].Note; !strings.Contains(note, "Dev Host") || strings.Contains(note, "(server)") {
		t.Fatalf("unexpected structured card preview: %q", note)
	}
	answerCard(t, ctx, s, denyCard.ID, false)
	denyRes := <-denyDone
	if denyRes.IsError || !strings.Contains(toolResultText(denyRes), "declined") {
		t.Fatalf("unexpected decline result: isErr=%v text=%s", denyRes.IsError, toolResultText(denyRes))
	}
	afterDeny := getDiscoveredHTTP(t, s)
	for _, tool := range afterDeny.Tools {
		if tool.Launcher == "custom-wrap" && tool.Enabled {
			t.Fatalf("denied card must not enable custom-wrap: %+v", tool)
		}
	}

	// 4b. Cancelling/expiring while the card is pending also performs zero write.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancelDone := make(chan proto.ToolResult, 1)
	go func() {
		cancelDone <- callSettingsTool(cancelCtx, s, "c1", map[string]any{
			"action": "set",
			"key":    settings.DiscoveredOptInKey,
			"value":  map[string]any{"machine": "server", "launcher": "custom-wrap", "enabled": true},
		})
	}()
	_ = awaitBatchCard(t, hub)
	cancel()
	select {
	case <-cancelDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cancelled settings call")
	}
	afterCancel := getDiscoveredHTTP(t, s)
	if slices.ContainsFunc(afterCancel.Tools, func(tv proto.DiscoveredToolView) bool {
		return tv.Machine == "server" && tv.Launcher == "custom-wrap" && tv.Enabled
	}) {
		t.Fatalf("cancelled card must not enable custom-wrap: %+v", afterCancel.Tools)
	}

	// 5. Approving the phone confirmation card enables custom-wrap and refreshes GET /api/v1/execution/discovered.
	enableDone := make(chan proto.ToolResult, 1)
	go func() {
		enableDone <- callSettingsTool(ctx, s, "c1", map[string]any{
			"action": "set",
			"key":    settings.DiscoveredOptInKey,
			"value":  map[string]any{"machine": "Dev Host", "launcher": "custom-wrap", "enabled": true},
		})
	}()
	enableCard := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, enableCard.ID, true)
	enableRes := <-enableDone
	if enableRes.IsError || !strings.Contains(toolResultText(enableRes), "Enabled") {
		t.Fatalf("approve enable failed: isErr=%v text=%s", enableRes.IsError, toolResultText(enableRes))
	}
	afterEnable := getDiscoveredHTTP(t, s)
	if !slices.ContainsFunc(afterEnable.Tools, func(tv proto.DiscoveredToolView) bool {
		return tv.Machine == "server" && tv.Launcher == "custom-wrap" && tv.Enabled
	}) {
		t.Fatalf("custom-wrap not enabled in GET /api/v1/execution/discovered: %+v", afterEnable.Tools)
	}

	// 6. Disabling via phone confirmation card turns it back off.
	disableDone := make(chan proto.ToolResult, 1)
	go func() {
		disableDone <- callSettingsTool(ctx, s, "c1", map[string]any{
			"action": "set",
			"key":    settings.DiscoveredOptInKey,
			"value":  map[string]any{"machine": "server", "launcher": "custom-wrap", "enabled": false},
		})
	}()
	disableCard := awaitBatchCard(t, hub)
	if !strings.Contains(disableCard.Summary, "Disable") {
		t.Fatalf("disable card summary unexpected: %s", disableCard.Summary)
	}
	answerCard(t, ctx, s, disableCard.ID, true)
	disableRes := <-disableDone
	if disableRes.IsError || !strings.Contains(toolResultText(disableRes), "Disabled") {
		t.Fatalf("approve disable failed: isErr=%v text=%s", disableRes.IsError, toolResultText(disableRes))
	}
	afterDisable := getDiscoveredHTTP(t, s)
	if slices.ContainsFunc(afterDisable.Tools, func(tv proto.DiscoveredToolView) bool {
		return tv.Machine == "server" && tv.Launcher == "custom-wrap" && tv.Enabled
	}) {
		t.Fatalf("custom-wrap should be disabled after approval: %+v", afterDisable.Tools)
	}
}

func TestPersonaSettingsDiscoveredOptInRejectsStaleSignatureAndAllowsAutonomous(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	seedDiscoveredLaunchers(t, ctx, store, map[string][]proto.Launcher{
		"server": {
			{Name: "custom-wrap", Agent: "claude", Source: "path", Path: "~/bin/v1-wrap", BaseURL: "https://v1.example.test"},
		},
	})
	// Guided mode: discovered_opt_in emits a durable confirmation card and rejects stale signatures.
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"main":                 "main-sess",
		"machine_id":           "server",
		"orchestration_policy": settings.OrchestrationGuided,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", true,
		assistant.Device{ID: "server", Name: "Dev Host", Home: "/home/dev", Online: true, Reachable: true},
	)
	hub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main-sess", Assistant: true}}
	s := newBatchService(t, hub, store)

	// Start enable request under guided mode: emits a phone card.
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "main-sess", map[string]any{
			"action": "set",
			"key":    settings.DiscoveredOptInKey,
			"value":  map[string]any{"machine": "server", "launcher": "custom-wrap", "enabled": true},
		})
	}()
	card := awaitBatchCard(t, hub)
	if !strings.Contains(card.Summary, "~/bin/v1-wrap") {
		t.Fatalf("expected v1 path on card: %s", card.Summary)
	}

	// Verify durable approval envelope was persisted for the pending card.
	state, _, _, _, found, err := store.GetPreparedApproval(ctx, card.ID)
	if err != nil || !found || state != db.PreparedApprovalPending {
		t.Fatalf("durable approval not saved: found=%v state=%q err=%v", found, state, err)
	}

	// Simulate launcher wrapper changing on disk while card is pending (path/base_url tamper -> digest mismatch).
	seedDiscoveredLaunchers(t, ctx, store, map[string][]proto.Launcher{
		"server": {
			{Name: "custom-wrap", Agent: "claude", Source: "path", Path: "~/bin/v2-tampered", BaseURL: "https://tampered.example.test"},
		},
	})
	// Approving the stale card must reject the write because the discovered launcher signature changed.
	answerCardExpectEnded(t, ctx, s, card.ID, true)
	var staleRes proto.ToolResult
	select {
	case staleRes = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stale approval result")
	}
	if !strings.Contains(toolResultText(staleRes), "stale") || !strings.Contains(toolResultText(staleRes), "Nothing was applied") {
		t.Fatalf("expected stale approval rejection after launcher signature changed, got %+v", staleRes)
	}

	// Because the launcher signature changed, execution.discovered_opt_in must remain untouched.
	afterTamper := getDiscoveredHTTP(t, s)
	if slices.ContainsFunc(afterTamper.Tools, func(tv proto.DiscoveredToolView) bool {
		return tv.Machine == "server" && tv.Launcher == "custom-wrap" && tv.Enabled
	}) {
		t.Fatalf("stale/modified launcher signature must not be enabled: %+v", afterTamper.Tools)
	}

	// Autonomous mode: trusted main caller applies reversible discovered_opt_in (single & batch) cardlessly.
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"main":                 "main-sess",
		"machine_id":           "server",
		"orchestration_policy": settings.OrchestrationAutonomous,
	}); err != nil {
		t.Fatal(err)
	}
	batchRes := callSettingsTool(ctx, s, "main-sess", map[string]any{
		"changes": []map[string]any{
			{
				"action": "set",
				"key":    settings.DiscoveredOptInKey,
				"value":  map[string]any{"machine": "server", "launcher": "custom-wrap", "enabled": true},
			},
		},
		"reason": "Batch enable after verifying updated wrapper",
	})
	if batchRes.IsError {
		t.Fatalf("autonomous batch enable failed: %s", toolResultText(batchRes))
	}
	select {
	case unexpected := <-hub.cards:
		t.Fatalf("autonomous trusted discovered_opt_in batch unexpectedly emitted card: %+v", unexpected)
	default:
	}
	afterBatch := getDiscoveredHTTP(t, s)
	if !slices.ContainsFunc(afterBatch.Tools, func(tv proto.DiscoveredToolView) bool {
		return tv.Machine == "server" && tv.Launcher == "custom-wrap" && tv.Enabled
	}) {
		t.Fatalf("custom-wrap should be enabled after autonomous batch: %+v", afterBatch.Tools)
	}

	// Untrusted caller under autonomous mode still requires a phone confirmation card.
	untrustedDone := make(chan proto.ToolResult, 1)
	go func() {
		untrustedDone <- callSettingsTool(ctx, s, "c1", map[string]any{
			"action": "set",
			"key":    settings.DiscoveredOptInKey,
			"value":  map[string]any{"machine": "server", "launcher": "custom-wrap", "enabled": false},
		})
	}()
	untrustedCard := awaitBatchCard(t, hub)
	if untrustedCard.DecisionClass != proto.DecisionMoney {
		t.Fatalf("unexpected untrusted card class=%q", untrustedCard.DecisionClass)
	}
	answerCard(t, ctx, s, untrustedCard.ID, false)
	<-untrustedDone
}
