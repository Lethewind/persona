package outboundtext

import (
	"html"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/outboundscan"
)

// PrivacySignal is the privacy screen's rule check on a message's text: whether outboundscan finds a private detail
// once HTML entities are decoded and full-width ASCII forms (！ to ～) are folded to ASCII, so that neither hides one.
// The screen's setting and its model check stay with the root (outbound_privacy.go), which reads the store and the
// models.
const (
	PrivacyModeOff      = "off"
	PrivacyModeCombined = "rules_and_model"
	PrivacyModeRules    = "rules_only"
	PrivacyModeModel    = "model_only"
)

// ValidOutboundPrivacyMode reports whether mode is an accepted assistant.outbound_privacy value.
func ValidOutboundPrivacyMode(mode string) bool {
	return mode == PrivacyModeOff || mode == PrivacyModeCombined || mode == PrivacyModeRules || mode == PrivacyModeModel
}

func normalizePrivacyText(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= '！' && r <= '～' {
			return r - '！' + '!'
		}
		return r
	}, html.UnescapeString(text))
}

func PrivacySignal(text string) bool {
	return outboundscan.HasSignal(normalizePrivacyText(text))
}

// HardPrivacyRedline reports verifiable credentials, payment cards, Resident IDs, or IBANs
// that must remain fail-closed even if the screening model times out or is unavailable.
func HardPrivacyRedline(text string) bool {
	return outboundscan.HasHardCredentialOrID(normalizePrivacyText(text))
}

// ResolveOutboundModelVerdict turns the screening model outcome into a log result and owner-confirmation decision.
// Unavailable or unknown model verdicts fail open on ordinary text so slow screening never deadlocks sends,
// while verifiable hard redlines and affirmative sensitive categories remain strictly blocked.
func ResolveOutboundModelVerdict(text string, unavailable bool, categories []string, known bool) (result string, confirm bool) {
	if unavailable {
		if HardPrivacyRedline(text) {
			return "model_error_hard_redline", true
		}
		return "model_timeout_or_error", false
	}
	if !known {
		if HardPrivacyRedline(text) {
			return "model_unknown_hard_redline", true
		}
		return "model_unknown_categories", false
	}
	if len(categories) > 0 {
		return "model_sensitive", true
	}
	return "model_clear", false
}
