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

// runPasteLoopScenario drives one task where the planner emits paste and
// asserts whether the relay action RPC was sent.
func runPasteLoopScenario(t *testing.T, name string, withProof, safePasteCap bool, phoneOK bool) {
	t.Helper()
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_paste", "PastePhone", "PX1"))
	var actionCalls, models atomic.Int32
	var gotExpected string
	var gotAction string
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpObserve:
			ime := true
			return okCallResult(p, screenObserveResponse{
				SnapshotID: "snap_paste", TopPackage: "com.example.idlefish", UIHash: 1,
				ImeVisible: &ime, Width: 1080, Height: 2400,
				Elements: []screenElement{{Ref: "@e1", Name: "Description", Focused: true, Editable: true}},
			}), nil
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t"}), nil
		case phoneControlOpAction:
			actionCalls.Add(1)
			var req screenActionRequest
			if err := json.Unmarshal(payload.Args, &req); err != nil {
				t.Fatal(err)
			}
			gotAction = req.Action
			if v, ok := req.Params["expected_sha256"].(string); ok {
				gotExpected = v
			}
			if !phoneOK {
				return okCallResult(p, screenActionResponse{OK: false, Error: "clipboard hash mismatch", Detail: "clipboard hash mismatch"}), nil
			}
			return okCallResult(p, screenActionResponse{OK: true, Detail: "Pasted"}), nil
		}
		return okCallResult(p, map[string]any{}), nil
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		n := models.Add(1)
		if n == 1 {
			return wire.ModelCompleteResult{Model: "test", JSON: mustJSON(hubPlannedAction{Action: "paste", Ref: "@e1", Narration: "Paste copy"})}, nil
		}
		verified := true
		return wire.ModelCompleteResult{Model: "test", JSON: mustJSON(hubPlannedAction{Action: "finish", Answer: "done", Verified: &verified})}, nil
	}
	a := newApp()
	a.runner.overlayPollMs = 10 * time.Millisecond
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	dev := deviceEntry{id: "dev_paste", name: "PastePhone", online: true, enabled: true, ready: true}
	if safePasteCap {
		dev.capabilities = []string{"device_state", "observe", "action", "safe_paste"}
	} else {
		dev.capabilities = []string{"device_state", "observe", "action"}
	}
	proof := ""
	if withProof {
		proof = clipboardSHA256Hex("listing copy")
	}
	task, err := a.runner.startWithVerifiedClipboard(dev, hub, a.bridge, "paste fixture", "", "", "", 0, proof, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.runner.cancel(dev.id, task.TaskID)
	waitUntilContains(t, a, task.TaskID, "[done]")

	if withProof && safePasteCap {
		if actionCalls.Load() != 1 || gotAction != "paste" {
			t.Fatalf("%s: expected one paste RPC, got calls=%d action=%q", name, actionCalls.Load(), gotAction)
		}
		if gotExpected != proof {
			t.Fatalf("%s: expected expected_sha256=%s, got %q", name, proof, gotExpected)
		}
	} else {
		if actionCalls.Load() != 0 {
			t.Fatalf("%s: paste must be blocked locally, but %d action RPCs were sent", name, actionCalls.Load())
		}
	}
	report, found, err := a.runner.export(dev.id, task.TaskID, "")
	if err != nil || !found {
		t.Fatal("export failed")
	}
	raw := string(mustJSON(report))
	if strings.Contains(raw, "listing copy") {
		t.Fatalf("%s: clipboard plaintext leaked into export", name)
	}
}

func TestPasteRunLoopGate(t *testing.T) {
	t.Run("without proof blocked", func(t *testing.T) {
		runPasteLoopScenario(t, "no-proof", false, true, true)
	})
	t.Run("legacy device blocked", func(t *testing.T) {
		runPasteLoopScenario(t, "legacy", true, false, true)
	})
	t.Run("verified paste dispatched with hash", func(t *testing.T) {
		runPasteLoopScenario(t, "armed", true, true, true)
	})
}
