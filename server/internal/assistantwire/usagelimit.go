package assistantwire

import (
	"regexp"
	"strings"
	"sync"
)

// usageLimitLine is the line Claude Code writes itself when a subscription's limit refused a request: "You've hit
// your session limit · resets 4:20pm (Asia/Shanghai)", "You've hit your weekly limit · resets Sep 28, 4pm (…)". The
// limit is named within a few words, before any full stop: "You've hit your target of 90%. Next, the rate limit…" is
// a reply. Compiled on first use, not whenever a program that links the contract starts (a hook, #1308). A contract
// depends on the standard library only, so not internal/lazyre.
var usageLimitLine = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^You(?:'|’)ve hit your [^·\n.]{0,40}\blimit\b`)
})

// UsageLimitText: text is a model-runtime line for a subscription usage or quota limit (only as the start of the
// text: a reply may quote one). transcript.UsageLimitText calls this, so the line has one definition; CutOff uses it too.
func UsageLimitText(text string) bool {
	return usageLimitLine().MatchString(strings.TrimSpace(text)) || GatewayQuotaText(text) || AgyQuotaText(text)
}

var singleModelFamilyWord = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b(?:opus|sonnet|haiku)\b`)
})

// NativeAccountUsageLimitText reports whether text starts with a native subscription's
// account-wide usage-limit line (excluding single-family Opus/Sonnet/Haiku limits).
// Matching is anchored on the leading limit phrase so truncated 160-char summaries match identically.
func NativeAccountUsageLimitText(text string) bool {
	head := usageLimitLine().FindString(strings.TrimSpace(text))
	return head != "" && !singleModelFamilyWord().MatchString(head)
}

var agyQuotaLine = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:⚠\x{FE0F}?[ \t]*)?(?:RESOURCE_EXHAUSTED(?: \(code 429\))?:[ \t]*)?(?:Individual|Third-party) quota reached\b`)
})

// AgyQuotaText matches Antigravity's quota message at the start of the answer, with or without its warning and status.
func AgyQuotaText(text string) bool {
	return agyQuotaLine().MatchString(strings.TrimSpace(text))
}

// GatewayQuotaText matches the gateway's own quota error, never a quotation in a normal answer.
func GatewayQuotaText(text string) bool {
	t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "API Error:"))
	return strings.HasPrefix(t, "Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at ")
}

// GatewayCapacityText names a temporary lack of upstream accounts, not a user stop or a billing error.
func GatewayCapacityText(text string) bool {
	t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "API Error:"))
	return t == "Request rejected (429) · upstream account capacity is temporarily unavailable"
}
