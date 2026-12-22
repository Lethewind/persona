package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/series"
	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (a *app) overviewTab(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	epoch := d.cache.disk.Generation()
	var friends *wire.Section
	var reads sync.WaitGroup
	if d.config.FriendsRadarEnabled && d.hasKey() {
		reads.Go(func() {
			sec := d.friendsSection(ctx, t, refresh)
			sec.Key = "today-friends"
			friends = &sec
		})
	}
	s := d.snapshot(ctx, t.storeLanguage, refresh, true)
	reads.Wait()

	var artworkIDs []uint32
	if a.images != nil {
		defer func() { a.images.prewarmArtwork(artworkIDs, epoch) }()
		if list := s.recent.Data; list != nil && st.RecentPage > 0 {
			start, end := window(len(list.Games), &st.RecentPage)
			for _, g := range list.Games[start:end] {
				artworkIDs = append(artworkIDs, g.AppID)
			}
		}
	}

	view := &wire.View{Title: "Steam"}
	p := s.player.Data
	if p == nil {
		return unavailablePage(t, s.player.Issue)
	}

	name := p.Name
	if name == "" {
		name = t.status
	}
	header := wire.Component{
		Type:     wire.ComponentHeader,
		Key:      "today-player-header",
		Title:    name,
		Subtitle: t.presence(p),
		Avatar:   playerAvatar(p, name),
	}
	if !p.Public {
		header.Badges = []wire.Badge{{Text: t.guide.privateBadge, Tone: wire.ToneCaution}}
		profile := wire.Section{
			Key:    "today-focus",
			Title:  t.overview,
			Icon:   wire.NavIconPerson,
			Link:   &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh"}},
			Footer: t.message(s.player.Issue, s.player.Stale),
			Items:  []wire.Component{header, aiComposeRow(t, t.overviewUI.recommend, gameRecommendAction)},
		}
		view.Sections = []wire.Section{profile, privacyRecoverySection(t, problemPrivate, "private-overview", true)}
		return view
	}
	if p.Playing != "" || p.PlayApp != 0 {
		header.Badges = []wire.Badge{{Text: t.inGameBadge, Tone: wire.TonePositive}}
	}

	steamID, _ := d.readID(s.player)
	var entries map[uint32]BacklogEntry
	var libGames []backlogGame
	playingCount := "—"
	if s.library.Data != nil {
		entries, _ = a.backlogEntries(d, s.player)
		libGames = backlogGames(s.library.Data, s.recent, entries)
		counts := backlogCounts(libGames)
		playingCount = strconv.Itoa(counts[string(BacklogPlaying)])
	}

	var wishTargets map[uint32]WishlistTarget
	var wishHistories map[uint32]PriceHistory
	if s.wishlist.Data != nil {
		if wishID, issue := d.wishlistID(s.player); issue == "" {
			wishTargets, _ = d.effectiveWishlistTargetsForView(wishID, s.wishCountry, s.wishlist.Data.Items)
			wishHistories = d.wishlistPriceHistories(wishID, s.wishCountry, s.wishlist.Data.Items)
		}
	}

	// 1. Top full-span focus card: identity, key metrics, active/recent game with 1-click guide & progress, and concise shortcuts.
	focusTitle := t.overview
	var focusGame *game
	focusFrom := recentSection
	if p.PlayApp != 0 {
		focusTitle = t.overviewUI.nowPlayingSection
		if g, from, ok := findGameInSnapshot(p.PlayApp, s.recent.Data, s.library.Data); ok {
			focusGame = &g
			focusFrom = from
		} else {
			focusGame = &game{AppID: p.PlayApp, Name: p.Playing}
			focusFrom = librarySection
		}
	} else if s.recent.Data != nil && len(s.recent.Data.Games) > 0 {
		focusTitle = t.overviewUI.continueSection
		g := s.recent.Data.Games[0]
		focusGame = &g
		focusFrom = recentSection
	} else {
		focusTitle = t.overviewUI.focusNoRecent
	}

	focusItems := []wire.Component{
		header,
		{Type: wire.ComponentStatGrid, Key: "today-stats", Stats: []wire.Stat{
			{Label: t.recentTime, Value: recentValue(t, s.recent)},
			{Label: t.owned, Value: countValue(s.library.Data)},
			{Label: t.discounted, Value: discountValue(t, s.wishlist)},
			{Label: t.overviewUI.playingCount, Value: playingCount},
		}},
	}

	var focusAch *achievementProgress
	if focusGame != nil && focusGame.AppID != 0 {
		artworkIDs = append(artworkIDs, focusGame.AppID)
		id := appIDText(focusGame.AppID)
		focusRow := wire.Component{
			Type:      wire.ComponentRow,
			Key:       "today-focus-game",
			Title:     t.gameName(focusGame.AppID, focusGame.Name),
			Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(focusGame.AppID), Aspect: wire.ThumbnailAspectWide},
			Action:    &wire.Action{ID: focusFrom + "-game-" + id},
			Actions: []wire.RowAction{{
				Title:  t.overviewUI.guideAction,
				Icon:   wire.NavIconDoc,
				Action: wire.Action{ID: openTopicPrefix + id},
			}},
		}
		var subParts []string
		if focusGame.Playtime2Weeks > 0 {
			subParts = append(subParts, t.recentTime+" · "+t.playtime(uint64(focusGame.Playtime2Weeks)))
		}
		if focusGame.PlaytimeForever > 0 {
			subParts = append(subParts, t.totalTime+" · "+t.playtime(uint64(focusGame.PlaytimeForever)))
		}
		if post := a.latestCachedOfficialNews(focusGame.AppID); post != nil && post.Title != "" {
			subParts = append(subParts, truncateRunes(post.Title, 48))
		}
		focusRow.Subtitle = joinWithDot(subParts...)
		if p.PlayApp == focusGame.AppID {
			focusRow.Badge = &wire.Badge{Text: t.inGameBadge, Tone: wire.TonePositive}
		} else if badge := backlogBadge(t, entries[focusGame.AppID].Status); badge != nil {
			focusRow.Badge = badge
		}
		focusItems = append(focusItems, focusRow)
		if note := strings.Join(strings.Fields(entries[focusGame.AppID].Note), " "); note != "" {
			focusItems = append(focusItems, wire.Component{
				Type: wire.ComponentText, Key: "today-focus-note", Style: "secondary",
				Text: joinWithDot(t.backlog.note, truncateRunes(note, 48)),
			})
		}

		if steamID != "" {
			if cached := d.progress.Peek(steamID+"/"+id, maxStaleAge); cached != nil && cached.Total > 0 {
				focusAch = cached
				ratio := float64(cached.Unlocked) / float64(cached.Total)
				tone := wire.ToneNeutral
				if ratio >= 0.75 {
					tone = wire.TonePositive
				}
				focusItems = append(focusItems, wire.Component{
					Type:   wire.ComponentProgress,
					Key:    "today-focus-progress",
					Style:  wire.ProgressStyleBar,
					Label:  t.achievements,
					Value:  fmt.Sprintf("%d / %d", cached.Unlocked, cached.Total),
					Ratio:  pluginkit.Ratio(ratio),
					Detail: fmt.Sprintf("%.0f%%", ratio*100),
					Tone:   tone,
				})
			}
		}
	} else if len(libGames) > 0 {
		focusItems = append(focusItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "today-focus-tonight",
			Title:     t.tonight.title,
			Subtitle:  t.tonight.subtitle,
			Icon:      wire.NavIconStar,
			IconColor: wire.ColorAmber,
			Action:    &wire.Action{ID: tonightAction},
		})
	} else {
		focusItems = append(focusItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "today-focus-discover",
			Title:     t.overviewUI.exploreStore,
			Subtitle:  t.overviewUI.exploreStoreHint,
			Icon:      wire.NavIconSearch,
			IconColor: wire.ColorBlue,
			Action:    &wire.Action{ID: openDiscoverAction},
		})
	}

	var tonightSec *wire.Section
	var tonightIDs []uint32
	if len(libGames) > 0 {
		tonightSec, tonightIDs = todayTonightCard(t, libGames, entries)
	}
	if tonightSec == nil {
		focusItems = append(focusItems, button(t.tonight.title, tonightAction))
	}
	focusItems = append(focusItems,
		button(t.topics.legacyHubBtn, topicsAction),
		button(t.topics.openMahjongHubBtn, openTopicPrefix+appIDText(mahjongSoulAppID)),
		button(t.tabs.insights, recapAction),
	)

	profile := wire.Section{
		Key:    "today-focus",
		Title:  focusTitle,
		Span:   wire.SectionSpanFull,
		Link:   &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh"}},
		Footer: t.message(s.player.Issue, s.player.Stale),
		Items:  focusItems,
	}

	sections := []wire.Section{profile}

	// 2. Balanced multi-column cards row: Tonight's Pick (top 3), Notable Deals (adaptive, with Spark), Friends Online (adaptive).
	if tonightSec != nil {
		sections = append(sections, *tonightSec)
		artworkIDs = append(artworkIDs, tonightIDs...)
	}
	if spotlight, ids := wishlistDealsSpotlightSection(t, s.wishlist, wishTargets, wishHistories, d.wishlistNow()); spotlight != nil {
		sections = append(sections, *spotlight)
		artworkIDs = append(artworkIDs, ids...)
	}
	if friends != nil {
		sections = append(sections, *friends)
	}

	// 3. Full-width bands: Recently Played gallery + Recent Saved Guides (adaptive).
	libraryHidden := s.library.Data == nil && s.library.Issue == problemGameDetails
	recentSec := recentGallerySection(t, s.recent, &st, entries, p.PlayApp, false)
	recentSec.Key = "today-recent"
	recentSec.Span = wire.SectionSpanFull
	recentSec.Icon = wire.NavIconClock
	sections = append(sections, recentSec)
	if libraryHidden && s.recent.Data != nil {
		priv := privacyRecoverySection(t, problemGameDetails, "overview-library-privacy", false)
		priv.Span = wire.SectionSpanFull
		sections = append(sections, priv)
	}

	if guidesSec, ids := a.todayGuidesSection(d, t); guidesSec != nil {
		sections = append(sections, *guidesSec)
		artworkIDs = append(artworkIDs, ids...)
	}

	// 4. Bottom balanced multi-column row: Important Updates + Recent Progress (adaptive, real history only) + AI Discover.
	updatesSec, updateIDs := a.todayUpdatesSection(t, p.PlayApp, s.recent.Data, s.library.Data)
	artworkIDs = append(artworkIDs, updateIDs...)
	sections = append(sections, updatesSec)

	progressSec := a.todayProgressSection(d, t, steamID, s.library, entries, focusGame, focusAch)
	ct := collectionTextFor(t)
	discoverSec := wire.Section{
		Key:       "today-discover",
		Title:     t.overviewUI.discoverSection,
		Icon:      wire.NavIconBolt,
		IconColor: wire.ColorBlue,
		Items: []wire.Component{
			a.workspaceCollectionEntryRow(d, t, "today-entry-collections", ct.discoverCollectionsSub),
			a.workspaceGuideEntryRow(d, t, "today-entry-guides", ct.discoverGuidesSub),
			aiComposeRow(t, t.overviewUI.recommend, gameRecommendAction),
		},
	}
	if progressSec != nil {
		sections = append(sections, *progressSec)
	}
	sections = append(sections, discoverSec)

	view.Layout = wire.LayoutColumns
	view.Sections = sections
	view.State = ext.EncodeState(st)
	view.RefreshAfter = int(presenceTTL.Seconds())
	return view
}

func findGameInSnapshot(appID uint32, recent, library *gameList) (game, string, bool) {
	if recent != nil {
		if i := slices.IndexFunc(recent.Games, func(g game) bool { return g.AppID == appID }); i >= 0 {
			return recent.Games[i], recentSection, true
		}
	}
	if library != nil {
		if i := slices.IndexFunc(library.Games, func(g game) bool { return g.AppID == appID }); i >= 0 {
			return library.Games[i], librarySection, true
		}
	}
	return game{}, "", false
}

func todayTonightCard(t *text, games []backlogGame, entries map[uint32]BacklogEntry) (*wire.Section, []uint32) {
	picks := newTonightPool(games, entries).picks(tonightArgs{
		AvailableMinutes: tonightMinutesForBudget(tonightBudget2h),
		Mood:             moodContinue,
		Limit:            tonightViewLimit,
	}, &t.backlog)
	if len(picks) == 0 {
		return nil, nil
	}
	items := make([]wire.Component, 0, len(picks))
	ids := make([]uint32, 0, len(picks))
	for _, pick := range picks {
		ids = append(ids, pick.AppID)
		items = append(items, tonightPickRow(t, pick, "today-tonight", 0))
	}
	return &wire.Section{
		Key:       "today-tonight",
		Title:     t.tonight.title,
		Icon:      wire.NavIconStar,
		IconColor: wire.ColorAmber,
		Link:      &wire.SectionLink{Title: t.overviewUI.tonightLink, Action: wire.Action{ID: tonightAction}},
		Items:     items,
	}, ids
}

func (a *app) todayGuidesSection(d *steamData, t *text) (*wire.Section, []uint32) {
	const maxTodayGuides = 4
	items := make([]wire.Component, 0, maxTodayGuides)
	ids := make([]uint32, 0, maxTodayGuides)
	seen := make(map[uint32]bool)
	hasLiving := false

	if scope, _, ok := d.collectionScopeLocal(); ok {
		gt := guideTextFor(t)
		guides, _ := a.listScopeGuides(scope)
		for _, item := range guides {
			if len(items) >= maxTodayGuides || item.AppID == 0 || seen[item.AppID] {
				continue
			}
			hasLiving = true
			seen[item.AppID] = true
			ids = append(ids, item.AppID)
			id := appIDText(item.AppID)
			sub := item.StageTitle
			if item.LastChapterName != "" {
				sub = joinWithDot(sub, gt.resumeLabel+" · "+truncateRunes(item.LastChapterName, 40))
			}
			row := wire.Component{
				Type:      wire.ComponentRow,
				Key:       "today-guide-" + id,
				Title:     t.gameName(item.AppID, item.GameName),
				Subtitle:  truncateRunes(sub, 100),
				Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(item.AppID), Aspect: wire.ThumbnailAspectWide},
				Action:    &wire.Action{ID: guideOpenPrefix + id},
			}
			if !item.LastReadAt.IsZero() {
				row.Value = item.LastReadAt.UTC().Format(time.DateOnly)
			} else if !item.UpdatedAt.IsZero() {
				row.Value = item.UpdatedAt.UTC().Format(time.DateOnly)
			}
			if item.Pinned {
				row.Badge = &wire.Badge{Text: gt.pinnedBadge, Tone: wire.TonePositive}
			} else {
				row.Badge = &wire.Badge{Text: gt.localWorkspaceBadge, Color: wire.ColorBlue}
			}
			items = append(items, row)
		}
	}

	if d != nil && d.stores.topics != nil && len(items) < maxTodayGuides {
		if topics, err := d.stores.topics.List(); err == nil {
			for _, item := range topics {
				if len(items) >= maxTodayGuides || item.AppID == 0 || seen[item.AppID] {
					continue
				}
				seen[item.AppID] = true
				ids = append(ids, item.AppID)
				id := appIDText(item.AppID)
				sub := fmt.Sprintf(t.topics.countsFmt, item.Sections, item.Tables, item.Drills)
				if item.Sections == 0 && item.Tables == 0 && item.Drills == 0 && item.Subtitle != "" {
					sub = truncateRunes(item.Subtitle, 80)
				}
				row := wire.Component{
					Type:      wire.ComponentRow,
					Key:       "today-guide-" + id,
					Title:     t.gameName(item.AppID, item.GameName),
					Subtitle:  sub,
					Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(item.AppID), Aspect: wire.ThumbnailAspectWide},
					Action:    &wire.Action{ID: openTopicPrefix + id},
				}
				if !item.UpdatedAt.IsZero() {
					row.Value = item.UpdatedAt.UTC().Format(time.DateOnly)
				}
				if item.LastSectionTitle != "" {
					row.Subtitle = truncateRunes(fmt.Sprintf(t.topics.resumeFmt, item.LastSectionTitle), 80)
					row.Value = item.LastReadAt.UTC().Format(time.DateOnly)
				}
				if item.Pinned {
					row.Badge = &wire.Badge{Text: t.topics.pinned, Tone: wire.TonePositive}
				} else if item.AppID == mahjongSoulAppID {
					row.Badge = &wire.Badge{Text: t.topics.mahjongTableBadge, Tone: wire.TonePositive}
				} else {
					row.Badge = &wire.Badge{Text: t.topics.readyBadge, Tone: wire.TonePositive}
				}
				items = append(items, row)
			}
		}
	}

	if len(items) == 0 {
		return nil, nil
	}
	linkTitle, linkAction := t.tabs.topics, topicsAction
	if hasLiving {
		linkTitle, linkAction = guideTextFor(t).entryButton, guideHubAction
	}
	return &wire.Section{
		Key:     "today-guides",
		Title:   t.overviewUI.guidesTitle,
		Icon:    wire.NavIconDoc,
		Span:    wire.SectionSpanFull,
		Columns: 2,
		Link:    &wire.SectionLink{Title: linkTitle, Action: wire.Action{ID: linkAction}},
		Items:   items,
	}, ids
}

func (a *app) todayUpdatesSection(t *text, playApp uint32, recent, library *gameList) (wire.Section, []uint32) {
	sec := wire.Section{
		Key:   "today-updates",
		Title: t.recentNews,
		Icon:  wire.NavIconDoc,
		Link:  &wire.SectionLink{Title: t.overviewUI.updatesLink, Action: wire.Action{ID: gameNewsAction}},
	}
	type cachedUpdate struct {
		appID    uint32
		gameName string
		post     gameNewsItem
	}
	seen := make(map[uint32]bool)
	candidates := make([]game, 0, 5)
	addCandidate := func(g game) {
		if g.AppID == 0 || seen[g.AppID] || len(candidates) >= 5 {
			return
		}
		seen[g.AppID] = true
		candidates = append(candidates, g)
	}
	if playApp != 0 {
		if g, _, ok := findGameInSnapshot(playApp, recent, library); ok {
			addCandidate(g)
		} else {
			addCandidate(game{AppID: playApp})
		}
	}
	if recent != nil {
		for _, g := range recent.Games {
			addCandidate(g)
		}
	}
	var updates []cachedUpdate
	for _, g := range candidates {
		if post := a.latestCachedOfficialNews(g.AppID); post != nil {
			updates = append(updates, cachedUpdate{appID: g.AppID, gameName: g.Name, post: *post})
		}
	}
	slices.SortFunc(updates, func(a, b cachedUpdate) int {
		return cmp.Compare(b.post.Date, a.post.Date)
	})
	if len(updates) > 3 {
		updates = updates[:3]
	}
	var ids []uint32
	for _, u := range updates {
		ids = append(ids, u.appID)
		date := time.Unix(u.post.Date, 0).UTC().Format(time.DateOnly)
		sec.Items = append(sec.Items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "today-update-" + appIDText(u.appID) + "-" + u.post.GID,
			Title:     truncateRunes(u.post.Title, 80),
			Subtitle:  joinWithDot(t.gameName(u.appID, u.gameName), date),
			Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(u.appID), Aspect: wire.ThumbnailAspectWide},
			Action:    &wire.Action{ID: gameNewsAction},
		})
	}
	if len(sec.Items) == 0 {
		sec.Items = []wire.Component{{
			Type:      wire.ComponentRow,
			Key:       "today-updates-open",
			Title:     t.overviewUI.updatesPrompt,
			Subtitle:  t.overviewUI.updatesHint,
			Icon:      wire.NavIconDoc,
			IconColor: wire.ColorBlue,
			Action:    &wire.Action{ID: gameNewsAction},
		}}
	}
	return sec, ids
}

func (a *app) todayProgressSection(
	d *steamData,
	t *text,
	steamID string,
	library reading[gameList],
	entries map[uint32]BacklogEntry,
	focusGame *game,
	focusAch *achievementProgress,
) *wire.Section {
	owned := library.Data
	if owned == nil || owned.Truncated || library.Stale || library.Issue != "" {
		return nil
	}
	history, err := d.stores.playtime.RecapHistory(steamID)
	if err != nil || len(history) == 0 {
		return nil
	}
	current := recapSnapshot{At: library.At, Minutes: make(map[uint32]uint32, len(owned.Games))}
	if entries != nil {
		current.Statuses = make(map[uint32]BacklogStatus, len(entries))
	}
	for _, game := range owned.Games {
		current.Minutes[game.AppID] = game.PlaytimeForever
		if status := entries[game.AppID].Status; status != "" {
			current.Statuses[game.AppID] = status
		}
	}
	delta := recapSince(history, series.UTCDay(library.At).AddDate(0, 0, -31), current, owned.Games, t, 0)
	if delta == nil {
		return nil
	}
	var gauge *wire.Tile
	if progress := delta.Progress; progress != nil && progress.Rate != nil {
		color := wire.ColorBlue
		if *progress.Rate >= 0.5 {
			color = wire.ColorGreen
		}
		tile := gaugeTile("today-progress-gauge", t.recap.consumption, fmt.Sprintf("%d / %d", progress.Consumed, progress.AtStart), "", "", color, *progress.Rate)
		gauge = &tile
	}
	// Fallback to real cached achievement ratio on the focus game if no backlog consumption ratio exists.
	if gauge == nil && focusGame != nil && focusAch != nil && focusAch.Total > 0 {
		ratio := float64(focusAch.Unlocked) / float64(focusAch.Total)
		color := wire.ColorAmber
		if ratio >= 0.75 {
			color = wire.ColorGreen
		} else if ratio >= 0.25 {
			color = wire.ColorBlue
		}
		tile := gaugeTile(
			"today-progress-gauge",
			truncateRunes(t.gameName(focusGame.AppID, focusGame.Name), 32),
			fmt.Sprintf("%d / %d", focusAch.Unlocked, focusAch.Total),
			"",
			"",
			color,
			ratio,
		)
		gauge = &tile
	}

	windowSub := fmt.Sprintf("%s – %s", delta.From.UTC().Format("01-02"), delta.To.UTC().Format("01-02"))
	if delta.NewGames > 0 {
		windowSub = joinWithDot(windowSub, fmt.Sprintf(t.overviewUI.addedGames, delta.NewGames))
	}
	playTile := wire.Tile{
		Key:      "today-progress-playtime",
		Title:    truncateRunes(t.overviewUI.addedPlaytime, 40),
		Subtitle: truncateRunes(windowSub, 80),
		Value:    truncateRunes("+"+t.playtime(delta.PlaytimeMinutes), 40),
		Icon:     wire.NavIconClock,
		Color:    wire.ColorBlue,
	}
	tiles := make([]wire.Tile, 0, 2)
	if gauge != nil {
		tiles = append(tiles, *gauge)
	}
	tiles = append(tiles, playTile)

	return &wire.Section{
		Key:       "today-progress",
		Title:     t.overviewUI.progressTitle,
		Icon:      wire.NavIconGauge,
		IconColor: wire.ColorGreen,
		Link:      &wire.SectionLink{Title: t.tabs.insights, Action: wire.Action{ID: recapAction}},
		Items: []wire.Component{{
			Type:       wire.ComponentGrid,
			Key:        "today-progress-grid",
			MaxColumns: 2,
			Tiles:      tiles,
		}},
	}
}

func wishlistDealsSpotlightSection(t *text, r reading[wishList], targets map[uint32]WishlistTarget, histories map[uint32]PriceHistory, now time.Time) (*wire.Section, []uint32) {
	if r.Data == nil || len(r.Data.Items) == 0 {
		return nil, nil
	}
	type dealCandidate struct {
		item      wishItem
		target    WishlistTarget
		hasTarget bool
		targetMet bool
		sig       wishRowSignals
		discount  int
		index     int
	}
	deals := make([]dealCandidate, 0)
	for i, item := range r.Data.Items {
		target, hasTarget := targets[item.AppID]
		met := hasTarget && target.MetBy(item.Price)
		sig := wishlistItemSignals(item, r.Data.Store, histories, now)
		discount := 0
		if item.Price != nil {
			discount = item.Price.DiscountPercent
		}
		if !met && sig.low != market.NewLow && !sig.giveaway && discount <= 0 {
			continue
		}
		deals = append(deals, dealCandidate{
			item:      item,
			target:    target,
			hasTarget: hasTarget,
			targetMet: met,
			sig:       sig,
			discount:  discount,
			index:     i,
		})
	}
	if len(deals) == 0 {
		return nil, nil
	}
	slices.SortFunc(deals, func(a, b dealCandidate) int {
		if a.targetMet != b.targetMet {
			if a.targetMet {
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

	items := make([]wire.Component, 0, len(deals))
	ids := make([]uint32, 0, len(deals))
	for _, deal := range deals {
		row := wishlistRowWithSignals(t, deal.item, deal.target, deal.hasTarget, deal.sig)
		row.Key = "spotlight-wish-" + appIDText(deal.item.AppID)
		row.Actions = nil
		if deal.item.Price != nil {
			if hist, ok := histories[deal.item.AppID]; ok {
				if spark := priceHistorySpark(hist, deal.item.Price.Currency); spark != nil {
					row.Spark = spark
					row.Thumbnail = nil
					row.Icon = wire.NavIconTag
					row.IconColor = "green"
				}
			}
		}
		items = append(items, row)
		ids = append(ids, deal.item.AppID)
	}
	return &wire.Section{
		Key:       "today-deals",
		Title:     t.overviewUI.dealsSpotlight,
		Icon:      wire.NavIconTag,
		IconColor: "green",
		Link:      &wire.SectionLink{Title: t.overviewUI.viewAllWishlist, Action: wire.Action{ID: openWishlistAction}},
		Footer:    t.message(r.Issue, r.Stale),
		Items:     items,
	}, ids
}
