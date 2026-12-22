package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func makeV033RelayDevice(id, name, model string) wire.DeviceRelayDevice {
	meta, _ := json.Marshal(map[string]any{
		"manufacturer":    "exampleoem",
		"model":           model,
		"android_release": "17",
		"android_sdk":     37,
		"ready":           true,
		"capabilities":    []string{"device_state", "observe", "screenshot_a11y_jpeg", "action", "session", "otp_consume", "fill_verification_code", "virtual_display_shell"},
		"permissions":     map[string]bool{"accessibility": true, "notification_listener": true, "overlay": true, "battery_optimization_ignored": true},
		"safety_policy":   map[string]bool{"allow_notification_otp_auto_login": true, "block_real_payment": true, "allow_normal_actions_directly": true, "require_phone_for_biometric_or_captcha": true},
		"runtime":         map[string]any{"interactive": true, "helper_available": true, "user_unlocked": true, "ready": true},
	})
	return wire.DeviceRelayDevice{
		DeviceID: wire.DeviceRelayDeviceID(id),
		Channel:  phoneControlChannel,
		Name:     name,
		Online:   true,
		Primary:  true,
		Meta:     wire.DeviceRelayMeta(meta),
	}
}

func TestV033ManifestConciseAndPreferredModels(t *testing.T) {
	var parsed struct {
		Version       string `json:"version"`
		Description   string `json:"description"`
		Configuration struct {
			Properties map[string]map[string]any `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(manifest, &parsed); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	if parsed.Version != "0.4.13" {
		t.Fatalf("expected version 0.4.13, got %s", parsed.Version)
	}
	if n := utf8.RuneCountInString(parsed.Description); n > 100 {
		t.Fatalf("description should be concise (<=100 runes), got %d: %s", n, parsed.Description)
	}
	for _, banned := range []string{"URI Scheme", "8766", "Bearer"} {
		if strings.Contains(parsed.Description, banned) {
			t.Fatalf("description should not contain %q: %s", banned, parsed.Description)
		}
	}
	if _, ok := parsed.Configuration.Properties["preferred_models"]; !ok {
		t.Fatalf("expected preferred_models configuration property")
	}
	got := parsePreferredModels("deepseek-v4.1-flash, gemini-2.5-flash，deepseek-v4.1-flash\ngpt-4.1-mini")
	if len(got) != 3 || got[0] != "deepseek-v4.1-flash" || got[1] != "gemini-2.5-flash" || got[2] != "gpt-4.1-mini" {
		t.Fatalf("unexpected parsed preferred models: %#v", got)
	}
}

func TestV033NormalizeActionParamsRefAndEditableFallback(t *testing.T) {
	obs := screenObserveResponse{
		Elements: []screenElement{
			{Ref: "@e1", Role: "button", Name: "登录", Clickable: true},
			{Ref: "@e2", Role: "text", Name: "手机号"},
			{Ref: "@e3", Role: "edit_text", Name: "请输入手机号", Editable: true, Focused: true},
		},
	}
	p1 := normalizeActionParams("tap", map[string]any{"ref": "e1"}, obs)
	if p1["ref"] != "@e1" {
		t.Fatalf("expected @e1, got %v", p1["ref"])
	}
	p2 := normalizeActionParams("input_text", map[string]any{"ref": "e2", "text": "55501000"}, obs)
	if p2["ref"] != "@e2" {
		t.Fatalf("expected named ref @e2, got %v", p2["ref"])
	}
	p3 := normalizeActionParams("input_text", map[string]any{"text": "55501000"}, obs)
	if p3["ref"] != "@e3" {
		t.Fatalf("expected editable fallback @e3, got %v", p3["ref"])
	}
}

func TestV033PageModelSettingsActionAndPreferredModelsPassThrough(t *testing.T) {
	var seenModels []string
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_m1", "ExamplePhone Beta", "EX-BETA1"))
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpDeviceState:
			return okCallResult(p, deviceResponse{Status: "ok", Ready: true, Device: &deviceState{Interactive: true, HelperAvailable: true, Ready: true}}), nil
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			return okCallResult(p, screenObserveResponse{SnapshotID: "snap_1", TopPackage: "com.test", Width: 1080, Height: 2340}), nil
		}
		return okCallResult(p, map[string]any{"ok": true}), nil
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		seenModels = append([]string(nil), p.Models...)
		return wire.ModelCompleteResult{Model: "deepseek-v4.1-flash", JSON: json.RawMessage(`{"action":"finish","answer":"ok","verified":true}`)}, nil
	}

	a := newApp()
	initIn := testInitPayload(t, t.TempDir(), map[string]any{
		"default_wait_seconds": 25,
		"require_confirmation": false,
		"preferred_models":     "deepseek-v4.1-flash, gemini-2.5-flash",
	})
	if _, err := a.initWithHub(context.Background(), initIn, hub); err != nil {
		t.Fatalf("init: %v", err)
	}
	view, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", Platform: "android"}})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if err := wire.CheckView(view); err != nil {
		t.Fatalf("CheckView failed: %v", err)
	}
	res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Action: actionOpenModelSettings, Locale: "zh-CN"}})
	if err != nil {
		t.Fatalf("action open_model_settings: %v", err)
	}
	if res.OpenURL != modelSettingsURL {
		t.Fatalf("expected OpenURL=%q, got %q", modelSettingsURL, res.OpenURL)
	}

	dev, _ := a.resolveControllableDevice(context.Background(), "")
	st := a.snapshot()
	task, err := st.runner.start(dev, st.hub, st.bridge, "check preferred models", "", "", a.recordDevice)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	for i := 0; i < 10; i++ {
		done, _, _ := st.runner.wait(context.Background(), dev.id, task.TaskID, 2)
		if isTerminalStatus(done.Status) {
			break
		}
	}
	if len(seenModels) != 2 || seenModels[0] != "deepseek-v4.1-flash" || seenModels[1] != "gemini-2.5-flash" {
		t.Fatalf("expected Models=[deepseek-v4.1-flash gemini-2.5-flash], got %#v", seenModels)
	}
}

func TestV033WaitingForAnswerRespectsOverlayStopAndQueuedCancelDoesNotTouchOverlay(t *testing.T) {
	var stopFlag atomic.Bool
	var cancelledSessions atomic.Int32
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_stop1", "ExamplePhone Beta", "EX-BETA1"))
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var sr screenSessionRequest
			_ = json.Unmarshal(payload.Args, &sr)
			if sr.Status == "cancelled" {
				cancelledSessions.Add(1)
			}
			return okCallResult(p, screenSessionResponse{TaskID: sr.TaskID}), nil
		case phoneControlOpObserve:
			return okCallResult(p, screenObserveResponse{SnapshotID: "snap_1", TopPackage: "com.test", Width: 1080, Height: 2340}), nil
		case phoneControlOpDeviceState:
			return okCallResult(p, deviceResponse{
				Status:         "ready",
				Ready:          true,
				OverlayControl: &overlayControlState{StopRequested: stopFlag.Load()},
			}), nil
		}
		return okCallResult(p, map[string]any{"ok": true}), nil
	}
	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		return wire.ModelCompleteResult{
			Model: "deepseek-v4.1-flash",
			JSON:  json.RawMessage(`{"action":"ask_user","question":"继续吗？"}`),
		}, nil
	}

	a := newApp()
	a.runner.overlayPollMs = 15 * time.Millisecond
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatalf("init: %v", err)
	}
	dev := deviceEntry{id: "dev_stop1", name: "ExamplePhone Beta", online: true, enabled: true, ready: true}
	t1, err := a.runner.start(dev, hub, a.bridge, "task 1", "", "", nil)
	if err != nil {
		t.Fatalf("start t1: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := a.runner.get(dev.id, t1.TaskID); ok && cur.Status == "waiting_for_answer" {
			break
		}
		<-time.After(15 * time.Millisecond)
	}
	t2, err := a.runner.start(dev, hub, a.bridge, "task 2", "", "", nil)
	if err != nil {
		t.Fatalf("start t2: %v", err)
	}
	<-time.After(40 * time.Millisecond)
	if _, ok, err := a.runner.cancel(dev.id, t2.TaskID); err != nil || !ok {
		t.Fatalf("cancel t2: ok=%v err=%v", ok, err)
	}
	if got := cancelledSessions.Load(); got != 0 {
		t.Fatalf("cancelling queued t2 should not send bridge.Session(cancelled), got %d", got)
	}
	stopFlag.Store(true)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := a.runner.get(dev.id, t1.TaskID); ok && cur.Status == "cancelled" {
			return
		}
		<-time.After(15 * time.Millisecond)
	}
	cur, _ := a.runner.get(dev.id, t1.TaskID)
	t.Fatalf("expected t1 to cancel on phone stop_requested during waiting_for_answer, got %s", cur.Status)
}

func TestV033ScreenshotToolSavesImageAndStats(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 120, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 120; x++ {
			img.Set(x, y, color.RGBA{R: 180, G: 200, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	b64 := base64.StdEncoding.EncodeToString(buf.Bytes())

	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_shot1", "ExamplePhone Alpha", "EX-ALPHA1"))
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, _ phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		return okCallResult(p, screenObserveResponse{
			SnapshotID:          "snap_shot",
			DisplayID:           0,
			Width:               1080,
			Height:              2340,
			TopPackage:          "com.example.persona.demoapp",
			UsingVirtualDisplay: false,
			VisibleTexts:        []string{"Persona 手机操控", "远程屏幕操控"},
			Screenshot: &screenScreenshot{
				MimeType:   "image/jpeg",
				Width:      120,
				Height:     200,
				Bytes:      buf.Len(),
				DataBase64: b64,
			},
		}), nil
	}
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatalf("init: %v", err)
	}
	out, err := a.callTool(context.Background(), "personaphone_screenshot", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("personaphone_screenshot: %v", err)
	}
	if !strings.Contains(out, "Screenshot saved: ") || !strings.Contains(out, "non_black=100.0%") {
		t.Fatalf("unexpected screenshot output:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "Screenshot saved: ") {
			p := strings.TrimPrefix(line, "Screenshot saved: ")
			if st, err := os.Stat(p); err != nil || st.Size() == 0 {
				t.Fatalf("saved screenshot file missing or empty: %s (%v)", p, err)
			}
		}
	}
}

func TestFillVerificationCodeKeepsANamedFieldThatCannotTakeText(t *testing.T) {
	// A read-only code field and a browser address bar, the only editable element, which is not focused.
	obs := screenObserveResponse{
		Elements: []screenElement{
			{Ref: "@e1", Role: "edit_text", Name: "Address bar", Editable: true},
			{Ref: "@e2", Role: "edit_text", Name: "Verification code"},
		},
	}
	fill := normalizeActionParams("fill_verification_code", map[string]any{"ref": "@e2"}, obs)
	if fill["ref"] != "@e2" {
		t.Fatalf("fill_verification_code must keep the named field, got %v", fill["ref"])
	}
	// Only an unnamed verification fill may infer the sole editable field.
	if got := normalizeActionParams("fill_verification_code", map[string]any{}, obs); got["ref"] != "@e1" {
		t.Fatalf("expected the only editable field without a ref, got %v", got["ref"])
	}
	if got := normalizeActionParams("input_text", map[string]any{"ref": "@e2", "text": "hello"}, obs); got["ref"] != "@e2" {
		t.Fatalf("expected input_text to keep the named field, got %v", got["ref"])
	}
	// Even a focused field cannot replace a named target.
	obs.Elements[0].Focused = true
	if got := normalizeActionParams("fill_verification_code", map[string]any{"ref": "@e2"}, obs); got["ref"] != "@e2" {
		t.Fatalf("expected the named field, got %v", got["ref"])
	}
}
