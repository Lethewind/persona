package outboundtext_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
)

// The rule check sees through HTML entities and full-width forms: the bare outboundscan.HasSignal misses the hidden
// cases below today, so they fail if PrivacySignal stops decoding.
func TestPrivacySignalDecodesBeforeScanning(t *testing.T) {
	const plain = "My personal phone is +1 (202) 555-0142."
	if !outboundtext.PrivacySignal(plain) {
		t.Fatalf("PrivacySignal(%q) = false, want true", plain)
	}
	for _, hidden := range []string{
		"My personal phone is &#43;&#49; &#40;&#50;&#48;&#50;&#41; &#53;&#53;&#53;&#45;&#48;&#49;&#52;&#50;.",
		"My personal phone is ＋１ （２０２） ５５５－０１４２.",
	} {
		if !outboundtext.PrivacySignal(hidden) {
			t.Fatalf("PrivacySignal(%q) = false, want true", hidden)
		}
	}
	if outboundtext.PrivacySignal("Please review the build log.") {
		t.Fatal("PrivacySignal on a plain request = true, want false")
	}
}

func TestValidOutboundPrivacyModeAndModelVerdict(t *testing.T) {
	for _, valid := range []string{"off", "rules_only", "model_only", "rules_and_model"} {
		if !outboundtext.ValidOutboundPrivacyMode(valid) {
			t.Fatalf("ValidOutboundPrivacyMode(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "disabled", "strict"} {
		if outboundtext.ValidOutboundPrivacyMode(invalid) {
			t.Fatalf("ValidOutboundPrivacyMode(%q) = true, want false", invalid)
		}
	}

	for _, tc := range []struct {
		name        string
		text        string
		unavailable bool
		categories  []string
		known       bool
		wantResult  string
		wantConfirm bool
	}{
		{name: "timeout ordinary text fails open", text: "Here is the prescription.", unavailable: true, wantResult: "model_timeout_or_error", wantConfirm: false},
		{name: "unknown category ordinary text fails open", text: "Here is the prescription.", known: false, wantResult: "model_unknown_categories", wantConfirm: false},
		{name: "timeout Luhn payment card fails closed", text: "Please check 4111111111111111.", unavailable: true, wantResult: "model_error_hard_redline", wantConfirm: true},
		{name: "timeout full-width payment card fails closed", text: "Please check ４１１１１１１１１１１１１１１１.", unavailable: true, wantResult: "model_error_hard_redline", wantConfirm: true},
		{name: "timeout 18-digit Resident ID fails closed", text: "Resident ID 11010519491231002X.", unavailable: true, wantResult: "model_error_hard_redline", wantConfirm: true},
		{name: "unknown verdict valid IBAN fails closed", text: "Wire to DE89370400440532013000.", known: false, wantResult: "model_unknown_hard_redline", wantConfirm: true},
		{name: "affirmative sensitive verdict fails closed", text: "Here is the prescription.", categories: []string{"health"}, known: true, wantResult: "model_sensitive", wantConfirm: true},
		{name: "clean model verdict passes", text: "Here is the prescription.", categories: nil, known: true, wantResult: "model_clear", wantConfirm: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotResult, gotConfirm := outboundtext.ResolveOutboundModelVerdict(tc.text, tc.unavailable, tc.categories, tc.known)
			if gotResult != tc.wantResult || gotConfirm != tc.wantConfirm {
				t.Fatalf("ResolveOutboundModelVerdict() = (%q, %t), want (%q, %t)",
					gotResult, gotConfirm, tc.wantResult, tc.wantConfirm)
			}
		})
	}
}
