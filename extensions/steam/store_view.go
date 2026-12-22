package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	storeSection              = "store"
	setupGuideAction          = "setup-guide"
	storeClearSearchAction    = "store-clear-search"
	storeClearFiltersAction   = "store-clear-filters"
	storeCategoryAction       = "store-category"
	storeCategoryField        = "store_category"
	storePlatformAction       = "store-platform"
	storePlatformField        = "store_platform"
	storeTagAction            = "store-tag"
	storeTagField             = "store_tag"
	storeRegionalPricesAction = "store-regional-prices"
	storeAboutToggleAction    = "store-about-toggle"
	storeTabAction            = "store-tab"
	storeTabField             = "store_tab"
	storeTabModelKey          = "store_tab"
	storeTabOverview          = "overview"
	storeTabAbout             = "about"
	storeTabMedia             = "media"
	openStorePagePrefix       = "open-store-page-"

	storeCatSpecials    = "specials"
	storeCatTopSellers  = "top_sellers"
	storeCatComingSoon  = "coming_soon"
	storeCatNewReleases = "new_releases"
	storeCatFree        = "free"

	storePlatformAll     = "all"
	storePlatformWindows = "windows"
	storePlatformMacOS   = "macos"
	storePlatformLinux   = "linux"
	storePlatformDeck    = "steam_deck"

	storeTagAll       = "all"
	storeTagCoop      = "1685"
	storeTagRoguelike = "1716"
	storeTagRPG       = "122"
	storeTagIndie     = "492"

	storeAboutPreviewRunes = 1200
)

func validStoreCategory(v string) bool {
	switch v {
	case storeCatSpecials, storeCatTopSellers, storeCatComingSoon, storeCatNewReleases, storeCatFree:
		return true
	default:
		return false
	}
}

func validStorePlatform(v string) bool {
	switch v {
	case storePlatformAll, storePlatformWindows, storePlatformMacOS, storePlatformLinux, storePlatformDeck:
		return true
	default:
		return false
	}
}

func validStoreTag(v string) bool {
	switch v {
	case storeTagAll, storeTagCoop, storeTagRoguelike, storeTagRPG, storeTagIndie:
		return true
	default:
		return false
	}
}

func validStoreTab(v string) bool {
	switch v {
	case storeTabOverview, storeTabAbout, storeTabMedia:
		return true
	default:
		return false
	}
}

func normalizedStoreTab(v string) string {
	if validStoreTab(v) {
		return v
	}
	return storeTabOverview
}

func compactConnectSection(t *text, tab string) wire.Section {
	s := t.storeUI
	title, subtitle := s.connectTitle, s.connectSubtitle
	switch tab {
	case tabOverview:
		title, subtitle = t.tabs.overview, s.connectToday
	case tabLibrary:
		title, subtitle = t.tabs.library, s.connectLibrary
	case tabWishlist:
		title, subtitle = t.tabs.wishlist, t.guide.step2PublicDetail
	}
	return wire.Section{
		Title:     s.connectSection,
		Icon:      wire.NavIconShield,
		IconColor: "green",
		Footer:    t.message(problemSetup, false),
		Link:      &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh"}},
		Items: []wire.Component{
			{
				Type:     wire.ComponentHeader,
				Key:      "store-connect-header",
				Title:    title,
				Subtitle: subtitle,
				Badges: []wire.Badge{
					{Text: t.guide.zeroSession, Tone: wire.TonePositive},
					{Text: s.publicStoreBadge, Color: "blue"},
				},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "store-open-settings",
				Title:  t.guide.openSettings,
				Action: &wire.Action{ID: openSettingsAction},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "store-setup-guide",
				Title:  s.setupSteps,
				Action: &wire.Action{ID: setupGuideAction},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "store-refresh",
				Title:  t.refresh,
				Action: &wire.Action{ID: "refresh"},
			},
		},
	}
}

type storeOwnership struct {
	owned               map[uint32]struct{}
	wishlist            map[uint32]struct{}
	wishlistUnavailable bool
}

func (d *steamData) storeAccount(ctx context.Context) (profile reading[player], country, targetScope string) {
	if d.setup != "" {
		return reading[player]{}, d.publicStoreCountry(), publicTargetScope
	}
	profile = d.account(ctx, profileTTL, false)
	steamID, _ := d.wishlistID(profile)
	targetScope = publicTargetScope
	if validSteamID(steamID) {
		targetScope = steamID
	}
	return profile, d.storeCountry(ctx, steamID), targetScope
}

func (d *steamData) storeOwnership(ctx context.Context, profile reading[player], language string) (own storeOwnership) {
	if d.setup != "" {
		return own
	}
	var wishes reading[wishList]
	var lib reading[gameList]
	var reads sync.WaitGroup
	reads.Go(func() {
		wishes = d.wishlist(ctx, profile, language, false)
	})
	if d.hasKey() {
		reads.Go(func() {
			lib = d.ownedGames(ctx, profile, false)
		})
	}
	reads.Wait()

	own.wishlistUnavailable = wishes.Data == nil || wishes.Stale
	if wishes.Data != nil && len(wishes.Data.Items) > 0 {
		own.wishlist = make(map[uint32]struct{}, len(wishes.Data.Items))
		for _, item := range wishes.Data.Items {
			own.wishlist[item.AppID] = struct{}{}
		}
	}
	if lib.Data != nil {
		own.owned = make(map[uint32]struct{}, len(lib.Data.Games))
		for _, g := range lib.Data.Games {
			own.owned[g.AppID] = struct{}{}
		}
	}
	return own
}

func normalizedStoreCategory(v string) string {
	if validStoreCategory(v) {
		return v
	}
	return storeCatSpecials
}

func normalizedStorePlatform(v string) string {
	if validStorePlatform(v) {
		return v
	}
	return storePlatformAll
}

func normalizedStoreTag(v string) string {
	if validStoreTag(v) {
		return v
	}
	return storeTagAll
}

func (a *app) storeTabView(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	epoch := d.cache.disk.Generation()
	profile, country, scope := d.storeAccount(ctx)
	own := d.storeOwnership(ctx, profile, t.storeLanguage)
	var targets map[uint32]WishlistTarget
	if d.stores.targets != nil {
		targets, _ = d.stores.targets.List(scope)
	}
	view := &wire.View{
		Title: "Steam",
		Search: &wire.Search{
			Placeholder: t.storeUI.searchPlaceholder,
			Value:       st.StoreQuery,
			Action:      wire.Action{ID: "search"},
		},
		State: ext.EncodeState(st),
	}

	discoverySections, refreshAfter := a.buildStoreDiscoverySections(ctx, epoch, t, st, st.StoreQuery, country, targets, own, refresh, true)
	hasFilter := normalizedStorePlatform(st.StorePlatform) != storePlatformAll || normalizedStoreTag(st.StoreTag) != storeTagAll
	if st.StoreQuery == "" && !hasFilter {
		ct := collectionTextFor(t)
		discoverySections = append(discoverySections, wire.Section{
			Key:     "store-workspace",
			Title:   ct.workspaceSectionTitle,
			Icon:    wire.NavIconFolder,
			Columns: 2,
			Items: []wire.Component{
				a.workspaceCollectionEntryRow(d, t, "store-entry-collections", ct.discoverCollectionsSub),
				a.workspaceGuideEntryRow(d, t, "store-entry-guides", ct.discoverGuidesSub),
			},
		})
	}
	view.Sections = discoverySections
	view.RefreshAfter = refreshAfter
	return view
}

func (a *app) publicStoreHomeView(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	epoch := d.cache.disk.Generation()
	country := d.publicStoreCountry()
	view := &wire.View{
		Title: "Steam",
		Search: &wire.Search{
			Placeholder: t.storeUI.searchPlaceholder,
			Value:       st.Query,
			Action:      wire.Action{ID: "search"},
		},
		State: ext.EncodeState(st),
	}

	var targets map[uint32]WishlistTarget
	if d.stores.targets != nil {
		targets, _ = d.stores.targets.List(publicTargetScope)
	}
	var own storeOwnership

	sections := []wire.Section{compactConnectSection(t, tabStore)}
	discoverySections, refreshAfter := a.buildStoreDiscoverySections(ctx, epoch, t, st, st.Query, country, targets, own, refresh, false)
	hasFilter := normalizedStorePlatform(st.StorePlatform) != storePlatformAll || normalizedStoreTag(st.StoreTag) != storeTagAll
	if st.Query == "" && !hasFilter && len(discoverySections) > 0 {
		ct := collectionTextFor(t)
		discoverySections[0].Items = append(discoverySections[0].Items,
			wire.Component{Type: wire.ComponentDivider, Key: "store-workspace-divider"},
			a.workspaceCollectionEntryRow(d, t, "store-entry-collections", ct.discoverCollectionsSub),
			a.workspaceGuideEntryRow(d, t, "store-entry-guides", ct.discoverGuidesSub),
		)
	}
	view.Sections = append(sections, discoverySections...)
	view.RefreshAfter = refreshAfter
	return view
}

func storeCategorySegmented(t *text, active string) wire.Component {
	s := t.storeUI
	return wire.Component{
		Type:   wire.ComponentSegmented,
		Key:    "store-category",
		Name:   storeCategoryField,
		Value:  active,
		Action: &wire.Action{ID: storeCategoryAction},
		Choices: []wire.Choice{
			{Value: storeCatSpecials, Title: s.catSpecials},
			{Value: storeCatTopSellers, Title: s.catTopSellers},
			{Value: storeCatComingSoon, Title: s.catComingSoon},
			{Value: storeCatNewReleases, Title: s.catNewReleases},
			{Value: storeCatFree, Title: s.catFree},
		},
	}
}

func storePlatformSegmented(t *text, active string) wire.Component {
	s := t.storeUI
	return wire.Component{
		Type:   wire.ComponentSegmented,
		Key:    "store-platform",
		Name:   storePlatformField,
		Value:  active,
		Action: &wire.Action{ID: storePlatformAction},
		Choices: []wire.Choice{
			{Value: storePlatformAll, Title: s.platformAll},
			{Value: storePlatformWindows, Title: "Windows"},
			{Value: storePlatformMacOS, Title: "macOS"},
			{Value: storePlatformLinux, Title: "Linux"},
			{Value: storePlatformDeck, Title: s.platformDeck},
		},
	}
}

func storeTagSegmented(t *text, active string) wire.Component {
	s := t.storeUI
	return wire.Component{
		Type:   wire.ComponentSegmented,
		Key:    "store-tag",
		Name:   storeTagField,
		Value:  active,
		Action: &wire.Action{ID: storeTagAction},
		Choices: []wire.Choice{
			{Value: storeTagAll, Title: s.tagAll},
			{Value: storeTagCoop, Title: s.tagCoop},
			{Value: storeTagRoguelike, Title: s.tagRoguelike},
			{Value: storeTagRPG, Title: s.tagRPG},
			{Value: storeTagIndie, Title: s.tagIndie},
		},
	}
}

func storePlatformLabel(t *text, platform string) string {
	switch platform {
	case storePlatformWindows:
		return "Windows"
	case storePlatformMacOS:
		return "macOS"
	case storePlatformLinux:
		return "Linux"
	case storePlatformDeck:
		return t.storeUI.platformDeck
	default:
		return ""
	}
}

func storeTagLabel(t *text, tagID string) string {
	switch tagID {
	case storeTagCoop:
		return t.storeUI.tagCoop
	case storeTagRoguelike:
		return t.storeUI.tagRoguelike
	case storeTagRPG:
		return t.storeUI.tagRPG
	case storeTagIndie:
		return t.storeUI.tagIndie
	default:
		return ""
	}
}

func (a *app) buildStoreDiscoverySections(
	ctx context.Context,
	epoch uint64,
	t *text,
	st pageState,
	query, country string,
	targets map[uint32]WishlistTarget,
	own storeOwnership,
	refresh, showRefreshLink bool,
) ([]wire.Section, int) {
	cat := normalizedStoreCategory(st.StoreCategory)
	platform := normalizedStorePlatform(st.StorePlatform)
	tagID := normalizedStoreTag(st.StoreTag)
	hasFilter := platform != storePlatformAll || tagID != storeTagAll

	if query != "" || hasFilter {
		var searchRes reading[publicStoreSearchResult]
		if a.publicStore != nil {
			if hasFilter {
				searchRes = a.publicStore.fetchFilteredSearch(ctx, query, platform, tagID, country, t.storeLanguage, refresh)
			} else {
				searchRes = a.publicStore.fetchSearch(ctx, query, country, t.storeLanguage, refresh)
			}
		} else {
			searchRes = reading[publicStoreSearchResult]{Issue: problemNetwork}
		}
		if searchRes.Data != nil && a.images != nil {
			if len(searchRes.Data.Artwork) > 0 {
				a.images.recordArtworkAt(searchRes.Data.Artwork, epoch)
			} else if len(searchRes.Data.Items) > 0 {
				ids := make([]uint32, 0, len(searchRes.Data.Items))
				for _, item := range searchRes.Data.Items {
					ids = append(ids, item.AppID)
				}
				a.images.prewarmArtwork(ids, epoch)
			}
		}
		return []wire.Section{storeSearchSection(t, query, platform, tagID, searchRes, targets, own)}, 0
	}

	var highlights reading[publicStoreHighlights]
	if a.publicStore != nil {
		highlights = a.publicStore.fetchHighlights(ctx, country, t.storeLanguage, refresh)
	} else {
		highlights = reading[publicStoreHighlights]{Issue: problemNetwork}
	}
	if highlights.Data != nil && a.images != nil {
		a.images.recordArtworkAt(highlights.Data.Artwork, epoch)
	}

	var sections []wire.Section
	refreshAfter := 0
	hasAnyHighlights := highlights.Data != nil &&
		(len(highlights.Data.Specials) > 0 ||
			len(highlights.Data.TopSellers) > 0 ||
			len(highlights.Data.ComingSoon) > 0 ||
			len(highlights.Data.NewReleases) > 0 ||
			len(highlights.Data.FreeHighlights) > 0)

	if hasAnyHighlights {
		title, icon, iconColor, keyPrefix, items := storeCategoryBucket(t, cat, highlights.Data)
		sec := wire.Section{
			Title:     title,
			Icon:      icon,
			IconColor: iconColor,
			Footer:    t.message(highlights.Issue, highlights.Stale),
			Items: []wire.Component{
				storeCategorySegmented(t, cat),
				storePlatformSegmented(t, platform),
				storeTagSegmented(t, tagID),
				aiComposeRow(t, t.storeUI.recommend, gameRecommendAction),
				{Type: wire.ComponentDivider, Key: "store-browse-divider"},
			},
		}
		if showRefreshLink {
			sec.Link = &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh"}}
		}
		if len(items) == 0 {
			sec.Items = append(sec.Items, wire.Component{
				Type:      wire.ComponentEmpty,
				Key:       "store-category-empty",
				Title:     t.storeUI.categoryEmpty,
				Icon:      wire.NavIconInfo,
				IconColor: "gray",
			})
		} else {
			comingSoon := cat == storeCatComingSoon
			for _, item := range items {
				target, hasTarget := targets[item.AppID]
				sec.Items = append(sec.Items, publicStoreRow(t, keyPrefix, item, target, hasTarget, own, comingSoon))
			}
		}
		sections = append(sections, sec)
		refreshAfter = int(featuredHighlightsTTL.Seconds())
	} else {
		fallback := wire.Section{
			Title:     t.storeUI.highlightsSection,
			Icon:      wire.NavIconStar,
			IconColor: "blue",
			Items: []wire.Component{
				aiComposeRow(t, t.storeUI.recommend, gameRecommendAction),
				{
					Type:      wire.ComponentEmpty,
					Key:       "store-highlights-empty",
					Title:     t.storeUI.highlightsEmpty,
					Detail:    t.message(highlights.Issue, highlights.Stale),
					Icon:      wire.NavIconInfo,
					IconColor: "gray",
				},
				{
					Type:   wire.ComponentButton,
					Key:    "store-highlights-retry",
					Title:  t.storeUI.retry,
					Action: &wire.Action{ID: "refresh"},
				},
			},
		}
		sections = append(sections, fallback)
	}

	if cal := steamEventsCalendarSection(t, a.clock().UTC()); cal != nil {
		sections = append(sections, *cal)
	}
	return sections, refreshAfter
}

func storeCategoryBucket(t *text, cat string, h *publicStoreHighlights) (title, icon, iconColor, keyPrefix string, items []publicStoreItem) {
	switch cat {
	case storeCatTopSellers:
		return t.storeUI.topSellersSection, wire.NavIconStar, "blue", "store-top", h.TopSellers
	case storeCatComingSoon:
		return t.storeUI.comingSoonSection, wire.NavIconClock, "indigo", "store-soon", h.ComingSoon
	case storeCatNewReleases:
		return t.storeUI.newReleasesSection, wire.NavIconBolt, "amber", "store-new", h.NewReleases
	case storeCatFree:
		return t.storeUI.freeSection, wire.NavIconHeart, "green", "store-free", h.FreeHighlights
	default:
		return t.storeUI.specialsSection, wire.NavIconTag, "green", "store-special", h.Specials
	}
}

func steamEventsCalendarSection(t *text, now time.Time) *wire.Section {
	events := upcomingSteamEvents(now, 3)
	if len(events) == 0 {
		return nil
	}
	items := make([]wire.Component, 0, len(events))
	for _, ev := range events {
		icon := wire.NavIconTag
		iconColor := "amber"
		if ev.Kind == "next_fest" {
			icon = wire.NavIconCalendar
			iconColor = "indigo"
		}
		badge := &wire.Badge{Text: formatEventUpcomingBadge(t, ev.DaysUntilStart), Color: "blue"}
		if ev.Status == "active" {
			badge = &wire.Badge{Text: formatEventActiveBadge(t, ev.DaysRemaining), Tone: wire.TonePositive}
		}
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "store-event-" + ev.ID,
			Title:     formatSteamEventTitle(t, ev.steamEvent),
			Subtitle:  fmt.Sprintf("%s – %s (UTC)", ev.Start.UTC().Format(time.DateOnly), ev.End.UTC().Format(time.DateOnly)),
			Icon:      icon,
			IconColor: iconColor,
			Badge:     badge,
		})
	}
	return &wire.Section{
		Title:     t.storeUI.eventsSection,
		Icon:      wire.NavIconCalendar,
		IconColor: "amber",
		Footer:    t.storeUI.eventsFooter,
		Items:     items,
	}
}

func formatEventActiveBadge(t *text, days int) string {
	if days <= 1 {
		return t.storeUI.eventActiveOne
	}
	return fmt.Sprintf(t.storeUI.eventActiveMany, days)
}

func formatEventUpcomingBadge(t *text, days int) string {
	if days <= 1 {
		return t.storeUI.eventUpcomingOne
	}
	return fmt.Sprintf(t.storeUI.eventUpcomingMany, days)
}

func formatSteamEventTitle(t *text, ev steamEvent) string {
	parts := strings.Split(ev.ID, "-")
	year := ""
	if len(parts) > 0 && len(parts[len(parts)-1]) == 4 {
		year = parts[len(parts)-1]
	}
	if year == "" {
		year = strconv.Itoa(ev.Start.UTC().Year())
	}
	switch {
	case strings.HasPrefix(ev.ID, "spring-sale-"):
		return fmt.Sprintf(t.storeUI.eventSpringSale, year)
	case strings.HasPrefix(ev.ID, "summer-sale-"):
		return fmt.Sprintf(t.storeUI.eventSummerSale, year)
	case strings.HasPrefix(ev.ID, "autumn-sale-"):
		return fmt.Sprintf(t.storeUI.eventAutumnSale, year)
	case strings.HasPrefix(ev.ID, "winter-sale-"):
		return fmt.Sprintf(t.storeUI.eventWinterSale, year)
	case ev.Kind == "next_fest":
		if t.storeLanguage == "schinese" {
			return fmt.Sprintf(t.storeUI.eventNextFest, year, fmt.Sprintf("%d 月", int(ev.Start.UTC().Month())))
		}
		return fmt.Sprintf(t.storeUI.eventNextFest, ev.Start.UTC().Format("Jan"), year)
	default:
		return t.storeUI.eventFallbackSale
	}
}

func storeSearchSection(t *text, query, platform, tagID string, res reading[publicStoreSearchResult], targets map[uint32]WishlistTarget, own storeOwnership) wire.Section {
	hasFilter := platform != storePlatformAll || tagID != storeTagAll
	var title string
	if query != "" && !hasFilter {
		title = fmt.Sprintf(t.storeUI.searchSectionQuery, truncateRunes(query, 40))
	} else {
		var parts []string
		if query != "" {
			parts = append(parts, truncateRunes(query, 32))
		}
		if label := storePlatformLabel(t, platform); label != "" {
			parts = append(parts, label)
		}
		if label := storeTagLabel(t, tagID); label != "" {
			parts = append(parts, label)
		}
		if len(parts) == 0 {
			title = t.storeUI.searchSection
		} else {
			title = fmt.Sprintf(t.storeUI.filteredSectionTitle, strings.Join(parts, " · "))
		}
	}

	clearLabel := t.storeUI.clearSearch
	if hasFilter && query == "" {
		clearLabel = t.storeUI.resetFilters
	}
	emptyLabel := t.storeUI.noSearchResults
	if hasFilter {
		emptyLabel = t.storeUI.noFilterResults
	}

	section := wire.Section{
		Title:     title,
		Icon:      wire.NavIconList,
		IconColor: "blue",
		Footer:    t.message(res.Issue, res.Stale),
		Items: []wire.Component{
			storePlatformSegmented(t, platform),
			storeTagSegmented(t, tagID),
			aiComposeRow(t, t.storeUI.recommend, gameRecommendAction),
			{Type: wire.ComponentDivider, Key: "store-search-divider"},
		},
	}
	if res.Data == nil {
		section.Items = append(section.Items,
			wire.Component{
				Type:      wire.ComponentEmpty,
				Key:       "store-search-error",
				Title:     t.storeUI.searchUnavailable,
				Detail:    section.Footer,
				Icon:      wire.NavIconInfo,
				IconColor: "gray",
			},
			wire.Component{
				Type:   wire.ComponentButton,
				Key:    "store-search-retry",
				Title:  t.storeUI.retry,
				Action: &wire.Action{ID: "refresh"},
			},
			wire.Component{
				Type:   wire.ComponentButton,
				Key:    "store-search-clear",
				Title:  clearLabel,
				Action: &wire.Action{ID: storeClearSearchAction},
			},
		)
		section.Footer = ""
		return section
	}
	if len(res.Data.Items) == 0 {
		section.Items = append(section.Items,
			wire.Component{
				Type:      wire.ComponentEmpty,
				Key:       "store-search-empty",
				Title:     emptyLabel,
				Icon:      wire.NavIconInfo,
				IconColor: "gray",
			},
			wire.Component{
				Type:   wire.ComponentButton,
				Key:    "store-search-clear",
				Title:  clearLabel,
				Action: &wire.Action{ID: storeClearSearchAction},
			},
		)
		return section
	}
	for _, item := range res.Data.Items {
		target, hasTarget := targets[item.AppID]
		section.Items = append(section.Items, publicStoreRow(t, "store-search", item, target, hasTarget, own, false))
	}
	section.Items = append(section.Items, wire.Component{
		Type:   wire.ComponentButton,
		Key:    "store-search-clear",
		Title:  clearLabel,
		Action: &wire.Action{ID: storeClearSearchAction},
	})
	return section
}

func publicStoreRow(t *text, keyPrefix string, item publicStoreItem, target WishlistTarget, hasTarget bool, own storeOwnership, comingSoon bool) wire.Component {
	id := appIDText(item.AppID)
	row := wire.Component{
		Type:      wire.ComponentRow,
		Key:       keyPrefix + "-" + id,
		Title:     truncateRunes(t.gameName(item.AppID, item.Name), 80),
		Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(item.AppID), Aspect: wire.ThumbnailAspectWide},
		Action:    &wire.Action{ID: storeSection + "-game-" + id},
	}
	switch {
	case item.Price != nil:
		row.Value = item.Price.FinalFormatted
		if row.Value == "" {
			row.Value = formatCurrencyAmount(item.Price.Currency, item.Price.Final)
		}
		if item.Price.DiscountPercent > 0 {
			row.Badge = &wire.Badge{Text: fmt.Sprintf("-%d%%", item.Price.DiscountPercent), Tone: wire.TonePositive}
			if item.OriginalUnits > item.Price.Final {
				row.Subtitle = fmt.Sprintf(t.wishTarget.wasPriceDiscount, formatCurrencyAmount(item.Price.Currency, item.OriginalUnits), item.Price.DiscountPercent)
			}
		}
	case item.IsFree:
		row.Value = t.freeToPlay
		row.Badge = &wire.Badge{Text: t.freeBadge, Tone: wire.TonePositive}
	case comingSoon:
		row.Badge = &wire.Badge{Text: t.wishTarget.comingSoon, Color: "indigo"}
	}

	targetMet := false
	if hasTarget && target.MaxUnits > 0 {
		targetHint := t.targetHint(target, item.Price)
		if target.MetBy(item.Price) {
			targetMet = true
			row.Badge = &wire.Badge{Text: t.wishTarget.metBadge, Tone: wire.TonePositive}
			if item.Price != nil && item.Price.DiscountPercent > 0 {
				row.Subtitle = fmt.Sprintf(t.discount, item.Price.DiscountPercent) + " · " + targetHint
			} else {
				row.Subtitle = targetHint
			}
		} else if row.Subtitle == "" {
			row.Subtitle = targetHint
		} else {
			row.Subtitle += " · " + targetHint
		}
	}

	if _, isOwned := own.owned[item.AppID]; isOwned {
		if item.Price != nil && item.Price.DiscountPercent > 0 && row.Subtitle == "" {
			row.Subtitle = fmt.Sprintf(t.discount, item.Price.DiscountPercent)
		}
		row.Badge = &wire.Badge{Text: t.storeUI.inLibraryBadge, Color: "blue"}
	} else if _, isWish := own.wishlist[item.AppID]; isWish {
		if targetMet {
			row.Subtitle = t.storeUI.onWishlistBadge + " · " + row.Subtitle
		} else {
			if item.Price != nil && item.Price.DiscountPercent > 0 && row.Subtitle == "" {
				row.Subtitle = fmt.Sprintf(t.discount, item.Price.DiscountPercent)
			}
			row.Badge = &wire.Badge{Text: t.storeUI.onWishlistBadge, Color: "indigo"}
		}
	}
	return row
}
