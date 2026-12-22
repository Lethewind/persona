package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/clean"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// maxPageVersions is how many versions the page lists.
const maxPageVersions = 20

// renderPage draws the read-only page: the current cards, the bindings and the versions; the drafts and the
// proposals waiting in the chat are only counted. Every change is made in the chat and allowed on the phone.
func (p *Plugin) renderPage(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	s, err := p.state()
	if err != nil {
		return &wire.View{Title: i18n.T(i18n.Default, "title")}, nil
	}
	if l := i18n.Resolve(r.Locale); l != "" {
		s.lang = l
	}
	p.refreshPending(ctx, s)
	return pageView(ctx, s), nil
}

func pageView(ctx context.Context, s state) *wire.View {
	v := &wire.View{Title: s.t("title")}
	if !s.styleOK || !s.granted["style.read"] {
		v.Sections = append(v.Sections, wire.Section{Key: "no_style", Items: []wire.Component{
			{Type: "text", Key: "no_style", Text: s.t("no_style"), Style: "secondary"},
		}})
		v.Sections = append(v.Sections, draftSection(s))
		return v
	}
	set, err := styleCurrent(ctx, s.hub, 0)
	if err != nil {
		v.Sections = append(v.Sections, wire.Section{Key: "error", Items: []wire.Component{
			{Type: "text", Key: "error", Text: s.t("set_unreadable", i18n.Args{"why": clean.Clip(err.Error(), 300)}), Style: "secondary"},
		}})
		return v
	}
	v.Sections = append(v.Sections, cardsSection(s, set), bindingsSection(s, set), versionsSection(s, set), draftSection(s))
	return v
}

func cardsSection(s state, set wire.StyleSet) wire.Section {
	sec := wire.Section{Key: "cards", Title: s.t("page_cards"), Footer: s.t("page_footer")}
	if len(set.Cards) == 0 {
		sec.Items = []wire.Component{{Type: "text", Key: "cards_empty", Text: s.t("page_no_cards"), Style: "secondary"}}
		return sec
	}
	for _, c := range set.Cards {
		sec.Items = append(sec.Items,
			wire.Component{Type: "row", Key: "card:" + string(c.ID), Title: c.Name,
				Subtitle: s.t("page_card_meta", i18n.Args{"source": word(s.lang, "source_", string(c.Source)), "use": word(s.lang, "use_", string(c.DefaultUse))}),
				Value:    s.t("page_version", i18n.Args{"version": fmt.Sprint(c.Version)})},
			wire.Component{Type: "text", Key: "rules:" + string(c.ID), Text: clean.Clip(c.Rules, 2000)},
		)
		if n := len(c.Examples); n > 0 {
			sec.Items = append(sec.Items, wire.Component{Type: "text", Key: "examples:" + string(c.ID), Style: "secondary",
				Text: s.t("page_examples", i18n.Args{"n": fmt.Sprint(n)})})
		}
	}
	return sec
}

func bindingsSection(s state, set wire.StyleSet) wire.Section {
	sec := wire.Section{Key: "bindings", Title: s.t("bindings_head")}
	names := cardNames(set)
	if len(set.Bindings) == 0 {
		sec.Items = []wire.Component{{Type: "text", Key: "bindings_empty", Text: s.t("bindings_none"), Style: "secondary"}}
		return sec
	}
	for i, b := range set.Bindings {
		sec.Items = append(sec.Items, wire.Component{Type: "text", Key: fmt.Sprintf("binding:%d", i), Text: bindingWords(s.lang, b, names)})
	}
	return sec
}

func versionsSection(s state, set wire.StyleSet) wire.Section {
	sec := wire.Section{Key: "versions", Title: s.t("versions_head"), Footer: s.t("page_versions_footer")}
	vs := loadVersions(s.st)
	logged := map[int64]bool{}
	for _, v := range vs {
		logged[v.Revision] = true
	}
	if set.Revision > 0 && !logged[set.Revision] {
		// Changed outside this extension (or before it logged): still listed.
		vs = append(vs, versionEntry{Revision: set.Revision, At: set.At, How: "outside"})
	}
	if len(vs) == 0 {
		sec.Items = []wire.Component{{Type: "text", Key: "versions_empty", Text: s.t("page_no_versions"), Style: "secondary"}}
		return sec
	}
	for i := len(vs) - 1; i >= 0 && i >= len(vs)-maxPageVersions; i-- {
		v := vs[i]
		row := wire.Component{Type: "row", Key: fmt.Sprintf("version:%d", v.Revision),
			Title:    s.t("page_revision", i18n.Args{"revision": fmt.Sprint(v.Revision)}) + " · " + word(s.lang, "how_", v.How),
			Subtitle: clean.Clip(v.Summary, 200), Value: when(v.At, s.tz)}
		if v.Revision == set.Revision {
			row.Badge = &wire.Badge{Text: s.t("page_current"), Tone: "positive"}
		}
		sec.Items = append(sec.Items, row)
	}
	return sec
}

func draftSection(s state) wire.Section {
	sec := wire.Section{Key: "drafts", Title: s.t("page_drafts")}
	for _, key := range cards.Keys {
		d, _ := loadDraft(s.st, key)
		if d == nil {
			continue
		}
		sec.Items = append(sec.Items, wire.Component{Type: "row", Key: "draft:" + key, Title: d.Name,
			Subtitle: s.t("page_draft_meta", i18n.Args{"rules": fmt.Sprint(len(d.Rules)), "watching": fmt.Sprint(len(d.Watching)), "questions": fmt.Sprint(len(d.Questions))}),
			Value:    d.At.In(s.tz).Format("2006-01-02")})
	}
	if pend := waiting(loadPending(s.st)); len(pend) > 0 {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Key: "pending", Title: s.t("pending_head"), Value: fmt.Sprint(len(pend)),
			Badge: &wire.Badge{Text: s.t("page_on_phone"), Tone: "warning"}})
	}
	if n := len(pendingProposals(loadProposals(s.st))); n > 0 {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Key: "proposals", Title: s.t("page_proposals"), Value: fmt.Sprint(n)})
	}
	var rep scanReport
	if err := s.st.Load(store.Scan, &rep); err == nil && !rep.Started.IsZero() {
		sec.Items = append(sec.Items, wire.Component{Type: "text", Key: "scan", Text: clean.Clip(scanLine(s, rep), 2000), Style: "secondary"})
	}
	if len(sec.Items) == 0 {
		sec.Items = []wire.Component{{Type: "text", Key: "drafts_empty", Text: s.t("page_start"), Style: "secondary"}}
	}
	sec.Footer = strings.TrimSpace(s.t("page_drafts_footer"))
	return sec
}
