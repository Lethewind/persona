package prompts

import (
	"strings"
	"unicode"
)

// ToneCard is one tone card as a prompt carries it (tone/card, docs/assistant/tone-cards.md): the card's text inside
// the core guardrail that keeps it to wording. The card's text is untrusted (an extension may have proposed it): it is
// escaped so it can neither close its own block nor the context block around it.
type ToneCard struct {
	Lang      string   // i18n code: "en", "ja"; "" or "zh-Hans" is Chinese
	AsOwner   bool     // true: the owner in first person; false: Persona to the owner
	Assistant string   // the assistant's name; "" is Persona
	Owner     string   // the owner's name; "" is the word for "the user"
	Name      string   // the card's name
	Rules     string   // the card's rules
	Examples  []string // already picked for the language
	Push      bool     // owner-facing: the card also covers notification and card text
	// PushOnly: owner-facing, the card covers only notification and card text (a push card that differs from the
	// conversation's own, rendered after it).
	PushOnly bool
}

// toneCardTag is the block's own tag, which the card's text may not spell.
const toneCardTag = "tone-card"

// RenderToneCard is the card inside its guardrail, "" when the card has neither rules nor examples (no card: every
// prompt that carries one stays as it was).
func RenderToneCard(c ToneCard) string {
	d := c
	d.Name = toneCardLine(c.Name)
	d.Rules = toneCardText(c.Rules)
	d.Examples = nil
	for _, e := range c.Examples {
		if e = toneCardText(e); e != "" {
			d.Examples = append(d.Examples, e)
		}
	}
	if d.Rules == "" && len(d.Examples) == 0 {
		return ""
	}
	// The names go into sentences: no '<' there may start a tag.
	d.Assistant = strings.ReplaceAll(toneCardLine(c.Assistant), "<", "&lt;")
	d.Owner = strings.ReplaceAll(toneCardLine(c.Owner), "<", "&lt;")
	return render("tone/card", d)
}

// toneCardText is a card's rules or one example made safe inside the block: control and invisible characters dropped,
// context, style and tone-card tags and every closing tag escaped, continuation lines indented
// (DreamStyleUntrustedBody).
func toneCardText(s string) string {
	return DreamStyleUntrustedBody(s, toneCardTag)
}

// toneCardLine is a name on one line: control and invisible characters dropped and white space collapsed.
func toneCardLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
