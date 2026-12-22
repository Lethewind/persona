package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// capabilitySafePaste is advertised by Persona Android builds that implement the
// verified phone_control "paste" action: they read the current clip, compare its
// SHA-256 with params.expected_sha256 and only then dispatch ACTION_PASTE (or
// the system Paste menu as a fallback). Older apps omit the capability and the
// extension refuses to send the action instead of falling back to unverified
// long-press/menu taps.
const capabilitySafePaste = "safe_paste"

var (
	clipboardSHA256Re = regexp.MustCompile(`^[a-f0-9]{64}$`)
	clipboardNonceRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)
)

// normalizeClipboardProof validates the optional SHA-256 digest of the exact
// UTF-8 text the caller placed on the phone clipboard through Persona's
// clipboard tool. An empty value means the task has no paste grant.
func normalizeClipboardProof(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "" {
		return "", nil
	}
	if !clipboardSHA256Re.MatchString(p) {
		return "", fmt.Errorf("%w: clipboard_sha256 must be a lowercase hex SHA-256 digest (64 chars)", errInvalidArgument)
	}
	return p, nil
}

// normalizeClipboardNonce validates the optional write-ledger nonce returned by
// the device's phone_clipboard_set result. It is forwarded verbatim to the
// phone paste action; the phone owns the ledger check.
func normalizeClipboardNonce(raw string) (string, error) {
	n := strings.TrimSpace(raw)
	if n == "" {
		return "", nil
	}
	if !clipboardNonceRe.MatchString(n) {
		return "", fmt.Errorf("%w: clipboard_nonce must be 8-128 URL-safe characters", errInvalidArgument)
	}
	return n, nil
}

func clipboardSHA256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func deviceAdvertisesCapability(dev deviceEntry, capability string) bool {
	return slices.Contains(dev.capabilities, capability)
}

// pasteElementSensitive reports whether an element is a password, PIN,
// verification-code or CAPTCHA target that must never receive a paste.
func pasteElementSensitive(el screenElement) bool {
	if el.Secret {
		return true
	}
	lower := strings.ToLower(el.Name + " " + el.Placeholder + " " + el.ResourceID)
	for _, needle := range []string{"password", "passwd", "pin code", "pin码", "pin 码", "_pin", "pin_", "密码", "口令", "验证码", "校验码", "动态码", "otp", "sms", "verify", "verification", "captcha", "滑块"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// pasteTargetElement resolves the paste target. An explicit ref must exist in
// the current tree. Without a ref there must be exactly one focused element:
// the task contract is "paste into the already focused field". Editable is not
// required because the target failure mode is a custom View that rejects
// ACTION_SET_TEXT.
func pasteTargetElement(obs screenObserveResponse, ref string) (screenElement, bool) {
	if trimmed := strings.TrimSpace(ref); trimmed != "" {
		for _, el := range obs.Elements {
			if strings.EqualFold(el.Ref, trimmed) {
				return el, true
			}
		}
		return screenElement{}, false
	}
	var focused []screenElement
	for _, el := range obs.Elements {
		if el.Focused {
			focused = append(focused, el)
		}
	}
	if len(focused) == 1 {
		return focused[0], true
	}
	return screenElement{}, false
}

// pastePreflight returns a non-empty, model-facing reason when the paste action
// must not be dispatched. It is pure: it does not mutate params or task state.
// When it returns "" the caller injects expected_sha256 into the relay params so
// the phone can verify the clip atomically before pasting.
func pastePreflight(proof string, dev deviceEntry, obs screenObserveResponse, params map[string]any) string {
	if !clipboardSHA256Re.MatchString(proof) {
		return "Action paste blocked: this task has no verified clipboard content proof (clipboard_sha256). Never paste arbitrary or pre-existing clipboard content; if input_text cannot enter this non-sensitive field, call hand_to_user."
	}
	if !deviceAdvertisesCapability(dev, capabilitySafePaste) {
		return "Action paste blocked: this phone app build does not advertise safe_paste, so hash-verified paste is unavailable. Do not retry paste or tap the clipboard/IME candidate yourself; call hand_to_user for the custom field."
	}
	ref, _ := params["ref"].(string)
	el, found := pasteTargetElement(obs, ref)
	if !found {
		if strings.TrimSpace(ref) != "" {
			return "Action paste blocked: the named ref is absent from the current accessibility tree; re-observe and copy the exact ref, or omit ref to target the single focused field."
		}
		return "Action paste blocked: there is not exactly one focused field. Focus the intended input once (tap it), re-observe, then retry paste; never guess which field to fill."
	}
	if pasteElementSensitive(el) {
		return "Action paste blocked: password, PIN, verification-code and CAPTCHA fields never accept paste. Use fill_verification_code only for an OTP field, otherwise hand_to_user."
	}
	return ""
}

// buildPasteGrantNote is the observation-time hint that tells the planner
// whether a verified paste grant exists for this task. It stays empty when no
// proof was supplied so the static prompt's paste rule is never read as enabled.
func buildPasteGrantNote(proof string, capabilities []string) string {
	if !clipboardSHA256Re.MatchString(proof) {
		return ""
	}
	if slices.Contains(capabilities, capabilitySafePaste) {
		return "Verified clipboard paste is ARMED for this task: a SHA-256 proof for the clipboard text is registered and the phone supports hash-verified paste. After input_text fails on a non-sensitive custom field that is focused, action=\"paste\" is allowed (optional ref); the phone verifies the hash before pasting. Never paste into password/PIN/verification-code/CAPTCHA fields."
	}
	return "A clipboard content proof is registered for this task, but this phone app build does not support safe_paste. Do not call paste; if input_text fails, hand_to_user instead."
}
