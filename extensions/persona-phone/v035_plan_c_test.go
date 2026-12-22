package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func makeSolidJpegBase64(t *testing.T, r, g, b uint8) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 128))
	for y := 0; y < 128; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestV035AssistantHistoryPreservesSafeParamsAndRedactsSecrets(t *testing.T) {
	obs := screenObserveResponse{
		TopPackage:       "com.example.shop",
		HasPasswordField: false,
		Elements: []screenElement{
			{Ref: "@e3", Role: "button", Name: "登录", Clickable: true},
			{Ref: "@e4", Role: "edit_text", Name: "搜索商品", Editable: true},
			{Ref: "@e5", Role: "edit_text", Name: "请输入密码", Editable: true, Secret: true},
		},
	}

	scrub := func(s string) string { return strings.ReplaceAll(s, "987654", "[redacted]") }

	hTap := formatRedactedHistoryAction("tap", map[string]any{"ref": "@e3"}, "点击登录", obs, scrub)
	if !strings.Contains(hTap, `"action":"tap"`) || !strings.Contains(hTap, `"ref":"@e3"`) {
		t.Fatalf("tap history must preserve ref, got: %s", hTap)
	}

	hXY := formatRedactedHistoryAction("tap_xy", map[string]any{"x": 540, "y": 1200}, "点击横幅", obs, scrub)
	if !strings.Contains(hXY, `"x":540`) || !strings.Contains(hXY, `"y":1200`) {
		t.Fatalf("tap_xy history must preserve x/y, got: %s", hXY)
	}

	hLaunch := formatRedactedHistoryAction("launch_app", map[string]any{"app": "com.example.shop", "prefer_virtual_display": true}, "启动应用", obs, scrub)
	if !strings.Contains(hLaunch, `"app":"com.example.shop"`) {
		t.Fatalf("launch_app history must preserve app, got: %s", hLaunch)
	}

	hSafeInput := formatRedactedHistoryAction("input_text", map[string]any{"ref": "@e4", "text": "耳机"}, "输入搜索词", obs, scrub)
	if !strings.Contains(hSafeInput, `"ref":"@e4"`) || strings.Contains(hSafeInput, "耳机") {
		t.Fatalf("non-secret input_text should retain only the ref, got: %s", hSafeInput)
	}

	// Secret password element or OTP-like digits MUST NEVER be recorded in history
	hSecret := formatRedactedHistoryAction("input_text", map[string]any{"ref": "@e5", "text": "SuperSecretPass!"}, "输入密码", obs, scrub)
	if strings.Contains(hSecret, "SuperSecretPass!") {
		t.Fatalf("secret password leaked into history: %s", hSecret)
	}
	if !strings.Contains(hSecret, `"ref":"@e5"`) {
		t.Fatalf("secret input_text should still preserve ref for pattern clarity: %s", hSecret)
	}

	hOtp := formatRedactedHistoryAction("input_text", map[string]any{"ref": "@e4", "text": "482910"}, "输入验证码", obs, scrub)
	if strings.Contains(hOtp, "482910") {
		t.Fatalf("OTP digits leaked into history: %s", hOtp)
	}

	obsPwd := obs
	obsPwd.HasPasswordField = true
	hOnPwdScreen := formatRedactedHistoryAction("input_text", map[string]any{"ref": "@e4", "text": "MyPass123"}, "输入", obsPwd, scrub)
	if strings.Contains(hOnPwdScreen, "MyPass123") {
		t.Fatalf("text on password screen leaked into history: %s", hOnPwdScreen)
	}

	// End-to-end check inside hubRunner: step 2 model prompt sees step 1's {"action":"tap","ref":"@e3",...}
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_hist", "ExamplePhone Alpha", "EX-ALPHA1"))
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t_hist"}), nil
		case phoneControlOpObserve:
			ime := false
			return okCallResult(p, screenObserveResponse{
				SnapshotID: "snap_h",
				TopPackage: "com.example.shop",
				Width:      1080,
				Height:     2340,
				ImeVisible: &ime,
				Elements:   obs.Elements,
			}), nil
		case phoneControlOpAction:
			return okCallResult(p, screenActionResponse{OK: true, Detail: "Clicked @e3"}), nil
		}
		return okCallResult(p, map[string]any{"ok": true}), nil
	}

	var mu sync.Mutex
	var secondCallMsgs []wire.ModelMessage
	var callNum atomic.Int32
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		n := callNum.Add(1)
		if n == 1 {
			return wire.ModelCompleteResult{
				Model: "deepseek-v4.1-flash",
				JSON:  json.RawMessage(`{"action":"tap","ref":"@e3","narration":"点击登录"}`),
			}, nil
		}
		mu.Lock()
		secondCallMsgs = append([]wire.ModelMessage(nil), p.Messages...)
		mu.Unlock()
		return wire.ModelCompleteResult{
			Model: "deepseek-v4.1-flash",
			JSON:  json.RawMessage(`{"action":"finish","answer":"done","verified":true}`),
		}, nil
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatalf("init: %v", err)
	}
	dev := deviceEntry{id: "dev_hist", name: "ExamplePhone Alpha", online: true, enabled: true, ready: true}
	task, err := a.runner.start(dev, hub, a.bridge, "login", "", "", nil)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	for i := 0; i < 20; i++ {
		cur, _, _ := a.runner.wait(context.Background(), dev.id, task.TaskID, 2)
		if isTerminalStatus(cur.Status) {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	foundAssistantWithRef := false
	for _, m := range secondCallMsgs {
		if m.Role == wire.ModelRoleAssistant && strings.Contains(m.Content, `"action":"tap"`) && strings.Contains(m.Content, `"ref":"@e3"`) {
			foundAssistantWithRef = true
		}
	}
	if !foundAssistantWithRef {
		t.Fatalf("expected step 2 assistant history to preserve ref @e3, got messages: %#v", secondCallMsgs)
	}
}

func TestV035NormalizeAndLocalPreValidationTapRecovery(t *testing.T) {
	obs := screenObserveResponse{
		TopPackage: "com.example.app",
		Elements: []screenElement{
			{Ref: "@e1", Role: "ViewGroup", Name: "Outer", Bounds: []int{0, 0, 1080, 1000}, Clickable: false},
			{Ref: "@e2", Role: "Button", Name: "立即登录", Bounds: []int{200, 500, 880, 620}, Clickable: true},
		},
	}

	// 1) tap with (x, y) inside @e2 bounds recovers @e2 (smallest area) and stays action="tap"
	x, y := 540, 560
	act1, p1 := normalizePlannedAction(hubPlannedAction{Action: "tap", X: &x, Y: &y}, obs)
	if act1 != "tap" || p1["ref"] != "@e2" {
		t.Fatalf("expected tap recovered to @e2, got action=%q params=%#v", act1, p1)
	}

	// 2) tap with (x, y) outside all bounds rewrites to tap_xy
	xOut, yOut := 540, 1800
	act2, p2 := normalizePlannedAction(hubPlannedAction{Action: "tap", X: &xOut, Y: &yOut}, obs)
	if act2 != "tap_xy" || p2["x"] != 540 || p2["y"] != 1800 {
		t.Fatalf("expected tap(x,y) outside bounds -> tap_xy, got action=%q params=%#v", act2, p2)
	}

	// 3) tap missing ref but narration mentions @e2 recovers @e2
	act3, p3 := normalizePlannedAction(hubPlannedAction{Action: "tap", Narration: "点击 @e2 立即登录"}, obs)
	if act3 != "tap" || p3["ref"] != "@e2" {
		t.Fatalf("expected tap ref extracted from narration @e2, got action=%q params=%#v", act3, p3)
	}

	// 4) tap completely missing ref & coords fails local pre-validation BEFORE RPC and self-corrects without burning step
	var actionRPCCount atomic.Int32
	var modelCallCount atomic.Int32
	var sawCorrectionFeedback atomic.Bool
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_val", "ExamplePhone Alpha", "EX-ALPHA1"))
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t_val"}), nil
		case phoneControlOpObserve:
			return okCallResult(p, screenObserveResponse{SnapshotID: "snap_v", TopPackage: "com.example.app", Width: 1080, Height: 2340, Elements: obs.Elements}), nil
		case phoneControlOpAction:
			actionRPCCount.Add(1)
			return okCallResult(p, screenActionResponse{OK: true, Detail: "Clicked @e2"}), nil
		}
		return okCallResult(p, map[string]any{"ok": true}), nil
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		n := modelCallCount.Add(1)
		switch n {
		case 1:
			// Bad tap without ref/coords
			return wire.ModelCompleteResult{Model: "deepseek-v4.1-flash", JSON: json.RawMessage(`{"action":"tap","narration":"点击按钮"}`)}, nil
		case 2:
			last := p.Messages[len(p.Messages)-1].Content
			if strings.Contains(last, `requires top-level field "ref"`) && strings.Contains(last, `action="tap_xy"`) {
				sawCorrectionFeedback.Store(true)
			}
			return wire.ModelCompleteResult{Model: "deepseek-v4.1-flash", JSON: json.RawMessage(`{"action":"tap","ref":"@e2","narration":"点击登录"}`)}, nil
		default:
			return wire.ModelCompleteResult{Model: "deepseek-v4.1-flash", JSON: json.RawMessage(`{"action":"finish","answer":"ok","verified":true}`)}, nil
		}
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatalf("init: %v", err)
	}
	dev := deviceEntry{id: "dev_val", name: "ExamplePhone Alpha", online: true, enabled: true, ready: true}
	task, err := a.runner.start(dev, hub, a.bridge, "tap login", "", "", nil)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	var finalTask remoteTask
	for i := 0; i < 20; i++ {
		cur, _, _ := a.runner.wait(context.Background(), dev.id, task.TaskID, 2)
		finalTask = cur
		if isTerminalStatus(cur.Status) {
			break
		}
	}
	if finalTask.Status != "done" {
		t.Fatalf("expected done, got %s (%s)", finalTask.Status, finalTask.Reason)
	}
	if !sawCorrectionFeedback.Load() {
		t.Fatalf("expected precise top-level field correction feedback on local validation failure")
	}
	if got := actionRPCCount.Load(); got != 1 {
		t.Fatalf("expected only 1 remote action RPC (invalid tap must be rejected locally), got %d", got)
	}
	if stepVal(finalTask.Step) != 2 {
		t.Fatalf("local pre-validation retry should not burn a real step (expected step=2, got %d)", stepVal(finalTask.Step))
	}

	// Schema & prompt checks
	if !json.Valid(hubActionJSONSchema) {
		t.Fatalf("hubActionJSONSchema is not valid JSON: %s", string(hubActionJSONSchema))
	}
	if !strings.Contains(string(hubActionJSONSchema), `"description"`) || !strings.Contains(string(hubActionJSONSchema), `"requires_foreground"`) {
		t.Fatalf("hubActionJSONSchema missing description or requires_foreground")
	}
	sys := buildHubSystemPrompt(safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true})
	if !strings.Contains(sys, `{"action":"tap","ref":"@e3"`) || !strings.Contains(sys, "ime_visible=true") {
		t.Fatalf("system prompt missing JSON example or ime_visible rule:\n%s", sys)
	}
}

func TestV035EmptyTreeDiagnosticsLockedAndBlackScreenshot(t *testing.T) {
	t.Run("locked_display0_pauses_instead_of_blind_running", func(t *testing.T) {
		var resumed atomic.Bool
		var sawSessionReq screenSessionRequest
		var sessMu sync.Mutex
		var obsCalls atomic.Int32

		hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_lock", "ExamplePhone Alpha", "EX-ALPHA1"))
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				var req screenSessionRequest
				_ = json.Unmarshal(payload.Args, &req)
				if req.Status == "waiting_on_phone" {
					sessMu.Lock()
					sawSessionReq = req
					sessMu.Unlock()
				}
				return okCallResult(p, screenSessionResponse{
					TaskID: req.TaskID,
					OverlayControl: overlayControlState{
						ResumedFromPhone: resumed.Load(),
						HandoverPhase:    "pending_attention",
					},
				}), nil
			case phoneControlOpObserve:
				n := obsCalls.Add(1)
				if n == 1 {
					return okCallResult(p, screenObserveResponse{
						SnapshotID:          "snap_empty",
						DisplayID:           0,
						UsingVirtualDisplay: false,
						TopPackage:          "",
						Elements:            nil,
					}), nil
				}
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "snap_ok",
					DisplayID:  0,
					TopPackage: "com.example.app",
					Elements:   []screenElement{{Ref: "@e1", Role: "TextView", Name: "已登录"}},
				}), nil
			case phoneControlOpDeviceState:
				return okCallResult(p, deviceResponse{
					Status: "locked",
					Ready:  false,
					Device: &deviceState{Interactive: false, DeviceLocked: true, KeyguardShowing: true, HelperAvailable: true},
				}), nil
			}
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
		hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"finish","answer":"unlocked ok","verified":true}`)}, nil
		}

		a := newApp()
		a.runner.overlayPollMs = 15 * time.Millisecond
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
			t.Fatalf("init: %v", err)
		}
		dev := deviceEntry{id: "dev_lock", name: "ExamplePhone Alpha", online: true, enabled: true, ready: true}
		task, err := a.runner.start(dev, hub, a.bridge, "check login", "", "", nil)
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := a.runner.get(dev.id, task.TaskID)
			if cur.Status == "waiting_on_phone" && cur.WaitingFor == "screen_locked" {
				break
			}
			<-time.After(15 * time.Millisecond)
		}
		cur, _ := a.runner.get(dev.id, task.TaskID)
		if cur.Status != "waiting_on_phone" || cur.WaitingFor != "screen_locked" {
			t.Fatalf("expected waiting_on_phone(screen_locked), got %s (%s)", cur.Status, cur.WaitingFor)
		}
		sessMu.Lock()
		reqFg := sawSessionReq.RequiresForeground != nil && *sawSessionReq.RequiresForeground
		sessMu.Unlock()
		if !reqFg {
			t.Fatalf("expected requires_foreground=true for screen_locked")
		}

		resumed.Store(true)
		for i := 0; i < 20; i++ {
			c, _, _ := a.runner.wait(context.Background(), dev.id, task.TaskID, 2)
			if isTerminalStatus(c.Status) {
				if c.Status != "done" {
					t.Fatalf("expected done after unlock resume, got %s (%s)", c.Status, c.Reason)
				}
				return
			}
		}
		t.Fatalf("task did not finish after unlock resume")
	})

	t.Run("unlocked_empty_tree_triggers_diagnostic_screenshot", func(t *testing.T) {
		blackB64 := makeSolidJpegBase64(t, 0, 0, 0)
		var sawDiagShot atomic.Bool
		var sawDiagInPrompt atomic.Bool

		hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_blk", "ExamplePhone Alpha", "EX-ALPHA1"))
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				return okCallResult(p, screenSessionResponse{TaskID: "t_blk"}), nil
			case phoneControlOpDeviceState:
				return okCallResult(p, deviceResponse{
					Status: "ready",
					Ready:  true,
					Device: &deviceState{Interactive: true, DeviceLocked: false, HelperAvailable: true, Ready: true},
				}), nil
			case phoneControlOpObserve:
				var req screenObserveRequest
				_ = json.Unmarshal(payload.Args, &req)
				resp := screenObserveResponse{
					SnapshotID:        "snap_e",
					DisplayID:         2,
					Width:             1080,
					Height:            2340,
					TopPackage:        "",
					Elements:          nil,
					WindowDiagnostics: "0 app windows (FLAG_SECURE)",
				}
				if req.IncludeScreenshot {
					sawDiagShot.Store(true)
					resp.Screenshot = &screenScreenshot{
						MimeType:   "image/jpeg",
						Width:      64,
						Height:     128,
						Bytes:      len(blackB64),
						DataBase64: blackB64,
					}
				}
				return okCallResult(p, resp), nil
			}
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
		hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			msg := lastUserText(p.Messages)
			if strings.Contains(msg, "Empty-screen diagnostic:") && strings.Contains(msg, "all-black") {
				sawDiagInPrompt.Store(true)
			}
			return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"finish","answer":"protected page detected","verified":false}`)}, nil
		}

		a := newApp()
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
			t.Fatalf("init: %v", err)
		}
		dev := deviceEntry{id: "dev_blk", name: "ExamplePhone Alpha", online: true, enabled: true, ready: true}
		task, err := a.runner.start(dev, hub, a.bridge, "open bank", "", "", nil)
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		for i := 0; i < 20; i++ {
			c, _, _ := a.runner.wait(context.Background(), dev.id, task.TaskID, 2)
			if isTerminalStatus(c.Status) {
				break
			}
		}
		if !sawDiagShot.Load() {
			t.Fatalf("expected diagnostic observe with include_screenshot=true on empty tree")
		}
		if !sawDiagInPrompt.Load() {
			t.Fatalf("expected all-black empty-screen diagnostic note in model prompt")
		}
	})
}

func TestV035NonIntrusiveHandoverProtocolPhasesCancelAndTimeout(t *testing.T) {
	t.Run("phases_and_task_status_formatting", func(t *testing.T) {
		var phase atomic.Value
		phase.Store("pending_attention")
		var resumed atomic.Bool
		var sessionReqs []screenSessionRequest
		var mu sync.Mutex

		hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_ho1", "ExamplePhone Alpha", "EX-ALPHA1"))
		hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				var req screenSessionRequest
				_ = json.Unmarshal(payload.Args, &req)
				mu.Lock()
				sessionReqs = append(sessionReqs, req)
				mu.Unlock()
				return okCallResult(p, screenSessionResponse{
					TaskID: req.TaskID,
					OverlayControl: overlayControlState{
						HandoverPhase:    phase.Load().(string),
						ResumedFromPhone: resumed.Load(),
					},
				}), nil
			case phoneControlOpObserve:
				ime := true
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "snap_1",
					TopPackage: "com.example.carrier.demo",
					Width:      1080,
					Height:     2340,
					ImeVisible: &ime,
					Elements:   []screenElement{{Ref: "@e1", Role: "View", Name: "滑块验证"}},
				}), nil
			}
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
		var calls atomic.Int32
		hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			if calls.Add(1) == 1 {
				if !strings.Contains(p.Messages[len(p.Messages)-1].Content, "IME visible: true") {
					t.Errorf("expected IME visible: true in observation prompt")
				}
				return wire.ModelCompleteResult{
					Model: "test",
					JSON:  json.RawMessage(`{"action":"hand_to_user","reason":"请拖动拼图滑块完成验证","requires_foreground":false,"handover_hint":"inline"}`),
				}, nil
			}
			return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"finish","answer":"verified","verified":true}`)}, nil
		}

		a := newApp()
		a.runner.overlayPollMs = 15 * time.Millisecond
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
			t.Fatalf("init: %v", err)
		}
		dev := deviceEntry{id: "dev_ho1", name: "ExamplePhone Alpha", online: true, enabled: true, ready: true}
		task, err := a.runner.start(dev, hub, a.bridge, "complete captcha", "", "", nil)
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := a.runner.get(dev.id, task.TaskID)
			if cur.Status == "waiting_on_phone" {
				break
			}
			<-time.After(15 * time.Millisecond)
		}
		phase.Store("inline")
		<-time.After(45 * time.Millisecond)
		stOut, err := a.callTool(context.Background(), "personaphone_task_status", mustJSON(map[string]any{"task_id": task.TaskID}))
		if err != nil {
			t.Fatalf("task_status: %v", err)
		}
		if !strings.Contains(stOut, "Handover: phase=inline | mode=inline") || !strings.Contains(stOut, "non-intrusively") {
			t.Fatalf("unexpected task_status output:\n%s", stOut)
		}

		resumed.Store(true)
		for i := 0; i < 20; i++ {
			c, _, _ := a.runner.wait(context.Background(), dev.id, task.TaskID, 2)
			if isTerminalStatus(c.Status) {
				if c.Status != "done" {
					t.Fatalf("expected done, got %s", c.Status)
				}
				break
			}
		}

		mu.Lock()
		defer mu.Unlock()
		var waitReq *screenSessionRequest
		for i := range sessionReqs {
			if sessionReqs[i].Status == "waiting_on_phone" {
				waitReq = &sessionReqs[i]
				break
			}
		}
		if waitReq == nil {
			t.Fatalf("expected waiting_on_phone session request")
		}
		if waitReq.HandoverTimeoutS != 300 || waitReq.HandoverHint != "inline" || waitReq.RequiresForeground == nil || *waitReq.RequiresForeground {
			t.Fatalf("unexpected waiting_on_phone session fields: %+v", *waitReq)
		}
	})

	t.Run("user_cancelled_and_handover_timeout", func(t *testing.T) {
		// 1) user_cancelled=true cancels cleanly
		hubCancel := newFakeDeviceRelayHub(makeV033RelayDevice("dev_ho2", "ExamplePhone Alpha", "EX-ALPHA1"))
		hubCancel.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				return okCallResult(p, screenSessionResponse{
					OverlayControl: overlayControlState{UserCancelled: true, HandoverPhase: "pending_attention"},
				}), nil
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "snap_c", TopPackage: "com.test", Width: 1080, Height: 2340,
					Elements: []screenElement{{Ref: "@e1", Role: "View", Name: "滑块"}},
				}), nil
			}
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
		hubCancel.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"hand_to_user","reason":"验证"}`)}, nil
		}
		a1 := newApp()
		a1.runner.overlayPollMs = 15 * time.Millisecond
		_, _ = a1.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hubCancel)
		dev1 := deviceEntry{id: "dev_ho2", name: "ExamplePhone Alpha", online: true, enabled: true, ready: true}
		t1, _ := a1.runner.start(dev1, hubCancel, a1.bridge, "cancel test", "", "", nil)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := a1.runner.get(dev1.id, t1.TaskID)
			if isTerminalStatus(cur.Status) {
				if cur.Status != "cancelled" {
					t.Fatalf("expected cancelled on user_cancelled=true, got %s", cur.Status)
				}
				break
			}
			<-time.After(15 * time.Millisecond)
		}

		// 2) Handover timeout terminates cleanly with failure_kind=user_handover_timeout
		hubTimeout := newFakeDeviceRelayHub(makeV033RelayDevice("dev_ho3", "ExamplePhone Alpha", "EX-ALPHA1"))
		hubTimeout.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				return okCallResult(p, screenSessionResponse{
					OverlayControl: overlayControlState{HandoverPhase: "pending_attention"},
				}), nil
			case phoneControlOpObserve:
				return okCallResult(p, screenObserveResponse{
					SnapshotID: "snap_t", TopPackage: "com.test", Width: 1080, Height: 2340,
					Elements: []screenElement{{Ref: "@e1", Role: "View", Name: "滑块"}},
				}), nil
			}
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
		hubTimeout.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"hand_to_user","reason":"请验证"}`)}, nil
		}
		a2 := newApp()
		a2.runner.overlayPollMs = 15 * time.Millisecond
		_, _ = a2.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hubTimeout)
		a2.runner.setHandoverTimeout(80 * time.Millisecond)
		dev2 := deviceEntry{id: "dev_ho3", name: "ExamplePhone Alpha", online: true, enabled: true, ready: true}
		t2, _ := a2.runner.start(dev2, hubTimeout, a2.bridge, "timeout test", "", "", nil)
		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := a2.runner.get(dev2.id, t2.TaskID)
			if isTerminalStatus(cur.Status) {
				if cur.Status != "failed" || cur.FailureKind != "user_handover_timeout" {
					t.Fatalf("expected failed(user_handover_timeout), got %s (%s)", cur.Status, cur.FailureKind)
				}
				return
			}
			<-time.After(15 * time.Millisecond)
		}
		t.Fatalf("expected handover timeout failure")
	})
}
