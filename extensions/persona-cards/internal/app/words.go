package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona/sdk/go/wire"
)

func shortHash(s string) string {
	h := fnv.New64a()
	h.Write([]byte(s))
	return fmt.Sprintf("%012x", h.Sum64()&0xffffffffffff)
}

func newID(prefix string) string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return prefix + shortHash(time.Now().String())
	}
	return prefix + hex.EncodeToString(b[:])
}

// word is a label in the owner's language, the raw value when the catalog has none.
func word(l i18n.Lang, prefix, value string) string {
	key := prefix + value
	if w := i18n.T(l, key); w != key {
		return w
	}
	return value
}

// bindingWords is a binding in plain words: where, then the card ("no card" for an explicit none).
func bindingWords(l i18n.Lang, b wire.StyleBinding, names map[string]string) string {
	var where []string
	if b.Surface != "" {
		where = append(where, word(l, "surface_", string(b.Surface)))
	}
	if b.Audience != "" {
		where = append(where, word(l, "audience_", string(b.Audience)))
	}
	if b.Setting != "" {
		where = append(where, word(l, "setting_", string(b.Setting)))
	}
	if b.Channel != "" {
		where = append(where, i18n.T(l, "binding_channel", i18n.Args{"channel": string(b.Channel)}))
	}
	if b.Conversation != "" {
		where = append(where, i18n.T(l, "binding_conversation", i18n.Args{"id": string(b.Conversation)}))
	}
	if b.Contact != "" {
		where = append(where, i18n.T(l, "binding_contact", i18n.Args{"id": string(b.Contact)}))
	}
	card := i18n.T(l, "binding_no_card")
	if b.Card != "" {
		card = names[string(b.Card)]
		if card == "" {
			card = string(b.Card)
		}
	}
	return strings.Join(where, i18n.T(l, "list_sep")) + " → " + card
}

// cardNames are a set's card names by id.
func cardNames(set wire.StyleSet) map[string]string {
	out := map[string]string{}
	for _, c := range set.Cards {
		out[string(c.ID)] = c.Name
	}
	return out
}

// describeSet writes a revision's cards and bindings for the model.
func describeSet(l i18n.Lang, tz *time.Location, set wire.StyleSet) string {
	var b strings.Builder
	if set.Revision == 0 {
		b.WriteString(i18n.T(l, "set_empty"))
		b.WriteString("\n")
		return b.String()
	}
	b.WriteString(i18n.T(l, "set_head", i18n.Args{"revision": fmt.Sprint(set.Revision), "at": when(set.At, tz)}))
	b.WriteString("\n")
	for _, c := range set.Cards {
		b.WriteString(i18n.T(l, "card_head", i18n.Args{"name": c.Name, "id": string(c.ID), "version": fmt.Sprint(c.Version),
			"source": word(l, "source_", string(c.Source)), "use": word(l, "use_", string(c.DefaultUse))}))
		b.WriteString("\n")
		b.WriteString(indent(c.Rules, "  "))
		b.WriteString("\n")
		for _, e := range c.Examples {
			b.WriteString(i18n.T(l, "example_line", i18n.Args{"lang": string(e.Lang), "text": e.Text}))
			b.WriteString("\n")
		}
	}
	b.WriteString(i18n.T(l, "bindings_head"))
	b.WriteString("\n")
	names := cardNames(set)
	if len(set.Bindings) == 0 {
		b.WriteString("- " + i18n.T(l, "bindings_none") + "\n")
	}
	for _, bd := range set.Bindings {
		raw, _ := json.Marshal(bd)
		b.WriteString("- " + bindingWords(l, bd, names) + "  " + string(raw) + "\n")
	}
	return b.String()
}

// describeDraft writes a draft with every rule's evidence, the watching list and the questions.
func describeDraft(l i18n.Lang, d *cards.Draft) string {
	var b strings.Builder
	b.WriteString(i18n.T(l, "draft_head", i18n.Args{"name": d.Name, "key": d.Key, "at": d.At.Format("2006-01-02")}))
	if d.Saved != "" {
		b.WriteString(i18n.T(l, "draft_saved", i18n.Args{"id": d.Saved}))
	}
	b.WriteString("\n")
	if d.RulesText != "" {
		b.WriteString(i18n.T(l, "draft_edited"))
		b.WriteString("\n")
		b.WriteString(indent(d.RulesText, "  "))
		b.WriteString("\n")
	}
	if len(d.Rules) == 0 {
		b.WriteString("  " + i18n.T(l, "draft_no_rules") + "\n")
	}
	for i, r := range d.Rules {
		b.WriteString(fmt.Sprintf("%d. %s\n", i+1, cards.Line(r, l)))
		b.WriteString("   " + i18n.T(l, "rule_meta", i18n.Args{"strength": word(l, "strength_", r.Strength), "days": fmt.Sprint(r.Days)}) + "\n")
		for _, q := range r.Quotes {
			b.WriteString("   " + quoteLine(l, q) + "\n")
		}
	}
	if d.Baseline {
		b.WriteString("  " + i18n.T(l, "draft_baseline") + "\n")
	}
	if len(d.Watching) > 0 {
		b.WriteString(i18n.T(l, "watching_head") + "\n")
		for _, r := range d.Watching {
			line := "- " + cards.Line(r, l) + " (" + word(l, "why_", r.Why) + ")"
			b.WriteString(line + "\n")
			for _, q := range r.Quotes {
				b.WriteString("  " + quoteLine(l, q) + "\n")
			}
		}
	}
	if len(d.Questions) > 0 {
		b.WriteString(i18n.T(l, "questions_head") + "\n")
		for _, q := range d.Questions {
			b.WriteString("- [" + q.ID + "] " + q.Text + "\n")
			for _, qt := range q.Quotes {
				b.WriteString("  " + quoteLine(l, qt) + "\n")
			}
		}
	}
	if len(d.Examples) > 0 {
		b.WriteString(i18n.T(l, "examples_head") + "\n")
		for _, e := range d.Examples {
			b.WriteString(i18n.T(l, "example_line", i18n.Args{"lang": e.Lang, "text": e.Text}) + "\n")
		}
	}
	return b.String()
}

// quoteLine is one piece of evidence: the quote · the date · where it is from.
func quoteLine(l i18n.Lang, q cards.Quote) string {
	args := i18n.Args{"quote": q.Text, "date": q.Date, "source": sourceWords(l, q.Source)}
	if q.Setting != "" {
		args["setting"] = i18n.T(l, "tier_"+q.Setting)
		return i18n.T(l, "quote_line_setting", args)
	}
	return i18n.T(l, "quote_line", args)
}

// sourceWords is an evidence source in words: Persona chat, a chat on a channel, the memory note, the statistics.
func sourceWords(l i18n.Lang, source string) string {
	if rest, ok := strings.CutPrefix(source, "chat:"); ok {
		if rest == "" {
			rest = "?"
		}
		return i18n.T(l, "source_chat", i18n.Args{"source": rest})
	}
	return word(l, "evidence_", source)
}

func when(t time.Time, tz *time.Location) string {
	if t.IsZero() {
		return "—"
	}
	return t.In(tz).Format("2006-01-02 15:04")
}

func indent(s, pad string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i, l := range lines {
		lines[i] = pad + l
	}
	return strings.Join(lines, "\n")
}
