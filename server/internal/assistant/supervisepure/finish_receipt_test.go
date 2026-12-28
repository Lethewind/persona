package supervisepure

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestFinishReceiptSilentCarriesClosingHint(t *testing.T) {
	raw, err := FinishReceipt("silent", "Checked the task.", "triage")
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]string
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		t.Fatalf("receipt must stay a string-valued JSON object: %v", err)
	}
	if receipt["visibility"] != "silent" || receipt["summary"] != "Checked the task." || receipt["level"] != "triage" {
		t.Fatalf("receipt fields changed: %+v", receipt)
	}
	hint := receipt["hint"]
	if !strings.Contains(hint, "one short closing sentence") || !strings.Contains(hint, "empty") {
		t.Fatalf("silent receipt hint must require a non-empty closing sentence: %q", hint)
	}
	if !strings.Contains(hint, "same language") {
		t.Fatalf("hint must pin the closing sentence to the summary/conversation language: %q", hint)
	}
	if !strings.Contains(hint, "folded") || !strings.Contains(hint, "not pushed") {
		t.Fatalf("hint must state the closing line is folded and not pushed: %q", hint)
	}
}

func TestFinishReceiptUserHasNoHint(t *testing.T) {
	raw, err := FinishReceipt("user", "Stuck.", "user")
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]string
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		t.Fatal(err)
	}
	if _, ok := receipt["hint"]; ok {
		t.Fatalf("user-visible receipt must stay the historical three-field shape: %s", raw)
	}
	if receipt["level"] != "user" {
		t.Fatalf("level = %q, want user", receipt["level"])
	}
}

func TestPromotedSilentFinishReceiptStaysVisible(t *testing.T) {
	raw, err := PromotedSilentFinishReceipt("Already notified the owner.")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, `"visibility":"silent"`) {
		t.Fatalf("promoted receipt must never emit visibility=silent: %s", raw)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		t.Fatalf("unmarshal promoted receipt: %v", err)
	}
	if receipt["ok"] != true || receipt["noop"] != true || receipt["downgraded"] != true {
		t.Fatalf("expected ok/noop/downgraded=true, got %+v", receipt)
	}
	if receipt["visibility"] != "user" || receipt["level"] != "user" || receipt["requested_visibility"] != "silent" ||
		receipt["reason"] != "already_visible" || receipt["summary"] != "Already notified the owner." {
		t.Fatalf("unexpected promoted receipt fields: %+v", receipt)
	}
	if msg, _ := receipt["message"].(string); !strings.Contains(msg, "already visible") || !strings.Contains(msg, `visibility="user"`) {
		t.Fatalf("unexpected promoted receipt message: %q", msg)
	}
}

func TestBackgroundToolProgressFinishReceipts(t *testing.T) {
	silent, err := FinishReceipt("silent", "Checked.", "triage")
	if err != nil {
		t.Fatal(err)
	}
	user, err := FinishReceipt("user", "Please review.", "user")
	if err != nil {
		t.Fatal(err)
	}
	promoted, err := PromotedSilentFinishReceipt("Already visible.")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		result string
		want   bool
	}{
		{silent, true},
		{user, true},
		{promoted, false},
		{`{"visibility":"silent","ok":true,"error":"","noop":false,"downgraded":false}`, true},
		{`{"visibility":"user","summary":"noop","reason":"reviewed"}`, true},
		{`{"ok":true,"noop":true}`, false},
		{`{"visibility":"silent","noop":true}`, false},
		{`{"visibility":"user","downgraded":true}`, false},
		{`{"visibility":"user","reason":"already_visible"}`, false},
		{`{"visibility":"user","already_visible":true}`, false},
		{`{"visibility":"silent","ok":false}`, false},
		{`{"visibility":"user","error":"expired"}`, false},
		{`{"visibility":"user","error":" "}`, false},
		{`{"visibility":"user","error":null}`, false},
		{`{"visibility":"user","reason":null}`, false},
		{`{"visibility":"user","ok":"true"}`, false},
		{`{"visibility":"silent","noop":0}`, false},
		{`{"visibility":"silent","downgraded":"false"}`, false},
		{`{"visibility":"SILENT"}`, false},
		{`{"visibility":null}`, false},
		{`{"visibility":"user"} {}`, false},
		{`{"visibility":"user"`, false},
		{"", false}, {"null", false}, {"[]", false}, {"{}", false},
	} {
		if got := BackgroundToolProgress("supervision_finish", tc.result); got != tc.want {
			t.Errorf("progress(%q) = %v, want %v", tc.result, got, tc.want)
		}
	}
}

func TestBackgroundToolProgressProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		visibility := rapid.SampledFrom([]string{"user", "silent"}).Draw(t, "visibility")
		receipt := map[string]any{"visibility": visibility, "summary": rapid.String().Draw(t, "summary")}
		check := func(want bool) {
			raw, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if got := BackgroundToolProgress("supervision_finish", string(raw)); got != want {
				t.Fatalf("progress(%s) = %v, want %v", raw, got, want)
			}
		}
		check(true)
		flag := rapid.SampledFrom([]string{"ok", "noop", "downgraded", "already_visible", "error", "reason"}).Draw(t, "control")
		receipt[flag] = rapid.SampledFrom([]any{nil, 0, []string{}, map[string]int{}}).Draw(t, "invalid")
		check(false)
		delete(receipt, flag)
		ok := rapid.Bool().Draw(t, "ok")
		noop := rapid.Bool().Draw(t, "noop")
		downgraded := rapid.Bool().Draw(t, "downgraded")
		receipt["ok"], receipt["noop"], receipt["downgraded"] = ok, noop, downgraded
		check(ok && !noop && !downgraded)
	})
}

func TestBackgroundToolProgressOtherTools(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		result := rapid.String().Draw(t, "result")
		for _, tool := range []string{"task_review", "agent_send", "task_scope", "task_decided",
			"task_plan", "interaction_answer", "ask_escalate", "notify_user"} {
			if !BackgroundToolProgress(tool, result) {
				t.Fatalf("%s lost progress for %q", tool, result)
			}
		}
		for _, tool := range []string{"", "todo_get", "supervision_finish ", "SUPERVISION_FINISH"} {
			if BackgroundToolProgress(tool, `{"visibility":"user"}`) {
				t.Fatalf("%q credited", tool)
			}
		}
	})
}
