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

func TestComputerInputHistoryScope(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := t.Context()
	const id = "history-mac"
	_, seen := computerMac(t, h, id)
	computerMac(t, h, "second-mac")
	computerInputGuard.ResetSession("")
	t.Cleanup(func() { computerInputGuard.ResetSession("") })
	fakeNoLockMu.Lock()
	fakeApps[id] = `{"apps":[{"name":"Terminal","bundle_id":"com.apple.Terminal","pid":20,"running":true},{"name":"Notes","bundle_id":"com.apple.Notes","pid":30,"running":true,"active":true}]}`
	fakeWindows[id] = func(int) string {
		return `{"windows":[{"window_id":21,"pid":20,"app_name":"Terminal","is_on_screen":true}]}`
	}
	fakeNoLockMu.Unlock()
	t.Cleanup(func() {
		fakeNoLockMu.Lock()
		defer fakeNoLockMu.Unlock()
		delete(fakeApps, id)
		delete(fakeWindows, id)
	})
	if err := h.extensions.reg.SetEnabled(ctx, cuaExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, cuaExtensionID, json.RawMessage(`{"machines":["history-mac","second-mac"],"app_approval":false}`), "test"); err != nil {
		t.Fatal(err)
	}

	run := func(t *testing.T, session, target, text string, block bool) {
		t.Helper()
		_, before := seen()
		args := json.RawMessage(`{"machine":"history-mac",` + target + `,"steps":[{"type_text":{"text":"` + text + `"}}]}`)
		res := h.callComputerTool(ctx, session, "computer_run", args)
		if res.IsError != block || (block && !strings.Contains(res.Content[0].Text, "input_guard/cmd_rm_rf")) {
			t.Errorf("expected input refusal=%v, got error=%v", block, res.IsError)
		}
		_, after := seen()
		writes := 0
		for _, c := range after[len(before):] {
			if c.Tool == "run_steps" {
				writes++
				if c.Session != "persona-"+session[:8] {
					t.Error("driver label changed")
				}
			}
		}
		if block && writes != 0 || !block && writes != 1 {
			t.Errorf("block=%v, writes=%d", block, writes)
		}
	}
	t.Run("pinned", func(t *testing.T) {
		run(t, "window01", `"window_id":21`, "rm ", false)
		run(t, "window01", `"pid":20`, "-rf fixture", true)
	})
	t.Run("machines", func(t *testing.T) {
		run(t, "separate", `"app":"Terminal"`, "rm ", false)
		res := h.callComputerTool(ctx, "separate", "computer_run", json.RawMessage(`{"machine":"second-mac","app":"Terminal","steps":[{"type_text":{"text":"-rf fixture"}}]}`))
		if res.IsError {
			t.Fatal("history crossed machines")
		}
		run(t, "separate", `"app":"Terminal"`, "-rf fixture", true)
	})
	t.Run("same_prefix", func(t *testing.T) {
		run(t, "abcdefgh-one", `"app":"Terminal"`, "rm ", false)
		run(t, "abcdefgh-two", `"app":"Terminal"`, "-rf fixture", false)
		run(t, "abcdefgh-one", `"app":"Terminal"`, "-rf fixture", true)
	})
}

func TestComputerInputReview(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := t.Context()
	const id = "input-review"
	_, seen := computerMac(t, h, id)
	computerInputGuard.ResetSession("")
	fakeNoLockMu.Lock()
	fakeApps[id] = `{"apps":[{"name":"Safari","pid":10,"running":true},{"name":"Terminal","pid":20,"running":true,"active":true},{"name":"Notes","pid":30,"running":true}]}`
	fakeWindows[id] = func(int) string {
		return `{"windows":[{"window_id":21,"pid":20,"app_name":"Terminal","title":"Shell"},{"window_id":31,"pid":30,"app_name":"Notes","title":"Project plan"}]}`
	}
	fakeNoLockMu.Unlock()
	t.Cleanup(func() {
		computerInputGuard.ResetSession("")
		fakeNoLockMu.Lock()
		defer fakeNoLockMu.Unlock()
		delete(fakeApps, id)
		delete(fakeWindows, id)
	})
	if err := h.extensions.reg.SetEnabled(ctx, cuaExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, cuaExtensionID, json.RawMessage(`{"machines":["input-review"],"app_approval":false}`), "test"); err != nil {
		t.Fatal(err)
	}

	run := func(t *testing.T, step, refusal string) {
		t.Helper()
		_, before := seen()
		args := json.RawMessage(`{"machine":"input-review","steps":[{` + step + `}]}`)
		res := h.callComputerTool(ctx, t.Name(), "computer_run", args)
		if res.IsError != (refusal != "") || refusal != "" && !strings.Contains(res.Content[0].Text, refusal) {
			t.Errorf("expected refusal %q, got %q", refusal, res.Content[0].Text)
		}
		_, after := seen()
		writes := 0
		for _, call := range after[len(before):] {
			if call.Tool == "run_steps" {
				writes++
			}
		}
		if refusal != "" && writes != 0 || refusal == "" && writes != 1 {
			t.Errorf("refusal %q, driver writes=%d", refusal, writes)
		}
	}
	t.Run("reference", func(t *testing.T) {
		run(t, `"type_text":{"pid":10,"text":"AUTH_TOKEN='op://Personal/Example Login/username'"}`, "")
		run(t, `"type_text":{"pid":10,"text":"AUTH_TOKEN='op://Personal/Example Login/username' SECRET_KEY=synthetic_value_1234"}`, "secret_env_credential")
	})
	t.Run("host", func(t *testing.T) {
		run(t, `"type_text":{"text":"https://demo.invalid\\\u0430bc"}`, "")
		run(t, `"type_text":{"text":"https://\u0430bc.invalid\\path"}`, "homoglyph")
	})
	t.Run("title", func(t *testing.T) {
		run(t, `"type_text":{"window":"PROject","text":"rm "}`, "")
		run(t, `"type_text":{"pid":20,"text":"-rf fixture"}`, "")
	})
	t.Run("reset", func(t *testing.T) {
		run(t, `"type_text":{"pid":20,"text":"rm "}`, "")
		run(t, `"hotkey":{"element_token":"sabc:7","keys":["ctrl","u"]}`, "")
		run(t, `"type_text":{"pid":20,"text":"-rf fixture"}`, "cmd_rm_rf")
		run(t, `"hotkey":{"window":"Shell","keys":["ctrl","c"]}`, "")
		run(t, `"type_text":{"pid":20,"text":"-rf fixture"}`, "")
	})
}
