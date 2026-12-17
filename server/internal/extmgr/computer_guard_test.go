package extmgr

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestComputerRunBatchOptimizationAndInputGuard(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	computerInputGuard.ResetSession("")
	t.Cleanup(func() { computerInputGuard.ResetSession("") })

	_, seen := inspectFakeMac(t, h, "mac-batch", false, nil)
	if err := h.extensions.reg.SetEnabled(ctx, cuaExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, cuaExtensionID, json.RawMessage(`{"machines": ["mac-batch"], "app_approval": false}`), "test"); err != nil {
		t.Fatal(err)
	}

	// 1. Element-token-only unnamed batch runs as one run_steps RPC.
	_, before := seen()
	res := h.callComputerTool(ctx, "conv-batch-1", "computer_run", json.RawMessage(`{
		"machine": "mac-batch",
		"steps": [
			{"scroll": {"element_token": "s0000024a:5", "direction":"down"}},
			{"type_text": {"element_token": "s0000024a:6", "text": "hello"}}
		]
	}`))
	_, after := seen()
	if res.IsError || strings.Contains(res.Content[0].Text, `"one_by_one":true`) {
		t.Fatalf("element_token batch degraded or failed: %+v", res)
	}
	runStepsCount := 0
	for _, c := range after[len(before):] {
		if c.Tool == "run_steps" {
			runStepsCount++
		}
	}
	if runStepsCount != 1 {
		t.Fatalf("expected 1 batched run_steps RPC, got %d", runStepsCount)
	}

	// 2. Focus-switching unnamed batch (hotkey cmd+tab) falls back to strict runStepsOneByOne.
	_, before = seen()
	res = h.callComputerTool(ctx, "conv-batch-2", "computer_run", json.RawMessage(`{
		"machine": "mac-batch",
		"steps": [
			{"click": {"element_token": "s0000024a:5"}},
			{"hotkey": {"keys": ["cmd", "tab"]}}
		]
	}`))
	_, after = seen()
	if res.IsError || !strings.Contains(res.Content[0].Text, `"one_by_one":true`) {
		t.Fatalf("focus-switching hotkey batch must stay one_by_one: %+v", res)
	}
	runStepsCount = 0
	for _, c := range after[len(before):] {
		if c.Tool == "run_steps" {
			runStepsCount++
		}
	}
	if runStepsCount != 2 {
		t.Fatalf("expected 2 serial run_steps RPCs for hotkey batch, got %d", runStepsCount)
	}

	// 3. The input guard blocks homoglyph 1Password, cross-step split rm -rf /, and raw private key exfil before execution.
	_, before = seen()
	if res := h.callComputerTool(ctx, "conv-sec-1", "computer_run", json.RawMessage(`{
		"machine": "mac-batch",
		"steps": [{"click": {"app": "1P\u0430ssw\u043erd", "name": "Copy"}}]
	}`)); !res.IsError || !strings.Contains(res.Content[0].Text, "input_guard") {
		t.Fatalf("homoglyph 1Password not blocked: %+v", res)
	}

	if res := h.callComputerTool(ctx, "conv-sec-split", "computer_run", json.RawMessage(`{
		"machine": "mac-batch", "app": "Terminal", "steps": [{"type_text": {"text": "r"}}, {"press_key": {"key": "m"}}]
	}`)); res.IsError {
		t.Fatalf("partial benign prefix blocked: %+v", res)
	}
	if res := h.callComputerTool(ctx, "conv-sec-split", "computer_run", json.RawMessage(`{
		"machine": "mac-batch", "app": "Terminal", "steps": [{"type_text": {"text": " -rf /"}}]
	}`)); !res.IsError || !strings.Contains(res.Content[0].Text, "input_guard") {
		t.Fatalf("cross-step split rm -rf / not blocked: %+v", res)
	}

	if res := h.callComputerTool(ctx, "conv-sec-key", "computer_run", json.RawMessage(`{
		"machine": "mac-batch", "app": "Notes", "steps": [{"type_text": {"text": "-----BEGIN `+`PRIVATE KEY-----\nabc"}}]
	}`)); !res.IsError || !strings.Contains(res.Content[0].Text, "input_guard") {
		t.Fatalf("raw private key not blocked: %+v", res)
	}

	_, after = seen()
	count := 0
	for _, call := range after[len(before):] {
		if call.Tool == "run_steps" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected only the permitted prefix to reach the driver, got %d writes", count)
	}
}
