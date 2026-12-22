package main

import (
	"context"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The page (ui contribution "feishu-sidebar", a nav_page): the Feishu applink for the hub's public address and the
// default path, with what to do before there is one. It carries no state: the link is computed from the settings.

func (a *app) render(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	return a.pageFor(localeOf(r)), nil
}

// action redraws the page (nothing on it needs an action of its own; the link opens inside the app).
func (a *app) action(_ context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	return &wire.ActionResult{View: a.pageFor(localeOf(r))}, nil
}

func text(s, style string) wire.Component {
	return wire.Component{Type: wire.ComponentText, Text: s, Style: style}
}

// page draws the link, or what to do before there is one (default locale).
func (a *app) page() *wire.View {
	return a.pageFor("")
}

func (a *app) pageFor(locale string) *wire.View {
	tr := textsFor(locale)
	hubURL, defPath := a.snapshot()
	if hubURL == "" {
		return &wire.View{Title: tr.pageTitle, Sections: []wire.Section{{Items: []wire.Component{
			text(tr.pageNoHubBody, wire.TextStyleBody),
			text(tr.pageNoHubHint, wire.TextStyleSecondary),
		}}}}
	}

	link, target, err := buildLinkFor(hubURL, defPath)
	if err != nil {
		return &wire.View{Title: tr.pageTitle, Sections: []wire.Section{{Items: []wire.Component{
			text(clip(tr.formatLinkError(err), 1900), wire.TextStyleSecondary),
			text(tr.pageBadConfigHint, wire.TextStyleSecondary),
		}}}}
	}

	linkRunes := utf8.RuneCountInString(link)
	var openItems []wire.Component
	if linkRunes <= wire.StringMost {
		openItems = append(openItems,
			wire.Component{Type: wire.ComponentLink, Title: tr.openLinkTitle, URL: link},
			text(tr.copyHint, wire.TextStyleCaption),
			text(clip(link, 1900), wire.TextStyleBody),
		)
		if linkRunes > 1900 {
			openItems = append(openItems, text(tr.truncatedHint, wire.TextStyleCaption))
		}
	} else {
		openItems = append(openItems,
			text(tr.tooLongHint, wire.TextStyleSecondary),
			text(clip(link, 1900), wire.TextStyleBody),
		)
	}
	open := wire.Section{Title: tr.openSectionTitle, Items: openItems}

	notes := wire.Section{Title: tr.notesSectionTitle, Items: []wire.Component{
		text(tr.opensTargetPrefix+clip(target, 1900), wire.TextStyleCaption),
		text(tr.noteDesktop, wire.TextStyleSecondary),
		text(tr.noteLogin, wire.TextStyleSecondary),
		text(tr.notePrivacy, wire.TextStyleSecondary),
	}}

	return &wire.View{Title: tr.pageTitle, Sections: []wire.Section{open, notes}}
}
