package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (a *app) page(ctx context.Context, t *text, st pageState, refresh bool) *wire.View {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	return a.accountPage(ctx, a.steamData, t, st, refresh)
}

func workspaceTabs(t *text, activeTab string) *wire.Tabs {
	items := []wire.Tab{
		{Value: tabOverview, Title: t.tabs.overview},
		{Value: tabLibrary, Title: t.tabs.library},
		{Value: tabWishlist, Title: t.tabs.wishlist},
		{Value: tabStore, Title: t.tabs.store},
	}
	return &wire.Tabs{
		Name:   tabField,
		Value:  activeTab,
		Items:  items,
		Action: wire.Action{ID: tabAction},
	}
}

func guideShortcuts(t *text) []wire.Component {
	return []wire.Component{button(t.topics.legacyHubBtn, topicsAction), button(t.topics.openMahjongHubBtn, openTopicPrefix+appIDText(mahjongSoulAppID))}
}

func viewHasAction(view *wire.View, actionID string) bool {
	if view == nil {
		return false
	}
	for _, sec := range view.Sections {
		if sec.Link != nil && sec.Link.Action.ID == actionID {
			return true
		}
		for _, item := range sec.Items {
			if item.Action != nil && item.Action.ID == actionID {
				return true
			}
		}
	}
	return false
}

func (a *app) accountPage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	ctx = context.WithValue(ctx, viewReadKey{}, true)
	switch {
	case st.Storage:
		return a.storagePage(t, st, "")
	case st.Collections:
		return a.collectionsPage(ctx, d, t, st, refresh)
	case st.Mahjong:
		return a.mahjongPage(d, t, st, false)
	case st.GuideHub || st.GuideAppID != 0:
		return a.guideWorkspacePage(ctx, d, t, st, refresh)
	case st.TopicAppID != 0:
		return a.topicDetailPage(ctx, d, t, st)
	case st.SetupGuide && d.setup == problemSetup:
		return setupGuideView(t, ext.EncodeState(st), true)
	}
	st.SetupGuide = false
	st.BacklogAccount, st.TargetAccount, st.TargetCurrency = "", "", ""
	switch {
	case st.AppID != 0 && st.From == storeSection:
		return a.publicStoreGameDetailView(ctx, d, t, st, refresh)
	case st.Tab == tabTopics && st.AppID == 0:
		return a.topicsTab(d, t, st, d.keyReadIssue() != "")
	case d.setup != "" && d.setup != problemSetup:
		return unavailablePage(t, d.setup)
	case st.News:
		return a.gameNewsPage(ctx, d, t, st)
	case st.Tonight:
		return a.tonightPage(ctx, d, t, st, refresh)
	case st.FriendCoopID != "" || st.CoopPicking:
		return a.friendCoopPage(ctx, d, t, st, refresh)
	case st.AppID != 0 && st.From == wishSection:
		return a.wishlistDetail(ctx, d, t, st, refresh)
	case st.AppID != 0:
		return a.gameDetail(ctx, d, t, st, refresh)
	}

	if st.Tab == tabInsights {
		if d.keyReadIssue() == "" {
			return a.insightsTab(ctx, d, t, st, refresh)
		}
		st.Tab = tabLibrary
	}
	view := a.workspacePage(ctx, d, t, st, refresh)
	view.Tabs = workspaceTabs(t, st.Tab)
	if view.State == "" {
		view.State = ext.EncodeState(st)
	}
	switch st.Tab {
	case tabOverview:
		if len(view.Sections) > 0 && !viewHasAction(view, guideHubAction) {
			view.Sections[0].Items = append(view.Sections[0].Items, button(guideTextFor(t).entryButton, guideHubAction))
		}
		if len(view.Sections) > 0 && !viewHasAction(view, topicsAction) {
			view.Sections[0].Items = append(view.Sections[0].Items, guideShortcuts(t)...)
		}
		if len(view.Sections) > 0 && !viewHasAction(view, collectionsAction) {
			view.Sections[0].Items = append(view.Sections[0].Items, button(collectionTextFor(t).todayShortcut, collectionsAction))
		}
	case tabLibrary:
		mgmtItems := a.libraryCollectionsItems(d, t)
		mgmtItems = append(mgmtItems, button(guideTextFor(t).entryButton, guideHubAction))
		mgmtItems = append(mgmtItems, guideShortcuts(t)...)
		mgmtItems = append(mgmtItems, button(t.storage.title, storageAction))
		view.Sections = append(view.Sections, wire.Section{
			Key: "library-management", Title: t.tabs.settings, Icon: wire.NavIconSettings, Columns: 2,
			Link:  &wire.SectionLink{Title: t.guide.openSettings, Action: wire.Action{ID: openSettingsAction}},
			Items: mgmtItems,
		})
	}
	return view
}

func (a *app) workspacePage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	if d.setup == problemSetup {
		if st.Tab == tabStore {
			return a.publicStoreHomeView(ctx, d, t, st, refresh)
		}
		if st.Tab == tabWishlist {
			return a.wishlistTab(ctx, d, t, st, refresh, true)
		}
		return &wire.View{Title: "Steam", Sections: []wire.Section{compactConnectSection(t, st.Tab)}}
	}
	switch st.Tab {
	case tabLibrary:
		if !d.hasKey() {
			return &wire.View{Title: "Steam", Sections: []wire.Section{publicOverviewSection(t)}}
		}
		return a.libraryTab(ctx, d, t, st, refresh)
	case tabStore:
		return a.storeTabView(ctx, d, t, st, refresh)
	case tabWishlist:
		return a.wishlistTab(ctx, d, t, st, refresh, !d.hasKey())
	default:
		if d.hasKey() {
			return a.overviewTab(ctx, d, t, st, refresh)
		}
		epoch := d.cache.disk.Generation()
		p := reading[player]{Issue: problemKeyRequired}
		wishes, wishCountry := d.wishlistWithCountry(ctx, p, t.storeLanguage, refresh)
		var wishTargets map[uint32]WishlistTarget
		var wishHistories map[uint32]PriceHistory
		if wishes.Data != nil {
			if steamID, issue := d.wishlistID(p); issue == "" {
				wishTargets, _ = d.effectiveWishlistTargetsForView(steamID, wishCountry, wishes.Data.Items)
				wishHistories = d.wishlistPriceHistories(steamID, wishCountry, wishes.Data.Items)
			}
		}
		pubIntro := publicOverviewSection(t)
		pubIntro.Span = wire.SectionSpanFull
		sections := []wire.Section{
			pubIntro,
		}
		if spotlight, ids := wishlistDealsSpotlightSection(t, wishes, wishTargets, wishHistories, d.wishlistNow()); spotlight != nil {
			spotlight.Span = wire.SectionSpanFull
			sections = append(sections, *spotlight)
			if a.images != nil && len(ids) > 0 {
				a.images.prewarmArtwork(ids, epoch)
			}
		} else {
			wlSec := wishlistSection(t, wishes, &st, wishTargets)
			wlSec.Span = wire.SectionSpanFull
			sections = append(sections, wlSec)
		}
		return &wire.View{
			Title:        "Steam",
			Layout:       wire.LayoutColumns,
			Sections:     sections,
			State:        ext.EncodeState(st),
			RefreshAfter: int(wishlistTTL.Seconds()),
		}
	}
}

func (a *app) libraryTab(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	epoch := d.cache.disk.Generation()
	p := d.account(ctx, profileTTL, refresh)
	if p.Data == nil {
		return unavailablePage(t, p.Issue)
	}
	if !p.Data.Public {
		return a.privateProfileTabView(t, p, st)
	}

	var lib, recent reading[gameList]
	var reads sync.WaitGroup
	reads.Go(func() { lib = d.ownedGames(ctx, p, refresh) })
	reads.Go(func() { recent = d.recentGames(ctx, p, refresh) })
	reads.Wait()

	var entries map[uint32]BacklogEntry
	var backlogIssue problem
	if lib.Data != nil {
		entries, backlogIssue = a.backlogEntries(d, p)
	}

	library, visibleGames := gamesSection(t, librarySection, lib, &st, entries)
	library.Key = "library-games"
	library.Columns = 2
	library.Link = &wire.SectionLink{Title: t.tonight.title, Action: wire.Action{ID: tonightAction}}

	if a.images != nil && len(visibleGames) > 0 {
		ids := make([]uint32, 0, len(visibleGames))
		for _, g := range visibleGames {
			ids = append(ids, g.AppID)
		}
		a.images.prewarmArtwork(ids, epoch)
	}

	sections := []wire.Section{
		library,
	}
	if lib.Data != nil {
		backlog := backlogSection(t, lib.Data, recent, entries, backlogIssue)
		backlog.Key = "library-backlog"
		backlog.Items = append(backlog.Items,
			a.backlogCollectionRow(d, t, "library-entry-backlog-plan"),
			libraryAchievementRouteRow(t, entries),
			button(t.tabs.insights, recapAction),
		)
		sections = append(sections, backlog)
	}

	return &wire.View{
		Title: "Steam",
		Search: &wire.Search{
			Placeholder: t.search,
			Value:       st.Query,
			Action:      wire.Action{ID: "search"},
		},
		Filter: &wire.Filter{
			Name: "order", Title: t.sort, Value: st.Sort, Action: wire.Action{ID: "sort"},
			Choices: []wire.Choice{
				{Value: sortPlaytime, Title: t.byPlaytime},
				{Value: sortLastPlayed, Title: t.byLastPlayed},
				{Value: sortName, Title: t.byName},
			},
		},
		Sections:     sections,
		State:        ext.EncodeState(st),
		RefreshAfter: int(libraryTTL.Seconds()),
	}
}

func (a *app) wishlistTab(ctx context.Context, d *steamData, t *text, st pageState, refresh, publicOnly bool) *wire.View {
	epoch := d.cache.disk.Generation()
	var p reading[player]
	if publicOnly {
		p = reading[player]{Issue: problemKeyRequired}
	} else {
		p = d.account(ctx, profileTTL, refresh)
		if p.Data == nil {
			return unavailablePage(t, p.Issue)
		}
		if !p.Data.Public {
			return a.privateProfileTabView(t, p, st)
		}
	}

	var wishes reading[wishList]
	steamID, wishCountry := publicTargetScope, d.publicStoreCountry()
	if d.setup == "" {
		steamID, _ = d.wishlistID(p)
		wishes, wishCountry = d.wishlistWithCountry(ctx, p, t.storeLanguage, refresh)
	}
	var watches reading[wishList]
	if d.setup == problemSetup || d.canObserve(steamID, p) {
		watches = d.localWatches(ctx, steamID, wishCountry, t.storeLanguage, p, wishes, refresh)
	}
	var items []wishItem
	if wishes.Data != nil {
		items = wishes.Data.Items
	}
	if watches.Data != nil {
		items = slices.Concat(items, watches.Data.Items)
		if validSteamID(steamID) && !watches.Stale && !watches.At.IsZero() {
			_ = d.stores.prices.Observe(steamID, wishCountry, watches.At, wishlistQuotes(watches.Data))
		}
	}
	wishTargets, _ := d.effectiveWishlistTargetsForView(steamID, wishCountry, items)
	histories := d.wishlistPriceHistories(steamID, wishCountry, items)

	now := d.wishlistNow()
	wl, visibleIDs := wishlistTabListSection(t, wishes, &st, wishTargets, histories, now)
	if d.setup == problemSetup {
		wl = compactConnectSection(t, tabWishlist)
	}
	wl.Link = &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh"}}

	var sections []wire.Section
	var artworkIDs []uint32
	saleListAttached := false
	if st.WishFilter == wishFilterAll && st.WishPage == 0 {
		if radar, ids := wishlistDealRadarSection(t, wishes, wishTargets, histories, now); radar != nil {
			if !st.SaleOpen {
				radar.Items = append(radar.Items, a.wishlistSaleCollectionButton(d, t))
				saleListAttached = true
			}
			sections = append(sections, *radar)
			artworkIDs = append(artworkIDs, ids...)
		}
	}
	st.WatchScope = ""
	if st.SaleOpen {
		saleSec := saleBudgetSection(t, &st, storeCurrency(wishCountry), wishTargets, histories, now, wishes, watches)
		saleSec.Items = append(saleSec.Items, a.wishlistSaleCollectionRow(d, t))
		saleListAttached = true
		sections = append(sections, saleSec)
	}
	if watches.Data != nil {
		st.WatchScope = steamID
		if d.setup == "" {
			wl.Title = "Steam " + t.wishlist
		}
		sections = append(sections, watchSection(t, watches, &st, wishTargets, histories, d.setup == "" && d.config.AllowsInboxEvents(), now))
	} else if watches.Issue != "" {
		wl.Footer = joinText(wl.Footer, t.message(watches.Issue, false))
	}
	if !st.SaleOpen && len(items) > 0 {
		title := t.sale.title + " · " + storeCurrency(wishCountry)
		if len(sections) > 0 {
			sections[0].Link = &wire.SectionLink{Title: title, Action: wire.Action{ID: saleToggleAction}}
		} else {
			wl.Items = append(wl.Items, button(title, saleToggleAction))
		}
	}
	if !saleListAttached && st.WishFilter == wishFilterAll && st.WishPage == 0 {
		wl.Items = append(wl.Items, a.wishlistSaleCollectionButton(d, t))
	}
	sections = append(sections, wl)
	if st.WishPage > 0 || st.WishFilter != wishFilterAll {
		artworkIDs = append(artworkIDs, visibleIDs...)
	}
	if a.images != nil && len(artworkIDs) > 0 {
		a.images.prewarmArtwork(artworkIDs, epoch)
	}

	return &wire.View{
		Title:        "Steam",
		Sections:     sections,
		State:        ext.EncodeState(st),
		RefreshAfter: int(wishlistTTL.Seconds()),
	}
}

func libraryAchievementRouteRow(t *text, entries map[uint32]BacklogEntry) wire.Component {
	ct := collectionTextFor(t)
	pinnedGames, pinnedTargets := 0, 0
	for _, entry := range entries {
		if n := len(entry.PinnedAchievements); n > 0 {
			pinnedGames++
			pinnedTargets += n
		}
	}
	sub := ct.achRouteEmptySub
	var badge *wire.Badge
	if pinnedTargets > 0 {
		sub = fmt.Sprintf(ct.achRouteActiveFmt, pinnedGames, pinnedTargets)
		badge = &wire.Badge{Text: fmt.Sprintf(ct.achRouteBadgeFmt, pinnedTargets), Tone: wire.TonePositive}
	}
	return wire.Component{
		Type:      wire.ComponentRow,
		Key:       "library-entry-achievement-route",
		Title:     ct.achRouteEntryTitle,
		Subtitle:  sub,
		Icon:      wire.NavIconStar,
		IconColor: wire.ColorAmber,
		Badge:     badge,
		Action:    &wire.Action{ID: openAchievementsAction},
	}
}

func (a *app) privateProfileTabView(t *text, p reading[player], st pageState) *wire.View {
	name := p.Data.Name
	if name == "" {
		name = t.status
	}
	header := wire.Component{
		Type:     wire.ComponentHeader,
		Title:    name,
		Subtitle: t.presence(p.Data),
		Avatar:   playerAvatar(p.Data, name),
		Badges:   []wire.Badge{{Text: t.guide.privateBadge, Tone: wire.ToneCaution}},
	}
	profile := wire.Section{
		Title:  t.overview,
		Footer: t.message(p.Issue, p.Stale),
		Items:  []wire.Component{header},
	}
	return &wire.View{
		Title:    "Steam",
		State:    ext.EncodeState(st),
		Sections: []wire.Section{profile, privacyRecoverySection(t, problemPrivate, "private-overview", true)},
	}
}

func (a *app) gameNewsPage(ctx context.Context, d *steamData, t *text, st pageState) *wire.View {
	epoch := d.cache.disk.Generation()
	options := gameNewsOptions{
		limit:        newsPageLimit,
		gamesLimit:   defaultNewsGames,
		officialOnly: true,
		summary:      d.config.TokenConfig.AllowsPatchNotesSummary(),
	}
	news := a.accountGameNews(ctx, d, t, options)
	navSection := wire.Section{Items: []wire.Component{button(t.back, "back")}}
	if news.Available && len(news.Updates) == 0 {
		navSection.Items = append(navSection.Items, emptyWithIcon(t.noRecentNews, wire.NavIconDoc))
	}
	seen := make(map[string]bool)
	for _, warning := range news.Warnings {
		if !seen[warning.Message] {
			navSection.Footer = joinText(navSection.Footer, warning.Message)
			seen[warning.Message] = true
		}
	}

	sections := []wire.Section{navSection}
	var artworkIDs []uint32
	for _, item := range news.Updates {
		artworkIDs = append(artworkIDs, item.AppID)
		date := time.Unix(item.Date, 0).UTC().Format(time.DateOnly)
		gameTitle := t.gameName(item.AppID, item.GameName)
		subtitle := date
		if item.Label != "" {
			subtitle = date + " · " + item.Label
		}
		cardItems := []wire.Component{{
			Type:      wire.ComponentRow,
			Key:       "news-game-" + item.GID,
			Title:     gameTitle,
			Subtitle:  subtitle,
			Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(item.AppID), Aspect: wire.ThumbnailAspectWide},
		}}
		if news.SummaryEnabled && item.Excerpt != "" {
			cardItems = append(cardItems, wire.Component{
				Type:  wire.ComponentText,
				Key:   "news-excerpt-" + item.GID,
				Text:  truncateRunes(item.Excerpt, 320),
				Style: "secondary",
			})
		}
		if item.URL != "" {
			cardItems = append(cardItems, wire.Component{
				Type:  wire.ComponentLink,
				Key:   item.GID,
				URL:   item.URL,
				Title: item.Title,
			})
		} else {
			cardItems = append(cardItems, wire.Component{
				Type: wire.ComponentText,
				Key:  "news-title-" + item.GID,
				Text: item.Title,
			})
		}
		sections = append(sections, wire.Section{Items: cardItems})
	}
	if a.images != nil && len(artworkIDs) > 0 {
		a.images.prewarmArtwork(artworkIDs, epoch)
	}
	return &wire.View{Title: t.recentNews, State: ext.EncodeState(st), Sections: sections}
}

func (a *app) card(ctx context.Context, r *ext.UIRequest) (view *wire.View, err error) {
	defer func() { a.images.applyArtwork(view) }()
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	ctx = context.WithValue(ctx, viewReadKey{}, true)
	t := a.viewText(r)
	s := a.snapshot(ctx, t.storeLanguage, false, false)
	issue := s.player.Issue
	if issue == "" && s.player.Data != nil && !s.player.Data.Public {
		issue = problemPrivate
	}
	if issue == problemKeyRequired {
		section := wire.Section{
			Footer: t.guide.cardPublicFooter,
			Items: []wire.Component{{Type: wire.ComponentStatGrid, Stats: []wire.Stat{
				{Label: t.discounted, Value: discountValue(t, s.wishlist), Detail: t.message(s.wishlist.Issue, s.wishlist.Stale)},
			}}},
		}
		return &wire.View{Title: t.overview, Sections: []wire.Section{section}, RefreshAfter: int(wishlistTTL.Seconds())}, nil
	}
	if card := compactIssueCard(t, issue, s.player.Data); card != nil {
		return card, nil
	}
	identity := wire.Component{Type: wire.ComponentText, Text: t.presence(s.player.Data)}
	if p := s.player.Data; p != nil {
		name := p.Name
		if name == "" {
			name = t.status
		}
		identity = wire.Component{
			Type:     wire.ComponentRow,
			Title:    name,
			Subtitle: t.presence(p),
			Avatar:   playerAvatar(p, name),
		}
		if p.Playing != "" || p.PlayApp != 0 {
			identity.Badge = &wire.Badge{Text: t.inGameBadge, Tone: wire.TonePositive}
		}
	}
	section := wire.Section{
		Footer: t.message(issue, s.player.Stale),
		Items: []wire.Component{
			identity,
			{Type: wire.ComponentStatGrid, Stats: []wire.Stat{
				{Label: t.recentTime, Value: recentValue(t, s.recent), Detail: t.message(s.recent.Issue, s.recent.Stale)},
				{Label: t.discounted, Value: discountValue(t, s.wishlist), Detail: t.message(s.wishlist.Issue, s.wishlist.Stale)},
			}},
		},
	}
	return &wire.View{Title: t.overview, Sections: []wire.Section{section}, RefreshAfter: int(presenceTTL.Seconds())}, nil
}

func recentValue(t *text, r reading[gameList]) string {
	if r.Data == nil {
		return "—"
	}
	return t.playtime(r.Data.Playtime2Weeks)
}

func countValue(list *gameList) string {
	if list == nil {
		return "—"
	}
	return strconv.Itoa(list.Total)
}

func discountValue(t *text, r reading[wishList]) string {
	if r.Data == nil || (r.Data.Total > 0 && r.Data.Checked == 0) {
		return "—"
	}
	if r.Data.Checked < r.Data.Total {
		return fmt.Sprintf(t.atLeast, r.Data.Discounted)
	}
	return strconv.Itoa(r.Data.Discounted)
}

func backlogBadge(t *text, status BacklogStatus) *wire.Badge {
	label := t.backlog.statuses[status]
	if label == "" {
		return nil
	}
	badge := &wire.Badge{Text: label}
	switch status {
	case BacklogPlaying, BacklogCompleted:
		badge.Tone = wire.TonePositive
	case BacklogPaused:
		badge.Tone = wire.ToneCaution
	}
	return badge
}

func formatRatingStars(rating int) string {
	if rating < 1 || rating > maxBacklogRating {
		return ""
	}
	return fmt.Sprintf("★ %d", rating)
}

func ratingBadge(rating int) *wire.Badge {
	label := formatRatingStars(rating)
	if label == "" {
		return nil
	}
	badge := &wire.Badge{Text: label}
	switch {
	case rating >= 4:
		badge.Tone = wire.TonePositive
	case rating <= 2:
		badge.Tone = wire.ToneCaution
	}
	return badge
}

func recentGallerySection(t *text, r reading[gameList], st *pageState, entries map[uint32]BacklogEntry, playingApp uint32, libraryShowsPrivacy bool) wire.Section {
	section := wire.Section{Title: t.recent, Footer: t.message(r.Issue, r.Stale)}
	if r.Data == nil {
		if r.Issue == problemGameDetails {
			if libraryShowsPrivacy {
				section.Items, section.Footer = []wire.Component{{
					Type:      wire.ComponentEmpty,
					Key:       "recent-privacy-hint",
					Title:     section.Footer,
					Detail:    t.guide.gameDetailsCompactHint,
					Icon:      wire.NavIconLock,
					IconColor: "amber",
				}}, ""
			} else {
				section.Items = privacyChecklistItems(t, "recent-privacy")
			}
			return section
		}
		section.Items, section.Footer = []wire.Component{empty(section.Footer)}, ""
		return section
	}
	games := r.Data.Games
	if len(games) == 0 {
		section.Items = []wire.Component{empty(t.noRecent)}
		return section
	}
	start, end := window(len(games), &st.RecentPage)
	tiles := make([]wire.Tile, 0, end-start)
	for _, game := range games[start:end] {
		id := appIDText(game.AppID)
		tile := wire.Tile{
			Key:      recentSection + "-" + id,
			Title:    truncateRunes(t.gameName(game.AppID, game.Name), 40),
			Subtitle: truncateRunes(t.totalTime+" · "+t.playtime(uint64(game.PlaytimeForever)), 80),
			Value:    truncateRunes(t.recentTime+" · "+t.playtime(uint64(game.Playtime2Weeks)), 40),
			Image:    &wire.ImageSource{Ref: appHeaderRef(game.AppID)},
			Action:   &wire.Action{ID: recentSection + "-game-" + id},
		}
		if badge := backlogBadge(t, entries[game.AppID].Status); badge != nil {
			tile.Badge = badge
		} else if playingApp != 0 && playingApp == game.AppID {
			tile.Badge = &wire.Badge{Text: t.inGameBadge, Tone: wire.TonePositive}
		} else if badge := ratingBadge(entries[game.AppID].Rating); badge != nil {
			tile.Badge = badge
		}
		tiles = append(tiles, tile)
	}
	maxCols := 3
	if len(tiles) <= 2 {
		maxCols = 2
	}
	section.Items = append(section.Items, wire.Component{
		Type:       wire.ComponentGrid,
		Key:        "recent-gallery",
		Tiles:      tiles,
		MaxColumns: maxCols,
	})
	addPager(t, &section, recentSection, start, end, len(games))
	if r.Data.Truncated {
		section.Footer = joinText(section.Footer, fmt.Sprintf(t.capped, len(r.Data.Games), r.Data.Total))
	}
	return section
}

func hasActiveLibraryFilters(st *pageState) bool {
	return st.Query != "" ||
		st.PlayStatus != playStatusAll ||
		st.BacklogFilter != backlogFilterAll ||
		st.RatingFilter != ratingFilterAll ||
		st.TagFilter != ""
}

func libraryEmptyMessage(t *text, st *pageState) string {
	extraFilters := st.BacklogFilter != backlogFilterAll || st.RatingFilter != ratingFilterAll || st.TagFilter != ""
	switch {
	case extraFilters:
		return t.noFilteredMatches
	case st.Query != "" && st.PlayStatus != playStatusAll:
		return t.noFilteredMatches
	case st.Query != "":
		return t.noMatches
	case st.PlayStatus == playStatusPlayed:
		return t.noPlayedGames
	case st.PlayStatus == playStatusUnplayed:
		return t.noUnplayedGames
	default:
		return t.noGames
	}
}

func gamesSection(t *text, kind string, r reading[gameList], st *pageState, entries map[uint32]BacklogEntry) (wire.Section, []game) {
	title, emptyMessage, sectionIcon := t.recent, t.noRecent, wire.NavIconClock
	index := &st.RecentPage
	if kind == librarySection {
		title, emptyMessage, sectionIcon, index = t.library, libraryEmptyMessage(t, st), wire.NavIconList, &st.LibraryPage
	}
	section := wire.Section{Title: title, Icon: sectionIcon, Footer: t.message(r.Issue, r.Stale)}
	if r.Data == nil {
		if r.Issue == problemGameDetails {
			section.Items = privacyChecklistItems(t, kind+"-privacy")
			return section, nil
		}
		section.Items, section.Footer = []wire.Component{emptyWithIcon(section.Footer, wire.NavIconInfo)}, ""
		return section, nil
	}
	games := r.Data.Games
	if kind == librarySection {
		if len(r.Data.Games) > 0 || hasActiveLibraryFilters(st) {
			f := t.libraryFilters
			section.Items = append(section.Items,
				wire.Component{
					Type:   wire.ComponentSegmented,
					Key:    "library-play-status",
					Name:   playStatusField,
					Value:  st.PlayStatus,
					Action: &wire.Action{ID: playStatusAction},
					Choices: []wire.Choice{
						{Value: playStatusAll, Title: t.playStatusAll},
						{Value: playStatusPlayed, Title: t.playStatusPlayed},
						{Value: playStatusUnplayed, Title: t.playStatusUnplayed},
					},
				},
				wire.Component{
					Type:   wire.ComponentSegmented,
					Key:    "library-rating-filter",
					Name:   ratingFilterField,
					Value:  st.RatingFilter,
					Action: &wire.Action{ID: ratingFilterAction},
					Choices: []wire.Choice{
						{Value: ratingFilterAll, Title: f.ratingAll},
						{Value: ratingFilterRated, Title: f.ratingRated},
						{Value: ratingFilter4Plus, Title: f.rating4Plus},
					},
				},
				wire.Component{
					Type:  wire.ComponentField,
					Key:   "library-backlog-filter",
					Kind:  wire.FieldKindChoice,
					Label: f.backlogLabel,
					Name:  backlogFilterField,
					Value: st.BacklogFilter,
					Choices: []wire.Choice{
						{Value: backlogFilterAll, Title: f.backlogAll},
						{Value: backlogFilterPlaying, Title: f.backlogPlaying},
						{Value: backlogFilterCompleted, Title: f.backlogCompleted},
						{Value: backlogFilterPaused, Title: f.backlogPaused},
						{Value: backlogFilterWant, Title: f.backlogWant},
						{Value: backlogFilterUnmarked, Title: f.backlogUnmarked},
					},
				},
			)
			tags := collectLibraryTags(r.Data.Games, entries)
			if len(tags) > 0 || st.TagFilter != "" {
				tagChoices := make([]wire.Choice, 0, len(tags)+2)
				tagChoices = append(tagChoices, wire.Choice{Value: "", Title: f.tagAll})
				hasSelected := st.TagFilter == ""
				for _, tag := range tags {
					tagChoices = append(tagChoices, wire.Choice{Value: tag, Title: tag})
					if strings.EqualFold(tag, st.TagFilter) {
						hasSelected = true
					}
				}
				if !hasSelected {
					tagChoices = append(tagChoices, wire.Choice{Value: st.TagFilter, Title: st.TagFilter})
				}
				section.Items = append(section.Items, wire.Component{
					Type:    wire.ComponentField,
					Key:     "library-tag-filter",
					Kind:    wire.FieldKindChoice,
					Label:   f.tagLabel,
					Name:    tagFilterField,
					Value:   st.TagFilter,
					Choices: tagChoices,
				})
			}
			section.Items = append(section.Items, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "library-filters-apply",
				Title:  f.applyFilters,
				Action: &wire.Action{ID: libraryFilterAction, Submit: true},
			})
			if hasActiveLibraryFilters(st) {
				section.Items = append(section.Items, wire.Component{
					Type:   wire.ComponentButton,
					Key:    "library-filters-clear",
					Title:  f.clearFilters,
					Action: &wire.Action{ID: libraryFilterClear},
				})
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentDivider, Key: "library-filters-divider"})
		}
		games = filterLibraryGames(games, entries, st.Query, st.Sort, st.PlayStatus, st.BacklogFilter, st.RatingFilter, st.TagFilter)
	}
	if len(games) == 0 {
		section.Items = append(section.Items, emptyWithIcon(emptyMessage, sectionIcon))
	}
	start, end := window(len(games), index)
	visible := games[start:end]
	for _, game := range visible {
		subtitle := t.totalTime + " · " + t.playtime(uint64(game.PlaytimeForever))
		if kind == recentSection {
			subtitle = t.recentTime + " · " + t.playtime(uint64(game.Playtime2Weeks)) + "  /  " + subtitle
		} else if game.RtimeLastPlayed > 0 {
			subtitle += " · " + fmt.Sprintf(t.lastPlayedRow, game.lastPlayedAt().Format(time.DateOnly))
		}
		id := appIDText(game.AppID)
		row := wire.Component{
			Type:      wire.ComponentRow,
			Key:       kind + "-" + id,
			Title:     t.gameName(game.AppID, game.Name),
			Subtitle:  subtitle,
			Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(game.AppID), Aspect: wire.ThumbnailAspectWide},
			Action:    &wire.Action{ID: kind + "-game-" + id},
		}
		entry := entries[game.AppID]
		if badge := backlogBadge(t, entry.Status); badge != nil {
			row.Badge = badge
			if stars := formatRatingStars(entry.Rating); stars != "" {
				row.Value = stars
			}
		} else if badge := ratingBadge(entry.Rating); badge != nil {
			row.Badge = badge
		}
		section.Items = append(section.Items, row)
	}
	addPager(t, &section, kind, start, end, len(games))
	if r.Data.Truncated {
		section.Footer = joinText(section.Footer, fmt.Sprintf(t.capped, len(r.Data.Games), r.Data.Total))
	}
	return section, visible
}

func wishlistSection(t *text, r reading[wishList], st *pageState, targets map[uint32]WishlistTarget) wire.Section {
	section := wire.Section{Title: t.wishlist, Icon: wire.NavIconStar, Footer: t.message(r.Issue, r.Stale)}
	if r.Data == nil {
		section.Items, section.Footer = []wire.Component{emptyWithIcon(section.Footer, wire.NavIconInfo)}, ""
		return section
	}
	items := r.Data.Items
	if len(items) == 0 {
		section.Items = []wire.Component{emptyWithIcon(t.noWishes, wire.NavIconStar)}
	}
	start, end := window(len(items), &st.WishPage)
	for _, item := range items[start:end] {
		target, hasTarget := targets[item.AppID]
		section.Items = append(section.Items, wishlistRow(t, item, target, hasTarget))
	}
	addPager(t, &section, wishSection, start, end, len(items))
	if r.Data.Total > len(items) {
		section.Footer = joinText(section.Footer, fmt.Sprintf(t.capped, len(items), r.Data.Total))
	}
	return section
}
