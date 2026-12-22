package main

import (
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	saleToggleAction = "sale-toggle"
	salePlanAction   = "sale-plan"
	saleBudgetField  = "sale_budget"
)

func planSale(budget uint32, currency string, targets map[uint32]WishlistTarget, histories map[uint32]PriceHistory, now time.Time, lists ...reading[wishList]) market.Plan {
	var offers []market.SaleItem
	for _, list := range lists {
		if list.Data == nil {
			continue
		}
		offers = slices.Grow(offers, len(list.Data.Items))
		for _, item := range list.Data.Items {
			offers = append(offers, market.SaleItem{Item: item, Stale: list.Stale, Original: list.Data.Store[item.AppID].originalPrice()})
		}
	}
	return market.PlanSale(budget, currency, targets, histories, now, offers)
}

func saleReason(t *text, pick market.Pick) string {
	var parts []string
	if pick.Met {
		parts = append(parts, t.wishTarget.metBadge)
	}
	if discount := pick.Item.Price.DiscountPercent; discount > 0 {
		parts = append(parts, fmt.Sprintf("-%d%%", discount))
	}
	if pick.Low != market.NoLow {
		parts = append(parts, t.lowBadge(pick.Low))
	}
	if len(parts) == 0 {
		return t.sale.order
	}
	return joinWithDot(parts...)
}

func saleBudgetControls(t *text, currency string, units uint32, action string) []wire.Component {
	field := wire.Component{Type: wire.ComponentField, Key: "sale-amount", Name: saleBudgetField, Kind: wire.FieldKindNumber, Label: fmt.Sprintf(t.sale.amount, currency), Placeholder: "100.00"}
	if units > 0 {
		field.Value = formatPriceInput(units)
	}
	return []wire.Component{field, {Type: wire.ComponentButton, Key: "sale-submit", Title: t.sale.calculate, Action: &wire.Action{ID: action, Submit: true}}}
}

func collectionSale(list collection.Collection, evaluations map[uint32]candidateEvaluation, histories map[uint32]PriceHistory, now time.Time) market.Plan {
	var offers wishList
	targets := make(map[uint32]WishlistTarget)
	for _, item := range list.Items {
		evaluation := evaluations[item.AppID]
		if evaluation.Excluded || item.State != collection.Candidate && item.State != collection.Shortlisted {
			continue
		}
		wish := wishItem{AppID: item.AppID, Name: evaluation.Name}
		if offer := evaluation.Offer; offer != nil {
			wish.Price, wish.PriceChecked, wish.IsFree = offer.Price, offer.Price != nil, offer.Free
			targets[item.AppID] = WishlistTarget{AppID: item.AppID, Currency: offer.TargetCurrency, MaxUnits: offer.TargetUnits}
		}
		offers.Items = append(offers.Items, wish)
	}
	return planSale(list.Budget.Units, list.Budget.Currency, targets, histories, now, reading[wishList]{Data: &offers})
}

func collectionBudgetSection(t *text, currency string, budget collection.Budget, plan market.Plan) wire.Section {
	section := wire.Section{Key: "col-sale-budget", Title: t.sale.title + " · " + currency, Icon: wire.NavIconMoney, IconColor: wire.ColorPurple}
	if budget.Currency != "" && budget.Currency != currency {
		budget.Units, section.Footer = 0, t.sale.changed
	}
	section.Items = saleBudgetControls(t, currency, budget.Units, collectionBudgetAction)
	if budget.Units > 0 {
		remaining := uint32(0)
		if budget.Units > plan.Total {
			remaining = budget.Units - plan.Total
		}
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentStatGrid,
			Key:  "col-sale-stats",
			Stats: []wire.Stat{
				{Label: fmt.Sprintf(t.sale.total, len(plan.Picks)), Value: formatCurrencyAmount(currency, plan.Total)},
				{Label: t.sale.left, Value: formatCurrencyAmount(currency, remaining)},
				{Label: t.sale.saved, Value: formatCurrencyUnits64(currency, plan.Saved)},
			},
		})
		if len(plan.Picks) == 0 {
			section.Items = append(section.Items, emptyWithIcon(t.sale.empty, wire.NavIconTag))
		} else {
			for _, pick := range plan.Picks[:min(6, len(plan.Picks))] {
				id := appIDText(pick.Item.AppID)
				row := wire.Component{
					Type:      wire.ComponentRow,
					Key:       "col-sale-pick-" + id,
					Title:     truncateRunes(t.gameName(pick.Item.AppID, pick.Item.Name), 80),
					Subtitle:  saleReason(t, pick),
					Value:     formatCurrencyAmount(currency, pick.Item.Price.Final),
					Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(pick.Item.AppID), Aspect: wire.ThumbnailAspectWide},
					Action:    &wire.Action{ID: collectionItemOpenPrefix + id},
				}
				if pick.Met {
					row.Badge = &wire.Badge{Text: t.wishTarget.metBadge, Tone: wire.TonePositive}
				}
				section.Items = append(section.Items, row)
			}
		}
		section.Footer = fmt.Sprintf(t.sale.excluded, plan.Free, plan.Missing, plan.Foreign)
		if plan.UnknownSavings > 0 {
			section.Footer = joinText(section.Footer, fmt.Sprintf(t.sale.unknown, plan.UnknownSavings))
		}
	}
	return section
}

func saleBudgetSection(t *text, st *pageState, currency string, targets map[uint32]WishlistTarget, histories map[uint32]PriceHistory, now time.Time, wishes, watches reading[wishList]) wire.Section {
	section := wire.Section{Key: "sale-budget", Title: t.sale.title + " · " + currency, Icon: wire.NavIconMoney, Link: &wire.SectionLink{Title: t.sale.collapse, Action: wire.Action{ID: saleToggleAction}}}
	if st.SaleCurrency != "" && st.SaleCurrency != currency {
		st.SaleBudget, st.SalePage = 0, 0
		section.Footer = t.sale.changed
	}
	st.SaleCurrency = currency
	section.Items = saleBudgetControls(t, currency, st.SaleBudget, salePlanAction)
	if st.SaleBudget == 0 {
		return section
	}
	plan := planSale(st.SaleBudget, currency, targets, histories, now, wishes, watches)
	section.Items = append(section.Items, wire.Component{Type: wire.ComponentStatGrid, Key: "sale-totals", Stats: []wire.Stat{
		{Label: fmt.Sprintf(t.sale.total, len(plan.Picks)), Value: formatCurrencyAmount(currency, plan.Total)},
		{Label: t.sale.left, Value: formatCurrencyAmount(currency, st.SaleBudget-plan.Total)},
		{Label: t.sale.saved, Value: formatCurrencyUnits64(currency, plan.Saved)},
	}})
	section.Footer = fmt.Sprintf(t.sale.excluded, plan.Free, plan.Missing, plan.Foreign)
	if plan.UnknownSavings > 0 {
		section.Footer = joinText(section.Footer, fmt.Sprintf(t.sale.unknown, plan.UnknownSavings))
	}
	if len(plan.Picks) == 0 {
		section.Items = append(section.Items, emptyWithIcon(t.sale.empty, wire.NavIconTag))
	}
	start, end := window(len(plan.Picks), &st.SalePage)
	for _, pick := range plan.Picks[start:end] {
		id := appIDText(pick.Item.AppID)
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: "sale-pick-" + id, Title: t.gameName(pick.Item.AppID, pick.Item.Name), Subtitle: saleReason(t, pick), Value: formatCurrencyAmount(currency, pick.Item.Price.Final), Action: &wire.Action{ID: openStorePagePrefix + id}})
	}
	addPager(t, &section, "sale", start, end, len(plan.Picks))
	return section
}
