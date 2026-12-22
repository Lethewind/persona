package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestV042InferRequiresForeground(t *testing.T) {
	cases := []struct {
		name       string
		waitingFor string
		reason     string
		pkg        string
		wantFg     bool
		wantHint   string
	}{
		// Negative cases: ordinary login, static password, secure keyboard, CAPTCHA -> Mode A inline overlay.
		{
			name:       "ordinary_login_page_zh",
			waitingFor: "hand_to_user",
			reason:     "请在登录页输入账号完成登录",
			pkg:        "com.example.shop",
			wantFg:     false,
			wantHint:   "inline",
		},
		{
			name:       "ordinary_login_page_en",
			waitingFor: "hand_to_user",
			reason:     "Please sign in on the login page",
			pkg:        "com.example.shop",
			wantFg:     false,
			wantHint:   "inline",
		},
		{
			name:       "static_password_zh",
			waitingFor: "hand_to_user",
			reason:     "请输入静态密码完成登录",
			pkg:        "com.example.mail",
			wantFg:     false,
			wantHint:   "inline",
		},
		{
			name:       "password_keyword_en",
			waitingFor: "hand_to_user",
			reason:     "Enter account password to continue",
			pkg:        "com.example.mail",
			wantFg:     false,
			wantHint:   "inline",
		},
		{
			name:       "secure_keyboard_zh",
			waitingFor: "hand_to_user",
			reason:     "请使用安全键盘输入密码",
			pkg:        "com.example.bank",
			wantFg:     false,
			wantHint:   "inline",
		},
		{
			name:       "slider_captcha",
			waitingFor: "hand_to_user",
			reason:     "请拖动拼图滑块完成验证",
			pkg:        "com.example.travel",
			wantFg:     false,
			wantHint:   "inline",
		},
		{
			name:       "word_boundary_interface_not_face",
			waitingFor: "hand_to_user",
			reason:     "Complete verification on the user interface",
			pkg:        "com.example.surface",
			wantFg:     false,
			wantHint:   "inline",
		},
		// Positive cases: hardware/system hard limits -> fullscreen.
		{
			name:       "flag_secure_black_screen",
			waitingFor: "hand_to_user",
			reason:     "检测到 FLAG_SECURE 加密黑屏，请在前台完成",
			pkg:        "com.example.bank",
			wantFg:     true,
			wantHint:   "fullscreen",
		},
		{
			name:       "protected_screen",
			waitingFor: "hand_to_user",
			reason:     "Protected screen cannot be captured in virtual display",
			pkg:        "com.example.bank",
			wantFg:     true,
			wantHint:   "fullscreen",
		},
		{
			name:       "biometric_prompt_en",
			waitingFor: "hand_to_user",
			reason:     "System biometric prompt requires confirmation",
			pkg:        "com.example.pay",
			wantFg:     true,
			wantHint:   "fullscreen",
		},
		{
			name:       "fingerprint_zh",
			waitingFor: "hand_to_user",
			reason:     "请完成指纹验证",
			pkg:        "com.example.pay",
			wantFg:     true,
			wantHint:   "fullscreen",
		},
		{
			name:       "face_recognition_zh",
			waitingFor: "hand_to_user",
			reason:     "请进行面容或人脸识别确认",
			pkg:        "com.example.pay",
			wantFg:     true,
			wantHint:   "fullscreen",
		},
		{
			name:       "face_unlock_en",
			waitingFor: "hand_to_user",
			reason:     "Please complete face unlock",
			pkg:        "com.example.pay",
			wantFg:     true,
			wantHint:   "fullscreen",
		},
		{
			name:       "faceid_en",
			waitingFor: "hand_to_user",
			reason:     "Confirm with FaceID",
			pkg:        "com.example.pay",
			wantFg:     true,
			wantHint:   "fullscreen",
		},
		{
			name:       "screen_locked_waiting_for",
			waitingFor: "screen_locked",
			reason:     "请先解锁手机屏幕",
			pkg:        "",
			wantFg:     true,
			wantHint:   "fullscreen",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotFg := inferRequiresForeground(tc.waitingFor, tc.reason, tc.pkg)
			if gotFg != tc.wantFg {
				t.Fatalf("inferRequiresForeground(%q, %q, %q) = %v, want %v",
					tc.waitingFor, tc.reason, tc.pkg, gotFg, tc.wantFg)
			}
			gotHint := handoverHintFor(gotFg)
			if gotHint != tc.wantHint {
				t.Fatalf("handoverHintFor(%v) = %q, want %q", gotFg, gotHint, tc.wantHint)
			}
		})
	}
}

func TestV042PromptAndSchemaForegroundRules(t *testing.T) {
	if !json.Valid(hubActionJSONSchema) {
		t.Fatalf("hubActionJSONSchema is not valid JSON")
	}
	schemaText := string(hubActionJSONSchema)
	if !strings.Contains(schemaText, "FLAG_SECURE") || !strings.Contains(schemaText, "screen_locked") {
		t.Fatalf("hubActionJSONSchema missing FLAG_SECURE / screen_locked guidance: %s", schemaText)
	}
	if strings.Contains(schemaText, "static password/secure keyboard") {
		t.Fatalf("hubActionJSONSchema still instructs requires_foreground=true for static password/secure keyboard")
	}

	sys := buildHubSystemPrompt(safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true})
	if !strings.Contains(sys, "FLAG_SECURE/protected black screens") || !strings.Contains(sys, "NOT for normal login pages or static password inputs") {
		t.Fatalf("system prompt missing narrowed requires_foreground rule:\n%s", sys)
	}
	if strings.Contains(sys, "ONLY for biometrics, static passwords/secure keyboards") {
		t.Fatalf("system prompt still contains old broad static password foreground rule:\n%s", sys)
	}
}

func runV042HandToUserScenario(t *testing.T, modelJSON string) screenSessionRequest {
	t.Helper()

	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_test_phone", "Test Android Phone", "Pixel 9"))
	var resumed atomic.Bool
	handoverCh := make(chan screenSessionRequest, 1)
	var modelCalls atomic.Int32

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.Status == "waiting_on_phone" {
				select {
				case handoverCh <- req:
				default:
				}
			}
			return okCallResult(p, screenSessionResponse{
				TaskID: req.TaskID,
				OverlayControl: overlayControlState{
					ResumedFromPhone: resumed.Load(),
					HandoverPhase:    "pending_attention",
				},
			}), nil
		case phoneControlOpObserve:
			return okCallResult(p, normalRichScreen(4201)), nil
		case phoneControlOpAction:
			return okCallResult(p, screenActionResponse{OK: true, Detail: "ok"}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}

	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		if modelCalls.Add(1) == 1 {
			return wire.ModelCompleteResult{Model: "test-model", JSON: json.RawMessage(modelJSON)}, nil
		}
		return wire.ModelCompleteResult{
			Model: "test-model",
			JSON:  json.RawMessage(`{"action":"finish","answer":"completed","verified":true}`),
		}, nil
	}

	a := newApp()
	a.runner.overlayPollMs = 10 * time.Millisecond
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatalf("init: %v", err)
	}
	dev := deviceEntry{id: "dev_test_phone", name: "Test Android Phone", online: true, enabled: true, ready: true}
	task, err := a.runner.start(dev, hub, a.bridge, "complete login step", "", "", nil)
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	var gotReq screenSessionRequest
	select {
	case gotReq = <-handoverCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for waiting_on_phone session request")
	}

	resumed.Store(true)
	finalTask := waitForTerminalTask(t, a.runner, dev.id, task.TaskID)
	if finalTask.Status != "done" {
		t.Fatalf("final task status = %q (%s), want done", finalTask.Status, finalTask.Reason)
	}
	return gotReq
}

func TestV042HandToUserDefaultsToInlineForLoginAndPassword(t *testing.T) {
	cases := []struct {
		name      string
		modelJSON string
	}{
		{
			name:      "static_password_login",
			modelJSON: `{"action":"hand_to_user","reason":"请在登录页输入静态密码完成登录"}`,
		},
		{
			name:      "english_password_prompt",
			modelJSON: `{"action":"hand_to_user","reason":"Please enter your password on the login page"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := runV042HandToUserScenario(t, tc.modelJSON)
			if req.RequiresForeground == nil {
				t.Fatalf("expected non-nil RequiresForeground")
			}
			if *req.RequiresForeground {
				t.Fatalf("RequiresForeground = true for %s, want false (inline Mode A)", tc.name)
			}
			if req.HandoverHint != "inline" {
				t.Fatalf("HandoverHint = %q, want inline", req.HandoverHint)
			}
		})
	}
}

func TestV042HandToUserFullscreenForHardHardwareLimits(t *testing.T) {
	cases := []struct {
		name      string
		modelJSON string
	}{
		{
			name:      "flag_secure_protected_screen",
			modelJSON: `{"action":"hand_to_user","reason":"检测到 FLAG_SECURE 加密保护页面黑屏，请在前台完成"}`,
		},
		{
			name:      "biometric_fingerprint_prompt",
			modelJSON: `{"action":"hand_to_user","reason":"请完成系统指纹验证"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := runV042HandToUserScenario(t, tc.modelJSON)
			if req.RequiresForeground == nil || !*req.RequiresForeground {
				t.Fatalf("RequiresForeground = %v for %s, want true", req.RequiresForeground, tc.name)
			}
			if req.HandoverHint != "fullscreen" {
				t.Fatalf("HandoverHint = %q, want fullscreen", req.HandoverHint)
			}
		})
	}
}

func TestV042ManifestVersion(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if manifest.ID != "persona-phone" || manifest.Version != "0.4.13" {
		t.Fatalf("manifest = %+v, want persona-phone 0.4.10", manifest)
	}
}
