package outboundtext

import "github.com/nwverse/persona/server/internal/lazyre"

// placeholderRE is a blank a draft leaves for the user to fill in — text in full-width lenticular brackets, {{…}}.
var placeholderRE = lazyre.New(`【[^】\n]*】|\{\{[^}\n]*\}\}`) // i18n-ignore: bracket punctuation marking a blank, not prose

// DraftPlaceholder is the first blank in a draft left to fill in; empty when it has none. The draft tool refuses to
// send such text unchanged, and the suggestion validation applies the same rule.
func DraftPlaceholder(text string) string {
	return placeholderRE.FindString(text)
}
