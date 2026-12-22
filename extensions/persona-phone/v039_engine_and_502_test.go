package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestV039ModelSettingsURLAndGuidance(t *testing.T) {
	if modelSettingsURL != "persona://settings/extensions/persona-phone" {
		t.Fatalf("modelSettingsURL = %q, want whitelisted persona://settings/extensions/persona-phone", modelSettingsURL)
	}
	if strings.Contains(modelSettingsURL, "persona://open/settings") {
		t.Fatalf("modelSettingsURL must not use blocked persona://open/settings scheme: %q", modelSettingsURL)
	}

	a := newApp()
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		return okCallResult(p, deviceResponse{Status: "ok", Ready: true, Device: &deviceState{Interactive: true, HelperAvailable: true, Ready: true}}), nil
	}
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Action: actionOpenModelSettings, Locale: "zh-Hans"}})
	if err != nil {
		t.Fatalf("action(%s): %v", actionOpenModelSettings, err)
	}
	if res.OpenURL != "persona://settings/extensions/persona-phone" {
		t.Fatalf("OpenURL = %q, want persona://settings/extensions/persona-phone", res.OpenURL)
	}

	for _, tc := range []struct {
		locale string
		want   string
	}{
		{"zh-Hans", "设置 › 模型 › 模型配置 › extension.persona-phone"},
		{"en", "Settings › Models › Model configuration › extension.persona-phone"},
	} {
		view, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: tc.locale}})
		if err != nil {
			t.Fatalf("render(%s): %v", tc.locale, err)
		}
		if err := wire.CheckView(view); err != nil {
			t.Fatalf("CheckView(%s): %v", tc.locale, err)
		}
		found := false
		for _, sec := range view.Sections {
			for _, item := range sec.Items {
				if item.Key == "ext-model-policy" {
					found = true
					if !strings.Contains(item.Subtitle, tc.want) {
						t.Fatalf("locale %s ext-model-policy subtitle = %q, want substring %q", tc.locale, item.Subtitle, tc.want)
					}
				}
			}
		}
		if !found {
			t.Fatalf("locale %s: ext-model-policy row not found", tc.locale)
		}
	}
}

func TestV039MaxStepsConfigAndValidation(t *testing.T) {
	if hubDefaultMaxSteps != 40 || defaultMaxSteps != 40 {
		t.Fatalf("default max steps = (%d, %d), want (40, 40)", hubDefaultMaxSteps, defaultMaxSteps)
	}

	// Manifest declares version 0.4.10 and default_max_steps (10-60, default 40)
	var parsed struct {
		Version       string `json:"version"`
		Configuration struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(manifest, &parsed); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if parsed.Version != "0.4.13" {
		t.Fatalf("manifest version = %q, want 0.4.10", parsed.Version)
	}
	rawProp, ok := parsed.Configuration.Properties["default_max_steps"]
	if !ok {
		t.Fatalf("manifest missing configuration.properties.default_max_steps")
	}
	var prop struct {
		Type        string `json:"type"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Minimum     int    `json:"minimum"`
		Maximum     int    `json:"maximum"`
		Default     int    `json:"default"`
	}
	if err := json.Unmarshal(rawProp, &prop); err != nil {
		t.Fatalf("unmarshal default_max_steps prop: %v", err)
	}
	if prop.Type != "integer" || prop.Minimum != 10 || prop.Maximum != 60 || prop.Default != 40 {
		t.Fatalf("default_max_steps schema = %+v, want integer 10..60 default 40", prop)
	}
	if !strings.Contains(prop.Description, "40") || !strings.Contains(prop.Description, "max_steps") {
		t.Fatalf("default_max_steps description missing expected guidance: %q", prop.Description)
	}

	// Default config -> 40
	a := newApp()
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{}), hub); err != nil {
		t.Fatalf("init default: %v", err)
	}
	if got := a.snapshot().defaultMaxSteps; got != 40 {
		t.Fatalf("defaultMaxSteps = %d, want 40", got)
	}
	if got := a.runner.resolveMaxSteps(0); got != 40 {
		t.Fatalf("runner.resolveMaxSteps(0) = %d, want 40", got)
	}

	// Extension config default_max_steps overrides default 40
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"default_max_steps": 50}), hub); err != nil {
		t.Fatalf("init default_max_steps=50: %v", err)
	}
	if got := a.snapshot().defaultMaxSteps; got != 50 {
		t.Fatalf("defaultMaxSteps = %d, want 50", got)
	}
	if got := a.runner.resolveMaxSteps(0); got != 50 {
		t.Fatalf("runner.resolveMaxSteps(0) = %d, want 50", got)
	}
	// Task max_steps overrides extension config default_max_steps
	if got := a.runner.resolveMaxSteps(15); got != 15 {
		t.Fatalf("runner.resolveMaxSteps(15) = %d, want 15", got)
	}

	// Invalid extension config default_max_steps rejected
	for _, bad := range []int{9, 61} {
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"default_max_steps": bad}), hub); err == nil {
			t.Fatalf("expected error for default_max_steps=%d", bad)
		}
	}

	// runTaskArgs max_steps validation (5-60)
	for _, bad := range []int{0, 4, 61} {
		v := bad
		args := runTaskArgs{Goal: "open settings", MaxSteps: &v}
		if err := args.normalize(); err == nil {
			t.Fatalf("expected error for runTaskArgs.MaxSteps=%d", bad)
		}
	}
	for _, good := range []int{5, 40, 60} {
		v := good
		args := runTaskArgs{Goal: "open settings", MaxSteps: &v}
		if err := args.normalize(); err != nil {
			t.Fatalf("unexpected error for runTaskArgs.MaxSteps=%d: %v", good, err)
		}
	}
}

func TestV039MaxStepsPriorityRuntimeAndStagnationGuard(t *testing.T) {
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))

	var mu sync.Mutex
	var prompts []string
	var sentActions []screenActionRequest

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			return okCallResult(p, screenObserveResponse{
				SnapshotID: "snap_stuck",
				DisplayID:  0,
				Width:      1080,
				Height:     2400,
				TopPackage: "ctrip.android.view",
				UIHash:     99887766,
				Elements: []screenElement{
					{Ref: "@e1", Role: "button", Name: "日历", CenterX: 540, CenterY: 800, Clickable: true},
				},
			}), nil
		case phoneControlOpAction:
			var req screenActionRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			sentActions = append(sentActions, req)
			mu.Unlock()
			return okCallResult(p, screenActionResponse{OK: true, Detail: "scrolled"}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}

	hub.onModel = func(_ context.Context, params wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		if len(params.Messages) > 0 {
			prompts = append(prompts, params.Messages[len(params.Messages)-1].Content)
		}
		mu.Unlock()
		return wire.ModelCompleteResult{
			Model: "test-model",
			JSON:  json.RawMessage(`{"action":"scroll","direction":"down","narration":"scroll calendar"}`),
		}, nil
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{
		"default_max_steps":    30,
		"require_confirmation": false,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}

	// Pass per-task max_steps=5 (overrides config default_max_steps=30)
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"查携程机票","max_steps":5}`))
	if err != nil {
		t.Fatalf("callWriteTool: %v", err)
	}
	fields := strings.Fields(out)
	if len(fields) < 5 {
		t.Fatalf("unexpected run_task output: %q", out)
	}
	taskID := fields[4]

	var task remoteTask
	for i := 0; i < 20; i++ {
		var ok bool
		var werr error
		task, ok, werr = a.runner.wait(context.Background(), "dev_demo_2", taskID, 5)
		if !ok || werr != nil {
			t.Fatalf("wait failed: ok=%t err=%v", ok, werr)
		}
		if isTerminalStatus(task.Status) {
			break
		}
	}

	if task.Status != "failed" || task.FailureKind != "max_steps" {
		t.Fatalf("task = (status=%s, kind=%s, reason=%q), want failed/max_steps", task.Status, task.FailureKind, task.Reason)
	}
	if task.Reason != fmt.Sprintf(runTextsFor("").maxStepsFmt, 5) {
		t.Fatalf("expected task reason to mention limit (5), got %q", task.Reason)
	}

	mu.Lock()
	gotPrompts := append([]string(nil), prompts...)
	gotActions := append([]screenActionRequest(nil), sentActions...)
	mu.Unlock()

	if len(gotActions) != 1 {
		t.Fatalf("executed %d actions, want 1 (unchanged screen blocks duplicates)", len(gotActions))
	}
	if len(gotPrompts) != 5 {
		t.Fatalf("captured %d prompts, want 5", len(gotPrompts))
	}
	if strings.Contains(gotPrompts[0], "STAGNATION WARNING") || strings.Contains(gotPrompts[1], "STAGNATION WARNING") {
		t.Fatalf("stagnation warning fired too early (step 1 or 2)")
	}
	if !strings.Contains(gotPrompts[2], "STAGNATION WARNING") {
		t.Fatalf("expected STAGNATION WARNING on step 3 after 2 unchanged ui_hash steps, got:\n%s", gotPrompts[2])
	}
	if !strings.Contains(gotPrompts[2], "ask_user") || !strings.Contains(gotPrompts[2], "swipe") {
		t.Fatalf("stagnation warning missing swipe/ask_user guidance:\n%s", gotPrompts[2])
	}
}

func TestV039StagnationDetectorAndHistoryWindow(t *testing.T) {
	// 1. Changing uiHash during scrolls should NOT falsely trigger stagnation
	progressing := []hubStepRecord{
		{Step: 1, UIHash: 101, Action: "scroll", Target: "down", OK: true},
		{Step: 2, UIHash: 102, Action: "scroll", Target: "down", OK: true},
	}
	if w := detectStagnationWarning(progressing, 103); w != "" {
		t.Fatalf("expected no warning when ui_hash changes across scrolls, got: %q", w)
	}

	// 2. Repeated identical tap on same ref triggers REPEATED ACTION WARNING even if ui_hash changed (e.g. clock tick)
	repeatedTap := []hubStepRecord{
		{Step: 1, UIHash: 201, Action: "tap", Target: "@e7", OK: true},
		{Step: 2, UIHash: 202, Action: "tap", Target: "@e7", OK: true},
	}
	if w := detectStagnationWarning(repeatedTap, 203); !strings.Contains(w, "REPEATED ACTION WARNING") {
		t.Fatalf("expected REPEATED ACTION WARNING for repeated tap(@e7), got: %q", w)
	}

	// 3. History window preserves up to 10 turns (20 messages) and trims older turns cleanly
	var history []wire.ModelMessage
	for i := 1; i <= 12; i++ {
		history = append(history,
			wire.ModelMessage{Role: wire.ModelRoleUser, Content: fmt.Sprintf("obs-%d", i)},
			wire.ModelMessage{Role: wire.ModelRoleAssistant, Content: fmt.Sprintf("act-%d", i)},
		)
	}
	trimmed := trimHubHistory(history, hubHistoryMaxMessages)
	if len(trimmed) != 20 {
		t.Fatalf("trimmed history len = %d, want 20 (10 turns)", len(trimmed))
	}
	if trimmed[0].Role != wire.ModelRoleUser || trimmed[0].Content != "obs-3" {
		t.Fatalf("trimmed[0] = %+v, want user obs-3", trimmed[0])
	}
	if trimmed[len(trimmed)-1].Content != "act-12" {
		t.Fatalf("trimmed[last] = %+v, want act-12", trimmed[len(trimmed)-1])
	}
}

func TestV039LargeSpanScrollMappingAndSystemPrompt(t *testing.T) {
	obs := screenObserveResponse{
		Width:  1080,
		Height: 2400,
		Elements: []screenElement{
			{Ref: "@e2", Role: "list", Name: "Calendar", Bounds: []int{40, 400, 1040, 2000}, Scrollable: true},
		},
	}

	// distance="long" without ref -> 75% screen height swipe (2100 -> 300)
	act, params := normalizePlannedAction(hubPlannedAction{
		Action:    "scroll",
		Direction: "down",
		Distance:  "long",
	}, obs)
	if act != "swipe" {
		t.Fatalf("scroll(long) action = %q, want swipe", act)
	}
	if _, hasDist := params["distance"]; hasDist {
		t.Fatalf("distance must be stripped before Android RPC: %+v", params)
	}
	if params["x1"] != 540 || params["x2"] != 540 || params["y1"] != 2100 || params["y2"] != 300 {
		t.Fatalf("scroll(long, down) params = %+v, want (540,2100)->(540,300)", params)
	}

	// distance="long" direction="up" -> reversed (300 -> 2100)
	actUp, paramsUp := normalizePlannedAction(hubPlannedAction{
		Action:    "scroll",
		Direction: "up",
		Distance:  "long",
	}, obs)
	if actUp != "swipe" || paramsUp["y1"] != 300 || paramsUp["y2"] != 2100 {
		t.Fatalf("scroll(long, up) = (%q, %+v), want swipe y1=300 y2=2100", actUp, paramsUp)
	}

	// A scrollable node can page directly without synthesizing a gesture.
	actRef, paramsRef := normalizePlannedAction(hubPlannedAction{
		Action:    "scroll",
		Direction: "down",
		Distance:  "long",
		Ref:       "@e2",
	}, obs)
	if actRef != "scroll" || paramsRef["ref"] != "@e2" || paramsRef["direction"] != "down" {
		t.Fatalf("scroll(long, @e2) = (%q, %+v), want native scroll", actRef, paramsRef)
	}

	// distance="medium" or empty -> stays standard scroll without distance param
	actMed, paramsMed := normalizePlannedAction(hubPlannedAction{
		Action:    "scroll",
		Direction: "down",
		Distance:  "medium",
	}, obs)
	if actMed != "scroll" {
		t.Fatalf("scroll(medium) action = %q, want scroll", actMed)
	}
	if _, hasDist := paramsMed["distance"]; hasDist {
		t.Fatalf("distance must not be forwarded for standard scroll: %+v", paramsMed)
	}

	sys := buildHubSystemPrompt(safetyPolicy{})
	if !strings.Contains(sys, `distance="long"`) || !strings.Contains(sys, "75%") {
		t.Fatalf("system prompt missing large-span scroll/swipe guidance:\n%s", sys)
	}
}

// The simulated list has a floating control over the old long-swipe start point.
func alarmListScreen() screenObserveResponse {
	obs := normalRichScreen(123)
	obs.TopPackage = "clock"
	obs.Elements = []screenElement{
		{Ref: "@e1", Role: "TextView", Name: "Alarms", CenterY: 240},
		{Ref: "@e2", Role: "RecyclerView", Scrollable: true, Bounds: []int{0, 800, 1080, 2400}},
		{Ref: "@e3", Role: "TextView", Name: "Row A", CenterX: 260, CenterY: 1100},
		{Ref: "@e4", Role: "TextView", Name: "Row B", CenterX: 260, CenterY: 1500},
		{Ref: "@e5", Role: "Button", Name: "Add", Clickable: true, CenterX: 540, CenterY: 2200},
	}
	return obs
}

func TestPhoneLongListUsesNativeScroll(t *testing.T) {
	obs := alarmListScreen()
	act, params := normalizePlannedAction(hubPlannedAction{Action: "scroll", Direction: "down", Distance: "long", Ref: "@e2"}, obs)
	if act != "scroll" || params["ref"] != "@e2" || params["direction"] != "down" || params["distance"] != nil {
		t.Fatalf("wanted Android node scroll, got %s %+v", act, params)
	}
}

func TestPhoneSwipeOutcomeInNextPrompt(t *testing.T) {
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("simulator", "Phone", "Example"))
	actions, calls := 0, 0
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpObserve:
			obs := alarmListScreen()
			obs.UIHash += int64(calls) // unrelated clock/overlay changes
			if actions >= 2 {
				obs.Elements[2].Name = "Row C"
				obs.Elements[3].Name = "Row D"
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			actions++
			return okCallResult(p, screenActionResponse{OK: true, Detail: "Swiped"}), nil
		}
		return okCallResult(p, map[string]any{"ok": true}), nil
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		calls++
		prompt := p.Messages[len(p.Messages)-1].Content
		if calls == 2 || calls == 3 || calls == 4 {
			_, feedback, _ := strings.Cut(prompt, "Last feedback: ")
			t.Log(strings.Split(feedback, "\n")[0])
		}
		if calls == 2 && (!strings.Contains(prompt, "screen unchanged") || strings.Contains(prompt, "swipe succeeded")) {
			t.Error("missing unchanged-screen feedback or false swipe success")
		}
		if calls == 3 && (actions != 1 || !strings.Contains(prompt, "blocked")) {
			t.Errorf("repeated swipe not blocked, actions=%d", actions)
		}
		if calls == 4 && !strings.Contains(prompt, "visible content changed") {
			t.Error("did not report changed rows")
		}
		result := wire.ModelCompleteResult{Model: "test-model"}
		switch calls {
		case 1, 2:
			result.JSON = json.RawMessage(`{"action":"swipe","x1":540,"y1":2200,"x2":540,"y2":1000}`)
		case 3:
			result.JSON = json.RawMessage(`{"action":"scroll","direction":"down","ref":"@e2"}`)
		default:
			result.JSON = json.RawMessage(`{"action":"finish","answer":"done","verified":true}`)
		}
		return result, nil
	}
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	dev := deviceEntry{id: "simulator", name: "Phone", online: true, enabled: true, ready: true}
	task, err := a.runner.start(dev, hub, a.bridge, "Read the list", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := waitForTerminalTask(t, a.runner, dev.id, task.TaskID); got.Status != "done" {
		t.Fatalf("task %v", got.Status)
	}
	rec, _, _ := a.runner.export(dev.id, task.TaskID, "")
	out := formatExport(rec, 50)
	if !strings.Contains(out, "scroll_unchanged") || !strings.Contains(out, "scroll_changed") || strings.Contains(out, "\"kind\":\"action_ok\"") {
		t.Error("incorrect exported swipe outcome")
	}
}

func TestPhoneScrollEvidence(t *testing.T) {
	obs := alarmListScreen()
	s := newScrollAttempt(1, "scroll", map[string]any{"ref": "@e2", "direction": "down"}, obs)
	obs.UIHash++
	obs.Elements[0].Name = "clock refreshed"
	if k, _ := s.outcome(obs); k != "scroll_unchanged" {
		t.Fatalf("outside clock affected %s", k)
	}
	obs.Elements[2].CenterY -= 100
	if k, _ := s.outcome(obs); k != "scroll_changed" {
		t.Fatalf("row moved: %s", k)
	}
	obs.Elements = nil
	obs.UIHash = 0
	if k, _ := s.outcome(obs); k != "scroll_unverified" {
		t.Fatalf("missing observation: %s", k)
	}
}
