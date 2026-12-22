package main

import (
	"strings"
	"testing"
)

func TestClipboardProofNormalizationAndHash(t *testing.T) {
	if got, err := normalizeClipboardProof(""); err != nil || got != "" {
		t.Fatalf("empty proof: %q %v", got, err)
	}
	valid := strings.Repeat("a", 64)
	got, err := normalizeClipboardProof("  " + strings.ToUpper(valid) + " ")
	if err != nil || got != valid {
		t.Fatalf("uppercase/space proof should normalize: %q %v", got, err)
	}
	for _, bad := range []string{"abc", strings.Repeat("z", 63), strings.Repeat("g", 64), strings.Repeat("0", 65)} {
		if _, err := normalizeClipboardProof(bad); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}
	// sha256("abc") = ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad
	if sum := clipboardSHA256Hex("abc"); sum != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("unexpected sha256: %s", sum)
	}
}

func TestPasteTargetElementResolution(t *testing.T) {
	obs := screenObserveResponse{Elements: []screenElement{
		{Ref: "@e1", Editable: true},
		{Ref: "@e2", Editable: true, Focused: true},
	}}
	if el, ok := pasteTargetElement(obs, "@e2"); !ok || el.Ref != "@e2" {
		t.Fatal("explicit ref should resolve")
	}
	if _, ok := pasteTargetElement(obs, "@e9"); ok {
		t.Fatal("missing explicit ref must not resolve")
	}
	focused := screenObserveResponse{Elements: []screenElement{
		{Ref: "@e1", Focused: true},
		{Ref: "@e2", Focused: true},
	}}
	if _, ok := pasteTargetElement(focused, ""); ok {
		t.Fatal("two focused fields must be ambiguous")
	}
	single := screenObserveResponse{Elements: []screenElement{{Ref: "@e3", Focused: true}}}
	if el, ok := pasteTargetElement(single, ""); !ok || el.Ref != "@e3" {
		t.Fatal("single focused field should resolve without ref")
	}
	if _, ok := pasteTargetElement(screenObserveResponse{}, ""); ok {
		t.Fatal("no focused field must not resolve")
	}
}

func TestPasteElementSensitive(t *testing.T) {
	sensitive := []screenElement{
		{Secret: true},
		{Name: "Password"},
		{Placeholder: "请输入密码"},
		{ResourceID: "login/passwd_edit"},
		{Name: "短信验证码"},
		{ResourceID: "otp_input"},
		{Name: "PIN 码"},
		{Name: "captcha"},
	}
	for _, el := range sensitive {
		if !pasteElementSensitive(el) {
			t.Errorf("should be sensitive: %+v", el)
		}
	}
	plain := []screenElement{{Name: "商品描述"}, {Placeholder: "描述一下你的宝贝"}, {ResourceID: "description_edit"}}
	for _, el := range plain {
		if pasteElementSensitive(el) {
			t.Errorf("plain field must be allowed: %+v", el)
		}
	}
}

func TestPastePreflightGates(t *testing.T) {
	proof := clipboardSHA256Hex("listing copy")
	devOK := deviceEntry{capabilities: []string{"safe_paste", "action"}}
	devOld := deviceEntry{capabilities: []string{"action"}}
	obs := screenObserveResponse{Elements: []screenElement{{Ref: "@e1", Focused: true, Name: "Description"}}}

	if reason := pastePreflight("", devOK, obs, map[string]any{}); reason == "" {
		t.Fatal("missing proof must block")
	}
	if reason := pastePreflight(proof, devOld, obs, map[string]any{}); reason == "" {
		t.Fatal("device without safe_paste must block")
	}
	if reason := pastePreflight(proof, devOK, obs, map[string]any{"ref": "@e9"}); reason == "" {
		t.Fatal("missing named ref must block")
	}
	secretObs := screenObserveResponse{Elements: []screenElement{{Ref: "@e1", Focused: true, Name: "Password"}}}
	if reason := pastePreflight(proof, devOK, secretObs, map[string]any{}); reason == "" {
		t.Fatal("password field must block")
	}
	otpObs := screenObserveResponse{Elements: []screenElement{{Ref: "@e1", Focused: true, ResourceID: "sms_code"}}}
	if reason := pastePreflight(proof, devOK, otpObs, map[string]any{}); reason == "" {
		t.Fatal("OTP field must block")
	}
	ambiguous := screenObserveResponse{Elements: []screenElement{{Ref: "@e1", Focused: true}, {Ref: "@e2", Focused: true}}}
	if reason := pastePreflight(proof, devOK, ambiguous, map[string]any{}); reason == "" {
		t.Fatal("ambiguous focus must block")
	}
	if reason := pastePreflight(proof, devOK, obs, map[string]any{"ref": "@e1"}); reason != "" {
		t.Fatalf("valid paste should pass: %s", reason)
	}
	if reason := pastePreflight(proof, devOK, obs, map[string]any{}); reason != "" {
		t.Fatalf("single focused field should pass without ref: %s", reason)
	}
}

func TestClipboardNonceNormalization(t *testing.T) {
	if got, err := normalizeClipboardNonce(""); err != nil || got != "" {
		t.Fatalf("empty nonce: %q %v", got, err)
	}
	if got, err := normalizeClipboardNonce("  nonce_abc-123 "); err != nil || got != "nonce_abc-123" {
		t.Fatalf("valid nonce: %q %v", got, err)
	}
	for _, bad := range []string{"short", strings.Repeat("n", 129), "has space", "bad/char"} {
		if _, err := normalizeClipboardNonce(bad); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}
}

func TestBuildPasteGrantNote(t *testing.T) {
	proof := clipboardSHA256Hex("x")
	if note := buildPasteGrantNote("", []string{"safe_paste"}); note != "" {
		t.Fatal("no proof must produce no grant note")
	}
	armed := buildPasteGrantNote(proof, []string{"safe_paste"})
	if !strings.Contains(armed, "ARMED") || !strings.Contains(armed, "hash") {
		t.Fatalf("armed note missing key facts: %q", armed)
	}
	legacy := buildPasteGrantNote(proof, []string{"action"})
	if !strings.Contains(legacy, "does not support safe_paste") {
		t.Fatalf("legacy device note should tell planner to hand off: %q", legacy)
	}
}

func TestSystemPromptAllowsVerifiedPasteAndKeepsKeyBans(t *testing.T) {
	prompt := buildHubSystemPrompt(safetyPolicy{})
	for _, want := range []string{
		`action="paste"`,
		"Verified clipboard paste is ARMED",
		"Never paste into a password/PIN/verification-code/CAPTCHA",
		"tap keyboard keys (including Pinyin)",
		"never long-press or tap the system Paste menu",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
	// The blanket clipboard prohibition must no longer state "use a clipboard"
	// as an absolute ban, since the gated paste exception follows it.
	if strings.Contains(prompt, "use a clipboard, or echo input") {
		t.Fatal("old blanket clipboard ban was not relaxed")
	}
}
