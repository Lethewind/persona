package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func calendarScreenObs(req screenObserveRequest) screenObserveResponse {
	obs := screenObserveResponse{
		SnapshotID: "snap_cal_v041",
		DisplayID:  0,
		Width:      1080,
		Height:     2400,
		TopPackage: "ctrip.android.view",
		UIHash:     888999,
		VisibleTexts: []string{
			"选择出发日期", "2026年12月", "周日", "周一", "周二", "周三", "周四", "周五", "周六",
		},
		Elements: []screenElement{
			{Ref: "@e1", Role: "View", Name: "选择出发日期", CenterX: 540, CenterY: 200},
			{Ref: "@e2", Role: "View", Name: "2026年12月", CenterX: 540, CenterY: 420},
			{Ref: "@e3", Role: "View", Name: "低价日历", CenterX: 540, CenterY: 600},
		},
	}
	if req.IncludeScreenshot {
		obs.Screenshot = testVisionJPEG()
	}
	return obs
}

func TestV041DefaultMaxTokensAndVisionTimeout(t *testing.T) {
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1"))

	var mu sync.Mutex
	var modelCalls []wire.ModelCompleteParams
	obsStep := 0

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t_v041_defaults"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			obsStep++
			cur := obsStep
			mu.Unlock()
			// Step 1: regular text-only screen; Step 2: calendar screen triggers on-demand vision.
			if cur == 1 {
				return okCallResult(p, normalRichScreen(101)), nil
			}
			return okCallResult(p, calendarScreenObs(req)), nil
		case phoneControlOpAction:
			return okCallResult(p, screenActionResponse{OK: true, Detail: "ok"}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}

	callIdx := 0
	hub.onModel = func(_ context.Context, params wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		modelCalls = append(modelCalls, params)
		callIdx++
		cur := callIdx
		mu.Unlock()
		if cur == 1 {
			return wire.ModelCompleteResult{
				Model: "deepseek-v4.1-flash",
				JSON:  json.RawMessage(`{"action":"tap","ref":"@e2","narration":"Open calendar"}`),
			}, nil
		}
		return wire.ModelCompleteResult{
			Model: "deepseek-v4.1-flash",
			JSON:  json.RawMessage(`{"action":"finish","answer":"Verified Dec 25","verified":true}`),
		}, nil
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"Check Dec 25 calendar"}`))
	if err != nil {
		t.Fatal(err)
	}
	taskID := strings.Fields(out)[4]
	task := waitForTerminalTask(t, a.runner, "dev_demo_1", taskID)
	if task.Status != "done" {
		t.Fatalf("task = %+v, want done", task)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(modelCalls) != 2 {
		t.Fatalf("modelCalls = %d, want 2", len(modelCalls))
	}
	// Step 1: text-only -> MaxTokens == 4096, TimeoutSeconds == 45
	if modelCalls[0].MaxTokens != 4096 {
		t.Fatalf("text step MaxTokens = %d, want 4096", modelCalls[0].MaxTokens)
	}
	if modelCalls[0].TimeoutSeconds != 45 {
		t.Fatalf("text step TimeoutSeconds = %d, want 45", modelCalls[0].TimeoutSeconds)
	}
	// Step 2: vision attached -> MaxTokens == 4096, TimeoutSeconds == 60
	totalImg, _ := countImageParts(modelCalls[1].Messages)
	if totalImg != 1 {
		t.Fatalf("vision step image parts = %d, want 1", totalImg)
	}
	if modelCalls[1].MaxTokens != 4096 {
		t.Fatalf("vision step MaxTokens = %d, want 4096", modelCalls[1].MaxTokens)
	}
	if modelCalls[1].TimeoutSeconds != 60 {
		t.Fatalf("vision step TimeoutSeconds = %d, want 60", modelCalls[1].TimeoutSeconds)
	}
}

func TestV041MaxTokensCutOffAutoRetryWith8192(t *testing.T) {
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1"))

	var mu sync.Mutex
	var modelCalls []wire.ModelCompleteParams

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t_v041_retry"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			return okCallResult(p, calendarScreenObs(req)), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}

	attempt := 0
	hub.onModel = func(_ context.Context, params wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		modelCalls = append(modelCalls, params)
		attempt++
		cur := attempt
		mu.Unlock()
		if cur == 1 {
			return wire.ModelCompleteResult{}, &ext.Error{
				Code:    wire.ModelErrorCodeInvalidOutput,
				Message: "the reply has no JSON value (the reply was cut off at max_tokens)",
			}
		}
		return wire.ModelCompleteResult{
			Model: "deepseek-v4.1-flash",
			JSON:  json.RawMessage(`{"action":"finish","answer":"Recovered after 8192 retry","verified":true}`),
		}, nil
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"Check Dec 25 calendar"}`))
	if err != nil {
		t.Fatal(err)
	}
	taskID := strings.Fields(out)[4]
	task := waitForTerminalTask(t, a.runner, "dev_demo_1", taskID)
	if task.Status != "done" {
		t.Fatalf("task = %+v, want done", task)
	}

	mu.Lock()
	if len(modelCalls) != 2 {
		mu.Unlock()
		t.Fatalf("modelCalls = %d, want 2", len(modelCalls))
	}
	first, second := modelCalls[0], modelCalls[1]
	mu.Unlock()

	if first.MaxTokens != 4096 {
		t.Fatalf("first call MaxTokens = %d, want 4096", first.MaxTokens)
	}
	if second.MaxTokens != 8192 {
		t.Fatalf("retry call MaxTokens = %d, want 8192", second.MaxTokens)
	}
	if second.TimeoutSeconds < 60 {
		t.Fatalf("retry call TimeoutSeconds = %d, want >= 60", second.TimeoutSeconds)
	}
	if imgCount, _ := countImageParts(second.Messages); imgCount != 1 {
		t.Fatalf("first max_tokens retry should retain screenshot, got image parts=%d", imgCount)
	}

	rec, ok, err := a.runner.export("dev_demo_1", taskID, "")
	if !ok || err != nil {
		t.Fatalf("export(%s): ok=%t err=%v", taskID, ok, err)
	}
	sawRetryEvent := false
	for _, ev := range rec.Events {
		if strings.Contains(string(ev), `"kind":"model_max_tokens_retry"`) {
			sawRetryEvent = true
			break
		}
	}
	if !sawRetryEvent {
		t.Fatalf("expected model_max_tokens_retry event in exported events: %v", rec.Events)
	}
	if strings.Contains(string(rec.Run), `"vision_fallback":true`) {
		t.Fatalf("expected vision_fallback=false when 8192 vision retry succeeds: %s", string(rec.Run))
	}
}

func TestV041MaxTokensDoubleCutOffVisionFallsBackToTextOnly(t *testing.T) {
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1"))

	var mu sync.Mutex
	var modelCalls []wire.ModelCompleteParams

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t_v041_text_fallback"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			return okCallResult(p, calendarScreenObs(req)), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}

	attempt := 0
	hub.onModel = func(_ context.Context, params wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		modelCalls = append(modelCalls, params)
		attempt++
		cur := attempt
		mu.Unlock()
		if cur <= 2 {
			return wire.ModelCompleteResult{}, &ext.Error{
				Code:    wire.ModelErrorCodeInvalidOutput,
				Message: "the reply has no JSON value (the reply was cut off at max_tokens)",
			}
		}
		return wire.ModelCompleteResult{
			Model: "deepseek-v4.1-flash",
			JSON:  json.RawMessage(`{"action":"finish","answer":"Recovered via text-only fallback","verified":true}`),
		}, nil
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"Check Dec 25 calendar"}`))
	if err != nil {
		t.Fatal(err)
	}
	taskID := strings.Fields(out)[4]
	task := waitForTerminalTask(t, a.runner, "dev_demo_1", taskID)
	if task.Status != "done" {
		t.Fatalf("task = %+v, want done", task)
	}

	mu.Lock()
	if len(modelCalls) != 3 {
		mu.Unlock()
		t.Fatalf("modelCalls = %d, want 3 (4096 vision -> 8192 vision -> 8192 text-only)", len(modelCalls))
	}
	c1, c2, c3 := modelCalls[0], modelCalls[1], modelCalls[2]
	mu.Unlock()

	if c1.MaxTokens != 4096 || c2.MaxTokens != 8192 || c3.MaxTokens != 8192 {
		t.Fatalf("MaxTokens progression = [%d, %d, %d], want [4096, 8192, 8192]", c1.MaxTokens, c2.MaxTokens, c3.MaxTokens)
	}
	if n1, _ := countImageParts(c1.Messages); n1 != 1 {
		t.Fatalf("call 1 image parts = %d, want 1", n1)
	}
	if n2, _ := countImageParts(c2.Messages); n2 != 1 {
		t.Fatalf("call 2 image parts = %d, want 1", n2)
	}
	if n3, _ := countImageParts(c3.Messages); n3 != 0 {
		t.Fatalf("call 3 (text-only fallback) image parts = %d, want 0", n3)
	}
	lastMsg := c3.Messages[len(c3.Messages)-1]
	if !strings.Contains(lastMsg.Content, "scroll") || !strings.Contains(lastMsg.Content, "@eN") {
		t.Fatalf("text-only fallback prompt should mention scroll and @eN anchor guidance, got: %s", lastMsg.Content)
	}

	rec, ok, err := a.runner.export("dev_demo_1", taskID, "")
	if !ok || err != nil {
		t.Fatalf("export(%s): ok=%t err=%v", taskID, ok, err)
	}
	var sawRetry, sawTextFallback bool
	for _, ev := range rec.Events {
		s := string(ev)
		if strings.Contains(s, `"kind":"model_max_tokens_retry"`) {
			sawRetry = true
		}
		if strings.Contains(s, `"kind":"model_max_tokens_text_fallback"`) {
			sawTextFallback = true
		}
	}
	if !sawRetry || !sawTextFallback {
		t.Fatalf("expected both model_max_tokens_retry and model_max_tokens_text_fallback events, got: %v", rec.Events)
	}
}

func TestV041SystemPromptForbidsPressHomeBeforeLaunchAppAndManifestVersion(t *testing.T) {
	prompt := buildHubSystemPrompt(safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true})
	if !strings.Contains(prompt, "launch_app") {
		t.Fatalf("system prompt missing launch_app rule")
	}
	if !strings.Contains(prompt, "NEVER call press_home before launch_app") {
		t.Fatalf("system prompt must explicitly forbid calling press_home before launch_app, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Persona") || !strings.Contains(prompt, "overlay") {
		t.Fatalf("system prompt should mention Persona overlay context for press_home guard, got:\n%s", prompt)
	}

	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatalf("read persona-extension.json: %v", err)
	}
	var manifest struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse persona-extension.json: %v", err)
	}
	if manifest.ID != "persona-phone" || manifest.Version != "0.4.13" {
		t.Fatalf("manifest = %+v, want persona-phone 0.4.10", manifest)
	}
}
