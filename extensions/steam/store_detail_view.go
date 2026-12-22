package main

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (a *app) publicStoreGameDetailView(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	reqMeta := uiReqMetaFrom(ctx)
	epoch := d.cache.disk.Generation()
	profile, country, targetScope := d.storeAccount(ctx)
	if d.setup == "" && validSteamID(targetScope) {
		st.TargetAccount = targetScope
	}
	id := appIDText(st.AppID)

	var own storeOwnership
	var reads sync.WaitGroup
	reads.Go(func() {
		supplement, cancel := context.WithTimeout(ctx, detailSupplementBudget)
		defer cancel()
		own = d.storeOwnership(supplement, profile, t.storeLanguage)
	})

	var richDetail *richStoreDetail
	var detailIssue problem
	var detailStale bool
	var reviews *storeReviewSummary
	var reviewStale bool
	if a.publicStore != nil {
		page := a.publicStore.fetchRichStorePage(ctx, st.AppID, country, t.storeLanguage, refresh)
		richDetail, detailIssue, detailStale = page.Detail.Data, page.Detail.Issue, page.Detail.Stale
		reviews, reviewStale = page.Reviews.Data, page.Reviews.Stale
	} else {
		detailIssue = problemNetwork
	}

	// Fall back gracefully to cached search/highlight metadata when appdetails is unavailable.
	fallbackUsed := false
	if richDetail == nil && a.publicStore != nil {
		if known, ok := a.publicStore.lookupKnown(st.AppID); ok {
			if known.Price != nil && known.Price.Currency != storeCurrency(country) {
				known.Price, known.OriginalUnits = nil, 0
			}
			richDetail = &richStoreDetail{
				publicStoreGameDetail: publicStoreGameDetail{
					AppID:         known.AppID,
					Name:          known.Name,
					IsFree:        known.IsFree,
					Price:         known.Price,
					OriginalUnits: known.OriginalUnits,
					Artwork:       known.Artwork,
				},
			}
			fallbackUsed = true
		}
	}
	if richDetail == nil {
		richDetail = &richStoreDetail{
			publicStoreGameDetail: publicStoreGameDetail{AppID: st.AppID},
		}
		fallbackUsed = true
	}

	detail := &richDetail.publicStoreGameDetail
	if a.images != nil && richDetail.Artwork != (appArtwork{}) {
		a.images.recordArtworkAt(map[uint32]appArtwork{st.AppID: richDetail.Artwork}, epoch)
	}

	title := t.gameName(st.AppID, detail.Name)
	var overviewFooter string
	if fallbackUsed && detailIssue != "" {
		overviewFooter = joinText(t.storeUI.detailFallbackNote, t.message(detailIssue, detailStale))
	} else {
		overviewFooter = t.message(detailIssue, detailStale)
		if overviewFooter == "" && reviewStale {
			overviewFooter = t.stale
		}
	}

	var target WishlistTarget
	var hasTarget bool
	var targetErr error
	if d.stores.targets != nil {
		target, hasTarget, targetErr = d.stores.targets.Get(targetScope, st.AppID)
		hasTarget = hasTarget && target.MaxUnits > 0
	}

	// Assemble shared GameSummary + OfferEvaluation so ownership, target-met,
	// currency mismatch, and monitoring semantics have one source of truth.
	reads.Wait()
	_, isOwned := own.owned[st.AppID]
	_, onWishlist := own.wishlist[st.AppID]
	var ownedBool, wishBool *bool
	if d.setup == "" {
		if own.owned != nil {
			ownedBool = new(isOwned)
		}
		if !own.wishlistUnavailable {
			wishBool = new(onWishlist)
		}
	}
	var savedTopic *GameTopic
	if d.stores.topics != nil {
		savedTopic, _ = d.stores.topics.Get(st.AppID, "")
	}
	summary := GameSummary{
		AppID:      st.AppID,
		Name:       title,
		Owned:      ownedBool,
		InWishlist: wishBool,
	}
	if savedTopic != nil {
		summary.Topic = new(savedTopic.summary())
	}
	var targetPtr *WishlistTarget
	if hasTarget {
		targetPtr = &target
	}
	var hist PriceHistory
	if d.setup == "" && validSteamID(targetScope) && d.stores.prices != nil {
		if histories, err := d.stores.prices.Histories(targetScope, country, st.AppID); err == nil {
			hist = histories[st.AppID]
		}
	}
	offer := summary.evaluateOffer(detail.Price, targetPtr, hist, a.clock().UTC(), country, d.setup == "" && d.config.AllowsInboxEvents())
	currency := offer.Currency
	st.TargetCurrency = currency

	stats := buildStoreOverviewStats(t, richDetail, reviews, country, currency, offer.TargetMet)

	// Build concise header badges (direct "-XX%", ownership, target status).
	badges := make([]wire.Badge, 0, 3)
	if detail.Price != nil && detail.Price.DiscountPercent > 0 {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf("-%d%%", detail.Price.DiscountPercent), Tone: wire.TonePositive})
	} else if detail.IsFree {
		badges = append(badges, wire.Badge{Text: t.freeBadge, Tone: wire.TonePositive})
	} else if detail.ComingSoon {
		badges = append(badges, wire.Badge{Text: t.wishTarget.comingSoon, Color: "indigo"})
	}
	if isOwned {
		badges = append(badges, wire.Badge{Text: t.storeUI.inLibraryBadge, Color: "blue"})
	} else if onWishlist {
		badges = append(badges, wire.Badge{Text: t.storeUI.onWishlistBadge, Color: "indigo"})
	}
	if len(badges) < 3 {
		if offer.TargetMet {
			badges = append(badges, wire.Badge{Text: t.wishTarget.metBadge, Tone: wire.TonePositive})
		} else if offer.CurrencyMismatch {
			badges = append(badges, wire.Badge{Text: t.wishTarget.reconfirmBadge, Tone: wire.ToneCaution})
		}
	}

	headerFacts := []wire.Fact{
		{Icon: wire.NavIconMoney, Label: t.wishTarget.currentPrice, Value: stats[0].Value},
	}
	if reviews != nil && reviews.TotalReviews > 0 {
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconStar,
			Label: t.storeUI.reviewsLabel,
			Value: formatReviewPercent(reviews.PositivePercent) + " · " + formatReviewCount(t, reviews.TotalReviews),
		})
	}
	if richDetail.SteamDeck != "" && richDetail.SteamDeck != "unknown" {
		deckText, _ := storeDeckDisplay(t, richDetail.SteamDeck)
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconCheck,
			Label: t.storeUI.deckLabel,
			Value: deckText,
		})
	}
	headerFacts = append(headerFacts, wire.Fact{
		Icon:  wire.NavIconTag,
		Label: t.wishTarget.regionCurrency,
		Value: country + " · " + currency,
	})

	var headerExtras []wire.Component
	if offer.TargetMet && offer.Target != nil {
		headerExtras = append(headerExtras, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "store-target-met-" + id,
			Title:     t.wishTarget.metBannerTitle,
			Subtitle:  fmt.Sprintf(t.wishTarget.metBannerDetail, formatCurrencyAmount(offer.Target.Currency, offer.Target.MaxUnits)),
			Icon:      wire.NavIconBell,
			IconColor: "green",
			Badge:     &wire.Badge{Text: t.wishTarget.metBadge, Tone: wire.TonePositive},
		})
	} else if offer.CurrencyMismatch && offer.Target != nil {
		headerExtras = append(headerExtras, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "store-currency-mismatch-" + id,
			Title:     fmt.Sprintf(t.wishTarget.reconfirmBtn, currency),
			Subtitle:  fmt.Sprintf(t.wishHistory.currencyMismatch, offer.Target.Currency, currency),
			Icon:      wire.NavIconWarning,
			IconColor: "amber",
			Badge:     &wire.Badge{Text: t.wishTarget.reconfirmBadge, Tone: wire.ToneCaution},
			Action:    &wire.Action{ID: wishlistTargetEditToggleAction},
		})
	}

	// Build Overview tab sections (lean first screen: price, reviews, regional prices trigger/table, collapsed target alert).
	summaryItems := []wire.Component{
		{Type: wire.ComponentStatGrid, Key: "store-stats-" + id, Stats: stats},
	}
	if reviews != nil && reviews.TotalReviews > 0 {
		label := reviews.ScoreDesc
		if label == "" {
			label = t.storeUI.reviewsLabel
		}
		summaryItems = append(summaryItems, wire.Component{
			Type:   wire.ComponentProgress,
			Key:    "store-reviews-bar-" + id,
			Label:  label,
			Ratio:  pluginkit.Ratio(reviews.PositivePercent / 100.0),
			Detail: fmt.Sprintf(t.storeUI.reviewsPosNegFmt, formatGroupedUint(uint64(reviews.TotalPositive)), formatGroupedUint(uint64(reviews.TotalNegative))),
		})
	}
	if !st.StoreRegions {
		summaryItems = append(summaryItems, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "store-regional-prices-open",
			Title:  t.storeUI.compareRegionsBtn,
			Action: &wire.Action{ID: storeRegionalPricesAction},
		})
	}

	overviewSecs := []wire.Section{{
		Key:   "store-summary",
		Title: t.storeUI.tabOverview,
		Icon:  wire.NavIconChart,
		Items: summaryItems,
	}}
	if st.StoreRegions && a.publicStore != nil {
		quotes := a.publicStore.fetchRegionalPrices(ctx, st.AppID, t.storeLanguage, nil, refresh)
		overviewSecs = append(overviewSecs, storeRegionalPricesSection(t, id, quotes, reqMeta.supportsLocalVisible()))
	}

	defaultTargetDesc := t.storeUI.targetDesc
	if d.setup == "" {
		defaultTargetDesc = t.storeUI.accountTargetDesc
	}
	if target.Watched {
		defaultTargetDesc = t.wishTarget.watchOnly
	}
	targetSection := d.offerTargetSection(
		t,
		"store-target",
		offer,
		hasTarget,
		true,
		hasTarget,
		onWishlist || target.Watched,
		own.wishlistUnavailable && !target.Watched,
		targetErr,
		st.EditTarget,
		defaultTargetDesc,
		t.storeUI.confirmClearTarget,
	)
	if !onWishlist && !isOwned && targetErr == nil && (validSteamID(targetScope) || d.setup == problemSetup) {
		switch {
		case target.Watched:
			targetSection.Items = append(targetSection.Items, button(t.wishTarget.watchRemove, watchRemoveAction))
		case st.EditTarget:
			save := button(t.wishTarget.watchSave, watchSaveAction)
			save.Action.Submit = true
			targetSection.Items = append(targetSection.Items, save)
		default:
			targetSection.Items = append(targetSection.Items, button(t.wishTarget.watchAdd, watchAddAction))
		}
	}
	overviewSecs = append(overviewSecs, targetSection)

	// Build About & Specs tab sections (offloaded from the first screen so long descriptions don't flood the viewport).
	var aboutSecs []wire.Section
	if about := storeAboutSection(t, id, richDetail.AboutTheGame, st.StoreAboutFull); about != nil {
		aboutSecs = append(aboutSecs, *about)
	}
	if specs := storeSpecsSection(t, id, richDetail); specs != nil {
		aboutSecs = append(aboutSecs, *specs)
	}
	if reqs := storePCRequirementsSection(t, id, richDetail.PCRequirements); reqs != nil {
		aboutSecs = append(aboutSecs, *reqs)
	}

	// Build Screenshots tab section (Carousel kept off initial Overview to control first-screen density).
	var mediaSecs []wire.Section
	if gallery := storeScreenshotsSection(t, st.AppID, richDetail.Artwork); gallery != nil {
		mediaSecs = append(mediaSecs, *gallery)
	}

	hasAboutTab := len(aboutSecs) > 0
	hasMediaTab := len(mediaSecs) > 0

	// Normalize active tab against available tabs so we never select an empty tab.
	activeTab := normalizedStoreTab(st.StoreTab)
	if activeTab == storeTabAbout && !hasAboutTab {
		activeTab = storeTabOverview
	}
	if activeTab == storeTabMedia && !hasMediaTab {
		activeTab = storeTabOverview
	}
	st.StoreTab = activeTab

	// Side pane (desktop split left column / mobile bottom info): compact cover + ownership + publisher/dev/platforms/languages + links.
	var sideFacts []wire.Component
	if isOwned {
		sideFacts = append(sideFacts, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "store-owned-" + id,
			Title:     t.storeUI.inLibraryBadge,
			Subtitle:  t.storeUI.ownershipOwnedNote,
			Icon:      wire.NavIconCheck,
			IconColor: "blue",
		})
	} else if onWishlist {
		sideFacts = append(sideFacts, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "store-wishlisted-" + id,
			Title:     t.storeUI.onWishlistBadge,
			Subtitle:  t.storeUI.ownershipWishlistNote,
			Icon:      wire.NavIconStar,
			IconColor: "indigo",
		})
	}
	sideFacts = append(sideFacts, buildStoreSideFacts(t, id, richDetail)...)
	topicTitle := t.topics.openGameHubBtn
	topicSub := ""
	if summary.Topic != nil {
		topicTitle = t.topics.openTopicBtn
		topicSub = fmt.Sprintf(t.topics.countsFmt, summary.Topic.Sections, summary.Topic.Tables, summary.Topic.Drills)
	} else if st.AppID == mahjongSoulAppID {
		topicTitle = t.topics.openMahjongHubBtn
	}
	sideLinks := []wire.Component{
		detailActionRow(openTopicPrefix+id, topicTitle, topicSub, wire.NavIconDoc, "blue", openTopicPrefix+id),
		{Type: wire.ComponentLink, Key: "store-link-" + id, Title: t.wishTarget.viewInStore, URL: storeLink(st.AppID)},
		{Type: wire.ComponentLink, Key: "store-community-" + id, Title: t.communityHub, URL: communityLink(st.AppID)},
	}
	sideSpec := gameDetailSideSpec{
		Key:      "store-side-info",
		Title:    t.storeUI.metadataSection,
		Icon:     wire.NavIconInfo,
		AppID:    st.AppID,
		CoverKey: "store-hero-" + id,
		CoverAlt: title,
		Facts:    sideFacts,
		Links:    sideLinks,
	}

	var mainSections []wire.Section
	var model *wire.DataModel
	if hasAboutTab || hasMediaTab {
		useLocalTabs := false
		if reqMeta.supportsLocalVisible() {
			visOverview := withSectionVisible(overviewSecs, modelEqExpr(storeTabModelKey, storeTabOverview))
			visAbout := withSectionVisible(aboutSecs, modelEqExpr(storeTabModelKey, storeTabAbout))
			visMedia := withSectionVisible(mediaSecs, modelEqExpr(storeTabModelKey, storeTabMedia))
			totalItems := len(headerExtras) + 2 + len(sideFacts) + len(sideLinks) +
				countWireSectionItems(visOverview) +
				countWireSectionItems(visAbout) +
				countWireSectionItems(visMedia)
			if totalItems <= v15LocalMultiTabItemBudget {
				useLocalTabs = true
				opts := []wire.ControlBarOption{pillOption(t.storeUI.tabOverview, storeTabOverview)}
				if hasAboutTab {
					opts = append(opts, pillOption(t.storeUI.tabAbout, storeTabAbout))
				}
				if hasMediaTab {
					opts = append(opts, pillOption(t.storeUI.tabMedia, storeTabMedia))
				}
				headerExtras = append(headerExtras, pillsControlBar("store-detail-tab", storeTabModelKey, "", opts))
				mainSections = append(mainSections, visOverview...)
				mainSections = append(mainSections, visAbout...)
				mainSections = append(mainSections, visMedia...)
				model = stringDataModel(map[string]string{storeTabModelKey: activeTab})
			}
		}
		if !useLocalTabs {
			choices := []wire.Choice{{Value: storeTabOverview, Title: t.storeUI.tabOverview}}
			if hasAboutTab {
				choices = append(choices, wire.Choice{Value: storeTabAbout, Title: t.storeUI.tabAbout})
			}
			if hasMediaTab {
				choices = append(choices, wire.Choice{Value: storeTabMedia, Title: t.storeUI.tabMedia})
			}
			headerExtras = append(headerExtras, wire.Component{
				Type:    wire.ComponentSegmented,
				Key:     "store-detail-tab",
				Name:    storeTabField,
				Value:   activeTab,
				Action:  &wire.Action{ID: storeTabAction},
				Choices: choices,
			})
			switch activeTab {
			case storeTabAbout:
				mainSections = append(mainSections, aboutSecs...)
			case storeTabMedia:
				mainSections = append(mainSections, mediaSecs...)
			default:
				mainSections = append(mainSections, overviewSecs...)
			}
		}
	} else {
		mainSections = overviewSecs
	}

	subtitle := detail.ShortDescription
	if subtitle == "" {
		if isOwned {
			subtitle = t.storeUI.ownershipOwnedNote
		} else if onWishlist {
			subtitle = t.storeUI.ownershipWishlistNote
		}
	}
	identity := gameDetailIdentity{
		AppID:        st.AppID,
		Title:        title,
		Subtitle:     subtitle,
		Badges:       badges,
		Facts:        headerFacts,
		BackTitle:    t.back,
		SectionKey:   "store-overview",
		SectionTitle: t.wishTarget.marketOverview,
		SectionIcon:  wire.NavIconTag,
		Footer:       overviewFooter,
		HeaderKey:    "store-header-" + id,
		ExtraItems:   headerExtras,
	}

	return buildGameDetailView(t, reqMeta, identity, mainSections, sideSpec, ext.EncodeState(st), model)
}

func buildStoreOverviewStats(t *text, richDetail *richStoreDetail, reviews *storeReviewSummary, country, currency string, met bool) []wire.Stat {
	detail := &richDetail.publicStoreGameDetail
	priceStat := wire.Stat{Label: t.wishTarget.currentPrice}
	switch {
	case detail.Price != nil:
		priceStat.Value = detail.Price.FinalFormatted
		if priceStat.Value == "" {
			priceStat.Value = formatCurrencyAmount(detail.Price.Currency, detail.Price.Final)
		}
		if detail.Price.DiscountPercent > 0 {
			priceStat.Tone = wire.TonePositive
			if detail.OriginalUnits > detail.Price.Final {
				priceStat.Detail = fmt.Sprintf(t.wishTarget.wasPriceDiscount, formatCurrencyAmount(detail.Price.Currency, detail.OriginalUnits), detail.Price.DiscountPercent)
			} else {
				priceStat.Detail = fmt.Sprintf(t.discount, detail.Price.DiscountPercent)
			}
		} else if met {
			priceStat.Tone = wire.TonePositive
		}
	case detail.IsFree:
		priceStat.Value = t.freeToPlay
		priceStat.Tone = wire.TonePositive
	case detail.ComingSoon:
		priceStat.Value = t.wishTarget.comingSoon
		priceStat.Detail = t.wishTarget.unreleasedHint
	default:
		priceStat.Value = t.wishTarget.unpriced
	}

	stats := []wire.Stat{priceStat}

	if reviews != nil {
		reviewStat := wire.Stat{Label: t.storeUI.reviewsLabel}
		if reviews.TotalReviews > 0 {
			reviewStat.Value = formatReviewPercent(reviews.PositivePercent)
			countLabel := formatReviewCount(t, reviews.TotalReviews)
			if reviews.ScoreDesc != "" {
				reviewStat.Detail = reviews.ScoreDesc + " · " + countLabel
			} else {
				reviewStat.Detail = countLabel
			}
			switch {
			case reviews.PositivePercent >= 70:
				reviewStat.Tone = wire.TonePositive
			case reviews.PositivePercent >= 40:
				reviewStat.Tone = wire.ToneCaution
			default:
				reviewStat.Tone = wire.ToneDanger
			}
		} else {
			reviewStat.Value = t.storeUI.noReviews
		}
		stats = append(stats, reviewStat)
	}

	if richDetail.SteamDeck != "" {
		deckText, deckTone := storeDeckDisplay(t, richDetail.SteamDeck)
		stats = append(stats, wire.Stat{
			Label: t.storeUI.deckLabel,
			Value: deckText,
			Tone:  deckTone,
		})
	}

	if detail.ReleaseDate != "" {
		stats = append(stats, wire.Stat{Label: t.storeUI.releaseDate, Value: detail.ReleaseDate})
	} else if len(detail.Platforms) > 0 {
		stats = append(stats, wire.Stat{Label: t.storeUI.platforms, Value: formatStorePlatforms(detail.Platforms)})
	}

	stats = append(stats, wire.Stat{Label: t.wishTarget.regionCurrency, Value: country + " · " + currency})
	return stats
}

func formatReviewPercent(pct float64) string {
	rounded := math.Round(pct*10) / 10
	if rounded == math.Trunc(rounded) {
		return fmt.Sprintf("%.0f%%", rounded)
	}
	return fmt.Sprintf("%.1f%%", rounded)
}

func formatReviewCount(t *text, n uint32) string {
	if n == 1 {
		return t.storeUI.reviewsCountOne
	}
	return fmt.Sprintf(t.storeUI.reviewsCountMany, formatGroupedUint(uint64(n)))
}

func formatGroupedUint(n uint64) string {
	raw := strconv.FormatUint(n, 10)
	if len(raw) <= 3 {
		return raw
	}
	var out strings.Builder
	rem := len(raw) % 3
	if rem > 0 {
		out.WriteString(raw[:rem])
	}
	for i := rem; i < len(raw); i += 3 {
		if out.Len() > 0 {
			out.WriteByte(',')
		}
		out.WriteString(raw[i : i+3])
	}
	return out.String()
}

func storeDeckDisplay(t *text, status string) (string, string) {
	switch status {
	case "verified":
		return t.storeUI.deckVerified, wire.TonePositive
	case "playable":
		return t.storeUI.deckPlayable, wire.ToneCaution
	case "unsupported":
		return t.storeUI.deckUnsupported, wire.ToneDanger
	default:
		return t.storeUI.deckUnknown, ""
	}
}

func storeScreenshotsSection(t *text, appID uint32, art appArtwork) *wire.Section {
	var tiles []wire.Tile
	id := appIDText(appID)
	for _, path := range art.ScreenshotPaths {
		if path == "" {
			continue
		}
		ref := appScreenshotRef(appID, path)
		if ref == "" {
			continue
		}
		idx := len(tiles) + 1
		tiles = append(tiles, wire.Tile{
			Key:   fmt.Sprintf("store-ss-%s-%d", id, idx),
			Title: truncateRunes(fmt.Sprintf(t.storeUI.screenshotLabel, idx), 40),
			Image: &wire.ImageSource{Ref: ref},
		})
	}
	if len(tiles) == 0 {
		return nil
	}
	return &wire.Section{
		Key:       "store-media",
		Title:     t.storeUI.screenshotsSection,
		Icon:      wire.NavIconCamera,
		IconColor: "blue",
		Items: []wire.Component{{
			Type:  wire.ComponentCarousel,
			Key:   "store-screenshots-" + id,
			Width: wire.TileWidthWide,
			Tiles: tiles,
		}},
	}
}

// sortRegionalQuotes orders regional price readings by minor currency units
// ONLY when every priced quote shares a single currency. Quotes in different
// currencies are never compared or cross-currency sorted.
func sortRegionalQuotes(quotes []regionalPriceReading) (sorted []regionalPriceReading, sharedCurrency string, sameCurrency bool) {
	sorted = make([]regionalPriceReading, len(quotes))
	copy(sorted, quotes)

	var seenCurrency string
	mixed := false
	pricedCount := 0
	for _, q := range sorted {
		if q.Data == nil {
			continue
		}
		if q.Data.Price != nil && q.Data.Price.Currency != "" {
			pricedCount++
			if seenCurrency == "" {
				seenCurrency = q.Data.Price.Currency
			} else if seenCurrency != q.Data.Price.Currency {
				mixed = true
			}
		}
	}
	if mixed || seenCurrency == "" || pricedCount < 2 {
		return sorted, seenCurrency, false
	}
	slices.SortStableFunc(sorted, func(a, b regionalPriceReading) int {
		rank := func(q regionalPriceReading) (int, uint32) {
			if q.Data == nil {
				return 2, 0
			}
			if q.Data.IsFree {
				return 0, 0
			}
			if q.Data.Price != nil {
				return 0, q.Data.Price.Final
			}
			return 1, 0
		}
		ra, fa := rank(a)
		rb, fb := rank(b)
		if c := cmp.Compare(ra, rb); c != 0 {
			return c
		}
		return cmp.Compare(fa, fb)
	})
	return sorted, seenCurrency, true
}

func storeRegionalPricesSection(t *text, id string, quotes []regionalPriceReading, allowSortable bool) wire.Section {
	ordered, sharedCurrency, sameCurrency := sortRegionalQuotes(quotes)
	rows := make([][]string, 0, len(ordered))
	hasPartial := false
	for _, q := range ordered {
		if q.Issue != "" || q.Stale {
			hasPartial = true
		}
		regionLabel := t.storeUI.regionNames[q.Country]
		if regionLabel == "" {
			regionLabel = q.Country
		}
		finalCell, origCell, discCell := "—", "—", "—"
		if q.Data != nil {
			switch {
			case q.Data.IsFree:
				finalCell = t.freeToPlay
			case q.Data.Price != nil:
				finalCell = q.Data.Price.FinalFormatted
				if finalCell == "" {
					finalCell = formatCurrencyAmount(q.Data.Price.Currency, q.Data.Price.Final)
				}
				if q.Data.OriginalFormatted != "" {
					origCell = q.Data.OriginalFormatted
				} else if q.Data.OriginalUnits > 0 {
					origCell = formatCurrencyAmount(q.Data.Price.Currency, q.Data.OriginalUnits)
				}
				if q.Data.Price.DiscountPercent > 0 {
					discCell = fmt.Sprintf("-%d%%", q.Data.Price.DiscountPercent)
				}
			default:
				finalCell = t.wishTarget.unpriced
			}
		}
		rows = append(rows, []string{regionLabel, finalCell, origCell, discCell})
	}
	caption := t.storeUI.regionalTableCaption
	footer := t.storeUI.regionalLocalCurrencyNote
	if sameCurrency {
		footer = fmt.Sprintf(t.storeUI.regionalSortedNote, sharedCurrency)
	}
	if hasPartial {
		footer = joinText(footer, t.storeUI.regionalPartialNote)
	}
	sec := wire.Section{
		Key:       "store-regional",
		Title:     t.storeUI.regionalSection,
		Icon:      wire.NavIconMoney,
		IconColor: "green",
		Footer:    footer,
		Items: []wire.Component{
			{
				Type:     wire.ComponentTable,
				Key:      "store-regional-table-" + id,
				Caption:  caption,
				Sortable: allowSortable && sameCurrency,
				Columns: []wire.TableColumn{
					{Title: t.storeUI.colRegion, Align: wire.TableAlignStart},
					{Title: t.storeUI.colFinalPrice, Align: wire.TableAlignEnd},
					{Title: t.storeUI.colOriginalPrice, Align: wire.TableAlignEnd},
					{Title: t.storeUI.colDiscount, Align: wire.TableAlignEnd},
				},
				Rows: rows,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "store-regional-prices-hide",
				Title:  t.storeUI.hideRegionsBtn,
				Action: &wire.Action{ID: storeRegionalPricesAction},
			},
		},
	}
	return sec
}

func storeAboutSection(t *text, id, about string, expanded bool) *wire.Section {
	about = strings.TrimSpace(about)
	if about == "" {
		return nil
	}
	long := utf8.RuneCountInString(about) > storeAboutPreviewRunes
	shown := about
	if long && !expanded {
		shown = truncateRunes(about, storeAboutPreviewRunes)
	}
	items := []wire.Component{safeStoreMarkdown("store-about-md-"+id, shown)}
	if long {
		btnTitle := t.storeUI.showFullAbout
		if expanded {
			btnTitle = t.storeUI.collapseAbout
		}
		items = append(items, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "store-about-toggle-" + id,
			Title:  btnTitle,
			Action: &wire.Action{ID: storeAboutToggleAction},
		})
	}
	return &wire.Section{
		Key:   "store-about",
		Title: t.storeUI.aboutSection,
		Icon:  wire.NavIconDoc,
		Items: items,
	}
}

func safeStoreMarkdown(key, md string) wire.Component {
	probe := &wire.View{
		Title: "Steam",
		Sections: []wire.Section{{
			Items: []wire.Component{{
				Type: wire.ComponentMarkdown,
				Key:  key,
				Text: md,
			}},
		}},
	}
	if wire.CheckView(probe) == nil {
		return wire.Component{
			Type: wire.ComponentMarkdown,
			Key:  key,
			Text: md,
		}
	}
	return wire.Component{
		Type:  wire.ComponentText,
		Key:   key,
		Text:  truncateRunes(md, wire.StringMost),
		Style: "secondary",
	}
}

func buildStoreSideFacts(t *text, id string, d *richStoreDetail) []wire.Component {
	var items []wire.Component
	if len(d.Developers) > 0 {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "store-meta-dev-" + id,
			Title:    t.storeUI.developers,
			Subtitle: truncateRunes(strings.Join(d.Developers, ", "), 160),
			Icon:     wire.NavIconPerson,
		})
	}
	if len(d.Publishers) > 0 {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "store-meta-pub-" + id,
			Title:    t.storeUI.publishers,
			Subtitle: truncateRunes(strings.Join(d.Publishers, ", "), 160),
			Icon:     wire.NavIconBank,
		})
	}
	if len(d.Platforms) > 0 {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "store-meta-platforms-" + id,
			Title:    t.storeUI.platforms,
			Subtitle: formatStorePlatforms(d.Platforms),
			Icon:     wire.NavIconTv,
		})
	}
	if d.SteamDeck != "" {
		deckText, deckTone := storeDeckDisplay(t, d.SteamDeck)
		badge := &wire.Badge{Text: deckText}
		if deckTone != "" {
			badge.Tone = deckTone
		}
		items = append(items, wire.Component{
			Type:  wire.ComponentRow,
			Key:   "store-meta-deck-" + id,
			Title: t.storeUI.deckLabel,
			Badge: badge,
			Icon:  wire.NavIconCheck,
		})
	}
	if d.ReleaseDate != "" {
		items = append(items, detailMetaRow("store-meta-release-"+id, t.storeUI.releaseDate, d.ReleaseDate, wire.NavIconCalendar))
	}
	if len(d.Genres) > 0 {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "store-meta-genres-" + id,
			Title:    t.storeUI.genres,
			Subtitle: truncateRunes(strings.Join(d.Genres, " · "), 160),
			Icon:     wire.NavIconTag,
		})
	}
	if d.SupportedLanguages != "" {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "store-meta-langs-" + id,
			Title:    t.storeUI.languages,
			Subtitle: truncateRunes(d.SupportedLanguages, 160),
			Icon:     wire.NavIconChat,
		})
	}
	if d.DLCCount > 0 {
		dlcVal := t.storeUI.dlcCountOne
		if d.DLCCount > 1 {
			dlcVal = fmt.Sprintf(t.storeUI.dlcCountMany, d.DLCCount)
		}
		items = append(items, detailMetaRow("store-meta-dlc-"+id, t.storeUI.dlcLabel, dlcVal, wire.NavIconExtension))
	}
	return items
}

func storeSpecsSection(t *text, id string, d *richStoreDetail) *wire.Section {
	var items []wire.Component
	if features := formatStoreFeatures(t, d.Features, d.Categories); features != "" {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "store-meta-features-" + id,
			Title:    t.storeUI.features,
			Subtitle: truncateRunes(features, 400),
			Icon:     wire.NavIconStar,
		})
	}
	if d.SupportedLanguages != "" && utf8.RuneCountInString(d.SupportedLanguages) > 160 {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "store-meta-langs-full-" + id,
			Title:    t.storeUI.languages,
			Subtitle: truncateRunes(d.SupportedLanguages, 400),
			Icon:     wire.NavIconChat,
		})
	}
	if d.DLCCount > 0 {
		dlcVal := t.storeUI.dlcCountOne
		if d.DLCCount > 1 {
			dlcVal = fmt.Sprintf(t.storeUI.dlcCountMany, d.DLCCount)
		}
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "store-specs-dlc-" + id,
			Title:    t.storeUI.dlcLabel,
			Subtitle: t.storeUI.dlcHint,
			Value:    dlcVal,
			Icon:     wire.NavIconExtension,
		})
	}
	if len(items) == 0 {
		return nil
	}
	return &wire.Section{
		Key:   "store-specs",
		Title: t.storeUI.metadataSection,
		Icon:  wire.NavIconInfo,
		Items: items,
	}
}

func formatStoreFeatures(t *text, f *discoveryFeatures, categories []discoveryCategory) string {
	var labels []string
	add := func(label string) {
		if label != "" && !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	if f != nil {
		if f.SinglePlayer {
			add(t.storeUI.featSinglePlayer)
		}
		if f.Multiplayer {
			add(t.storeUI.featMultiplayer)
		}
		if f.OnlineCoop {
			add(t.storeUI.featOnlineCoop)
		}
		if f.LocalCoop {
			add(t.storeUI.featLocalCoop)
		}
		if f.Coop && !f.OnlineCoop && !f.LocalCoop {
			add(t.storeUI.featCoop)
		}
		switch f.Controller {
		case "full":
			add(t.storeUI.featControllerFull)
		case "partial":
			add(t.storeUI.featControllerPartial)
		}
	}
	for _, cat := range categories {
		switch cat.ID {
		case 22:
			add(t.storeUI.featAchievements)
		case 23:
			add(t.storeUI.featCloud)
		case 30:
			add(t.storeUI.featWorkshop)
		case 29:
			add(t.storeUI.featTradingCards)
		}
	}
	if len(labels) == 0 {
		for _, cat := range categories[:min(len(categories), 6)] {
			add(cat.Name)
		}
	}
	return strings.Join(labels, " · ")
}

func storePCRequirementsSection(t *text, id string, req storePCRequirements) *wire.Section {
	minText := strings.TrimSpace(req.Minimum)
	recText := strings.TrimSpace(req.Recommended)
	if minText == "" && recText == "" {
		return nil
	}
	var items []wire.Component
	if minText != "" {
		items = append(items,
			wire.Component{Type: wire.ComponentText, Key: "store-req-min-head-" + id, Text: t.storeUI.pcReqMinimum, Style: "headline"},
			wire.Component{Type: wire.ComponentText, Key: "store-req-min-body-" + id, Text: truncateRunes(minText, 1800), Style: "secondary"},
		)
	}
	if recText != "" {
		items = append(items,
			wire.Component{Type: wire.ComponentText, Key: "store-req-rec-head-" + id, Text: t.storeUI.pcReqRecommended, Style: "headline"},
			wire.Component{Type: wire.ComponentText, Key: "store-req-rec-body-" + id, Text: truncateRunes(recText, 1800), Style: "secondary"},
		)
	}
	return &wire.Section{
		Key:   "store-pc-reqs",
		Title: t.storeUI.pcReqSection,
		Icon:  wire.NavIconSettings,
		Items: items,
	}
}

func formatStorePlatforms(platforms []string) string {
	labels := make([]string, 0, len(platforms))
	for _, p := range platforms {
		switch p {
		case "windows":
			labels = append(labels, "Windows")
		case "macos":
			labels = append(labels, "macOS")
		case "linux":
			labels = append(labels, "Linux")
		}
	}
	return strings.Join(labels, " · ")
}

func (a *app) storeTargetAction(ctx context.Context, r *ext.UIRequest, t *text, st pageState) (*wire.ActionResult, error) {
	if st.AppID == 0 || st.From != storeSection {
		return nil, invalid(t.invalidAction)
	}
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	d := a.steamData

	targetScope := publicTargetScope
	country := d.publicStoreCountry()
	if d.setup != "" && st.TargetAccount != "" {
		return nil, invalid(t.wishTarget.accountChanged)
	}
	renderBack := func() *wire.View { return a.accountPage(ctx, d, t, st, false) }
	if d.setup == "" {
		if !validSteamID(st.TargetAccount) {
			return nil, invalid(t.invalidAction)
		}
		id, issue := d.confirmedAccountID(ctx, true)
		if issue != "" {
			return nil, &ext.Error{Code: string(issue), Message: t.message(issue, false)}
		}
		if id != st.TargetAccount {
			return nil, invalid(t.wishTarget.accountChanged)
		}
		targetScope = id
		country = d.storeCountry(ctx, id)
	}

	if r.Action == watchAddAction || r.Action == watchRemoveAction {
		if err := d.setPriceWatch(targetScope, st.AppID, storeCurrency(country), r.Action == watchAddAction); err != nil {
			return nil, &ext.Error{Code: string(problemWishlistTargetStore), Message: t.message(problemWishlistTargetStore, false)}
		}
		st.EditTarget = false
		return &wire.ActionResult{View: renderBack()}, nil
	}
	if r.Action == wishlistTargetClearAction {
		if issue := d.clearWishlistTarget(ctx, targetScope, st.AppID); issue != "" {
			return nil, &ext.Error{Code: string(issue), Message: t.message(issue, false)}
		}
		st.EditTarget = false
		return &wire.ActionResult{View: renderBack(), Toast: t.wishTarget.cleared}, nil
	}

	units, ok := market.ParseUnits(r.Values[wishlistTargetPriceField])
	if !ok {
		return nil, invalid(t.wishTarget.invalidPrice)
	}

	var price *storePrice
	if a.publicStore != nil {
		page := a.publicStore.fetchRichStorePage(ctx, st.AppID, country, t.storeLanguage, false)
		if page.Detail.Data != nil {
			price = page.Detail.Data.Price
		}
	}
	currency := wishlistTargetCurrency(price, country)
	if currency != st.TargetCurrency {
		return nil, invalid(t.wishTarget.currencyChanged)
	}

	now := time.Now().UTC()
	if a.publicStore != nil && a.publicStore.now != nil {
		now = a.publicStore.now().UTC()
	}
	target := WishlistTarget{AppID: st.AppID, Currency: currency, MaxUnits: units, UpdatedAt: now, Watched: r.Action == watchSaveAction}
	if issue := d.saveWishlistTarget(ctx, targetScope, target); issue != "" {
		return nil, &ext.Error{Code: string(issue), Message: t.message(issue, false)}
	}
	toast := fmt.Sprintf(t.wishTarget.savedToast, formatCurrencyAmount(currency, units))
	st.EditTarget = false
	return &wire.ActionResult{View: renderBack(), Toast: toast}, nil
}
