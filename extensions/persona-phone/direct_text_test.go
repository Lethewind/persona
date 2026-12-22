package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDirectTextTargetAndPrompt(t *testing.T) {
	yes, no := true, false
	obs := screenObserveResponse{SnapshotID: "s", TopPackage: "example.search", ImeVisible: &yes}
	plan := hubPlannedAction{Action: "input_text", Text: "样例 🔍"}
	if !directTextAllowed(plan, obs) {
		t.Fatal("missing direct path")
	}
	for _, change := range []func(*screenObserveResponse){
		func(o *screenObserveResponse) { o.ImeVisible = &no },
		func(o *screenObserveResponse) { o.Elements = make([]screenElement, 100) },
		func(o *screenObserveResponse) {
			o.Elements = []screenElement{{Ref: "@e1", Editable: true, Focused: true}, {Ref: "@e2", Editable: true, Focused: true}}
		},
		func(o *screenObserveResponse) { o.ImeVisible = nil },
		func(o *screenObserveResponse) { o.HasPasswordField = true },
		func(o *screenObserveResponse) { o.SnapshotID = "" },
		func(o *screenObserveResponse) { o.TopPackage = "" },
		func(o *screenObserveResponse) { o.Elements = []screenElement{{Ref: "@e2", Editable: true}} },
		func(o *screenObserveResponse) { o.Elements = []screenElement{{Ref: "@e2", Secret: true}} },
	} {
		copy := obs
		change(&copy)
		if directTextAllowed(plan, copy) {
			t.Fatal("uncertain target allowed")
		}
	}
	plan.Text = "123456"
	if directTextAllowed(plan, obs) {
		t.Fatal("ref-less OTP allowed")
	}
	plan.Text = "fixture"
	obs.Elements = []screenElement{{Ref: "@e1", Editable: true, Focused: true}, {Ref: "@e2", Name: "OTP", Editable: true}}
	for _, ref := range []string{"@e9", "@e2", " "} {
		plan.Ref = ref
		if directTextAllowed(plan, obs) {
			t.Fatalf("unsafe ref accepted: %q", ref)
		}
	}
	plan.Ref = "e1"
	if !directTextAllowed(plan, obs) {
		t.Fatal("editable node regression")
	}
	prompt := buildHubSystemPrompt(safetyPolicy{})
	for _, phrase := range []string{"ENTIRE string", "omit ref", "Pinyin", "hand_to_user without retrying"} {
		if !strings.Contains(prompt, phrase) {
			t.Fatalf("missing %q", phrase)
		}
	}
}

func TestInputTextFailureSummaryKeepsPrefixAndPhoneReason(t *testing.T) {
	got := inputTextFailureSummary(screenActionResponse{OK: false, Detail: "Text target unavailable or changed; hand to user"})
	if !strings.HasPrefix(got, "input_text: manual check required") {
		t.Fatalf("stable prefix lost: %q", got)
	}
	if !strings.Contains(got, "Text target unavailable or changed") {
		t.Fatalf("phone reason dropped: %q", got)
	}
	got = inputTextFailureSummary(screenActionResponse{OK: false, Error: "ACTION_SET_TEXT rejected and IME commit unverified"})
	if !strings.Contains(got, "IME commit unverified") {
		t.Fatalf("error field not used as fallback: %q", got)
	}
	if plain := inputTextFailureSummary(screenActionResponse{OK: false}); plain != "input_text: manual check required" {
		t.Fatalf("empty reason should stay prefix-only, got %q", plain)
	}
}

func TestDirectTextWholeStringOrHandoff(t *testing.T) {
	const query = "样例 A🔎"
	for _, scenario := range []string{"accepted", "legacy refusal", "repeat after handoff", "keyboard tap"} {
		t.Run(scenario, func(t *testing.T) {
			ok := scenario == "accepted" || scenario == "keyboard tap"
			hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_search", "ExamplePhone", "EX"))
			var calls, models, waits atomic.Int32
			hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
				switch payload.Op {
				case phoneControlOpObserve:
					visible := true
					return okCallResult(p, screenObserveResponse{SnapshotID: "snap_search", TopPackage: "example.search", UIHash: int64(waits.Load()) + 1, ImeVisible: &visible, Width: 1080, Height: 2400,
						Elements: []screenElement{{Ref: "@e1", Name: "Search", Focused: true, Clickable: true}}}), nil
				case phoneControlOpSession:
					var req screenSessionRequest
					_ = json.Unmarshal(payload.Args, &req)
					if req.Status == "waiting_on_phone" {
						waits.Add(1)
						if req.WaitingFor != "hand_to_user" || strings.Contains(req.Summary, query) {
							t.Error("wrong handoff")
						}
					}
					return okCallResult(p, screenSessionResponse{TaskID: req.TaskID, OverlayControl: overlayControlState{ResumedFromPhone: waits.Load() > 0}}), nil
				case phoneControlOpAction:
					calls.Add(1)
					var req screenActionRequest
					_ = json.Unmarshal(payload.Args, &req)
					if req.Action != "input_text" || req.Params["text"] != query || req.Params["ref"] != nil || req.SnapshotID != "snap_search" || req.TaskID == "" || strings.Contains(req.Narration, query) {
						t.Error("wrong action, target, or narration")
					}
					reason := "No editable field found"
					if scenario == "repeat after handoff" {
						reason = "Text verification unavailable after dispatch"
					}
					return okCallResult(p, screenActionResponse{OK: ok, Error: reason, Detail: query}), nil
				}
				return okCallResult(p, map[string]any{}), nil
			}
			hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
				n := models.Add(1)
				if scenario == "keyboard tap" && n == 1 {
					return wire.ModelCompleteResult{Model: "test", JSON: json.RawMessage(`{"action":"tap_xy","x":300,"y":2000}`)}, nil
				}
				if n == 1 || scenario == "repeat after handoff" && n == 2 || scenario == "keyboard tap" && n == 2 {
					return wire.ModelCompleteResult{Model: "test", JSON: mustJSON(hubPlannedAction{Action: "input_text", Text: query, Narration: query})}, nil
				}
				if !ok && waits.Load() == 0 {
					t.Error("model retried before handoff")
				}
				for _, m := range p.Messages {
					if m.Role == wire.ModelRoleAssistant && strings.Contains(m.Content, query) {
						t.Error("action history leaked input")
					}
				}
				return wire.ModelCompleteResult{Model: "test", JSON: mustJSON(hubPlannedAction{Action: "finish", Answer: query})}, nil
			}
			a := newApp()
			a.runner.overlayPollMs = 10 * time.Millisecond
			if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
				t.Fatal(err)
			}
			dev := deviceEntry{id: "dev_search", name: "ExamplePhone", online: true, enabled: true, ready: true}
			task, err := a.runner.start(dev, hub, a.bridge, "search fixture", "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer a.runner.cancel(dev.id, task.TaskID)
			terminal := "[done]"
			if scenario == "repeat after handoff" {
				terminal = "[failed]"
			}
			wantModels := int32(2)
			if scenario == "keyboard tap" {
				wantModels++
			}
			waitUntilContains(t, a, task.TaskID, terminal)
			if calls.Load() != 1 || models.Load() != wantModels || waits.Load() != map[bool]int32{true: 0, false: 1}[ok] {
				t.Fatalf("action/model/handoff counts %d/%d/%d", calls.Load(), models.Load(), waits.Load())
			}
			report, found, err := a.runner.export(dev.id, task.TaskID, "")
			if err != nil || !found || strings.Contains(string(mustJSON(report)), query) {
				t.Fatal("export failed or leaked input")
			}
		})
	}
}

func TestImeTapBoundary(t *testing.T) {
	visible := true
	obs := screenObserveResponse{
		ImeVisible: &visible, Width: 1080, Height: 2400,
		ImeBounds: [][]int{{120, 1300, 930, 2200}, {0, 2250, 1080, 2400}},
		Elements:  []screenElement{{Ref: "@e1", CenterX: 300, CenterY: 1500, Clickable: true, Bounds: []int{150, 1400, 450, 1600}}},
	}
	for _, c := range []struct {
		x, y    int
		blocked bool
	}{
		{500, 1299, false}, {120, 1300, true}, {300, 1500, true}, {119, 1800, false},
		{930, 1450, false}, {400, 2200, false}, {20, 2250, true}, {-1, 10, true},
	} {
		if got := imeBlocksTap("tap_xy", map[string]any{"x": c.x, "y": c.y}, obs, true); got != c.blocked {
			t.Errorf("(%d,%d) blocked=%t", c.x, c.y, got)
		}
	}
	for _, action := range []string{"tap", "double_tap", "long_press"} {
		if !imeBlocksTap(action, map[string]any{"ref": "@e1", "x": 300, "y": 200}, obs, true) {
			t.Errorf("%s used the hidden ref", action)
		}
	}
	point := map[string]any{"x": 500, "y": 230}
	if !imeBlocksTap("tap_xy", point, obs, false) {
		t.Error("no screenshot or tree evidence")
	}
	for _, bounds := range [][][]int{nil, {{1, 2}}, {{0, 0, 0, 0}}, {{0, 2500, 1000, 2900}}} {
		obs.ImeBounds = bounds
		if !imeBlocksTap("tap_xy", point, obs, true) || imeBlocksTap("press_back", nil, obs, true) {
			t.Error("unknown geometry should permit only dismissal here")
		}
	}
	visible = false
	if imeBlocksTap("tap_xy", point, obs, true) {
		t.Error("fresh observation after dismissal blocked")
	}
}

func TestImeWebViewScreenshotTapAfterScaling(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var calls, models atomic.Int32
	shot := visualJPEG(t, 617, 1440, 20, 90, 400)
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := chromeOnlyScreen(77, nil)
			visible := true
			obs.ImeVisible = &visible
			obs.ImeBounds = [][]int{{0, 1260, 1080, 2400}}
			if req.IncludeScreenshot {
				obs.Screenshot = shot
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			var req screenActionRequest
			_ = json.Unmarshal(payload.Args, &req)
			calls.Add(1)
			x, _ := intParam(req.Params, "x")
			y, _ := intParam(req.Params, "y")
			if req.Action != "tap_xy" || x != 539 || y != 350 {
				t.Errorf("unexpected action %s (%d,%d)", req.Action, x, y)
			}
			return okCallResult(p, screenActionResponse{OK: true}), nil
		}
		return okCallResult(p, screenSessionResponse{TaskID: "t"}), nil
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		action := `{"action":"finish","answer":"done"}`
		switch models.Add(1) {
		case 1:
			action = `{"action":"tap_xy","x":308,"y":720}` // maps to the first row of the keyboard
		case 2:
			action = `{"action":"tap_xy","x":308,"y":200}` // visible suggestion without a ref
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(action)}, nil
	}
	task := runVisualTask(t, newVisualTestApp(t, hub), "select the visible suggestion")
	if task.Status != "done" || calls.Load() != 1 || models.Load() != 3 {
		t.Fatalf("status=%s calls=%d models=%d", task.Status, calls.Load(), models.Load())
	}
}
