package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func testFingerprint(value float64) screenshotFingerprint {
	cells := make([]float64, visualFingerprintCells*visualFingerprintCells)
	for i := range cells {
		cells[i] = value
	}
	return screenshotFingerprint{Cells: cells}
}

func TestVisualDetourGuardBlocksThirdRepeatedTap(t *testing.T) {
	fp := testFingerprint(100)
	var g visualDetourGuard
	g.note("tap_xy", 600, 600, true, fp)
	g.note("wait", 0, 0, false, fp)
	g.note("press_back", 0, 0, false, fp)
	if g.wouldBlock(610, 605, fp) {
		t.Fatal("second tap after back must be allowed")
	}
	g.note("tap_xy", 610, 605, true, fp)
	g.note("wait", 0, 0, false, fp)
	g.note("press_back", 0, 0, false, fp)
	if !g.wouldBlock(620, 610, fp) {
		t.Fatal("third identical tap after back must be blocked")
	}
}

func TestVisualDetourGuardAllowsMinorOverlayMotion(t *testing.T) {
	a := testFingerprint(100)
	b := testFingerprint(100)
	b.Cells[0] = 104 // a small overlay move, below the changed-cell threshold
	if !fingerprintsNearIdentical(a, b) {
		t.Fatal("minor overlay motion should still count as the same list")
	}
	c := testFingerprint(100)
	for i := 0; i < 80; i++ {
		c.Cells[i] = 180 // a scroll to different rows
	}
	if fingerprintsNearIdentical(a, c) {
		t.Fatal("a scrolled list must not count as the same screen")
	}
}

func TestVisualDetourGuardDoesNotBlockLegitimateTaps(t *testing.T) {
	fp := testFingerprint(100)
	var g visualDetourGuard

	// No back between taps: confirmation flows and deliberate double taps stay allowed.
	g.note("tap_xy", 600, 600, true, fp)
	if g.wouldBlock(601, 601, fp) {
		t.Fatal("a tap without an intervening back must not be blocked")
	}
	g.note("tap_xy", 601, 601, true, fp)
	if g.wouldBlock(602, 602, fp) {
		t.Fatal("repeated taps without back must not be blocked")
	}

	// A different screen after back resets the list context.
	g.note("press_back", 0, 0, false, fp)
	other := testFingerprint(30)
	if g.wouldBlock(605, 605, other) {
		t.Fatal("a tap on a different screen must not be blocked")
	}

	// A scroll is the corrective action and resets the guard.
	g.reset()
	g.note("tap_xy", 600, 600, true, fp)
	g.note("press_back", 0, 0, false, fp)
	g.note("scroll", 0, 0, false, fp)
	g.note("tap_xy", 600, 600, true, fp)
	g.note("press_back", 0, 0, false, fp)
	if g.wouldBlock(600, 600, fp) {
		t.Fatal("scroll must reset the detour counter")
	}
}

func TestVisualNavigationBlocksThirdDetourTapAndAsksToScroll(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	var prompts []string
	var actionCount int
	var tapCount int
	call := 0

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := chromeOnlyScreen(7070, nil)
			obs.Elements = append(obs.Elements,
				screenElement{Ref: "@e10", Role: "TextView", Name: "Item A", CenterX: 540, CenterY: 900},
				screenElement{Ref: "@e11", Role: "TextView", Name: "Item B", CenterX: 540, CenterY: 1200},
			)
			if req.IncludeScreenshot {
				obs.Screenshot = visualJPEG(t, 617, 1440, 20, 90, 400)
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			var req screenActionRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			actionCount++
			if req.Action == "tap_xy" {
				tapCount++
			}
			mu.Unlock()
			return okCallResult(p, screenActionResponse{OK: true, Detail: "ok", UIChanged: true}), nil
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
		sequence := map[int]string{
			1: `{"action":"tap_xy","x":300,"y":300,"narration":"open candidate"}`,
			2: `{"action":"wait","ms":100}`,
			3: `{"action":"press_back","narration":"return to list"}`,
			4: `{"action":"tap_xy","x":305,"y":302,"narration":"retry candidate"}`,
			5: `{"action":"wait","ms":100}`,
			6: `{"action":"press_back","narration":"return again"}`,
			7: `{"action":"tap_xy","x":308,"y":305,"narration":"third retry"}`,
			8: `{"action":"scroll","direction":"up","narration":"reveal earlier rows"}`,
		}
		if payload, ok := sequence[cur]; ok {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(payload)}, nil
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"stopped detour","verified":false}`)}, nil
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "select the requested item")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if tapCount != 2 {
		t.Fatalf("tap count = %d, want 2 (third identical detour blocked)", tapCount)
	}
	if actionCount != 7 {
		t.Fatalf("action count = %d, want 7 (blocked tap never reached phone)", actionCount)
	}
	if !strings.Contains(prompts[7], "Detour loop blocked") || !strings.Contains(prompts[7], "scroll up") {
		t.Fatalf("post-block prompt lacks corrective feedback:\n%s", prompts[7])
	}
	rec, _, _ := a.runner.export("dev_demo_2", task.TaskID, "")
	sawBlocked := false
	for _, ev := range rec.Events {
		if strings.Contains(string(ev), `"kind":"vision_detour_blocked"`) {
			sawBlocked = true
		}
	}
	if !sawBlocked {
		t.Fatal("expected vision_detour_blocked event")
	}
}
