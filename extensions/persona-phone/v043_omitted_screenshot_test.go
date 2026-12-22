package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func lastUserText(msgs []wire.ModelMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != wire.ModelRoleUser {
			continue
		}
		if msgs[i].Content != "" {
			return msgs[i].Content
		}
		for _, p := range msgs[i].Parts {
			if p.Type == wire.ModelContentPartTypeText {
				return p.Text
			}
		}
	}
	return ""
}

// runInspectScreen runs a task whose model asks for a screenshot once, with the phone answering the screenshot
// observe through shot, and returns the user message of the turn after it and how many images it carried.
func runInspectScreen(t *testing.T, shot func(*screenObserveResponse)) (string, int) {
	t.Helper()
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_shot", "ExamplePhone Shot", "EX-SHOT1"))
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := normalRichScreen(4242)
			if req.IncludeScreenshot {
				shot(&obs)
			}
			return okCallResult(p, obs), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	var mu sync.Mutex
	turn := 0
	var after string
	var images int
	hub.onModel = func(_ context.Context, params wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		defer mu.Unlock()
		turn++
		if turn == 1 {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"inspect_screen","narration":"look"}`)}, nil
		}
		if turn == 2 {
			after = lastUserText(params.Messages)
			images, _ = countImageParts(params.Messages)
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"ok","verified":true}`)}, nil
	}
	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"Read the screen"}`))
	if err != nil {
		t.Fatal(err)
	}
	if task := waitForTerminalTask(t, a.runner, "dev_shot", strings.Fields(out)[4]); task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	return after, images
}

func TestOmittedScreenshotIsToldToTheModel(t *testing.T) {
	prompt, images := runInspectScreen(t, func(obs *screenObserveResponse) {
		obs.Screenshot = nil
		obs.ScreenshotOmittedReason = "verification_code_on_screen"
	})
	if images != 0 {
		t.Fatalf("images = %d, want 0", images)
	}
	for _, want := range []string{"No screenshot this time (reason: verification_code_on_screen)", "Judge only from the accessibility tree", "do not say you saw a screenshot"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "On-demand screenshot attached") {
		t.Fatalf("prompt claims a screenshot is attached:\n%s", prompt)
	}
}

func TestRedactedScreenshotIsToldToTheModel(t *testing.T) {
	prompt, images := runInspectScreen(t, func(obs *screenObserveResponse) {
		obs.Screenshot = testVisionJPEG()
		obs.ScreenshotRedacted = true
	})
	if images != 1 || !strings.Contains(prompt, redactedScreenshotNote) || strings.Contains(prompt, "No screenshot this time") {
		t.Fatalf("images = %d, prompt:\n%s", images, prompt)
	}
	plain, _ := runInspectScreen(t, func(obs *screenObserveResponse) { obs.Screenshot = testVisionJPEG() })
	if strings.Contains(plain, redactedScreenshotNote) {
		t.Fatalf("an uncovered screenshot is reported covered:\n%s", plain)
	}
}

func TestScreenshotToolSaysWhenThereIsNoScreenshot(t *testing.T) {
	dev := deviceEntry{id: "dev_shot", name: "ExamplePhone Shot", model: "EX-SHOT1"}
	out, err := formatScreenshotCapture(dev, screenObserveResponse{
		Width: 1080, Height: 2400, TopPackage: "com.example.bank",
		ScreenshotOmittedReason: "verification_code_on_screen",
		VisibleTexts:            []string{"Enter the code", "Continue"},
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Screenshot: none.", "reason: verification_code_on_screen", "do not say you saw a screenshot", "Visible texts (sample): Enter the code | Continue"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Screenshot saved") {
		t.Fatalf("output claims a saved screenshot:\n%s", out)
	}

	covered, err := formatScreenshotCapture(dev, screenObserveResponse{Width: 1080, Height: 2400, Screenshot: testVisionJPEG(), ScreenshotRedacted: true}, t.TempDir())
	if err != nil || !strings.Contains(covered, "Screenshot saved") || !strings.Contains(covered, redactedScreenshotNote) {
		t.Fatalf("covered: err=%v\n%s", err, covered)
	}
}
