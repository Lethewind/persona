package supervisepure

import (
	"encoding/json"
	"strings"
	"testing"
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
