package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	wishlistTargetPriceField       = "target_price"
	wishlistTargetSaveAction       = "wishlist-target-save"
	wishlistTargetClearAction      = "wishlist-target-clear"
	wishlistTargetEditToggleAction = "wishlist-target-edit-toggle"
)

type wishRowSignals struct {
	giveaway bool
	low      market.Low
}

func (d *steamData) wishlistNow() time.Time {
	if d != nil && d.wishes != nil && d.wishes.Now != nil {
		return d.wishes.Now().UTC()
	}
	return time.Now().UTC()
}

func (d *steamData) wishlistPriceHistories(steamID, country string, items []wishItem) map[uint32]PriceHistory {
	if d == nil || d.stores.prices == nil || !validSteamID(steamID) || len(items) == 0 {
		return nil
	}
	if !validCountryCode(country) {
		country = defaultCountry
	}
	ids := make([]uint32, 0, len(items))
	for _, item := range items {
		if item.AppID != 0 {
			ids = append(ids, item.AppID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	histories, err := d.stores.prices.Histories(steamID, country, ids...)
	if err != nil {
		return nil
	}
	return histories
}

func wishlistItemSignals(item wishItem, store map[uint32]storeBrowseItem, histories map[uint32]PriceHistory, now time.Time) wishRowSignals {
	giveaway, _ := store[item.AppID].promotion(item.Price, now)
	history := histories[item.AppID]
	low := history.LatestLow(item.Price, now)
	if low == market.TiedLow && !history.ObservedLowestImproved && item.Price.DiscountPercent == 0 {
		low = market.NoLow
	}
	return wishRowSignals{giveaway: giveaway, low: low}
}

func (t *text) lowBadge(low market.Low) string {
	switch low {
	case market.NewLow:
		return t.wishRadar.localLowBadge
	case market.TiedLow:
		return t.wishRadar.tiedLowBadge
	}
	return ""
}

func wishlistRow(t *text, item wishItem, target WishlistTarget, hasTarget bool) wire.Component {
	return wishlistRowWithSignals(t, item, target, hasTarget, wishRowSignals{})
}

func (t *text) targetHint(target WishlistTarget, price *storePrice) string {
	hint := fmt.Sprintf(t.wishTarget.rowHint, formatCurrencyAmount(target.Currency, target.MaxUnits))
	if price != nil && target.Currency != price.Currency {
		hint = joinWithDot(hint, fmt.Sprintf(t.wishHistory.currencyMismatch, target.Currency, price.Currency))
	}
	return hint
}

func (d *steamData) targetForm(t *text, target WishlistTarget, currency string, onWishlist, unavailable bool) (prefill, status string) {
	if target.Currency != currency {
		return "", joinWithDot(t.targetHint(target, nil), fmt.Sprintf(t.wishHistory.currencyMismatch, target.Currency, currency))
	}
	prefill = formatPriceInput(target.MaxUnits)
	switch {
	case d.setup != "":
		status = t.wishTarget.savedDevice
	case unavailable:
		status = t.wishTarget.unverified
	case !onWishlist:
		status = t.wishTarget.savedOnly
	case !d.config.AllowsInboxEvents():
		status = t.wishTarget.paused
	default:
		status = t.wishTarget.monitoring
	}
	return prefill, status
}

func wishlistRowWithSignals(t *text, item wishItem, target WishlistTarget, hasTarget bool, sig wishRowSignals) wire.Component {
	id := appIDText(item.AppID)
	row := wire.Component{
		Type:      wire.ComponentRow,
		Key:       "wish-" + id,
		Title:     t.gameName(item.AppID, item.Name),
		Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(item.AppID), Aspect: wire.ThumbnailAspectWide},
		Action:    &wire.Action{ID: "wish-game-" + id},
		Actions: []wire.RowAction{{
			Title: t.storeUI.openStorePageBtn, Icon: wire.NavIconTag,
			Action: wire.Action{ID: openStorePagePrefix + id},
		}},
	}
	switch {
	case sig.giveaway:
		row.Value = t.inboxGiveaway
		row.Badge = &wire.Badge{Text: t.wishRadar.giveawayBadge, Tone: wire.TonePositive}
	case item.Price != nil:
		row.Value = item.Price.FinalFormatted
		if row.Value == "" {
			row.Value = formatCurrencyAmount(item.Price.Currency, item.Price.Final)
		}
		if sig.low == market.NewLow {
			row.Badge = &wire.Badge{Text: t.lowBadge(sig.low), Tone: wire.TonePositive}
			if item.Price.DiscountPercent > 0 {
				row.Subtitle = fmt.Sprintf(t.discount, item.Price.DiscountPercent)
			}
		} else if discount := item.Price.DiscountPercent; discount > 0 {
			row.Badge = &wire.Badge{Text: fmt.Sprintf("-%d%%", discount), Tone: wire.TonePositive}
			row.Subtitle = t.lowBadge(sig.low)
		} else if sig.low == market.TiedLow {
			row.Badge = &wire.Badge{Text: t.lowBadge(sig.low), Tone: wire.TonePositive}
		}
	case item.IsFree:
		row.Value = t.freeToPlay
		row.Badge = &wire.Badge{Text: t.freeBadge, Tone: wire.TonePositive}
	case item.PriceChecked:
		row.Subtitle = t.noPrice
		row.Badge = &wire.Badge{Text: t.unpricedBadge}
	default:
		row.Subtitle = t.priceUnchecked
		row.Badge = &wire.Badge{Text: t.pricePendingBadge, Tone: wire.ToneCaution}
	}

	if hasTarget {
		targetHint := t.targetHint(target, item.Price)
		if target.MetBy(item.Price) {
			row.Badge = &wire.Badge{Text: t.wishTarget.metBadge, Tone: wire.TonePositive}
			parts := []string{targetHint}
			if item.Price.DiscountPercent > 0 {
				parts = append(parts, fmt.Sprintf(t.discount, item.Price.DiscountPercent))
			}
			parts = append(parts, t.lowBadge(sig.low))
			row.Subtitle = joinWithDot(parts...)
		} else {
			row.Subtitle = joinWithDot(row.Subtitle, targetHint)
		}
	}
	return row
}

func joinWithDot(parts ...string) string {
	out := ""
	for _, part := range parts {
		if part == "" {
			continue
		}
		if out == "" {
			out = part
		} else {
			out += " · " + part
		}
	}
	return out
}

func filterWishlistItems(items []wishItem, targets map[uint32]WishlistTarget, filter string) []wishItem {
	switch filter {
	case "", wishFilterAll:
		return items
	case wishFilterDiscount:
		out := make([]wishItem, 0, len(items))
		for _, item := range items {
			if item.Price != nil && item.Price.DiscountPercent > 0 {
				out = append(out, item)
			}
		}
		return out
	case wishFilterTargetMet:
		out := make([]wishItem, 0, len(items))
		for _, item := range items {
			if target, ok := targets[item.AppID]; ok && target.MetBy(item.Price) {
				out = append(out, item)
			}
		}
		return out
	case wishFilterHasTarget:
		out := make([]wishItem, 0, len(items))
		for _, item := range items {
			if _, ok := targets[item.AppID]; ok {
				out = append(out, item)
			}
		}
		return out
	default:
		return items
	}
}

func wishlistFilterEmptyMessage(t *text, filter string) string {
	switch filter {
	case wishFilterDiscount:
		return t.wishRadar.emptyDiscounted
	case wishFilterTargetMet:
		return t.wishRadar.emptyTargetMet
	case wishFilterHasTarget:
		return t.wishRadar.emptyHasTarget
	default:
		return t.noWishes
	}
}

func wishlistFilterControl(t *text, active string) wire.Component {
	if !validWishFilter(active) {
		active = wishFilterAll
	}
	return wire.Component{
		Type:   wire.ComponentSegmented,
		Key:    "wishlist-filter",
		Name:   wishFilterField,
		Value:  active,
		Action: &wire.Action{ID: wishFilterAction},
		Choices: []wire.Choice{
			{Value: wishFilterAll, Title: t.wishRadar.filterAll},
			{Value: wishFilterDiscount, Title: t.wishRadar.filterDiscounted},
			{Value: wishFilterTargetMet, Title: t.wishRadar.filterTargetMet},
			{Value: wishFilterHasTarget, Title: t.wishRadar.filterHasTarget},
		},
	}
}

func wishlistDealRadarSection(t *text, r reading[wishList], targets map[uint32]WishlistTarget, histories map[uint32]PriceHistory, now time.Time) (*wire.Section, []uint32) {
	if r.Data == nil || len(r.Data.Items) == 0 {
		return nil, nil
	}
	type radarCandidate struct {
		item      wishItem
		target    WishlistTarget
		hasTarget bool
		targetMet bool
		sig       wishRowSignals
		discount  int
		index     int
	}
	var targetMetCount, localLowCount, freeCount int
	deals := make([]radarCandidate, 0)
	for i, item := range r.Data.Items {
		target, hasTarget := targets[item.AppID]
		met := hasTarget && target.MetBy(item.Price)
		sig := wishlistItemSignals(item, r.Data.Store, histories, now)
		discount := 0
		if item.Price != nil {
			discount = item.Price.DiscountPercent
		}
		isFree := sig.giveaway || item.IsFree
		if met {
			targetMetCount++
		}
		if sig.low == market.NewLow {
			localLowCount++
		}
		if isFree {
			freeCount++
		}
		if !met && sig.low != market.NewLow && !isFree && discount <= 0 {
			continue
		}
		deals = append(deals, radarCandidate{
			item:      item,
			target:    target,
			hasTarget: hasTarget,
			targetMet: met,
			sig:       sig,
			discount:  discount,
			index:     i,
		})
	}

	radarTier := func(c radarCandidate) int {
		switch {
		case c.targetMet:
			return 0
		case c.sig.low == market.NewLow || c.sig.giveaway:
			return 1
		case c.item.IsFree:
			return 2
		default:
			return 3
		}
	}
	slices.SortFunc(deals, func(a, b radarCandidate) int {
		if byTier := cmp.Compare(radarTier(a), radarTier(b)); byTier != 0 {
			return byTier
		}
		if a.sig.giveaway != b.sig.giveaway {
			if a.sig.giveaway {
				return -1
			}
			return 1
		}
		if (a.sig.low == market.NewLow) != (b.sig.low == market.NewLow) {
			if a.sig.low == market.NewLow {
				return -1
			}
			return 1
		}
		if byDisc := cmp.Compare(b.discount, a.discount); byDisc != 0 {
			return byDisc
		}
		return cmp.Compare(a.index, b.index)
	})
	if len(deals) > dealsSpotlightLimit {
		deals = deals[:dealsSpotlightLimit]
	}

	total := max(r.Data.Total, len(r.Data.Items))
	discountStat := wire.Stat{Label: t.wishRadar.statDiscounted, Value: discountValue(t, r)}
	if r.Data.Discounted > 0 {
		discountStat.Tone = wire.TonePositive
	}
	targetStat := wire.Stat{Label: t.wishRadar.statTargetMet, Value: strconv.Itoa(targetMetCount)}
	if targetMetCount > 0 {
		targetStat.Tone = wire.TonePositive
	}
	lowStat := wire.Stat{Label: t.wishRadar.statLocalLow, Value: strconv.Itoa(localLowCount)}
	if localLowCount > 0 {
		lowStat.Tone = wire.TonePositive
	}
	stats := []wire.Stat{
		{Label: t.wishRadar.statTotal, Value: strconv.Itoa(total)},
		discountStat,
		targetStat,
		lowStat,
	}
	if freeCount > 0 {
		stats = append(stats, wire.Stat{
			Label: t.wishRadar.statFree,
			Value: strconv.Itoa(freeCount),
			Tone:  wire.TonePositive,
		})
	}

	items := make([]wire.Component, 0, len(deals)+2)
	items = append(items, wire.Component{
		Type:  wire.ComponentStatGrid,
		Key:   "wishlist-deal-radar-stats",
		Stats: stats,
	})
	ids := make([]uint32, 0, len(deals))
	if len(deals) == 0 {
		items = append(items, wire.Component{
			Type:  wire.ComponentText,
			Key:   "wishlist-deal-radar-empty",
			Text:  t.wishRadar.noDealsHint,
			Style: "secondary",
		})
	} else {
		for _, deal := range deals {
			row := wishlistRowWithSignals(t, deal.item, deal.target, deal.hasTarget, deal.sig)
			row.Key = "radar-wish-" + appIDText(deal.item.AppID)
			items = append(items, row)
			ids = append(ids, deal.item.AppID)
		}
	}

	return &wire.Section{
		Title:     t.wishRadar.sectionTitle,
		Icon:      wire.NavIconTag,
		IconColor: "green",
		Items:     items,
	}, ids
}

func wishlistTabListSection(t *text, r reading[wishList], st *pageState, targets map[uint32]WishlistTarget, histories map[uint32]PriceHistory, now time.Time) (wire.Section, []uint32) {
	section := wire.Section{Title: t.wishlist, Icon: wire.NavIconStar, Footer: t.message(r.Issue, r.Stale)}
	if r.Data == nil {
		section.Items, section.Footer = []wire.Component{emptyWithIcon(section.Footer, wire.NavIconInfo)}, ""
		return section, nil
	}
	filter := st.WishFilter
	if !validWishFilter(filter) {
		filter = wishFilterAll
	}
	if len(r.Data.Items) > 0 || filter != wishFilterAll {
		section.Items = append(section.Items, wishlistFilterControl(t, filter))
	}
	items := filterWishlistItems(r.Data.Items, targets, filter)
	if len(items) == 0 {
		section.Items = append(section.Items, emptyWithIcon(wishlistFilterEmptyMessage(t, filter), wire.NavIconStar))
	}
	start, end := window(len(items), &st.WishPage)
	visibleIDs := make([]uint32, 0, end-start)
	for _, item := range items[start:end] {
		target, hasTarget := targets[item.AppID]
		sig := wishlistItemSignals(item, r.Data.Store, histories, now)
		section.Items = append(section.Items, wishlistRowWithSignals(t, item, target, hasTarget, sig))
		visibleIDs = append(visibleIDs, item.AppID)
	}
	addPager(t, &section, wishSection, start, end, len(items))
	if r.Data.Total > len(r.Data.Items) {
		section.Footer = joinText(section.Footer, fmt.Sprintf(t.capped, len(r.Data.Items), r.Data.Total))
	}
	return section, visibleIDs
}

func matchingPriceSamples(hist PriceHistory, hasHist bool, currency string) []PriceSample {
	if !hasHist || len(hist.Samples) == 0 || !market.ValidCurrency(currency) {
		return nil
	}
	samples := make([]PriceSample, 0, len(hist.Samples))
	for _, sample := range hist.Samples {
		if sample.Currency == currency && !sample.At.IsZero() {
			samples = append(samples, sample)
		}
	}
	if len(samples) == 0 {
		return nil
	}
	slices.SortFunc(samples, func(a, b PriceSample) int {
		return cmp.Compare(a.At.UnixNano(), b.At.UnixNano())
	})
	if len(samples) > wire.PointsMost {
		samples = samples[len(samples)-wire.PointsMost:]
	}
	return samples
}

func wishlistPriceHistorySection(
	t *text,
	item wishItem,
	offer OfferEvaluation,
	priceStat, lowStat wire.Stat,
	samples []PriceSample,
) wire.Section {
	currency := offer.Currency
	hasTarget := offer.Target != nil
	section := wire.Section{
		Key:    "wish-price-history",
		Title:  t.wishHistory.sectionTitle,
		Icon:   wire.NavIconChart,
		Footer: t.wishHistory.scope,
	}

	if len(samples) >= 2 {
		observedPoints := make([]wire.ChartPoint, 0, len(samples))
		for _, sample := range samples {
			observedPoints = append(observedPoints, wire.ChartPoint{
				Label:   sample.At.UTC().Format(time.DateOnly),
				Value:   float64(sample.Final) / 100.0,
				Display: formatCurrencyAmount(sample.Currency, sample.Final),
			})
		}
		series := []wire.ChartSeries{{
			Name:   t.wishHistory.observedSeries,
			Points: observedPoints,
		}}
		if hasTarget && !offer.CurrencyMismatch {
			targetVal := float64(offer.Target.MaxUnits) / 100.0
			targetDisp := formatCurrencyAmount(offer.Target.Currency, offer.Target.MaxUnits)
			targetPoints := make([]wire.ChartPoint, len(observedPoints))
			for i, pt := range observedPoints {
				targetPoints[i] = wire.ChartPoint{
					Label:   pt.Label,
					Value:   targetVal,
					Display: targetDisp,
				}
			}
			tone := wire.ToneCaution
			if offer.TargetMet {
				tone = wire.TonePositive
			}
			series = append(series, wire.ChartSeries{
				Name:   t.wishHistory.targetSeries,
				Tone:   tone,
				Points: targetPoints,
			})
		}
		detail := fmt.Sprintf(
			t.wishHistory.chartDetail,
			samples[0].At.UTC().Format(time.DateOnly),
			samples[len(samples)-1].At.UTC().Format(time.DateOnly),
			currency,
		)
		section.Items = append(section.Items, wire.Component{
			Type:   wire.ComponentChart,
			Key:    "wish-price-chart-" + appIDText(item.AppID),
			Kind:   wire.ChartKindLine,
			Unit:   currency,
			Detail: detail,
			Series: series,
		})
	} else {
		section.Items = append(section.Items, wire.Component{
			Type:   wire.ComponentEmpty,
			Key:    "wish-price-chart-empty-" + appIDText(item.AppID),
			Title:  t.wishHistory.collectingTitle,
			Detail: t.wishHistory.collectingDetail,
			Icon:   wire.NavIconChart,
		})
	}

	targetStat := wire.Stat{Label: t.wishHistory.targetPrice}
	if !hasTarget {
		targetStat.Value = t.wishHistory.notSet
		targetStat.Detail = t.wishHistory.setTargetHint
	} else {
		targetStat.Value = formatCurrencyAmount(offer.Target.Currency, offer.Target.MaxUnits)
		if offer.CurrencyMismatch {
			targetStat.Tone = wire.ToneCaution
			targetStat.Detail = fmt.Sprintf(t.wishHistory.currencyMismatch, offer.Target.Currency, currency)
		} else if offer.Price != nil {
			if offer.TargetMet {
				targetStat.Tone = wire.TonePositive
				if offer.Price.Final < offer.Target.MaxUnits {
					targetStat.Detail = fmt.Sprintf(t.wishHistory.targetMetBelow, formatCurrencyAmount(offer.Target.Currency, offer.Target.MaxUnits-offer.Price.Final))
				} else {
					targetStat.Detail = t.wishTarget.metBadge
				}
			} else {
				targetStat.Detail = fmt.Sprintf(t.wishHistory.targetGap, formatCurrencyAmount(offer.Target.Currency, offer.Price.Final-offer.Target.MaxUnits))
			}
		}
	}

	obsCount := len(samples)
	obsStat := wire.Stat{
		Label: t.wishHistory.observations,
		Value: strconv.Itoa(obsCount),
	}
	switch obsCount {
	case 0:
		obsStat.Detail = t.wishHistory.obsNone
	case 1:
		obsStat.Detail = fmt.Sprintf(t.wishHistory.obsSingle, samples[0].At.UTC().Format(time.DateOnly))
	default:
		obsStat.Detail = fmt.Sprintf(
			t.wishHistory.obsRange,
			samples[0].At.UTC().Format(time.DateOnly),
			samples[obsCount-1].At.UTC().Format(time.DateOnly),
		)
	}

	section.Items = append(section.Items, wire.Component{
		Type:  wire.ComponentStatGrid,
		Key:   "wish-price-history-stats-" + appIDText(item.AppID),
		Stats: []wire.Stat{priceStat, lowStat, targetStat, obsStat},
	})
	return section
}

func (d *steamData) offerTargetSection(
	t *text,
	sectionKey string,
	offer OfferEvaluation,
	hasTarget, isLocal, canClear, onWishlist, wishlistUnavailable bool,
	targetErr error,
	editing bool,
	defaultDesc, confirmClear string,
) wire.Section {
	section := wire.Section{Key: sectionKey, Title: t.wishTarget.sectionTitle, Icon: wire.NavIconBell}
	if targetErr != nil {
		section.Items = []wire.Component{emptyWithIcon(t.message(problemWishlistTargetStore, false), wire.NavIconWarning)}
		return section
	}

	prefill := ""
	desc := defaultDesc
	var statusBadge *wire.Badge
	rowIconColor := "blue"
	if hasTarget && offer.Target != nil {
		prefill, desc = d.targetForm(t, *offer.Target, offer.Currency, onWishlist, wishlistUnavailable)
		if !isLocal {
			desc = joinText(desc, t.wishTarget.legacyHint)
		}
		switch {
		case offer.CurrencyMismatch:
			statusBadge = &wire.Badge{Text: t.wishTarget.reconfirmBadge, Tone: wire.ToneCaution}
			rowIconColor = "amber"
		case offer.TargetMet:
			statusBadge = &wire.Badge{Text: t.wishTarget.metBadge, Tone: wire.TonePositive}
			rowIconColor = "green"
		case offer.Monitored && !wishlistUnavailable:
			statusBadge = &wire.Badge{Text: t.wishTarget.monitoringBadge, Tone: wire.TonePositive}
			rowIconColor = "green"
		case d.setup != "" || !onWishlist:
			statusBadge = &wire.Badge{Text: t.wishTarget.savedBadge, Color: "blue"}
			rowIconColor = "blue"
		default:
			statusBadge = &wire.Badge{Text: t.wishTarget.pausedBadge, Tone: wire.ToneCaution}
			rowIconColor = "amber"
		}
	}

	if !editing {
		rowTitle := t.wishHistory.notSet
		btnTitle := t.wishTarget.setBtn
		if hasTarget && offer.Target != nil {
			rowTitle = fmt.Sprintf(t.wishTarget.rowHint, formatCurrencyAmount(offer.Target.Currency, offer.Target.MaxUnits))
			if offer.CurrencyMismatch {
				btnTitle = fmt.Sprintf(t.wishTarget.reconfirmBtn, offer.Currency)
			} else {
				btnTitle = t.wishTarget.editBtn
			}
		}
		section.Items = []wire.Component{
			{
				Type:      wire.ComponentRow,
				Key:       sectionKey + "-summary",
				Title:     rowTitle,
				Subtitle:  desc,
				Icon:      wire.NavIconBell,
				IconColor: rowIconColor,
				Badge:     statusBadge,
			},
			{
				Type:   wire.ComponentButton,
				Key:    sectionKey + "-edit-open",
				Title:  btnTitle,
				Action: &wire.Action{ID: wishlistTargetEditToggleAction},
			},
		}
		return section
	}

	section.Items = append(section.Items,
		wire.Component{Type: wire.ComponentText, Key: sectionKey + "-desc", Text: desc, Style: "secondary"},
		wire.Component{
			Type:        wire.ComponentField,
			Key:         sectionKey + "-input",
			Kind:        wire.FieldKindNumber,
			Name:        wishlistTargetPriceField,
			Label:       fmt.Sprintf(t.wishTarget.priceLabel, offer.Currency),
			Value:       prefill,
			Placeholder: t.wishTarget.placeholder,
			Detail:      fmt.Sprintf(t.wishTarget.inputDetail, offer.Currency),
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    sectionKey + "-save",
			Title:  t.wishTarget.save,
			Action: &wire.Action{ID: wishlistTargetSaveAction, Submit: true},
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    sectionKey + "-edit-cancel",
			Title:  t.wishTarget.cancelEdit,
			Action: &wire.Action{ID: wishlistTargetEditToggleAction},
		},
	)
	if canClear {
		section.Items = append(section.Items, wire.Component{
			Type:   wire.ComponentButton,
			Key:    sectionKey + "-clear",
			Title:  t.wishTarget.clear,
			Role:   "destructive",
			Action: &wire.Action{ID: wishlistTargetClearAction, Confirm: confirmClear},
		})
	}
	return section
}

func (a *app) wishlistDetail(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	reqMeta := uiReqMetaFrom(ctx)
	view := &wire.View{Title: t.wishTarget.detailTitle, State: ext.EncodeState(st)}
	overview := wire.Section{Title: t.wishTarget.marketOverview, Icon: wire.NavIconStar, Link: detailRefreshLink(t, nil), Items: []wire.Component{button(t.back, "back")}}

	p := d.account(ctx, profileTTL, refresh)
	wishes, country := d.wishlistWithCountry(ctx, p, t.storeLanguage, refresh)
	if !validCountryCode(country) {
		country = defaultCountry
	}
	if wishes.Data == nil {
		overview.Items = append(overview.Items, emptyWithIcon(t.message(wishes.Issue, wishes.Stale), wire.NavIconInfo))
		view.Sections = []wire.Section{overview}
		return view
	}
	idx := slices.IndexFunc(wishes.Data.Items, func(item wishItem) bool { return item.AppID == st.AppID })
	if idx < 0 {
		overview.Items = append(overview.Items, emptyWithIcon(t.missingGame, wire.NavIconInfo))
		view.Sections = []wire.Section{overview}
		return view
	}

	item := wishes.Data.Items[idx]
	meta := wishes.Data.Store[item.AppID]
	steamID, _ := d.wishlistID(p)
	now := d.wishlistNow()

	target, hasTarget, isLocal, targetErr := d.effectiveWishlistTarget(steamID, country, &item)
	hist, hasHist := d.wishlistPriceHistories(steamID, country, []wishItem{item})[item.AppID]

	var savedTopic *GameTopic
	if d.stores.topics != nil {
		savedTopic, _ = d.stores.topics.Get(item.AppID, "")
	}
	summary := summarizeGame(item.AppID, item.Name, nil, wishes.Data, nil, savedTopic)
	var targetPtr *WishlistTarget
	if hasTarget {
		targetPtr = &target
	}
	offer := summary.evaluateOffer(item.Price, targetPtr, hist, now, country, d.config.AllowsInboxEvents())
	currency := offer.Currency
	st.TargetAccount, st.TargetCurrency = steamID, currency

	id := appIDText(item.AppID)
	title := t.gameName(item.AppID, summary.Name)
	samples := matchingPriceSamples(hist, hasHist, currency)

	// Build current price stat aligned with Steam Store terminology.
	priceStat := wire.Stat{Label: t.wishTarget.currentPrice}
	subtitle := ""
	switch {
	case offer.Price != nil:
		priceStat.Value = offer.Price.FinalFormatted
		if priceStat.Value == "" {
			priceStat.Value = formatCurrencyAmount(offer.Price.Currency, offer.Price.Final)
		}
		if offer.Price.DiscountPercent > 0 {
			priceStat.Tone = wire.TonePositive
			if orig, ok := market.OriginalUnits(meta.originalPrice(), offer.Price.Final); ok {
				priceStat.Detail = fmt.Sprintf(t.wishTarget.wasPriceDiscount, formatCurrencyAmount(offer.Price.Currency, orig), offer.Price.DiscountPercent)
				subtitle = priceStat.Detail
			} else {
				priceStat.Detail = fmt.Sprintf(t.discount, offer.Price.DiscountPercent)
				subtitle = priceStat.Detail
			}
		} else if offer.TargetMet {
			priceStat.Tone = wire.TonePositive
		}
	case item.IsFree:
		priceStat.Value = t.freeToPlay
		priceStat.Tone = wire.TonePositive
	default:
		if state, _ := meta.releaseState(now); state == "upcoming" {
			priceStat.Value = t.wishTarget.comingSoon
			priceStat.Detail = t.wishTarget.unreleasedHint
			subtitle = t.wishTarget.unreleasedHint
		} else if item.PriceChecked {
			priceStat.Value = t.wishTarget.unpriced
			priceStat.Detail = t.noPrice
			subtitle = t.noPrice
		} else {
			priceStat.Value = "—"
			priceStat.Detail = t.priceUnchecked
			subtitle = t.priceUnchecked
		}
	}

	// Consume OfferEvaluation recorded-low and new/tied-low signals directly.
	lowStat := wire.Stat{Label: t.wishTarget.observedLow, Value: t.wishTarget.noHistory}
	if offer.RecordedLow != nil {
		lowStat.Value = formatCurrencyAmount(offer.RecordedLow.Currency, offer.RecordedLow.Final)
		lowStat.Detail = fmt.Sprintf(t.wishHistory.lowDetail, offer.RecordedLow.At.UTC().Format(time.DateOnly), offer.SampleCount)
		if offer.RecordedLow.DiscountPercent > 0 {
			lowStat.Detail += " · " + fmt.Sprintf(t.discount, offer.RecordedLow.DiscountPercent)
		}
		if offer.NewLow {
			priceStat.Detail = joinWithDot(priceStat.Detail, t.wishRadar.localLowBadge)
		} else if offer.TiedLow {
			priceStat.Detail = joinWithDot(priceStat.Detail, t.wishRadar.tiedLowBadge)
		}
	}

	// Build concise, high-signal header badges (direct "-XX%" without circular discount gauges).
	badges := make([]wire.Badge, 0, 3)
	if offer.Price != nil && offer.Price.DiscountPercent > 0 {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf("-%d%%", offer.Price.DiscountPercent), Tone: wire.TonePositive})
	} else if item.IsFree {
		badges = append(badges, wire.Badge{Text: t.freeBadge, Tone: wire.TonePositive})
	}
	if offer.TargetMet {
		badges = append(badges, wire.Badge{Text: t.wishTarget.metBadge, Tone: wire.TonePositive})
	} else if offer.CurrencyMismatch {
		badges = append(badges, wire.Badge{Text: t.wishTarget.reconfirmBadge, Tone: wire.ToneCaution})
	}
	if len(badges) < 3 {
		if offer.NewLow {
			badges = append(badges, wire.Badge{Text: t.wishRadar.localLowBadge, Tone: wire.TonePositive})
		} else if offer.TiedLow {
			badges = append(badges, wire.Badge{Text: t.wishRadar.tiedLowBadge, Color: "blue"})
		}
	}

	targetFactVal := t.wishHistory.notSet
	if offer.Target != nil {
		targetFactVal = formatCurrencyAmount(offer.Target.Currency, offer.Target.MaxUnits)
	}
	headerFacts := []wire.Fact{
		{Icon: wire.NavIconMoney, Label: t.wishTarget.currentPrice, Value: priceStat.Value},
		{Icon: wire.NavIconBell, Label: t.wishHistory.targetPrice, Value: targetFactVal},
		{Icon: wire.NavIconChart, Label: t.wishTarget.observedLow, Value: lowStat.Value},
		{Icon: wire.NavIconTag, Label: t.wishTarget.regionCurrency, Value: country + " · " + currency},
	}

	var headerExtras []wire.Component
	if offer.TargetMet && offer.Target != nil {
		headerExtras = append(headerExtras, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "wish-target-met-" + id,
			Title:     t.wishTarget.metBannerTitle,
			Subtitle:  fmt.Sprintf(t.wishTarget.metBannerDetail, formatCurrencyAmount(offer.Target.Currency, offer.Target.MaxUnits)),
			Icon:      wire.NavIconBell,
			IconColor: "green",
			Badge:     &wire.Badge{Text: t.wishTarget.metBadge, Tone: wire.TonePositive},
		})
	} else if offer.CurrencyMismatch && offer.Target != nil {
		headerExtras = append(headerExtras, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "wish-currency-mismatch-" + id,
			Title:     fmt.Sprintf(t.wishTarget.reconfirmBtn, currency),
			Subtitle:  fmt.Sprintf(t.wishHistory.currencyMismatch, offer.Target.Currency, currency),
			Icon:      wire.NavIconWarning,
			IconColor: "amber",
			Badge:     &wire.Badge{Text: t.wishTarget.reconfirmBadge, Tone: wire.ToneCaution},
			Action:    &wire.Action{ID: wishlistTargetEditToggleAction},
		})
	}

	historySection := wishlistPriceHistorySection(t, item, offer, priceStat, lowStat, samples)
	targetSection := d.offerTargetSection(
		t,
		"wish-target",
		offer,
		hasTarget,
		isLocal,
		isLocal,
		true,
		wishes.Stale,
		targetErr,
		st.EditTarget,
		t.wishTarget.description,
		t.wishTarget.confirmClear,
	)

	// Side pane: compact cover (desktop split only), region/currency, monitoring status, sample range, and links.
	monitorVal := t.wishHistory.notSet
	if offer.Target != nil {
		switch {
		case offer.CurrencyMismatch:
			monitorVal = t.wishTarget.reconfirmBadge
		case offer.Monitored && !wishes.Stale:
			monitorVal = t.wishTarget.monitoringBadge
		default:
			monitorVal = t.wishTarget.pausedBadge
		}
	}
	sideFacts := []wire.Component{
		detailMetaRow("wish-side-region-"+id, t.wishTarget.regionCurrency, country+" · "+currency, wire.NavIconTag),
		detailMetaRow("wish-side-status-"+id, t.wishTarget.statusLabel, monitorVal, wire.NavIconBell),
	}
	if offer.SampleCount > 0 && !offer.SampleStart.IsZero() && !offer.SampleEnd.IsZero() {
		span := offer.SampleStart.UTC().Format(time.DateOnly)
		if offer.SampleCount > 1 {
			span = fmt.Sprintf(t.wishHistory.obsRange, offer.SampleStart.UTC().Format(time.DateOnly), offer.SampleEnd.UTC().Format(time.DateOnly))
		}
		sideFacts = append(sideFacts, detailMetaRow("wish-side-samples-"+id, t.wishTarget.sampleRangeLabel, span, wire.NavIconChart))
	}

	topicTitle := t.topics.openGameHubBtn
	if summary.Topic != nil {
		topicTitle = t.topics.openTopicBtn
	}
	sideLinks := []wire.Component{
		detailActionRow("open-store-page-"+id, t.storeUI.openStorePageBtn, "", wire.NavIconTag, "green", openStorePagePrefix+id),
		detailActionRow(openTopicPrefix+id, topicTitle, "", wire.NavIconDoc, "blue", openTopicPrefix+id),
		{Type: wire.ComponentLink, Key: "wish-store-link-" + id, Title: t.wishTarget.viewInStore, URL: storeLink(item.AppID)},
		{Type: wire.ComponentLink, Key: "wish-community-link-" + id, Title: t.communityHub, URL: communityLink(item.AppID)},
	}

	identity := gameDetailIdentity{
		AppID:        item.AppID,
		Title:        title,
		Subtitle:     subtitle,
		Badges:       badges,
		Facts:        headerFacts,
		BackTitle:    t.back,
		SectionKey:   "wish-overview",
		SectionTitle: t.wishTarget.marketOverview,
		SectionIcon:  wire.NavIconStar,
		Footer:       t.message(wishes.Issue, wishes.Stale),
		HeaderKey:    "wish-header-" + id,
		ExtraItems:   headerExtras,
	}
	sideSpec := gameDetailSideSpec{
		Key:      "wish-side-info",
		Title:    t.wishTarget.sideInfoTitle,
		Icon:     wire.NavIconInfo,
		AppID:    item.AppID,
		CoverKey: "hero-" + id,
		CoverAlt: title,
		Facts:    sideFacts,
		Links:    sideLinks,
	}

	mainSections := []wire.Section{historySection, targetSection}
	return buildGameDetailView(t, reqMeta, identity, mainSections, sideSpec, ext.EncodeState(st), nil)
}

func (a *app) wishlistTargetAction(ctx context.Context, r *ext.UIRequest, t *text, st pageState) (*wire.ActionResult, error) {
	if st.AppID == 0 || st.From != wishSection || !validSteamID(st.TargetAccount) {
		return nil, invalid(t.invalidAction)
	}
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	d := a.steamData

	id, issue := d.confirmedAccountID(ctx, true)
	if issue != "" {
		return nil, &ext.Error{Code: string(issue), Message: t.message(issue, false)}
	}
	if id != st.TargetAccount {
		return nil, invalid(t.wishTarget.accountChanged)
	}

	if r.Action == wishlistTargetClearAction {
		if issue := d.clearWishlistTarget(ctx, id, st.AppID); issue != "" {
			return nil, &ext.Error{Code: string(issue), Message: t.message(issue, false)}
		}
		st.EditTarget = false
		return &wire.ActionResult{View: a.accountPage(ctx, d, t, st, false), Toast: t.wishTarget.cleared}, nil
	}

	units, ok := market.ParseUnits(r.Values[wishlistTargetPriceField])
	if !ok {
		return nil, invalid(t.wishTarget.invalidPrice)
	}

	var price *storePrice
	p := d.account(ctx, profileTTL, false)
	wishes, country := d.wishlistWithCountry(ctx, p, t.storeLanguage, false)
	if wishes.Data != nil {
		if idx := slices.IndexFunc(wishes.Data.Items, func(item wishItem) bool { return item.AppID == st.AppID }); idx >= 0 {
			price = wishes.Data.Items[idx].Price
		}
	}
	currency := wishlistTargetCurrency(price, country)
	if currency != st.TargetCurrency {
		return nil, invalid(t.wishTarget.currencyChanged)
	}

	target := WishlistTarget{AppID: st.AppID, Currency: currency, MaxUnits: units, UpdatedAt: d.wishlistNow()}
	if issue := d.saveWishlistTarget(ctx, id, target); issue != "" {
		return nil, &ext.Error{Code: string(issue), Message: t.message(issue, false)}
	}
	toast := fmt.Sprintf(t.wishTarget.savedToast, formatCurrencyAmount(currency, units))
	st.EditTarget = false
	return &wire.ActionResult{View: a.accountPage(ctx, d, t, st, false), Toast: toast}, nil
}
