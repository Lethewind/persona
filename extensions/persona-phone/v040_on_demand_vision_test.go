package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func testVisionJPEG() *screenScreenshot {
	raw := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0xFF, 0xD9}
	return &screenScreenshot{
		MimeType:   "image/jpeg",
		Width:      324,
		Height:     720,
		ScaleX:     0.3,
		ScaleY:     0.3,
		Bytes:      len(raw),
		DataBase64: base64.StdEncoding.EncodeToString(raw),
	}
}

func normalRichScreen(hash int64) screenObserveResponse {
	return screenObserveResponse{
		SnapshotID: "snap_rich",
		DisplayID:  0,
		Width:      1080,
		Height:     2400,
		TopPackage: "com.android.settings",
		UIHash:     hash,
		Elements: []screenElement{
			{Ref: "@e1", Role: "TextView", Name: "Settings", CenterX: 180, CenterY: 160},
			{Ref: "@e2", Role: "Button", Name: "Network & internet", CenterX: 540, CenterY: 360, Clickable: true},
			{Ref: "@e3", Role: "Button", Name: "Connected devices", CenterX: 540, CenterY: 540, Clickable: true},
			{Ref: "@e4", Role: "Button", Name: "Apps", CenterX: 540, CenterY: 720, Clickable: true},
			{Ref: "@e5", Role: "Button", Name: "Battery", CenterX: 540, CenterY: 900, Clickable: true},
			{Ref: "@e6", Role: "Button", Name: "Display", CenterX: 540, CenterY: 1080, Clickable: true},
		},
	}
}

func waitForTerminalTask(t *testing.T, r *hubRunner, devID, taskID string) remoteTask {
	t.Helper()
	var task remoteTask
	for i := 0; i < 30; i++ {
		var ok bool
		var err error
		task, ok, err = r.wait(context.Background(), devID, taskID, 5)
		if !ok || err != nil {
			t.Fatalf("wait failed: ok=%t err=%v", ok, err)
		}
		if isTerminalStatus(task.Status) {
			return task
		}
	}
	t.Fatalf("task %s did not reach terminal status, last=%+v", taskID, task)
	return task
}

func countImageParts(msgs []wire.ModelMessage) (total int, inHistory int) {
	for idx, m := range msgs {
		for _, p := range m.Parts {
			if p.Type == wire.ModelContentPartTypeImage {
				total++
				if idx < len(msgs)-1 {
					inHistory++
				}
			}
		}
	}
	return total, inHistory
}

func TestV040RegularStepsStayTextOnlyLowLatency(t *testing.T) {
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))

	var mu sync.Mutex
	var observeReqs []screenObserveRequest
	var modelCalls []wire.ModelCompleteParams
	stepNum := 0

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			observeReqs = append(observeReqs, req)
			stepNum++
			h := int64(1000 + stepNum)
			mu.Unlock()
			return okCallResult(p, normalRichScreen(h)), nil
		case phoneControlOpAction:
			return okCallResult(p, screenActionResponse{OK: true, Detail: "tapped"}), nil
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
				Model: "vision-fast",
				JSON:  json.RawMessage(`{"action":"tap","ref":"@e5","narration":"Open Battery"}`),
			}, nil
		}
		return wire.ModelCompleteResult{
			Model: "vision-fast",
			JSON:  json.RawMessage(`{"action":"finish","answer":"Battery is 85%","verified":true}`),
		}, nil
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"Check battery level"}`))
	if err != nil {
		t.Fatal(err)
	}
	taskID := strings.Fields(out)[4]
	task := waitForTerminalTask(t, a.runner, "dev_demo_2", taskID)
	if task.Status != "done" {
		t.Fatalf("task = %+v, want done", task)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(observeReqs) != 2 {
		t.Fatalf("observe calls = %d, want 2", len(observeReqs))
	}
	for i, req := range observeReqs {
		if req.IncludeScreenshot {
			t.Fatalf("regular step %d unexpectedly requested screenshot: %+v", i+1, req)
		}
	}
	for i, mc := range modelCalls {
		total, _ := countImageParts(mc.Messages)
		if total != 0 {
			t.Fatalf("model call %d had %d image parts on regular text-only screen", i+1, total)
		}
		last := mc.Messages[len(mc.Messages)-1]
		if last.Content == "" || len(last.Parts) != 0 {
			t.Fatalf("regular step %d should send plain Content string, got Content=%q Parts=%d", i+1, last.Content, len(last.Parts))
		}
	}
}

func TestV040OnDemandVisionTriggersAndHistoryStripping(t *testing.T) {
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))

	var mu sync.Mutex
	var observeReqs []screenObserveRequest
	var modelCalls []wire.ModelCompleteParams

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			observeReqs = append(observeReqs, req)
			mu.Unlock()
			obs := screenObserveResponse{
				SnapshotID: "snap_cal",
				DisplayID:  0,
				Width:      1080,
				Height:     2400,
				TopPackage: "ctrip.android.view",
				UIHash:     555666,
				VisibleTexts: []string{
					"选择出发日期", "2026年12月", "周日", "周一", "周二", "周三", "周四", "周五", "周六",
				},
				Elements: []screenElement{
					{Ref: "@e1", Role: "View", Name: "选择出发日期", CenterX: 540, CenterY: 200},
					{Ref: "@e2", Role: "View", Name: "2026年12月", CenterX: 540, CenterY: 420},
					{Ref: "@e3", Role: "View", Name: "低价日历", CenterX: 540, CenterY: 600},
					{Ref: "@e4", Role: "View", Name: "含税", CenterX: 540, CenterY: 700},
					{Ref: "@e5", Role: "View", Name: "直飞", CenterX: 540, CenterY: 760},
				},
			}
			if req.IncludeScreenshot {
				obs.Screenshot = testVisionJPEG()
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			return okCallResult(p, screenActionResponse{OK: true, Detail: "tapped Dec 25"}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}

	step := 0
	hub.onModel = func(_ context.Context, params wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		modelCalls = append(modelCalls, params)
		step++
		cur := step
		mu.Unlock()
		if cur == 1 {
			return wire.ModelCompleteResult{
				Model: "gemini-vision",
				JSON:  json.RawMessage(`{"action":"tap_xy","x":760,"y":1320,"narration":"Tap Dec 25 on calendar"}`),
			}, nil
		}
		return wire.ModelCompleteResult{
			Model: "gemini-vision",
			JSON:  json.RawMessage(`{"action":"finish","answer":"Selected Dec 25, SGD 280","verified":true}`),
		}, nil
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"查携程12月25日新加坡飞深圳机票"}`))
	if err != nil {
		t.Fatal(err)
	}
	taskID := strings.Fields(out)[4]
	task := waitForTerminalTask(t, a.runner, "dev_demo_2", taskID)
	if task.Status != "done" {
		t.Fatalf("task = %+v, want done", task)
	}

	mu.Lock()
	defer mu.Unlock()
	saw1440 := false
	for _, req := range observeReqs {
		if req.IncludeScreenshot && req.ScreenshotMaxEdge == 1440 && req.ScreenshotQuality == 65 {
			saw1440 = true
		}
	}
	if !saw1440 {
		t.Fatalf("expected on-demand 1440px JPEG screenshot observe on calendar screen, reqs=%+v", observeReqs)
	}
	if len(modelCalls) != 2 {
		t.Fatalf("modelCalls = %d, want 2", len(modelCalls))
	}
	for i, mc := range modelCalls {
		total, inHist := countImageParts(mc.Messages)
		if total != 1 {
			t.Fatalf("model call %d: total image parts = %d, want 1 (current turn only)", i+1, total)
		}
		if inHist != 0 {
			t.Fatalf("model call %d leaked %d images into historical turns (token explosion guard)", i+1, inHist)
		}
		last := mc.Messages[len(mc.Messages)-1]
		if len(last.Parts) != 2 || last.Parts[0].Type != wire.ModelContentPartTypeText || last.Parts[1].Type != wire.ModelContentPartTypeImage {
			t.Fatalf("model call %d last parts = %+v, want [text, image]", i+1, last.Parts)
		}
		if last.Parts[1].MimeType != "image/jpeg" || !strings.Contains(last.Parts[0].Text, "calendar_or_date_picker") {
			t.Fatalf("model call %d missing calendar trigger note or jpeg mime: %+v", i+1, last.Parts[0].Text)
		}
	}

	rec, ok, err := a.runner.export("dev_demo_2", taskID, "")
	if !ok || err != nil {
		t.Fatalf("export: ok=%t err=%v", ok, err)
	}
	if rec.IncludesScreenshots {
		t.Fatal("export must never persist raw screenshots")
	}
	if !strings.Contains(string(rec.Run), `"vision_calls":2`) {
		t.Fatalf("export run summary missing vision_calls=2: %s", string(rec.Run))
	}
}

func TestV040ModelExplicitInspectScreenAndDebounce(t *testing.T) {
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))

	var mu sync.Mutex
	var screenshotObserved int
	var callsWithImg []int

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := normalRichScreen(777)
			if req.IncludeScreenshot {
				mu.Lock()
				screenshotObserved++
				mu.Unlock()
				obs.Screenshot = testVisionJPEG()
			}
			return okCallResult(p, obs), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}

	turn := 0
	hub.onModel = func(_ context.Context, params wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		turn++
		cur := turn
		total, _ := countImageParts(params.Messages)
		callsWithImg = append(callsWithImg, total)
		mu.Unlock()
		switch cur {
		case 1:
			return wire.ModelCompleteResult{
				Model: "vision-pro",
				JSON:  json.RawMessage(`{"action":"inspect_screen","narration":"Need visual check"}`),
			}, nil
		case 2:
			// Request inspect_screen again while screenshot was already provided -> should be debounced!
			return wire.ModelCompleteResult{
				Model: "vision-pro",
				JSON:  json.RawMessage(`{"action":"inspect_screen","narration":"Duplicate check"}`),
			}, nil
		default:
			return wire.ModelCompleteResult{
				Model: "vision-pro",
				JSON:  json.RawMessage(`{"action":"finish","answer":"Checked","verified":true}`),
			}, nil
		}
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"Check icon color"}`))
	if err != nil {
		t.Fatal(err)
	}
	taskID := strings.Fields(out)[4]
	task := waitForTerminalTask(t, a.runner, "dev_demo_2", taskID)
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}

	mu.Lock()
	defer mu.Unlock()
	if screenshotObserved != 1 {
		t.Fatalf("screenshotObserved = %d, want 1 (debounced duplicate inspect_screen)", screenshotObserved)
	}
	// Turn 1: text-only (0 img), Turn 2: model_requested (1 img), Turn 3: debounced back to text-only (0 img)
	if len(callsWithImg) != 3 || callsWithImg[0] != 0 || callsWithImg[1] != 1 || callsWithImg[2] != 0 {
		t.Fatalf("callsWithImg = %v, want [0 1 0]", callsWithImg)
	}
}

func TestV040GracefulFallbackWhenModelDoesNotSupportImageInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{
			name: "structured_image_input_unsupported",
			err: &ext.Error{
				Code:    wire.ModelErrorCodeImageInputUnsupported,
				Message: "model.complete: model deepseek-text does not support image input",
				Data:    json.RawMessage(`{"model":"deepseek-text","reason":"model_metadata_image_input_false"}`),
			},
		},
		{
			name: "legacy_hub_unknown_parts_field",
			err: &ext.Error{
				Code:    wire.ModelErrorCodeInvalidParams,
				Message: `model.complete: json: unknown field "parts"`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
			var mu sync.Mutex
			screenshotObsCalls := 0
			modelCallIdx := 0
			var imageCounts []int

			hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
				switch payload.Op {
				case phoneControlOpSession:
					return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
				case phoneControlOpObserve:
					var req screenObserveRequest
					_ = json.Unmarshal(payload.Args, &req)
					obs := screenObserveResponse{
						SnapshotID: "snap_sparse",
						DisplayID:  0,
						Width:      1080,
						Height:     2400,
						TopPackage: "com.example.webview",
						UIHash:     4242,
						Elements: []screenElement{
							{Ref: "@e1", Role: "WebView", Name: "Flight Search", CenterX: 540, CenterY: 1000, Clickable: true},
						},
					}
					if req.IncludeScreenshot {
						mu.Lock()
						screenshotObsCalls++
						mu.Unlock()
						obs.Screenshot = testVisionJPEG()
					}
					return okCallResult(p, obs), nil
				case phoneControlOpAction:
					return okCallResult(p, screenActionResponse{OK: true, Detail: "tapped"}), nil
				default:
					return okCallResult(p, map[string]any{"ok": true}), nil
				}
			}

			hub.onModel = func(_ context.Context, params wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
				mu.Lock()
				modelCallIdx++
				cur := modelCallIdx
				imgs, _ := countImageParts(params.Messages)
				imageCounts = append(imageCounts, imgs)
				mu.Unlock()
				if imgs > 0 {
					return wire.ModelCompleteResult{}, tc.err
				}
				if cur == 2 {
					return wire.ModelCompleteResult{
						Model: "deepseek-text",
						JSON:  json.RawMessage(`{"action":"tap","ref":"@e1","narration":"Tap webview fallback"}`),
					}, nil
				}
				return wire.ModelCompleteResult{
					Model: "deepseek-text",
					JSON:  json.RawMessage(`{"action":"finish","answer":"Completed in text-only fallback","verified":true}`),
				}, nil
			}

			a := newApp()
			if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
				t.Fatal(err)
			}
			out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"Test fallback"}`))
			if err != nil {
				t.Fatal(err)
			}
			taskID := strings.Fields(out)[4]
			task := waitForTerminalTask(t, a.runner, "dev_demo_2", taskID)
			if task.Status != "done" || task.Answer != "Completed in text-only fallback" {
				t.Fatalf("task = %+v, want graceful done after text fallback", task)
			}

			mu.Lock()
			gotShotCalls := screenshotObsCalls
			gotImgCounts := append([]int(nil), imageCounts...)
			mu.Unlock()

			// Screenshot captured only once (step 1); after fallback, step 2 never captures screenshots again.
			if gotShotCalls != 1 {
				t.Fatalf("screenshotObsCalls = %d, want 1 (disabled after fallback)", gotShotCalls)
			}
			// Call 1: image rejected; Call 2: immediate same-step text retry; Call 3: step 2 text-only.
			if len(gotImgCounts) != 3 || gotImgCounts[0] != 1 || gotImgCounts[1] != 0 || gotImgCounts[2] != 0 {
				t.Fatalf("imageCounts = %v, want [1 0 0]", gotImgCounts)
			}

			rec, ok, err := a.runner.export("dev_demo_2", taskID, "")
			if !ok || err != nil {
				t.Fatalf("export: ok=%t err=%v", ok, err)
			}
			if !strings.Contains(string(rec.Run), `"vision_fallback":true`) {
				t.Fatalf("export run summary missing vision_fallback=true: %s", string(rec.Run))
			}
			foundFallbackEv := false
			for _, ev := range rec.Events {
				if strings.Contains(string(ev), `"kind":"vision_fallback"`) {
					foundFallbackEv = true
					break
				}
			}
			if !foundFallbackEv {
				t.Fatalf("expected observable vision_fallback event in exported events: %v", rec.Events)
			}
		})
	}
}

func TestV040VisionGuardsSizePasswordAndHeuristics(t *testing.T) {
	// 1. Oversize screenshot (>1 MiB) and bad magic rejected cleanly.
	oversize := &screenScreenshot{
		MimeType:   "image/jpeg",
		DataBase64: base64.StdEncoding.EncodeToString(make([]byte, hubVisionMaxImageBytes+1)),
	}
	if _, err := prepareVisionAttachment(oversize); err == nil {
		t.Fatal("expected oversize screenshot to be rejected")
	}
	badMagic := &screenScreenshot{
		MimeType:   "image/jpeg",
		DataBase64: base64.StdEncoding.EncodeToString([]byte("not a jpeg")),
	}
	if _, err := prepareVisionAttachment(badMagic); err == nil {
		t.Fatal("expected mismatched magic bytes to be rejected")
	}
	if prep, err := prepareVisionAttachment(testVisionJPEG()); err != nil || prep.MimeType != "image/jpeg" {
		t.Fatalf("valid jpeg rejected: %+v %v", prep, err)
	}

	// 2. Heuristic triggers: stagnation, calendar, webview, sparse, and rich non-trigger.
	if r := selectOnDemandVisionReason(normalRichScreen(1), "STAGNATION WARNING: stuck", ""); r != "stagnation_guard" {
		t.Fatalf("stagnation trigger = %q", r)
	}
	if r := selectOnDemandVisionReason(normalRichScreen(1), "", "model_requested"); r != "model_requested" {
		t.Fatalf("explicit trigger = %q", r)
	}
	if r := selectOnDemandVisionReason(normalRichScreen(1), "", ""); r != "" {
		t.Fatalf("rich normal screen must not trigger vision, got %q", r)
	}
	sparse := screenObserveResponse{
		TopPackage: "com.custom.app",
		Elements: []screenElement{
			{Ref: "@e1", Role: "View", Name: ""},
			{Ref: "@e2", Role: "View", Name: ""},
		},
	}
	if r := selectOnDemandVisionReason(sparse, "", ""); r != "webview_or_sparse_tree" {
		t.Fatalf("sparse screen trigger = %q", r)
	}

	// 3. stripHistoryImages removes any old Parts while keeping textual context.
	hist := []wire.ModelMessage{
		{
			Role: wire.ModelRoleUser,
			Parts: []wire.ModelContentPart{
				{Type: wire.ModelContentPartTypeText, Text: "old obs"},
				{Type: wire.ModelContentPartTypeImage, MimeType: "image/jpeg", ImageBase64: testVisionJPEG().DataBase64},
			},
		},
		{Role: wire.ModelRoleAssistant, Content: `{"action":"scroll"}`},
	}
	trimmed := trimHubHistory(hist, hubHistoryMaxMessages)
	if len(trimmed[0].Parts) != 0 || trimmed[0].Content != "old obs" {
		t.Fatalf("history images not stripped: %+v", trimmed[0])
	}

	// 4. Password screen never captures on-demand screenshot even on sparse tree.
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	shotTaken := false
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.IncludeScreenshot {
				mu.Lock()
				shotTaken = true
				mu.Unlock()
			}
			return okCallResult(p, screenObserveResponse{
				SnapshotID:       "snap_pwd",
				Width:            1080,
				Height:           2400,
				TopPackage:       "com.bank.app",
				HasPasswordField: true,
				UIHash:           9001,
				Elements: []screenElement{
					{Ref: "@e1", Role: "EditText", Name: "密码", Editable: true, Secret: true},
				},
			}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		return wire.ModelCompleteResult{
			Model: "vision-pro",
			JSON:  json.RawMessage(`{"action":"finish","answer":"Stopped at password","verified":true}`),
		}, nil
	}
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"Check bank login"}`))
	if err != nil {
		t.Fatal(err)
	}
	taskID := strings.Fields(out)[4]
	_ = waitForTerminalTask(t, a.runner, "dev_demo_2", taskID)
	mu.Lock()
	if shotTaken {
		t.Fatal("password screen must never trigger on-demand screenshot")
	}
	mu.Unlock()
}

func TestV040StagnationGuardTriggersOnDemandVision(t *testing.T) {
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))

	var mu sync.Mutex
	var shotOnSteps []int
	var imgCountByCall []int

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := normalRichScreen(88888) // constant uiHash -> stagnation after step 2
			if req.IncludeScreenshot {
				mu.Lock()
				shotOnSteps = append(shotOnSteps, req.Step)
				mu.Unlock()
				obs.Screenshot = testVisionJPEG()
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			return okCallResult(p, screenActionResponse{OK: true, Detail: "done"}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}

	callIdx := 0
	hub.onModel = func(_ context.Context, params wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		callIdx++
		cur := callIdx
		imgs, inHist := countImageParts(params.Messages)
		if inHist != 0 {
			t.Errorf("call %d leaked %d images into history", cur, inHist)
		}
		imgCountByCall = append(imgCountByCall, imgs)
		mu.Unlock()
		switch cur {
		case 1, 2:
			return wire.ModelCompleteResult{
				Model: "vision-fast",
				JSON:  json.RawMessage(`{"action":"scroll","direction":"down","narration":"scroll"}`),
			}, nil
		default:
			return wire.ModelCompleteResult{
				Model: "vision-fast",
				JSON:  json.RawMessage(`{"action":"finish","answer":"Recovered via vision on step 3","verified":true}`),
			}, nil
		}
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"Unstick rich screen"}`))
	if err != nil {
		t.Fatal(err)
	}
	taskID := strings.Fields(out)[4]
	task := waitForTerminalTask(t, a.runner, "dev_demo_2", taskID)
	if task.Status != "done" || task.Answer != "Recovered via vision on step 3" {
		t.Fatalf("task = %+v", task)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(shotOnSteps) != 1 || shotOnSteps[0] != 3 {
		t.Fatalf("shotOnSteps = %v, want [3] (only on stagnation step 3)", shotOnSteps)
	}
	if len(imgCountByCall) != 3 || imgCountByCall[0] != 0 || imgCountByCall[1] != 0 || imgCountByCall[2] != 1 {
		t.Fatalf("imgCountByCall = %v, want [0 0 1]", imgCountByCall)
	}
}
