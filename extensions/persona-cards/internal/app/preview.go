package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/clean"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	previewTimeout = 60
	previewTokens  = 700
)

// The test prompts (design 4.2 step 3 and section 5.1 step 6). Each is answered on its own, in a clean context: one
// model call with the card and the prompt, no conversation history.
var (
	ownerTests   = []string{"briefing", "bad_news", "confirm", "small_talk", "english"}
	outwardTests = []string{"dm_reply", "group_update", "decline", "english_update", "agent_reply"}
)

type blindCheck struct {
	Test  string `json:"test"`
	Picks []int  `json:"picks"`
}

type previewArgs struct {
	Card       string          `json:"card"`
	Rules      string          `json:"rules"`
	Examples   []cards.Example `json:"examples"`
	Compare    bool            `json:"compare"`
	Blind      bool            `json:"blind"`
	Count      int             `json:"count"`
	BlindCheck *blindCheck     `json:"blind_check"`
}

// tried is the card a preview uses.
type tried struct {
	name     string
	rules    string
	examples []cards.Example
	outward  bool
	tier     string // familiar or formal for an outward card
}

// toolPreview is personacards_preview. as_owner previews both outward cards on the same prompts, one block per setting.
func (p *Plugin) toolPreview(ctx context.Context, s state, raw json.RawMessage, _ string) (string, error) {
	var a previewArgs
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	if a.BlindCheck != nil {
		return checkBlind(s, *a.BlindCheck)
	}
	if !s.granted["models"] {
		return "", coded("permission_denied", s.t("need_scope", i18n.Args{"scope": "models"}))
	}
	keys := []string{strings.TrimSpace(a.Card)}
	switch keys[0] {
	case "":
		keys = []string{cards.ToOwner}
	case cards.AsOwner:
		if strings.TrimSpace(a.Rules) != "" || a.Examples != nil {
			return "", coded("invalid_params", s.t("bind_as_owner_one"))
		}
		keys = cards.Outward
	}
	var picked []tried
	for _, k := range keys {
		card, err := p.pickCard(ctx, s, k, a)
		if err != nil {
			if len(keys) > 1 && errCode(err) == "not_found" {
				continue // a setting without a card yet
			}
			return "", err
		}
		picked = append(picked, card)
	}
	if len(picked) == 0 {
		return "", coded("not_found", s.t("no_card", i18n.Args{"id": a.Card}))
	}
	if a.Blind {
		return p.startBlinds(ctx, s, picked, a.Count)
	}
	assistant := assistantName(ctx, s)
	var b strings.Builder
	for i, card := range picked {
		if i > 0 {
			b.WriteString("\n")
		}
		text, err := previewCard(ctx, s, card, a.Compare, assistant)
		if err != nil {
			return "", err
		}
		b.WriteString(text)
	}
	b.WriteString("\n" + s.t("preview_next"))
	return b.String(), nil
}

// previewCard answers one card's five prompts, each in its own clean context, with or without the card.
func previewCard(ctx context.Context, s state, card tried, compare bool, assistant string) (string, error) {
	tests := ownerTests
	if card.outward {
		tests = outwardTests
	}
	type answer struct{ with, without string }
	answers := make([]answer, len(tests))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	run := func(i int, withCard bool) {
		defer wg.Done()
		text, err := previewOne(ctx, s, card, tests[i], withCard, assistant)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			text = s.t("preview_failed")
		}
		if withCard {
			answers[i].with = text
		} else {
			answers[i].without = text
		}
	}
	for i := range tests {
		wg.Add(1)
		go run(i, true)
		if compare {
			wg.Add(1)
			go run(i, false)
		}
	}
	wg.Wait()
	if firstErr != nil && !slices.ContainsFunc(answers, func(x answer) bool { return x.with != s.t("preview_failed") }) {
		return "", modelError(s, firstErr)
	}
	var b strings.Builder
	if card.tier != "" {
		b.WriteString(s.t("preview_tier_head", i18n.Args{"tier": s.t("tier_" + card.tier)}) + " ")
	}
	b.WriteString(s.t("preview_head", i18n.Args{"name": card.name}) + "\n")
	for i, t := range tests {
		b.WriteString(fmt.Sprintf("\n%d. %s\n", i+1, s.t("test_"+t+"_title")))
		b.WriteString("   " + s.t("preview_prompt", i18n.Args{"prompt": testPrompt(s.lang, t)}) + "\n")
		b.WriteString(indent(s.t("preview_with")+"\n"+answers[i].with, "   ") + "\n")
		if compare {
			b.WriteString(indent(s.t("preview_without")+"\n"+answers[i].without, "   ") + "\n")
		}
	}
	return b.String(), nil
}

// pickCard is the card key names (a draft key or a saved card id), with the arguments' rules or examples instead of
// its own when given.
func (p *Plugin) pickCard(ctx context.Context, s state, key string, a previewArgs) (tried, error) {
	var c tried
	found := false
	if slices.Contains(cards.Keys, key) {
		c.outward, c.tier = cards.IsOutward(key), cards.TierOf(key)
		if d, _ := loadDraft(s.st, key); d != nil {
			c.name, c.rules, c.examples, found = d.Name, d.Text(), d.Examples, true
		} else {
			c.name = cards.NameOf(key, s.lang)
		}
	}
	if !found && s.styleOK && s.granted["style.read"] {
		if set, err := styleCurrent(ctx, s.hub, 0); err == nil {
			for _, sc := range set.Cards {
				if string(sc.ID) == key || strings.EqualFold(sc.Name, c.name) && c.name != "" {
					c.name, c.rules, found = sc.Name, sc.Rules, true
					c.examples = nil
					for _, e := range sc.Examples {
						c.examples = append(c.examples, cards.Example{Lang: string(e.Lang), Text: e.Text})
					}
					if string(sc.ID) == key {
						switch sc.DefaultUse {
						case "outward_casual":
							c.outward, c.tier = true, "familiar"
						case "outward_formal", "outward":
							c.outward, c.tier = true, "formal"
						}
					}
					break
				}
			}
		}
	}
	if strings.TrimSpace(a.Rules) != "" {
		c.rules, found = strings.TrimSpace(a.Rules), true
	}
	if a.Examples != nil {
		c.examples = cards.CleanExamples(a.Examples)
	}
	if !found {
		return c, coded("not_found", s.t("no_card", i18n.Args{"id": key}))
	}
	if c.name == "" {
		c.name = key
	}
	return c, nil
}

// assistantName is the name the owner gave the assistant, else Persona.
func assistantName(ctx context.Context, s state) string {
	if s.styleOK && s.granted["style.read"] {
		if res, err := styleResolve(ctx, s.hub, wire.StylePlace{Surface: "main_chat", Audience: "owner"}); err == nil && res.AssistantName != "" {
			return res.AssistantName
		}
	}
	return "Persona"
}

// testPrompt is a test's prompt: the English ones are always English.
func testPrompt(l i18n.Lang, test string) string {
	if test == "english" || test == "english_update" {
		return i18n.T(i18n.En, "test_"+test+"_prompt")
	}
	return i18n.T(l, "test_"+test+"_prompt")
}

// previewSystem is the harness around the card: who speaks, wording only, a fresh conversation, the card's rules and
// examples. As the owner it asks for rough writing: short, no explaining or polite tails, causality not too smooth.
func previewSystem(s state, card tried, withCard bool, assistant string) string {
	key := "preview_owner_system"
	if card.outward {
		key = "preview_outward_system"
	}
	sys := s.t(key, i18n.Args{"assistant": assistant})
	if card.tier != "" {
		sys += "\n" + s.t("preview_tier_"+card.tier)
	}
	if !withCard {
		return sys
	}
	var b strings.Builder
	b.WriteString(sys)
	b.WriteString("\n\n<tone-card name=\"" + escapeTag(card.name) + "\">\n")
	b.WriteString(escapeTag(card.rules))
	if len(card.examples) > 0 {
		b.WriteString("\n" + s.t("preview_examples_label") + "\n")
		for _, e := range card.examples {
			b.WriteString("- (" + e.Lang + ") " + escapeTag(e.Text) + "\n")
		}
	}
	b.WriteString("\n</tone-card>")
	return b.String()
}

// escapeTag keeps a card's text from closing its block or opening another.
func escapeTag(s string) string {
	return strings.NewReplacer("<", "‹", ">", "›").Replace(s)
}

func previewOne(ctx context.Context, s state, card tried, test string, withCard bool, assistant string) (string, error) {
	res, err := complete(ctx, s.hub, wire.ModelCompleteParams{
		System:    previewSystem(s, card, withCard, assistant),
		Messages:  []wire.ModelMessage{{Role: "user", Content: testPrompt(s.lang, test)}},
		MaxTokens: previewTokens, TimeoutSeconds: previewTimeout, Label: "persona.preview", Models: s.cfg.StrongModels,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Text), nil
}

// startBlinds starts one blind test per outward card: each mixes the owner's held-out real lines from that card's
// setting with as many lines the card writes for the same situations. A setting with fewer than two held-out lines
// is skipped and said so.
func (p *Plugin) startBlinds(ctx context.Context, s state, picked []tried, count int) (string, error) {
	var hold holdout
	_ = s.st.Load(store.Holdout, &hold)
	var b strings.Builder
	started := 0
	for _, card := range picked {
		if !card.outward {
			return "", coded("invalid_params", s.t("blind_as_owner_only"))
		}
		var reals []holdLine
		for _, h := range hold.Lines {
			if h.Setting == card.tier || h.Setting == "" && card.tier == "formal" {
				reals = append(reals, h)
			}
		}
		if len(reals) < 2 {
			b.WriteString(s.t("blind_tier_skipped", i18n.Args{"tier": s.t("tier_" + card.tier)}) + "\n\n")
			continue
		}
		text, err := p.startBlind(ctx, s, card, reals, count)
		if err != nil {
			return "", err
		}
		b.WriteString(text + "\n\n")
		started++
	}
	if started == 0 {
		return "", coded("not_found", strings.TrimSpace(b.String())+" "+s.t("blind_no_holdout"))
	}
	return strings.TrimSpace(b.String()), nil
}

// startBlind starts a blind test for one card: count of its setting's held-out real lines and as many lines the
// card writes for the same situations, shuffled. The answer key stays in the data directory until the owner has
// picked.
func (p *Plugin) startBlind(ctx context.Context, s state, card tried, reals []holdLine, count int) (string, error) {
	if count == 0 {
		count = 5
	}
	count = min(max(count, 2), maxHoldout)
	if len(reals) > count {
		reals = reals[:count]
	}
	items := make([]blindItem, 0, 2*len(reals))
	for _, h := range reals {
		items = append(items, blindItem{Text: h.Text, Real: true})
	}
	gen := make([]string, len(reals))
	var wg sync.WaitGroup
	var firstErr error
	var mu sync.Mutex
	for i, h := range reals {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := complete(ctx, s.hub, wire.ModelCompleteParams{
				System:    previewSystem(s, card, true, "Persona"),
				Messages:  []wire.ModelMessage{{Role: "user", Content: blindPrompt(s, h)}},
				MaxTokens: 300, TimeoutSeconds: previewTimeout, Label: "persona.blind", Models: s.cfg.StrongModels,
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			gen[i] = strings.TrimSpace(res.Text)
		}()
	}
	wg.Wait()
	for _, g := range gen {
		if g != "" {
			items = append(items, blindItem{Text: clean.Clip(g, 300)})
		}
	}
	if len(items) == len(reals) {
		return "", modelError(s, firstErr)
	}
	shuffle(items)
	test := blindTest{ID: newID("bt_"), Created: p.now(), Setting: card.tier, Items: items}
	if err := s.st.Save(store.Blind(test.ID), test); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(s.t("blind_head", i18n.Args{"real": fmt.Sprint(len(reals)), "total": fmt.Sprint(len(items)), "test": test.ID,
		"tier": s.t("tier_" + card.tier)}) + "\n")
	for i, it := range items {
		b.WriteString(fmt.Sprintf("%d. %s\n", i+1, it.Text))
	}
	b.WriteString("\n" + s.t("blind_next", i18n.Args{"test": test.ID}))
	return b.String(), nil
}

// blindPrompt asks for one line in the held-out line's situation.
func blindPrompt(s state, h holdLine) string {
	kind := word(s.lang, "kind_", h.Kind)
	if h.Prev != "" {
		return s.t("blind_prompt_reply", i18n.Args{"kind": kind, "prev": h.Prev, "lang": h.Lang})
	}
	return s.t("blind_prompt_free", i18n.Args{"kind": kind, "lang": h.Lang})
}

func shuffle(items []blindItem) {
	for i := len(items) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return
		}
		j := int(n.Int64())
		items[i], items[j] = items[j], items[i]
	}
}

// checkBlind scores the owner's picks: how many of the lines they picked as theirs really were, and the key.
func checkBlind(s state, c blindCheck) (string, error) {
	if !strings.HasPrefix(c.Test, "bt_") || strings.ContainsAny(c.Test, "/\\.") {
		return "", coded("invalid_params", "test is a blind test id")
	}
	var t blindTest
	if err := s.st.Load(store.Blind(c.Test), &t); err != nil {
		return "", err
	}
	if t.ID == "" {
		return "", coded("not_found", s.t("blind_unknown"))
	}
	picked := map[int]bool{}
	for _, n := range c.Picks {
		if n >= 1 && n <= len(t.Items) {
			picked[n] = true
		}
	}
	right, reals := 0, 0
	var realNums []string
	for i, it := range t.Items {
		if it.Real {
			reals++
			realNums = append(realNums, fmt.Sprint(i+1))
		}
		if picked[i+1] == it.Real {
			right++
		}
	}
	hits := 0
	for n := range picked {
		if t.Items[n-1].Real {
			hits++
		}
	}
	pct := 0
	if len(t.Items) > 0 {
		pct = right * 100 / len(t.Items)
	}
	_ = s.st.Remove(store.Blind(t.ID))
	return s.t("blind_result", i18n.Args{"picked": fmt.Sprint(len(picked)), "hits": fmt.Sprint(hits), "real": fmt.Sprint(reals),
		"numbers": strings.Join(realNums, s.t("list_sep")), "pct": fmt.Sprint(pct)}), nil
}
