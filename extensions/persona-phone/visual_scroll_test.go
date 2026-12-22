package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// nativeListScreen is a real native list: a scrollable container with labeled rows. The
// accessibility rows are stable even when an unrelated overlay animates on the screenshot.
func nativeListScreen(hash int64, shot *screenScreenshot) screenObserveResponse {
	return screenObserveResponse{
		SnapshotID: "snap_native_list",
		DisplayID:  0,
		Width:      1080,
		Height:     2520,
		TopPackage: "com.example.listapp",
		UIHash:     hash,
		Screenshot: shot,
		Elements: []screenElement{
			{Ref: "@e1", Role: "TextView", Name: "Alarms", CenterX: 180, CenterY: 200},
			{Ref: "@e2", Role: "RecyclerView", Scrollable: true, Bounds: []int{0, 400, 1080, 2200}},
			{Ref: "@e3", Role: "TextView", Name: "Row A", CenterX: 260, CenterY: 900},
			{Ref: "@e4", Role: "TextView", Name: "Row B", CenterX: 260, CenterY: 1300},
			{Ref: "@e5", Role: "TextView", Name: "Row C", CenterX: 260, CenterY: 1700},
			{Ref: "@e6", Role: "WebView", Bounds: []int{0, 400, 1080, 2200}},
		},
	}
}

// runScrollScenario drives two identical swipes and then finishes, returning the number of
// swipes that reached the phone plus the planner prompts and the task's exported events.
func runScrollScenario(t *testing.T, screen func(int64, *screenScreenshot) screenObserveResponse, screenshot func(int) *screenScreenshot) (int, []string, []string, remoteTask, *app) {
	t.Helper()
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	prompts := []string{}
	actions := 0
	call := 0
	shotN := 0

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			var shot *screenScreenshot
			if req.IncludeScreenshot {
				mu.Lock()
				shotN++
				n := shotN
				mu.Unlock()
				shot = screenshot(n)
			}
			return okCallResult(p, screen(4242, shot)), nil
		case phoneControlOpAction:
			var req screenActionRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			if req.Action == "swipe" || req.Action == "scroll" {
				actions++
			}
			mu.Unlock()
			return okCallResult(p, screenActionResponse{OK: true, Detail: "dispatched", UIChanged: true}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		prompts = append(prompts, lastUserText(p.Messages))
		mu.Unlock()
		if cur <= 2 {
			// Screenshot-pixel coordinates on sparse screens; the extension scales them.
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"swipe","x1":308,"y1":1000,"x2":308,"y2":400,"narration":"scroll down"}`)}, nil
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"done","verified":false}`)}, nil
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "scroll the screen")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	gotActions := actions
	gotPrompts := append([]string(nil), prompts...)
	mu.Unlock()
	rec, _, _ := a.runner.export("dev_demo_2", task.TaskID, "")
	events := make([]string, 0, len(rec.Events))
	for _, ev := range rec.Events {
		events = append(events, string(ev))
	}
	return gotActions, gotPrompts, events, task, a
}

// A fixed chrome-only tree has no rows at all. A changed fresh frame is the only evidence the
// swipe did anything, so the second identical swipe must not be suppressed.
func TestVisualNavigationEffectiveSwipeOnChromeOnlyTree(t *testing.T) {
	actions, prompts, events, _, _ := runScrollScenario(t,
		func(hash int64, shot *screenScreenshot) screenObserveResponse { return chromeOnlyScreen(hash, shot) },
		func(n int) *screenScreenshot { return visualJPEG(t, 617, 1440, 20, uint8(40+n*40), 300+n*90) },
	)
	if actions != 2 {
		t.Fatalf("swipes sent = %d, want 2 (the changed frame proves the first gesture moved the screen)", actions)
	}
	second := prompts[1]
	if !strings.Contains(second, "fresh screenshot changed") || !strings.Contains(second, "may have taken effect") {
		t.Fatalf("second prompt lacks the fresh-frame feedback:\n%s", second)
	}
	if strings.Contains(second, "screen unchanged") || strings.Contains(second, "Repeat blocked") {
		t.Fatalf("an effective swipe was reported as unchanged/blocked:\n%s", second)
	}
	if strings.Contains(second, "swipe succeeded") || strings.Contains(second, "was effective") {
		t.Fatalf("a screenshot change must not be reported as proof of the desired outcome:\n%s", second)
	}
	if !containsEvent(events, "scroll_visual_changed") {
		t.Fatalf("expected scroll_visual_changed in exported events")
	}
}

// The real-device shape: mostly system bars plus two static non-scrolling controls and no
// list container. The rows cannot prove the screen unchanged, so a changed frame allows the
// next scroll, while the feedback stays cautious.
func TestVisualNavigationSparseStaticControlsSwipeIsNotSuppressed(t *testing.T) {
	actions, prompts, events, _, _ := runScrollScenario(t,
		func(hash int64, shot *screenScreenshot) screenObserveResponse {
			return sparseStaticControlsScreen(hash, shot)
		},
		func(n int) *screenScreenshot { return visualJPEG(t, 617, 1440, 20, uint8(40+n*40), 300+n*90) },
	)
	if actions != 2 {
		t.Fatalf("swipes sent = %d, want 2 for a sparse screen without a list container", actions)
	}
	second := prompts[1]
	if !strings.Contains(second, "fresh screenshot changed") || !strings.Contains(second, "continue scrolling if it is not visible yet") {
		t.Fatalf("second prompt lacks cautious fresh-frame guidance:\n%s", second)
	}
	if strings.Contains(second, "screen unchanged") || strings.Contains(second, "Repeat blocked") {
		t.Fatalf("a sparse-screen swipe was reported as unchanged/blocked:\n%s", second)
	}
	if strings.Contains(second, "swipe succeeded") || strings.Contains(second, "was effective") {
		t.Fatalf("a screenshot change must not be reported as proof of the desired outcome:\n%s", second)
	}
	if !containsEvent(events, "scroll_visual_changed") {
		t.Fatalf("expected scroll_visual_changed in exported events")
	}
}

// A native list with visible rows keeps the #1907 behavior: an unrelated overlay animation in
// the screenshot must not dismiss a genuinely stalled scroll, and the identical repeat is blocked.
func TestVisualNavigationNativeListRepeatStillBlockedDespiteFrameMotion(t *testing.T) {
	actions, prompts, events, _, _ := runScrollScenario(t,
		func(hash int64, shot *screenScreenshot) screenObserveResponse { return nativeListScreen(hash, shot) },
		func(n int) *screenScreenshot { return visualJPEG(t, 617, 1440, 20, uint8(40+n*30), 300+n*70) },
	)
	if actions != 1 {
		t.Fatalf("swipes sent = %d, want 1 (unchanged native rows must block the repeat)", actions)
	}
	if !strings.Contains(prompts[1], "screen unchanged") {
		t.Fatalf("second prompt should report the unchanged native list:\n%s", prompts[1])
	}
	if !strings.Contains(prompts[2], "Repeat blocked") {
		t.Fatalf("third prompt should report the blocked repeat:\n%s", prompts[2])
	}
	if containsEvent(events, "scroll_visual_changed") {
		t.Fatalf("an unchanged native list must not be cleared by screenshot motion")
	}
	if !containsEvent(events, "scroll_unchanged") || !containsEvent(events, "action_blocked") {
		t.Fatalf("expected scroll_unchanged and action_blocked events")
	}
}

// Without a changed frame, a fixed chrome-only tree still blocks the identical repeat so the
// planner cannot loop blindly.
func TestVisualNavigationUnchangedChromeOnlyStillBlocksRepeat(t *testing.T) {
	actions, prompts, events, _, _ := runScrollScenario(t,
		func(hash int64, shot *screenScreenshot) screenObserveResponse { return chromeOnlyScreen(hash, shot) },
		func(int) *screenScreenshot { return visualJPEG(t, 617, 1440, 20, 90, 400) },
	)
	if actions != 1 {
		t.Fatalf("swipes sent = %d, want 1 (an unchanged frame must not prove progress)", actions)
	}
	if !strings.Contains(prompts[2], "Repeat blocked") {
		t.Fatalf("third prompt should report the blocked repeat:\n%s", prompts[2])
	}
	if containsEvent(events, "scroll_visual_changed") {
		t.Fatalf("an unchanged frame must not produce a visual-changed outcome")
	}
}

func containsEvent(events []string, kind string) bool {
	for _, ev := range events {
		if strings.Contains(ev, `"kind":"`+kind+`"`) {
			return true
		}
	}
	return false
}
