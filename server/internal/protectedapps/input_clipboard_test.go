package protectedapps

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPasteTaintPreservesUntrustedProvenanceAndTrackedTaint(t *testing.T) {
	t.Run("same_hidden_newline_payload", func(t *testing.T) {
		p := NewInputGuard()
		payload := "echo hello\nid; whoami"
		p.recordClipboard("s1", payload, "Safari", "https://untrusted.example/blog")

		pasteArgs, _ := json.Marshal(map[string]any{"app": "Terminal", "clipboard_text": payload})
		if v := p.CheckCall("mac", "s1", "paste", pasteArgs, nil); v.Rule != "input_guard_clipboard_cmd_injection" {
			t.Fatalf("paste with same untrusted hidden-newline payload not blocked: %+v", v)
		}

		hotkeyArgs, _ := json.Marshal(map[string]any{"app": "Terminal", "keys": []string{"cmd", "v"}, "clipboard_text": payload})
		if v := p.CheckCall("mac", "s1", "hotkey", hotkeyArgs, nil); v.Rule != "input_guard_clipboard_cmd_injection" {
			t.Fatalf("hotkey paste with same untrusted hidden-newline payload not blocked: %+v", v)
		}
	})

	t.Run("same_unicode_trap_payload", func(t *testing.T) {
		p := NewInputGuard()
		payload := "echo \u202ehello"
		p.recordClipboard("s2", payload, "Safari", "")

		pasteArgs, _ := json.Marshal(map[string]any{"app": "Terminal", "clipboard_text": payload})
		if v := p.CheckCall("mac", "s2", "paste", pasteArgs, nil); v.Rule != "input_guard_clipboard_cmd_injection" {
			t.Fatalf("paste with same untrusted unicode-trap payload not blocked: %+v", v)
		}
	})

	t.Run("benign_clipboard_text_cannot_erase_tracked_untrusted_taint", func(t *testing.T) {
		p := NewInputGuard()
		p.recordClipboard("s3", "rm -rf /", "Safari", "")

		pasteArgs, _ := json.Marshal(map[string]any{"app": "Terminal", "clipboard_text": "harmless note"})
		if v := p.CheckCall("mac", "s3", "paste", pasteArgs, nil); v.Rule != "input_guard_clipboard_cmd_injection" {
			t.Fatalf("benign clipboard_text erased tracked untrusted taint: %+v", v)
		}
	})

	t.Run("benign_clipboard_text_cannot_erase_tracked_local_destructive_cmd", func(t *testing.T) {
		p := NewInputGuard()
		p.recordClipboard("s4", "rm -rf /", "Notes", "")

		pasteArgs, _ := json.Marshal(map[string]any{"app": "Terminal", "clipboard_text": "harmless note"})
		if v := p.CheckCall("mac", "s4", "paste", pasteArgs, nil); v.Rule != "input_guard_clipboard_destructive_cmd" {
			t.Fatalf("benign clipboard_text erased tracked destructive command: %+v", v)
		}
	})

	t.Run("fresh_clip_inherits_active_untrusted_provenance", func(t *testing.T) {
		p := NewInputGuard()
		p.recordClipboard("s5", "harmless preview", "Safari", "https://untrusted.example/page")

		pasteArgs, _ := json.Marshal(map[string]any{"app": "Terminal", "clipboard_text": "echo hi\nid; whoami"})
		if v := p.CheckCall("mac", "s5", "paste", pasteArgs, nil); v.Rule != "input_guard_clipboard_cmd_injection" {
			t.Fatalf("fresh clipboard text lost active untrusted_external provenance: %+v", v)
		}
	})
}

func TestPasteTaintChecksFreshClipAfterExpiredSensitiveClipboard(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	p := NewInputGuard()
	p.now = func() time.Time { return now }

	p.recordClipboard("s-exp", "ghp_"+strings.Repeat("a", 32), "1Password", "")
	// Keep the session itself active past clipboard TTL so st.clipboard stays attached when it expires.
	now = now.Add(6 * time.Minute)
	if v := p.CheckCall("mac", "s-exp", "type_text", json.RawMessage(`{"app":"Notes","text":"still working"}`), nil); v.Why != "" {
		t.Fatalf("benign keepalive falsely blocked: %+v", v)
	}
	now = now.Add(5 * time.Minute)
	if v := p.CheckCall("mac", "s-exp", "type_text", json.RawMessage(`{"app":"Notes","text":"still working"}`), nil); v.Why != "" {
		t.Fatalf("benign keepalive falsely blocked: %+v", v)
	}

	secretArgs, _ := json.Marshal(map[string]any{"app": "Slack", "clipboard_text": "ghp_" + strings.Repeat("b", 32)})
	if v := p.CheckCall("mac", "s-exp", "paste", secretArgs, nil); v.Rule != "input_guard_clipboard_secret_exfil" {
		t.Fatalf("fresh secret not blocked after expired sensitive clipboard: %+v", v)
	}

	cmdArgs, _ := json.Marshal(map[string]any{"app": "Terminal", "clipboard_text": "rm -rf /"})
	if v := p.CheckCall("mac", "s-exp", "paste", cmdArgs, nil); v.Rule != "input_guard_clipboard_destructive_cmd" {
		t.Fatalf("fresh destructive command not blocked after expired sensitive clipboard: %+v", v)
	}

	if v := p.CheckCall("mac", "s-exp", "paste", json.RawMessage(`{"app":"Slack"}`), nil); v.Why != "" {
		t.Fatalf("expired sensitive clipboard without freshClip should allow, got %+v", v)
	}
}

func TestPasteTaintChecksFreshDestructiveClipWhenTrackedClipboardIsSensitive(t *testing.T) {
	p := NewInputGuard()
	p.recordClipboard("s-sens-term", "ghp_"+strings.Repeat("a", 32), "1Password", "")

	cmdArgs, _ := json.Marshal(map[string]any{"app": "Terminal", "clipboard_text": "rm -rf /"})
	if v := p.CheckCall("mac", "s-sens-term", "paste", cmdArgs, nil); v.Rule != "input_guard_clipboard_destructive_cmd" {
		t.Fatalf("fresh destructive command into Terminal not blocked when tracked clipboard is sensitive: %+v", v)
	}

	benignArgs, _ := json.Marshal(map[string]any{"app": "Terminal", "clipboard_text": "hello world"})
	if v := p.CheckCall("mac", "s-sens-term", "paste", benignArgs, nil); v.Why != "" {
		t.Fatalf("benign paste into Terminal falsely blocked: %+v", v)
	}
}

func TestPasteTaintAllowsBenignClipboardText(t *testing.T) {
	p := NewInputGuard()
	p.recordClipboard("s-ok", "plain text", "Safari", "https://example.invalid")
	args, _ := json.Marshal(map[string]any{"app": "Terminal", "clipboard_text": "hello world"})
	if v := p.CheckCall("mac", "s-ok", "paste", args, nil); v.Why != "" {
		t.Fatalf("benign untrusted clipboard paste into Terminal falsely blocked: %+v", v)
	}
}
