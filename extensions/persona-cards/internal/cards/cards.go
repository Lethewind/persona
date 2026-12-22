// Package cards is the extension's draft of a tone card: rules with their evidence, the watching list, the questions
// for the owner and examples, and how a draft becomes the card text the hub stores (rules at most 2000 characters,
// at most 12 examples of at most 600 characters each).
package cards

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
)

// The two drafts the extension writes.
const (
	// ToOwner is "to me": how Persona speaks to the owner, from what the owner said to it.
	ToOwner = "to_owner"
	// AsOwnerCasual is "my voice · casual": how the owner writes in familiar settings (direct chats and small groups
	// the owner writes in often), from the lines they typed there.
	AsOwnerCasual = "as_owner_casual"
	// AsOwnerFormal is "my voice · formal": how the owner writes in big groups and public or professional settings,
	// from the lines they typed there (and wherever the setting is unknown).
	AsOwnerFormal = "as_owner_formal"
	// AsOwner names both outward cards in the tools' arguments.
	AsOwner = "as_owner"
)

// Keys are the draft keys in order.
var Keys = []string{ToOwner, AsOwnerCasual, AsOwnerFormal}

// Outward are the two outward cards, casual first.
var Outward = []string{AsOwnerCasual, AsOwnerFormal}

// IsOutward says whether a draft key is one of the outward cards.
func IsOutward(key string) bool { return key == AsOwnerCasual || key == AsOwnerFormal }

// Expand turns the tools' keys into draft keys: as_owner is both outward cards. Unknown keys are returned in bad.
func Expand(keys []string) (out []string, bad []string) {
	add := func(k string) {
		for _, x := range out {
			if x == k {
				return
			}
		}
		out = append(out, k)
	}
	for _, k := range keys {
		switch {
		case k == AsOwner:
			add(AsOwnerCasual)
			add(AsOwnerFormal)
		case k == ToOwner || IsOutward(k):
			add(k)
		default:
			bad = append(bad, k)
		}
	}
	return out, bad
}

// TierOf is the history setting an outward card learns from: familiar or formal ("" for to_owner).
func TierOf(key string) string {
	switch key {
	case AsOwnerCasual:
		return "familiar"
	case AsOwnerFormal:
		return "formal"
	}
	return ""
}

// Limits of a card the hub accepts, and of the extension's own drafts.
const (
	MaxRules        = 8
	MaxQuotes       = 2
	MaxQuoteRunes   = 40
	MaxRulesRunes   = 2000
	MaxExamples     = 12
	MaxExampleRunes = 600
	MaxNameRunes    = 80
	MaxQuestions    = 3
)

// Quote is one piece of evidence: the owner's own words (scrubbed, at most 40 characters), the day and where.
type Quote struct {
	Text   string `json:"text"`
	Date   string `json:"date"`
	Source string `json:"source"` // persona_chat, chat:<source>, memory or stats
	// Setting is the setting the line was written in (familiar or formal), for an outward card's evidence.
	Setting string `json:"setting,omitempty"`
}

// Rule is one wording rule with its scope and evidence.
type Rule struct {
	ID         string  `json:"id"`
	Text       string  `json:"text"`
	Surface    string  `json:"surface,omitempty"`  // voice, read_aloud, briefing, meeting, chat, outbound_draft; "" or any is everywhere
	Language   string  `json:"language,omitempty"` // zh, en, ja; "" or any is every language
	Setting    string  `json:"setting,omitempty"`  // familiar or formal when a rule names it; "" is every setting
	Dimension  string  `json:"dimension,omitempty"`
	Strength   string  `json:"strength,omitempty"` // explicit, repeated, inferred
	Days       int     `json:"days,omitempty"`
	Score      float64 `json:"score,omitempty"`
	FirstSeen  string  `json:"first_seen,omitempty"`
	LastSeen   string  `json:"last_seen,omitempty"`
	Since      string  `json:"since,omitempty"`
	Previously string  `json:"previously,omitempty"`
	Why        string  `json:"why,omitempty"` // a watching rule: why it is not on the card
	Quotes     []Quote `json:"quotes,omitempty"`
}

// Question is one thing to ask the owner: a conflict between two rules or a gap.
type Question struct {
	ID     string  `json:"id"`
	Kind   string  `json:"kind"` // conflict or gap
	Text   string  `json:"text"`
	Quotes []Quote `json:"quotes,omitempty"`
}

// Example is one example message, in the hub's shape.
type Example struct {
	Lang string `json:"lang"` // en, zh-Hans or ja
	Text string `json:"text"`
}

// Draft is one card being written.
type Draft struct {
	Key        string     `json:"key"`
	Name       string     `json:"name"`
	Lang       string     `json:"lang"` // the language the card's text is written in
	Source     string     `json:"source"`
	DefaultUse string     `json:"default_use"`
	Rules      []Rule     `json:"rules"`
	Watching   []Rule     `json:"watching,omitempty"`
	Questions  []Question `json:"questions,omitempty"`
	Examples   []Example  `json:"examples,omitempty"`
	// Baseline adds the outward writing baseline of the card's setting to the rules (the outward cards).
	Baseline bool `json:"baseline,omitempty"`
	// RulesText replaces the compiled rules after a plain-language edit.
	RulesText string    `json:"rules_text,omitempty"`
	At        time.Time `json:"at"`
	// Saved is the card id once a save of this draft was allowed.
	Saved string `json:"saved,omitempty"`
}

// DefaultUseOf is the hub's default_use for a draft key.
func DefaultUseOf(key string) string {
	switch key {
	case AsOwnerCasual:
		return "outward_casual"
	case AsOwnerFormal:
		return "outward_formal"
	}
	return "owner"
}

// NameOf is a draft's card name in a language.
func NameOf(key string, l i18n.Lang) string { return i18n.T(l, "card_"+key) }

// Text is the card's rules as the hub stores them: the plain-language edit when there is one, else the compiled rules.
func (d Draft) Text() string {
	edited := strings.TrimSpace(d.RulesText)
	if edited == "" {
		return Compile(d)
	}
	if d.Baseline {
		l := i18n.Lang(d.Lang)
		if i18n.Resolve(d.Lang) == "" {
			l = i18n.Default
		}
		if title := BaselineTitle(d.Key, l); !strings.Contains(edited, title) {
			// The outward baseline stays with an edited outward draft: generated outward text that drops it reads as
			// polished AI text.
			block := baselineBlock(d.Key, l)
			if utf8.RuneCountInString(edited)+1+utf8.RuneCountInString(block) <= MaxRulesRunes {
				edited += "\n" + block
			}
		}
	}
	return clipRunes(edited, MaxRulesRunes)
}

// baselinePrefix is the catalog prefix of an outward card's baseline.
func baselinePrefix(key string) string {
	if key == AsOwnerCasual {
		return "baseline_casual"
	}
	return "baseline_formal"
}

// BaselineTitle is the heading of an outward card's baseline in a language.
func BaselineTitle(key string, l i18n.Lang) string { return i18n.T(l, baselinePrefix(key)+"_title") }

func baselineBlock(key string, l i18n.Lang) string {
	var b strings.Builder
	b.WriteString(BaselineTitle(key, l))
	for _, n := range []string{"_1", "_2", "_3", "_4"} {
		b.WriteString("\n- ")
		b.WriteString(i18n.T(l, baselinePrefix(key)+n))
	}
	return b.String()
}

// Compile writes the rules one per line with their scope and, for an overridden rule, since when; then the outward
// baseline. Lowest-weighted rules go first when the text would pass the hub's limit.
func Compile(d Draft) string {
	l := i18n.Lang(d.Lang)
	if i18n.Resolve(d.Lang) == "" {
		l = i18n.Default
	}
	rules := d.Rules
	if len(rules) > MaxRules {
		rules = rules[:MaxRules]
	}
	for n := len(rules); n >= 0; n-- {
		var b strings.Builder
		for _, r := range rules[:n] {
			b.WriteString("- ")
			b.WriteString(Line(r, l))
			b.WriteString("\n")
		}
		if d.Baseline {
			b.WriteString(baselineBlock(d.Key, l))
		}
		out := strings.TrimSpace(b.String())
		if utf8.RuneCountInString(out) <= MaxRulesRunes {
			return out
		}
	}
	return ""
}

// Line is one rule as the card writes it: the rule, its scope, and since when it replaced an earlier one.
func Line(r Rule, l i18n.Lang) string {
	s := strings.TrimSpace(r.Text)
	if scope := ScopeWords(r, l); scope != "" {
		s += i18n.T(l, "scope_only", i18n.Args{"scope": scope})
	}
	if r.Since != "" {
		s += i18n.T(l, "since", i18n.Args{"date": r.Since, "previously": r.Previously})
	}
	return s
}

// ScopeWords is a rule's scope in words ("in voice, in Chinese"), "" when it holds everywhere.
func ScopeWords(r Rule, l i18n.Lang) string {
	var parts []string
	if r.Surface != "" && r.Surface != "any" {
		if w := i18n.T(l, "scope_surface_"+r.Surface); w != "scope_surface_"+r.Surface {
			parts = append(parts, w)
		}
	}
	if r.Setting != "" && r.Setting != "any" {
		if w := i18n.T(l, "scope_setting_"+r.Setting); w != "scope_setting_"+r.Setting {
			parts = append(parts, w)
		}
	}
	if r.Language != "" && r.Language != "any" {
		if w := i18n.T(l, "scope_language_"+r.Language); w != "scope_language_"+r.Language {
			parts = append(parts, w)
		}
	}
	return strings.Join(parts, i18n.T(l, "list_sep"))
}

// CleanExamples keeps at most 12 examples in a known language, each cut to 600 characters, without duplicates.
func CleanExamples(in []Example) []Example {
	var out []Example
	seen := map[string]bool{}
	for _, e := range in {
		lang := NormalizeLang(e.Lang)
		text := strings.TrimSpace(e.Text)
		if lang == "" || text == "" || seen[lang+"\x00"+text] {
			continue
		}
		seen[lang+"\x00"+text] = true
		out = append(out, Example{Lang: lang, Text: clipRunes(text, MaxExampleRunes)})
		if len(out) == MaxExamples {
			break
		}
	}
	return out
}

// NormalizeLang is a language tag as the hub's examples take it (en, zh-Hans, ja), "" for another.
func NormalizeLang(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "zh", "zh-hans", "zh-cn", "zh_cn", "cn", "chinese":
		return "zh-Hans"
	case "en", "en-us", "en-gb", "english":
		return "en"
	case "ja", "ja-jp", "japanese", "jp":
		return "ja"
	}
	return ""
}

// Visible drops what the hub refuses in a card's multiline text (tone_invalid): control and invisible format
// characters (bidi controls, zero-width spaces, BOM, tag characters) other than ZWJ (U+200D) and ZWNJ (U+200C), which
// stay for emoji sequences and scripts that need them; line and paragraph separators (U+2028, U+2029); characters that
// draw as blank (Hangul fillers, braille blank, combining grapheme joiner, Khmer inherent vowels); supplementary
// variation selectors; stray variation selectors; and invalid UTF-8 bytes. Line breaks and tabs stay.
func Visible(s string) string { return visible(s, true) }

// VisibleLine is Visible for single-line fields such as a card's name, where the hub also refuses line breaks and tabs.
func VisibleLine(s string) string { return strings.TrimSpace(visible(s, false)) }

func visible(s string, lines bool) string {
	var b strings.Builder
	b.Grow(len(s))
	prev := rune(-1)
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\n' || r == '\t' || r == '\r' {
			if !lines {
				if prev >= 0 && prev != ' ' {
					b.WriteByte(' ')
					prev = ' '
				}
				continue
			}
			if r == '\r' {
				continue
			}
			b.WriteRune(r)
			prev = r
			continue
		}
		if isUnseen(r) {
			continue
		}
		if unicode.Is(unicode.Variation_Selector, r) {
			if prev < 0 || unicode.Is(unicode.Variation_Selector, prev) || unicode.IsSpace(prev) || unicode.IsControl(prev) {
				continue
			}
		}
		b.WriteRune(r)
		prev = r
	}
	return b.String()
}

func isUnseen(r rune) bool {
	switch r {
	case 0x034F, 0x115F, 0x1160, 0x17B4, 0x17B5, 0x2800, 0x3164, 0xFFA0:
		return true
	case 0x200C, 0x200D:
		return false
	}
	if r >= 0xE0000 && r <= 0xE007F || r >= 0xE0100 && r <= 0xE01EF {
		return true
	}
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
