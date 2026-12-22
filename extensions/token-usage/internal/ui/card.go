package ui

import (
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

// PageTitle is the navigation page's title and CardTitle the overview card's (persona-extension.json). The hub's
// settings page lists every UI contribution by its title, so the card's says 「概况」 to tell it from the page's; it
// is also the card's header on Overview.
const (
	PageTitle = "Token 用量"
	CardTitle = PageTitle + " · 概况"
)

// Card draws the overview card: today's total against the seven-day daily average, and the model that used the most.
func (a *App) Card(r *ext.UIRequest) (*wire.View, error) {
	tr := textsFor(localeOf(r))
	var view *wire.View
	err := a.st.View(func(st *store.State) error {
		now, loc := a.now(), a.loc()
		today := usage.Summarize(st, now, 1, loc, usage.Filter{})
		week := usage.Summarize(st, now, 7, loc, usage.Filter{})
		average := week.Total.Total() / 7

		text, tone := formatChangeFor(today.Total.Total(), average, tr)
		top := tr.noUsageYet
		if len(today.Models) > 0 && today.Models[0].Total() > 0 {
			top = clipRunes(modelNameFor(today.Models[0].Name, tr), 200) + " " + formatTokens(today.Models[0].Total())
		}
		view = &wire.View{
			Title: tr.cardTitle,
			Sections: []wire.Section{{Items: []wire.Component{
				{Type: wire.ComponentMetric, Label: tr.today, Value: formatTokens(today.Total.Total()),
					Detail: tr.sevenDayAvg + formatTokens(average) + " · " + text, Tone: tone},
				{Type: wire.ComponentText, Text: tr.topLabel + top},
			}}},
			State: ext.EncodeState(pageState{Tab: tabOverview}),
		}
		return nil
	})
	return view, err
}
