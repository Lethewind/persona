package prompts

import (
	"encoding/json"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/compat"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/lazyre"
	"strings"
)

// contextTag matches any literal opening or closing context tag prefix (either generation, any case, optional
// spaces around the slash), even without a closing '>'.
var contextTag = lazyre.New(`(?i)<(\s*/?\s*` + compat.ContextPattern() + `\b)`)

// ContextBody makes text safe to go inside a context block: every literal opening or closing context tag has its
// '<' written as '&lt;' so nothing inside the body can close the block, trigger snapshot stripping, or be rewritten
// by compatibility adapters, while readers can restore the original text losslessly. Replacing '<' with '&lt;'
// never joins surrounding fragments into a new tag, so one linear pass suffices. Templates call it as 'ctx'.
func ContextBody(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	return contextTag.ReplaceAllString(s, "&lt;$1")
}

// QuoteUntrusted is s as one JSON string (double quotes, backslashes, control characters, U+2028 and U+2029
// escaped) in which '<' and '>' are written \u003c and \u003e too, so text somebody else wrote (a mail subject copied
// into a title) can neither end the string it sits in, start a new line or list item, nor spell a tag of any kind
// inside a context block. The reader still gets every character back. Templates call it as 'quote'.
func QuoteUntrusted(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)              // '&' stays itself; '<' and '>' are written below
	if err := enc.Encode(s); err != nil { // a string always encodes: a fallback only for the impossible
		return `""`
	}
	out := strings.TrimSuffix(b.String(), "\n")
	return strings.NewReplacer("<", `\u003c`, ">", `\u003e`).Replace(out)
}
