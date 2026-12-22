package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	actSwitchTab      = "tab"
	actToggleEvidence = "toggle_evidence"
	actApprove        = "approve:"
	actReject         = "reject:"
	actDefer          = "defer:"
	actApproveDefer   = "approve_defer:"
	actUndo           = "undo:"
	actRequeue        = "requeue:"
	actSeedSamples    = "seed_samples"
)

type pageState struct {
	Tab          string `json:"tab,omitempty"`
	ShowEvidence bool   `json:"show_evidence,omitempty"`
}

func (a *app) renderPage(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	lang := langOf(r.Locale)
	var st pageState
	_ = r.DecodeState(&st)
	if st.Tab == "" {
		st.Tab = "deck"
	}

	pending, stats, taste, err := a.store.Deck()
	if err != nil {
		return nil, err
	}

	tabs := &wire.Tabs{
		Name:   "tab",
		Value:  st.Tab,
		Action: wire.Action{ID: actSwitchTab},
		Items: []wire.Tab{
			{Value: "deck", Title: tr(lang, txTabDeck), Badge: badgeIfPositive(stats.PendingCount)},
			{Value: "deferred", Title: tr(lang, txTabDeferred), Badge: badgeIfPositive(stats.DeferredCount)},
			{Value: "history", Title: tr(lang, txTabHistory)},
			{Value: "taste", Title: tr(lang, txTabTaste)},
		},
	}

	var sections []wire.Section

	// Compact KPI summary strip at top.
	sections = append(sections, wire.Section{
		Key: "stats",
		Items: []wire.Component{{
			Type: wire.ComponentStatGrid,
			Stats: []wire.Stat{
				{Label: tr(lang, txStatPending), Value: fmt.Sprintf("%d", stats.PendingCount), Tone: wire.ToneNeutral},
				{Label: tr(lang, txStatApproved), Value: fmt.Sprintf("%d", stats.ApprovedCount), Tone: wire.TonePositive},
				{Label: tr(lang, txStatSaved), Value: formatMins(lang, stats.SavedMins), Tone: wire.ToneNeutral},
			},
		}},
	})

	switch st.Tab {
	case "deck":
		sections = append(sections, a.deckSections(lang, pending, st.ShowEvidence)...)
	case "deferred":
		sections = append(sections, a.deferredSections(lang)...)
	case "history":
		sections = append(sections, a.historySections(lang)...)
	case "taste":
		sections = append(sections, a.tasteSections(lang, taste)...)
	default:
		sections = append(sections, a.deckSections(lang, pending, st.ShowEvidence)...)
	}

	if a.executor.runner == nil && (st.Tab == "deck" && len(pending) != 0 || st.Tab == "deferred" && stats.DeferredCount != 0) {
		sections[0].Items = append(sections[0].Items, wire.Component{Type: wire.ComponentText, Text: tr(lang, txRecordOnly), Style: "caption"})
	}
	return &wire.View{
		Title:    tr(lang, txTitle),
		State:    ext.EncodeState(st),
		Tabs:     tabs,
		Sections: sections,
	}, nil
}

func (a *app) deckSections(lang Lang, pending []Proposal, showEvidence bool) []wire.Section {
	var sections []wire.Section

	// Show undo banner if the latest action is still undoable.
	if latest, ok := a.store.LatestUndoable(); ok {
		sections = append(sections, wire.Section{
			Key: "undo_banner",
			Items: []wire.Component{{
				Type:     wire.ComponentRow,
				Title:    tr(lang, txUndoBannerTitle),
				Subtitle: latest.Title,
				Icon:     "refresh",
				Badge:    &wire.Badge{Text: tr(lang, txBtnUndo), Tone: wire.ToneCaution},
				Action:   &wire.Action{ID: actUndo + latest.ID.String()},
			}},
		})
	}

	if len(pending) == 0 {
		sections = append(sections, wire.Section{
			Key: "empty_deck",
			Items: []wire.Component{{
				Type:  wire.ComponentEmpty,
				Title: tr(lang, txEmptyDeckTitle),
				Text:  tr(lang, txEmptyDeckSub),
				Icon:  "bolt",
				Button: &wire.EmptyButton{
					Title:  tr(lang, txBtnSeedSample),
					Action: wire.Action{ID: actSeedSamples},
				},
			}},
		})
		return sections
	}

	top := pending[0]
	riskTone := wire.TonePositive
	if top.RiskLevel == RiskMedium {
		riskTone = wire.ToneCaution
	}

	cardItems := []wire.Component{
		{
			Type:     wire.ComponentHeader,
			Title:    top.Title,
			Subtitle: top.Subtitle,
			Badges: []wire.Badge{
				{Text: categoryLabel(lang, top.Category), Tone: wire.ToneNeutral},
				{Text: fmt.Sprintf("%d%%", top.Confidence), Tone: wire.TonePositive},
				{Text: riskLabel(lang, top.RiskLevel), Tone: riskTone},
			},
			Facts: []wire.Fact{
				{Label: tr(lang, txEstimate), Value: formatMins(lang, top.SavedMins)},
				{Value: top.TriggerReason},
			},
		},
	}

	for i, step := range top.Actions {
		cardItems = append(cardItems, wire.Component{
			Type:  wire.ComponentRow,
			Title: step,
			Value: fmt.Sprintf("%d", i+1),
		})
	}

	if top.Evidence != "" {
		toggleLabel := tr(lang, txBtnToggleEvidence)
		if showEvidence {
			toggleLabel = tr(lang, txBtnHideEvidence)
			cardItems = append(cardItems, wire.Component{
				Type:  wire.ComponentText,
				Text:  top.Evidence,
				Style: "caption",
			})
		}
		cardItems = append(cardItems, wire.Component{
			Type:   wire.ComponentButton,
			Title:  toggleLabel,
			Action: &wire.Action{ID: actToggleEvidence},
		})
	}

	sections = append(sections,
		wire.Section{
			Key:   "top_card",
			Title: tr(lang, txSectionCurrent),
			Items: cardItems,
		},
		wire.Section{
			Key:   "quick_actions",
			Title: tr(lang, txSectionActions),
			Items: []wire.Component{
				{
					Type:        wire.ComponentField,
					Name:        "note",
					Label:       tr(lang, txSectionDeferNote),
					Kind:        wire.FieldKindText,
					Placeholder: tr(lang, txPlaceholderNote),
				},
				a.approvalButton(lang, top, actApprove, txBtnApprove),
				{
					Type:   wire.ComponentButton,
					Title:  tr(lang, txBtnDefer),
					Action: &wire.Action{ID: actDefer + top.ID.String(), Submit: true},
				},
				{
					Type:   wire.ComponentButton,
					Title:  tr(lang, txBtnReject),
					Style:  "destructive",
					Action: &wire.Action{ID: actReject + top.ID.String()},
				},
			},
		},
	)

	if len(pending) > 1 {
		nextItems := make([]wire.Component, 0, len(pending)-1)
		for _, p := range pending[1:] {
			nextItems = append(nextItems, wire.Component{
				Type:     wire.ComponentRow,
				Title:    p.Title,
				Subtitle: categoryLabel(lang, p.Category) + " · " + p.TriggerReason,
				Value:    fmt.Sprintf("%d%%", p.Confidence),
			})
		}
		sections = append(sections, wire.Section{
			Key:   "next_up",
			Title: tr(lang, txSectionNextUp),
			Items: nextItems,
		})
	}

	return sections
}

func (a *app) approvalButton(lang Lang, p Proposal, prefix string, label textKey) wire.Component {
	confirm := txConfirmMedium
	if a.executor.runner == nil {
		label, confirm = txRecord, txRecordConfirm
	}
	action := &wire.Action{ID: prefix + p.ID.String()}
	if p.RiskLevel == RiskMedium {
		action.Confirm = tr(lang, confirm)
	}
	return wire.Component{Type: wire.ComponentButton, Title: tr(lang, label), Style: "primary", Action: action}
}

func (a *app) deferredSections(lang Lang) []wire.Section {
	items := a.store.History(DecisionDefer, 30)
	if len(items) == 0 {
		return []wire.Section{{
			Key:   "deferred_empty",
			Items: []wire.Component{{Type: wire.ComponentEmpty, Title: tr(lang, txEmptyHistory)}},
		}}
	}
	var sections []wire.Section
	for _, p := range items {
		sub := p.TriggerReason
		if p.Note != "" {
			sub = p.Note
		}
		sections = append(sections, wire.Section{
			Key:   "defer_" + p.ID.String(),
			Title: p.Title,
			Items: []wire.Component{
				{
					Type:     wire.ComponentRow,
					Title:    categoryLabel(lang, p.Category),
					Subtitle: sub,
					Value:    riskLabel(lang, p.RiskLevel),
				},
				a.approvalButton(lang, p, actApproveDefer, txBtnApproveWithNote),
				{
					Type:   wire.ComponentButton,
					Title:  tr(lang, txBtnRequeue),
					Action: &wire.Action{ID: actRequeue + p.ID.String()},
				},
			},
		})
	}
	return sections
}

func (a *app) historySections(lang Lang) []wire.Section {
	items := a.store.History("", 40)
	if len(items) == 0 {
		return []wire.Section{{
			Key:   "history_empty",
			Items: []wire.Component{{Type: wire.ComponentEmpty, Title: tr(lang, txEmptyHistory)}},
		}}
	}
	rows := make([]wire.Component, 0, len(items))
	for _, p := range items {
		label, tone := string(p.Status), wire.ToneNeutral
		switch p.Status {
		case StatusDone:
			tone = wire.TonePositive
		case StatusUndoWait:
			label, tone = tr(lang, txUnconfirmed), wire.ToneCaution
			if p.UndoUntil != nil && a.now().Before(*p.UndoUntil) {
				label = tr(lang, txUndoBannerTitle)
			}
		case StatusDeferred:
			tone = wire.ToneCaution
		case StatusFailed:
			switch p.ErrorMessage {
			case noExecutor:
				label = tr(lang, txNotRun)
			case interrupted:
				label, tone = tr(lang, txUnconfirmed), wire.ToneCaution
			default:
				tone = wire.ToneDanger
			}
		}
		row := wire.Component{
			Type:     wire.ComponentRow,
			Title:    p.Title,
			Subtitle: categoryLabel(lang, p.Category) + " · " + p.UpdatedAt.Format("15:04"),
			Badge:    &wire.Badge{Text: label, Tone: tone},
		}
		if p.Status == StatusRejected || p.Status == StatusDeferred || p.Status == StatusFailed {
			row.Action = &wire.Action{ID: actRequeue + p.ID.String()}
		}
		rows = append(rows, row)
	}
	return []wire.Section{{Key: "history_list", Items: rows}}
}

func (a *app) tasteSections(lang Lang, records []TasteRecord) []wire.Section {
	now := a.now().UTC()
	rows := make([]wire.Component, 0, len(records))
	for _, rec := range records {
		row := wire.Component{
			Type:     wire.ComponentRow,
			Title:    categoryLabel(lang, rec.Category),
			Subtitle: fmt.Sprintf("✓ %d · ✕ %d · ⏸ %d", rec.Approved, rec.Rejected, rec.Deferred),
			Value:    fmt.Sprintf("×%.2f", rec.Weight),
		}
		if rec.InCooldown(now) {
			row.Badge = &wire.Badge{Text: tr(lang, txCooldownBadge), Tone: wire.ToneCaution}
		}
		rows = append(rows, row)
	}
	return []wire.Section{{Key: "taste_list", Items: rows}}
}

func (a *app) renderOverviewCard(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	lang := langOf(r.Locale)
	pending, stats, _, err := a.store.Deck()
	if err != nil {
		return nil, err
	}
	items := []wire.Component{{
		Type:  wire.ComponentMetric,
		Label: tr(lang, txStatPending),
		Value: fmt.Sprintf("%d", stats.PendingCount),
		Detail: fmt.Sprintf("%s: %s",
			tr(lang, txStatSaved), formatMins(lang, stats.SavedMins)),
	}}
	if len(pending) > 0 {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Title:    pending[0].Title,
			Subtitle: categoryLabel(lang, pending[0].Category) + " · " + pending[0].TriggerReason,
			Value:    fmt.Sprintf("%d%%", pending[0].Confidence),
		})
	}
	return &wire.View{
		Title:    tr(lang, txOverviewTitle),
		Sections: []wire.Section{{Key: "overview", Items: items}},
	}, nil
}

func (a *app) actPage(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	lang := langOf(r.Locale)
	var st pageState
	_ = r.DecodeState(&st)
	if st.Tab == "" {
		st.Tab = "deck"
	}

	var toast string
	approved := txToastApproved
	if a.executor.runner == nil {
		approved = txRecorded
	}
	switch {
	case r.Action == actSwitchTab:
		if next := r.Values["tab"]; next != "" {
			st.Tab = next
			st.ShowEvidence = false
		}
	case r.Action == actToggleEvidence:
		st.ShowEvidence = !st.ShowEvidence
	case r.Action == actSeedSamples:
		a.proposer.SeedSampleBatch(ctx)
		toast = tr(lang, txToastSeeded)
	case strings.HasPrefix(r.Action, actApprove):
		id, err := ParseProposalID(strings.TrimPrefix(r.Action, actApprove))
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		did := DecisionID(fmt.Sprintf("ui_%s_%d", id, a.now().UnixNano()))
		if _, err := a.executor.Decide(id, DecisionApprove, did, ""); err != nil {
			return nil, &ext.Error{Code: mapErrorCode(err), Message: err.Error()}
		}
		st.ShowEvidence = false
		toast = tr(lang, approved)
	case strings.HasPrefix(r.Action, actApproveDefer):
		id, err := ParseProposalID(strings.TrimPrefix(r.Action, actApproveDefer))
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		p, err := a.store.Get(id)
		if err != nil {
			return nil, &ext.Error{Code: mapErrorCode(err), Message: err.Error()}
		}
		did := DecisionID(fmt.Sprintf("ui_defer_%s_%d", id, a.now().UnixNano()))
		if _, err := a.executor.Decide(id, DecisionApprove, did, p.Note); err != nil {
			return nil, &ext.Error{Code: mapErrorCode(err), Message: err.Error()}
		}
		st.Tab = "deck"
		toast = tr(lang, approved)
	case strings.HasPrefix(r.Action, actReject):
		id, err := ParseProposalID(strings.TrimPrefix(r.Action, actReject))
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		did := DecisionID(fmt.Sprintf("ui_%s_%d", id, a.now().UnixNano()))
		if _, err := a.executor.Decide(id, DecisionReject, did, ""); err != nil {
			return nil, &ext.Error{Code: mapErrorCode(err), Message: err.Error()}
		}
		st.ShowEvidence = false
		toast = tr(lang, txToastRejected)
	case strings.HasPrefix(r.Action, actDefer):
		id, err := ParseProposalID(strings.TrimPrefix(r.Action, actDefer))
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		did := DecisionID(fmt.Sprintf("ui_%s_%d", id, a.now().UnixNano()))
		if _, err := a.executor.Decide(id, DecisionDefer, did, r.Values["note"]); err != nil {
			return nil, &ext.Error{Code: mapErrorCode(err), Message: err.Error()}
		}
		st.ShowEvidence = false
		toast = tr(lang, txToastDeferred)
	case strings.HasPrefix(r.Action, actUndo):
		id, err := ParseProposalID(strings.TrimPrefix(r.Action, actUndo))
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		if _, err := a.executor.Undo(id); err != nil {
			return nil, &ext.Error{Code: mapErrorCode(err), Message: err.Error()}
		}
		st.Tab = "deck"
		toast = tr(lang, txToastUndone)
	case strings.HasPrefix(r.Action, actRequeue):
		id, err := ParseProposalID(strings.TrimPrefix(r.Action, actRequeue))
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		if _, err := a.executor.Requeue(id); err != nil {
			return nil, &ext.Error{Code: mapErrorCode(err), Message: err.Error()}
		}
		st.Tab = "deck"
		toast = tr(lang, txToastRequeued)
	default:
		return nil, &ext.Error{Code: "invalid", Message: "unknown action: " + r.Action}
	}

	nextReq := *r
	nextReq.State = ext.EncodeState(st)
	v, err := a.renderPage(ctx, &nextReq)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v, Toast: toast}, nil
}

func badgeIfPositive(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("%d", n)
}
