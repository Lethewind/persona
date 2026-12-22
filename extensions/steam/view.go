package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	pageSize                = 12
	recentSection           = "recent"
	librarySection          = "library"
	wishSection             = "wishlist"
	tabOverview             = "overview"
	tabLibrary              = "library"
	tabWishlist             = "wishlist"
	tabStore                = "store"
	tabInsights             = "insights"
	tabAction               = "tab"
	tabField                = "tab"
	topicsAction            = "open-topics"
	openWishlistAction      = "open-wishlist"
	openDiscoverAction      = "open-discover"
	wishFilterAction        = "wishlist-filter"
	wishFilterField         = "wishlist_filter"
	wishFilterAll           = "all"
	wishFilterDiscount      = "discounted"
	wishFilterTargetMet     = "target_met"
	wishFilterHasTarget     = "has_target"
	playStatusAction        = "play-status"
	playStatusField         = "play_status"
	ratingFilterAction      = "rating-filter"
	ratingFilterField       = "rating_filter"
	backlogFilterAction     = "backlog-filter"
	backlogFilterField      = "backlog_filter"
	tagFilterAction         = "tag-filter"
	tagFilterField          = "tag_filter"
	libraryFilterAction     = "library-filters-apply"
	libraryFilterClear      = "library-filters-clear"
	gameRecommendAction     = "game-recommend"
	gameNewsAction          = "game-news"
	newsPageLimit           = 5
	detailNewsLimit         = 3
	detailSupplementBudget  = 1500 * time.Millisecond
	detailLockedAchLimit    = 5
	detailUnlockedLimit     = 3
	dealsSpotlightLimit     = 4
	backlogStatusField      = "backlog_status"
	backlogRatingField      = "backlog_rating"
	backlogNoteField        = "backlog_note"
	backlogTagsField        = "backlog_tags"
	backlogEditToggleAction = "backlog-edit-toggle"
	recapAction             = "playtime-recap"
	openAchievementsAction  = "open-insights-achievements"
	recapPeriodAction       = "recap-period"
)

type pageState struct {
	Pushed                 bool        `json:"pushed,omitempty"`
	Tab                    string      `json:"tab,omitempty"`
	Query                  string      `json:"query,omitempty"`
	StoreQuery             string      `json:"store_query,omitempty"`
	StoreCategory          string      `json:"store_cat,omitempty"`
	StorePlatform          string      `json:"store_plat,omitempty"`
	StoreTag               string      `json:"store_tag,omitempty"`
	StoreTab               string      `json:"store_tab,omitempty"`
	StoreRegions           bool        `json:"store_reg,omitempty"`
	StoreAboutFull         bool        `json:"store_about,omitempty"`
	EditBacklog            bool        `json:"edit_backlog,omitempty"`
	EditTarget             bool        `json:"edit_target,omitempty"`
	Sort                   string      `json:"sort,omitempty"`
	PlayStatus             string      `json:"play_status,omitempty"`
	BacklogFilter          string      `json:"backlog_filter,omitempty"`
	RatingFilter           string      `json:"rating_filter,omitempty"`
	TagFilter              string      `json:"tag_filter,omitempty"`
	RecentPage             int         `json:"recent_page,omitempty"`
	LibraryPage            int         `json:"library_page,omitempty"`
	WishFilter             string      `json:"wishlist_filter,omitempty"`
	WishPage               int         `json:"wishlist_page,omitempty"`
	WatchPage              int         `json:"watch_page,omitempty"`
	WatchScope             string      `json:"watch_scope,omitempty"`
	SaleOpen               bool        `json:"sale_open,omitempty"`
	SaleCurrency           string      `json:"sale_currency,omitempty"`
	SaleBudget             uint32      `json:"sale_budget,omitempty"`
	SalePage               int         `json:"sale_page,omitempty"`
	AppID                  uint32      `json:"appid,omitempty"`
	From                   string      `json:"from,omitempty"`
	News                   bool        `json:"news,omitempty"`
	SetupGuide             bool        `json:"setup_guide,omitempty"`
	Storage                bool        `json:"storage,omitempty"`
	Tonight                bool        `json:"tonight,omitempty"`
	TonightBudget          string      `json:"tonight_budget,omitempty"`
	TonightMood            string      `json:"tonight_mood,omitempty"`
	TonightBatch           int         `json:"tonight_batch,omitempty"`
	FriendCoopID           string      `json:"friend_coop_id,omitempty"`
	CoopPeers              []string    `json:"coop_peers,omitempty"`
	CoopPicking            bool        `json:"coop_picking,omitempty"`
	CoopPage               int         `json:"coop_page,omitempty"`
	CoopMode               string      `json:"coop_mode,omitempty"`
	BacklogAccount         string      `json:"backlog_account,omitempty"`
	TargetAccount          string      `json:"target_account,omitempty"`
	TargetCurrency         string      `json:"target_currency,omitempty"`
	Recap                  recapPeriod `json:"recap,omitempty"`
	InsightsView           string      `json:"insights_view,omitempty"`
	TopicAppID             uint32      `json:"topic_appid,omitempty"`
	TopicView              string      `json:"topic_view,omitempty"`
	TopicSection           string      `json:"topic_sec,omitempty"`
	TopicQuery             string      `json:"topic_q,omitempty"`
	TopicDrillID           string      `json:"topic_drill_id,omitempty"`
	TopicDrillRevision     string      `json:"topic_drill_revision,omitempty"`
	TopicDrillPick         int         `json:"topic_pick,omitempty"`
	Mahjong                bool        `json:"mj,omitempty"`
	MahjongMode            string      `json:"mj_mode,omitempty"`
	MahjongHand            string      `json:"mj_hand,omitempty"`
	MahjongPick            string      `json:"mj_pick,omitempty"`
	MahjongSeed            int64       `json:"mj_seed,omitempty"`
	MahjongAnalyzeHand     string      `json:"mj_ah,omitempty"`
	MahjongAnalyzeVis      string      `json:"mj_av,omitempty"`
	Collections            bool        `json:"cols,omitempty"`
	CollectionID           string      `json:"col_id,omitempty"`
	CollectionView         string      `json:"col_v,omitempty"`
	CollectionState        string      `json:"col_st,omitempty"`
	CollectionScenario     string      `json:"col_sc,omitempty"`
	CollectionItemAppID    uint32      `json:"col_app,omitempty"`
	CollectionShowArchived bool        `json:"col_arch,omitempty"`
	CollectionPeers        []string    `json:"col_peers,omitempty"`
	GuideHub               bool        `json:"gh,omitempty"`
	GuideAppID             uint32      `json:"ga,omitempty"`
	GuideTab               string      `json:"gt,omitempty"`
	GuideChapterID         string      `json:"gc,omitempty"`
	GuideEntryID           string      `json:"ge,omitempty"`
	GuideBuildID           string      `json:"gb,omitempty"`
	GuideWikiQuery         string      `json:"gwq,omitempty"`
	GuideWikiKind          string      `json:"gwk,omitempty"`
	GuideWikiOffset        int         `json:"gwo,omitempty"`
	GuideEditNoteID        string      `json:"gn,omitempty"`
	GuideSpoilerNotice     bool        `json:"gsn,omitempty"`
}

func (st *pageState) clearSubViews() {
	st.AppID = 0
	st.From = ""
	st.StoreTab = ""
	st.StoreRegions = false
	st.StoreAboutFull = false
	st.EditBacklog = false
	st.EditTarget = false
	st.WatchScope = ""
	st.News = false
	st.SetupGuide = false
	st.Storage = false
	st.Tonight = false
	st.TonightBatch = 0
	st.FriendCoopID = ""
	st.CoopPeers, st.CoopPicking, st.CoopPage, st.CoopMode = nil, false, 0, ""
	st.BacklogAccount = ""
	st.TargetAccount, st.TargetCurrency = "", ""
	st.TopicAppID = 0
	st.TopicView = ""
	st.TopicSection = ""
	st.TopicQuery = ""
	st.TopicDrillID, st.TopicDrillRevision = "", ""
	st.TopicDrillPick = 0
	st.Mahjong = false
	st.MahjongMode = ""
	st.MahjongHand = ""
	st.MahjongPick = ""
	st.MahjongSeed = 0
	st.MahjongAnalyzeHand = ""
	st.MahjongAnalyzeVis = ""
	st.Collections = false
	st.CollectionID = ""
	st.CollectionView = ""
	st.CollectionState = ""
	st.CollectionScenario = ""
	st.CollectionItemAppID = 0
	st.CollectionShowArchived = false
	st.CollectionPeers = nil
	st.GuideHub = false
	st.GuideAppID = 0
	st.GuideTab = ""
	st.GuideChapterID = ""
	st.GuideEntryID = ""
	st.GuideBuildID = ""
	st.GuideWikiQuery = ""
	st.GuideWikiKind = ""
	st.GuideWikiOffset = 0
	st.GuideEditNoteID = ""
	st.GuideSpoilerNotice = false
}

func validTab(tab string) bool {
	switch tab {
	case tabOverview, tabLibrary, tabWishlist, tabStore:
		return true
	default:
		return false
	}
}

func validBacklogFilter(v string) bool {
	switch v {
	case backlogFilterAll, backlogFilterPlaying, backlogFilterCompleted, backlogFilterPaused, backlogFilterWant, backlogFilterUnmarked:
		return true
	default:
		return false
	}
}

func validRatingFilter(v string) bool {
	switch v {
	case ratingFilterAll, ratingFilterRated, ratingFilter4Plus:
		return true
	default:
		return false
	}
}

func validWishFilter(v string) bool {
	switch v {
	case wishFilterAll, wishFilterDiscount, wishFilterTargetMet, wishFilterHasTarget:
		return true
	default:
		return false
	}
}

type snapshot struct {
	player      reading[player]
	recent      reading[gameList]
	library     reading[gameList]
	wishlist    reading[wishList]
	wishCountry string
}

func (d *steamData) snapshot(ctx context.Context, storeLanguage string, refresh, includeLibrary bool) snapshot {
	var s snapshot
	profile := d.account(ctx, presenceTTL, refresh)
	s.player = profile
	if _, issue := d.wishlistID(profile); issue != "" {
		return s
	}
	var reads sync.WaitGroup
	reads.Go(func() { s.recent = d.recentGames(ctx, profile, refresh) })
	reads.Go(func() { s.wishlist, s.wishCountry = d.wishlistWithCountry(ctx, profile, storeLanguage, refresh) })
	if includeLibrary {
		reads.Go(func() { s.library = d.ownedGames(ctx, profile, refresh) })
	}
	reads.Wait()
	return s
}

func (a *app) viewText(r *ext.UIRequest) *text {
	if r.Locale == "" {
		return textFor(a.locale)
	}
	return textFor(r.Locale)
}

func (a *app) viewQuery(value string) string {
	if a.client.key != "" {
		value = strings.ReplaceAll(value, a.client.key, "")
	}
	return cleanText(value, maxQueryRunes)
}

func (a *app) viewTagFilter(value string) string {
	if a.client.key != "" {
		value = strings.ReplaceAll(value, a.client.key, "")
	}
	return cleanText(value, maxBacklogTagRunes)
}

func (a *app) readState(r *ext.UIRequest, t *text) (pageState, error) {
	var st pageState
	if len(r.State) > 2048 || r.DecodeState(&st) != nil ||
		st.RecentPage < 0 || st.RecentPage > maxGames/pageSize ||
		st.LibraryPage < 0 || st.LibraryPage > maxGames/pageSize ||
		st.WatchPage < 0 || st.WatchPage > maxWishlistTargetsPerAccount/pageSize ||
		st.SalePage < 0 || st.SalePage > (maxWishlistItems+maxWishlistTargetsPerAccount)/pageSize ||
		st.WishPage < 0 || st.WishPage > maxWishlistItems/pageSize {
		return pageState{}, invalid(t.invalidPage)
	}

	subViews := 0
	if st.News {
		subViews++
	}
	if st.SetupGuide {
		subViews++
	}
	if st.Storage {
		subViews++
	}
	if st.Tonight {
		subViews++
	}
	if st.FriendCoopID != "" || st.CoopPicking || len(st.CoopPeers) > 0 {
		selection := st.coopSelection()
		args := coopOverlapArgs{FriendIDs: selection}
		if len(st.CoopPeers) >= maxGroupFriends || st.FriendCoopID == "" && len(st.CoopPeers) > 0 || len(selection) > 0 && !args.normalizeSelection() || st.CoopPage < 0 || st.CoopPage > maxGames/pageSize {
			return pageState{}, invalid(t.invalidPage)
		}
		subViews++
	}
	if st.AppID != 0 {
		if st.From != recentSection && st.From != librarySection && st.From != wishSection && st.From != storeSection && st.From != tonightSection {
			return pageState{}, invalid(t.invalidPage)
		}
		subViews++
	}
	if st.TopicAppID != 0 {
		subViews++
	}
	if st.Mahjong {
		subViews++
	}
	if st.Collections {
		if !validCollectionView(st.CollectionView) || !validCollectionStateFilter(st.CollectionState) || len(st.CollectionPeers) > maxGroupFriends {
			return pageState{}, invalid(t.invalidPage)
		}
		for _, peer := range st.CollectionPeers {
			if !validSteamID(peer) {
				return pageState{}, invalid(t.invalidPage)
			}
		}
		subViews++
	}
	if st.GuideHub && st.GuideAppID != 0 {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.GuideHub || st.GuideAppID != 0 {
		subViews++
	}
	if subViews > 1 {
		return pageState{}, invalid(t.invalidPage)
	}

	if st.Tab == "" {
		st.Tab = tabOverview
		if a.steamData.setup == problemSetup {
			st.Tab = tabStore
		}
	}
	if !validTab(st.Tab) && st.Tab != tabTopics && st.Tab != tabInsights {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.Recap != "" && !slices.Contains(recapPeriods[:], st.Recap) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.InsightsView != "" && !validInsightsView(st.InsightsView) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.Sort == "" {
		st.Sort = sortPlaytime
	}
	if st.Sort != sortPlaytime && st.Sort != sortLastPlayed && st.Sort != sortName {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.PlayStatus == "" {
		st.PlayStatus = playStatusAll
	}
	if st.PlayStatus != playStatusAll && st.PlayStatus != playStatusPlayed && st.PlayStatus != playStatusUnplayed {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.BacklogFilter == "" {
		st.BacklogFilter = backlogFilterAll
	}
	if !validBacklogFilter(st.BacklogFilter) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.RatingFilter == "" {
		st.RatingFilter = ratingFilterAll
	}
	if !validRatingFilter(st.RatingFilter) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.WishFilter == "" {
		st.WishFilter = wishFilterAll
	}
	if !validWishFilter(st.WishFilter) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.TonightBudget != "" && !validTonightBudget(st.TonightBudget) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.TonightMood != "" && !validTonightMood(st.TonightMood) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.TonightBatch < 0 || st.TonightBatch > 100 {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.StoreCategory == "" {
		st.StoreCategory = storeCatSpecials
	}
	if !validStoreCategory(st.StoreCategory) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.StorePlatform == "" {
		st.StorePlatform = storePlatformAll
	}
	if !validStorePlatform(st.StorePlatform) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.StoreTag == "" {
		st.StoreTag = storeTagAll
	}
	if !validStoreTag(st.StoreTag) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.AppID == 0 {
		st.From, st.BacklogAccount, st.TargetAccount, st.TargetCurrency = "", "", "", ""
		st.EditBacklog, st.EditTarget = false, false
	}
	if st.AppID == 0 || st.From == wishSection || st.From == storeSection {
		st.EditBacklog = false
	}
	if st.AppID == 0 || (st.From != wishSection && st.From != storeSection) {
		st.EditTarget = false
	}
	if st.AppID == 0 || st.From != storeSection {
		st.StoreTab = ""
		st.StoreRegions = false
		st.StoreAboutFull = false
	} else if st.StoreTab != "" && !validStoreTab(st.StoreTab) {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.TopicView != "" && !validTopicView(st.TopicView) {
		return pageState{}, invalid(t.invalidPage)
	}
	if checkTopicText("section", st.TopicSection, maxTopicIDRunes, false) != nil ||
		checkTopicText("drill", st.TopicDrillID, maxTopicIDRunes, false) != nil ||
		st.TopicDrillPick < 0 || st.TopicDrillPick > maxTopicChoices {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.TopicAppID == 0 {
		st.TopicView, st.TopicSection, st.TopicQuery = "", "", ""
		st.TopicDrillID, st.TopicDrillRevision, st.TopicDrillPick = "", "", 0
	}
	if st.MahjongMode != "" && !validMahjongMode(st.MahjongMode) {
		return pageState{}, invalid(t.invalidPage)
	}
	if !st.Mahjong {
		st.MahjongMode, st.MahjongHand, st.MahjongPick = "", "", ""
		st.MahjongSeed = 0
		st.MahjongAnalyzeHand, st.MahjongAnalyzeVis = "", ""
	}
	if st.GuideTab != "" && !validGuideTab(st.GuideTab) {
		return pageState{}, invalid(t.invalidPage)
	}
	if !validGuideWikiKind(st.GuideWikiKind) || st.GuideWikiOffset < 0 || st.GuideWikiOffset > 1024 ||
		checkTopicText("chapter", st.GuideChapterID, guideMaxIDRunes, false) != nil ||
		checkTopicText("entry", st.GuideEntryID, guideMaxIDRunes, false) != nil ||
		checkTopicText("build", st.GuideBuildID, guideMaxIDRunes, false) != nil ||
		checkTopicText("note", st.GuideEditNoteID, guideMaxIDRunes, false) != nil {
		return pageState{}, invalid(t.invalidPage)
	}
	if st.GuideAppID == 0 {
		st.GuideTab, st.GuideChapterID, st.GuideEntryID, st.GuideBuildID = "", "", "", ""
		st.GuideWikiQuery, st.GuideWikiKind, st.GuideWikiOffset = "", "", 0
		st.GuideEditNoteID, st.GuideSpoilerNotice = "", false
	}
	st.GuideWikiQuery = a.viewQuery(st.GuideWikiQuery)
	st.MahjongHand = cleanText(st.MahjongHand, 64)
	st.MahjongPick = cleanText(st.MahjongPick, 8)
	st.MahjongAnalyzeHand = cleanText(st.MahjongAnalyzeHand, 128)
	st.MahjongAnalyzeVis = cleanText(st.MahjongAnalyzeVis, 256)
	st.Query = a.viewQuery(st.Query)
	st.StoreQuery = a.viewQuery(st.StoreQuery)
	st.TopicQuery = a.viewQuery(st.TopicQuery)
	st.TagFilter = a.viewTagFilter(st.TagFilter)
	return st, nil
}

func pushPage(page pageState) *wire.ActionResult {
	page.Pushed = true
	return &wire.ActionResult{Push: &wire.Push{State: ext.EncodeState(page)}}
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	ctx = withUIReqMeta(ctx, r)
	t := a.viewText(r)
	st, err := a.readState(r, t)
	if err != nil {
		return nil, err
	}
	view := a.page(ctx, t, st, false)
	a.prepareView(t, view)
	return view, nil
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (result *wire.ActionResult, err error) {
	ctx = withUIReqMeta(ctx, r)
	t := a.viewText(r)
	defer func() {
		if result != nil {
			a.prepareView(t, result.View)
		}
	}()
	st, err := a.readState(r, t)
	if err != nil {
		return nil, err
	}
	if status := a.ai.availability(r.Action); status != aiNotEntry && !status.canCompose() {
		if status.needsSetup() {
			return &wire.ActionResult{OpenURL: steamSettingsURL}, nil
		}
		return &wire.ActionResult{Toast: status.hint(t, r.Action)}, nil
	}
	refresh := false
	switch r.Action {
	case openSettingsAction:
		return &wire.ActionResult{OpenURL: steamSettingsURL}, nil
	case gameRecommendAction:
		return &wire.ActionResult{OpenURL: topicComposeURL(gameRecommendPromptID, gameRecommendPromptText)}, nil
	case libraryRecommendAction:
		return &wire.ActionResult{OpenURL: topicComposeURL(libraryRecommendPromptID, libraryRecommendPromptText)}, nil
	case tabAction:
		tab := r.Values[tabField]
		if !validTab(tab) {
			return nil, invalid(t.invalidAction)
		}
		st.Tab = tab
		st.clearSubViews()
	case openWishlistAction:
		st.Tab = tabWishlist
		st.clearSubViews()
	case openDiscoverAction:
		st.Tab = tabStore
		st.clearSubViews()
	case topicsAction:
		return pushPage(pageState{Tab: tabTopics}), nil
	case wishFilterAction:
		wf := r.Values[wishFilterField]
		if !validWishFilter(wf) {
			return nil, invalid(t.invalidAction)
		}
		st.WishFilter, st.WishPage = wf, 0
	case "refresh":
		refresh = true
		if mode := r.Values[coopModeModelKey]; st.FriendCoopID != "" && validCoopMode(mode) {
			st.CoopMode = mode
		}
		if tab := r.Values[storeTabModelKey]; st.From == storeSection && validStoreTab(tab) {
			st.StoreTab = tab
		}
		if tab := r.Values[topicViewModelKey]; st.TopicAppID != 0 && validTopicView(tab) {
			st.TopicView = tab
		}
		if tab := r.Values[guideTabModelKey]; st.GuideAppID != 0 && validGuideTab(tab) {
			st.GuideTab = tab
		}
		if st.Tonight {
			if b := r.Values[tonightBudgetField]; validTonightBudget(b) {
				st.TonightBudget = b
			}
			if m := r.Values[tonightMoodField]; validTonightMood(m) {
				st.TonightMood = m
			}
		}
		if st.Tab == tabInsights && st.InsightsView == insightsViewRecap {
			if p := recapPeriod(r.Values[recapPeriodModelKey]); slices.Contains(recapPeriods[:], p) {
				st.Recap = p
			}
		}
		if st.Collections && st.CollectionID != "" {
			if cs := r.Values[colStateModelKey]; validCollectionStateFilter(cs) && cs != "" {
				st.CollectionState = cs
			}
		}
	case "search":
		q := a.viewQuery(r.Values["q"])
		if a.steamData.setup == problemSetup {
			st.Query = q
		} else if st.Tab == tabStore {
			st.StoreQuery = q
		} else {
			st.Query = q
			st.LibraryPage = 0
		}
		st.clearSubViews()
	case storeClearSearchAction:
		if a.steamData.setup == problemSetup {
			st.Query = ""
		} else {
			st.StoreQuery = ""
		}
		st.StorePlatform = storePlatformAll
		st.StoreTag = storeTagAll
		st.clearSubViews()
	case storeClearFiltersAction:
		st.StorePlatform = storePlatformAll
		st.StoreTag = storeTagAll
		st.clearSubViews()
	case storeCategoryAction:
		cat := r.Values[storeCategoryField]
		if !validStoreCategory(cat) {
			return nil, invalid(t.invalidAction)
		}
		st.StoreCategory = cat
		st.clearSubViews()
	case storePlatformAction:
		plat := r.Values[storePlatformField]
		if !validStorePlatform(plat) {
			return nil, invalid(t.invalidAction)
		}
		st.StorePlatform = plat
		st.clearSubViews()
	case storeTagAction:
		tag := r.Values[storeTagField]
		if !validStoreTag(tag) {
			return nil, invalid(t.invalidAction)
		}
		st.StoreTag = tag
		st.clearSubViews()
	case storeTabAction:
		tab := r.Values[storeTabField]
		if st.AppID == 0 || st.From != storeSection || !validStoreTab(tab) {
			return nil, invalid(t.invalidAction)
		}
		st.StoreTab = tab
	case storeRegionalPricesAction:
		if st.AppID == 0 || st.From != storeSection {
			return nil, invalid(t.invalidAction)
		}
		st.StoreRegions = !st.StoreRegions
		st.StoreTab = storeTabOverview
	case storeAboutToggleAction:
		if st.AppID == 0 || st.From != storeSection {
			return nil, invalid(t.invalidAction)
		}
		st.StoreAboutFull = !st.StoreAboutFull
		st.StoreTab = storeTabAbout
	case backlogEditToggleAction:
		if st.AppID == 0 || st.From == wishSection || st.From == storeSection {
			return nil, invalid(t.invalidAction)
		}
		st.EditBacklog = !st.EditBacklog
	case wishlistTargetEditToggleAction:
		if st.AppID == 0 || (st.From != wishSection && st.From != storeSection) {
			return nil, invalid(t.invalidAction)
		}
		st.EditTarget = !st.EditTarget
		if st.From == storeSection {
			st.StoreTab = storeTabOverview
		}
	case setupGuideAction:
		st.clearSubViews()
		st.SetupGuide = true
	case storageAction:
		st.clearSubViews()
		st.Storage = true
	case clearCacheAction:
		if !st.Storage {
			return nil, invalid(t.invalidAction)
		}
		if err := a.clearCache(); err != nil {
			return nil, &ext.Error{Code: "cache_clear_failed", Message: t.storage.clearFailed}
		}
		return &wire.ActionResult{
			View:  a.storagePage(t, st, t.storage.clearedNotice),
			Toast: t.storage.clearedNotice,
		}, nil
	case tonightAction:
		st.clearSubViews()
		st.Tonight = true
		if st.TonightBudget == "" {
			st.TonightBudget = tonightBudget2h
		}
		if st.TonightMood == "" {
			st.TonightMood = tonightMoodContinue
		}
	case tonightBudgetAction:
		if !st.Tonight {
			return nil, invalid(t.invalidAction)
		}
		budget := r.Values[tonightBudgetField]
		if !validTonightBudget(budget) {
			return nil, invalid(t.invalidAction)
		}
		st.TonightBudget = budget
		st.TonightBatch = 0
	case tonightMoodAction:
		if !st.Tonight {
			return nil, invalid(t.invalidAction)
		}
		mood := r.Values[tonightMoodField]
		if !validTonightMood(mood) {
			return nil, invalid(t.invalidAction)
		}
		st.TonightMood = mood
		st.TonightBatch = 0
	case tonightShuffleAction:
		if !st.Tonight {
			return nil, invalid(t.invalidAction)
		}
		if b := r.Values[tonightBudgetField]; validTonightBudget(b) {
			st.TonightBudget = b
		}
		if m := r.Values[tonightMoodField]; validTonightMood(m) {
			st.TonightMood = m
		}
		st.TonightBatch = (st.TonightBatch + 1) % max(1, tonightPoolLimit/tonightViewLimit)
	case "sort":
		order := r.Values["order"]
		if order != sortPlaytime && order != sortLastPlayed && order != sortName {
			return nil, invalid(t.invalidAction)
		}
		if q, ok := r.Values["q"]; ok {
			st.Query = a.viewQuery(q)
		}
		st.Sort, st.LibraryPage = order, 0
	case playStatusAction:
		status := r.Values[playStatusField]
		if status != playStatusAll && status != playStatusPlayed && status != playStatusUnplayed {
			return nil, invalid(t.invalidAction)
		}
		if q, ok := r.Values["q"]; ok {
			st.Query = a.viewQuery(q)
		}
		st.PlayStatus, st.LibraryPage = status, 0
	case ratingFilterAction:
		rf := r.Values[ratingFilterField]
		if !validRatingFilter(rf) {
			return nil, invalid(t.invalidAction)
		}
		if q, ok := r.Values["q"]; ok {
			st.Query = a.viewQuery(q)
		}
		st.RatingFilter, st.LibraryPage = rf, 0
	case backlogFilterAction:
		bf := r.Values[backlogFilterField]
		if !validBacklogFilter(bf) {
			return nil, invalid(t.invalidAction)
		}
		st.BacklogFilter, st.LibraryPage = bf, 0
	case tagFilterAction:
		st.TagFilter, st.LibraryPage = a.viewTagFilter(r.Values[tagFilterField]), 0
	case libraryFilterAction:
		if bf, ok := r.Values[backlogFilterField]; ok {
			if bf == "" {
				bf = backlogFilterAll
			}
			if !validBacklogFilter(bf) {
				return nil, invalid(t.invalidAction)
			}
			st.BacklogFilter = bf
		}
		if tf, ok := r.Values[tagFilterField]; ok {
			st.TagFilter = a.viewTagFilter(tf)
		}
		st.LibraryPage = 0
	case libraryFilterClear:
		st.Query = ""
		st.PlayStatus = playStatusAll
		st.BacklogFilter = backlogFilterAll
		st.RatingFilter = ratingFilterAll
		st.TagFilter = ""
		st.LibraryPage = 0
	case "back":
		if st.Pushed {
			return &wire.ActionResult{Pop: true}, nil
		}
		if st.GuideAppID != 0 && (st.GuideEntryID != "" || st.GuideBuildID != "") {
			st.GuideEntryID, st.GuideBuildID, st.GuideEditNoteID = "", "", ""
			break
		}
		if (st.Tab == tabTopics || st.Tab == tabInsights) && st.AppID == 0 && st.TopicAppID == 0 {
			st.Tab = tabLibrary
		}
		st.clearSubViews()
	case topicViewAction:
		tv := r.Values[topicViewField]
		if st.TopicAppID == 0 || !validTopicView(tv) {
			return nil, invalid(t.invalidAction)
		}
		st.TopicView = tv
	case topicSearchAction:
		if st.TopicAppID == 0 {
			return nil, invalid(t.invalidAction)
		}
		st.TopicView = topicViewTables
		st.TopicQuery = a.viewQuery(r.Values["q"])
	case topicClearSearchAction:
		if st.TopicAppID == 0 {
			return nil, invalid(t.invalidAction)
		}
		st.TopicView = topicViewTables
		st.TopicQuery = ""
	case topicPinAction, topicUnpinAction:
		if st.TopicAppID == 0 || a.stores.topics == nil {
			return nil, invalid(t.invalidAction)
		}
		if err := a.stores.topics.setPinned(st.TopicAppID, r.Action == topicPinAction); err != nil {
			return nil, &ext.Error{Code: "internal", Message: t.topics.storeUnavailable}
		}
		if tab := r.Values[topicViewModelKey]; validTopicView(tab) {
			st.TopicView = tab
		}
	case topicRefreshAction:
		return a.topicRefreshComposeAction(t, st)
	case topicBuildSubmitAction:
		return a.topicBuildSubmitComposeAction(r, t)
	case topicDeleteAction:
		return a.topicDeleteConfirmAction(ctx, t, st)
	case openMahjongAction, openMahjongAnalyzerAction:
		return a.openMahjongFromTopic(r), nil
	case mahjongModeAction:
		mode := r.Values[mahjongModeField]
		if !st.Mahjong || !validMahjongMode(mode) {
			return nil, invalid(t.invalidAction)
		}
		st.MahjongMode = mode
		if mode == mahjongModeTrainer && st.MahjongHand == "" {
			a.nextMahjongDrill(&st)
		}
	case mahjongNextHandAction:
		if !st.Mahjong {
			return nil, invalid(t.invalidAction)
		}
		st.MahjongMode = mahjongModeTrainer
		a.nextMahjongDrill(&st)
	case mahjongOpenInAnalyzerAction:
		if !st.Mahjong || st.MahjongHand == "" {
			return nil, invalid(t.invalidAction)
		}
		st.MahjongMode = mahjongModeAnalyzer
		st.MahjongAnalyzeHand = st.MahjongHand
		st.MahjongAnalyzeVis = ""
	case mahjongAnalyzeSubmitAction:
		if !st.Mahjong {
			return nil, invalid(t.invalidAction)
		}
		st.MahjongMode = mahjongModeAnalyzer
		st.MahjongAnalyzeHand = cleanText(strings.TrimSpace(r.Values[mahjongHandField]), 128)
		st.MahjongAnalyzeVis = cleanText(strings.TrimSpace(r.Values[mahjongVisibleField]), 256)
		return &wire.ActionResult{View: a.mahjongPage(a.steamData, t, st, true)}, nil
	case mahjongAnalyzeClearAction:
		if !st.Mahjong {
			return nil, invalid(t.invalidAction)
		}
		st.MahjongMode = mahjongModeAnalyzer
		st.MahjongAnalyzeHand = ""
		st.MahjongAnalyzeVis = ""
	case mahjongAskAIAction:
		return a.mahjongAskAIAction(t, st)
	case gameNewsAction:
		st.clearSubViews()
		st.News = true
	case recapAction:
		return pushPage(pageState{Tab: tabInsights, InsightsView: insightsViewRecap}), nil
	case openAchievementsAction:
		return pushPage(pageState{Tab: tabInsights, InsightsView: insightsViewAchievements}), nil
	case recapPeriodAction:
		period := recapPeriod(r.Values["period"])
		if st.Tab != tabInsights || !slices.Contains(recapPeriods[:], period) {
			return nil, invalid(t.invalidAction)
		}
		st.InsightsView = insightsViewRecap
		st.Recap = period
	case insightsViewAction:
		view := r.Values[insightsViewField]
		if st.Tab != tabInsights || !validInsightsView(view) {
			return nil, invalid(t.invalidAction)
		}
		st.clearSubViews()
		st.InsightsView = view
	case insightsHydrateValueAction:
		return a.hydrateValueAction(ctx, r, t, st)
	case "recent-next":
		st.RecentPage++
	case "recent-previous":
		st.RecentPage--
	case "library-next":
		st.LibraryPage++
	case "library-previous":
		st.LibraryPage--
	case "wishlist-next":
		st.WishPage++
	case "wishlist-previous":
		st.WishPage--
	case coopPickAction:
		if !a.config.FriendsRadarEnabled || !a.hasKey() {
			return nil, invalid(t.invalidAction)
		}
		if st.FriendCoopID == "" {
			return pushPage(pageState{CoopPicking: true}), nil
		}
		st.CoopPicking, st.CoopPage = true, 0
	case coopCompareAction:
		if !st.CoopPicking || st.FriendCoopID == "" {
			return nil, invalid(t.invalidAction)
		}
		st.CoopPicking, st.CoopPage, st.CoopMode = false, 0, coopModeAll
	case coopModeAction:
		mode := r.Values[coopModeModelKey]
		if st.FriendCoopID == "" || !validCoopMode(mode) {
			return nil, invalid(t.invalidAction)
		}
		st.CoopMode = mode
	case "coop-next", "coop-previous":
		if r.Action == "coop-next" {
			st.CoopPage++
		} else {
			st.CoopPage--
		}
		if mode := r.Values[coopModeModelKey]; validCoopMode(mode) {
			st.CoopMode = mode
		}
	case "watch-next":
		st.WatchPage++
	case "watch-previous":
		st.WatchPage--
	case saleToggleAction:
		st.SaleOpen = !st.SaleOpen
	case salePlanAction:
		amount, ok := market.ParseUnits(r.Values[saleBudgetField])
		if st.Tab != tabWishlist || !st.SaleOpen || !market.ValidCurrency(st.SaleCurrency) {
			return nil, invalid(t.invalidAction)
		}
		if !ok {
			return nil, invalid(t.sale.invalid)
		}
		st.SaleBudget, st.SalePage = amount, 0
	case "sale-next":
		st.SalePage++
	case "sale-previous":
		st.SalePage--
	case watchAddAction, watchRemoveAction, watchSaveAction:
		return a.storeTargetAction(ctx, r, t, st)
	case "backlog-save", "backlog-clear":
		return a.backlogAction(ctx, r, t, st)
	case achievementPinAction, achievementUnpinAction:
		return a.changeAchievementPin(ctx, r, t, st)
	case wishlistTargetSaveAction, wishlistTargetClearAction:
		if st.From == storeSection {
			return a.storeTargetAction(ctx, r, t, st)
		}
		return a.wishlistTargetAction(ctx, r, t, st)
	default:
		if res, handled, hErr := a.handleGuideAction(ctx, r, t, &st); handled {
			return res, hErr
		}
		if strings.HasPrefix(r.Action, watchRemovePrefix) || strings.HasPrefix(r.Action, watchEditPrefix) {
			id, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimPrefix(r.Action, watchRemovePrefix), watchEditPrefix), 10, 32)
			if err != nil || id == 0 || st.Tab != tabWishlist {
				return nil, invalid(t.invalidAction)
			}
			scope := publicTargetScope
			if a.setup == "" {
				var issue problem
				scope, issue = a.confirmedAccountID(ctx, true)
				if issue != "" {
					return nil, &ext.Error{Code: string(issue), Message: t.message(issue, false)}
				}
			}
			if st.WatchScope != scope {
				return nil, invalid(t.wishTarget.accountChanged)
			}
			if strings.HasPrefix(r.Action, watchEditPrefix) {
				return pushPage(pageState{From: storeSection, AppID: uint32(id), EditTarget: true}), nil
			}
			if err := a.setPriceWatch(scope, uint32(id), "", false); err != nil {
				return nil, &ext.Error{Code: string(problemWishlistTargetStore), Message: t.message(problemWishlistTargetStore, false)}
			}
		} else if friendID, ok := strings.CutPrefix(r.Action, coopTogglePrefix); ok {
			if !st.CoopPicking || !validSteamID(friendID) {
				return nil, invalid(t.invalidAction)
			}
			selected := st.coopSelection()
			if index := slices.Index(selected, friendID); index >= 0 {
				selected = slices.Delete(selected, index, index+1)
			} else {
				if len(selected) >= maxGroupFriends {
					return nil, invalid(t.coopUI.choose)
				}
				selected = append(selected, friendID)
			}
			st.FriendCoopID, st.CoopPeers = "", nil
			if len(selected) > 0 {
				st.FriendCoopID, st.CoopPeers = selected[0], selected[1:]
			}
		} else if friendID, ok := strings.CutPrefix(r.Action, friendCoopPrefix); ok {
			if !validSteamID(friendID) || !a.steamData.config.FriendsRadarEnabled || !a.steamData.hasKey() {
				return nil, invalid(t.invalidAction)
			}
			return pushPage(pageState{FriendCoopID: friendID}), nil
		} else if rawID, ok := strings.CutPrefix(r.Action, openStorePagePrefix); ok {
			id, parseErr := strconv.ParseUint(rawID, 10, 32)
			if parseErr != nil || id == 0 {
				return nil, invalid(t.invalidAction)
			}
			return pushPage(pageState{AppID: uint32(id), From: storeSection}), nil
		} else if rawID, ok := strings.CutPrefix(r.Action, openTopicPrefix); ok {
			id, parseErr := strconv.ParseUint(rawID, 10, 32)
			if parseErr != nil || id == 0 {
				return nil, invalid(t.invalidAction)
			}
			sectionID, readErr := a.stores.topics.recordRead(uint32(id), "", a.clock())
			opened := pushPage(pageState{TopicAppID: uint32(id), TopicView: topicViewSections, TopicSection: sectionID})
			if readErr != nil {
				opened.Toast = t.topics.storeUnavailable
			}
			return opened, nil
		} else if rawID, ok := strings.CutPrefix(r.Action, buildTopicPrefix); ok {
			id, parseErr := strconv.ParseUint(rawID, 10, 32)
			if parseErr != nil || id == 0 {
				return nil, invalid(t.invalidAction)
			}
			return a.triggerTopicCompose(t, "topic_build", uint32(id), "", "")
		} else if sectionID, ok := strings.CutPrefix(r.Action, topicSelectSectionPrefix); ok {
			if st.TopicAppID == 0 || sectionID == "" {
				return nil, invalid(t.invalidAction)
			}
			st.TopicView = topicViewSections
			if _, readErr := a.stores.topics.recordRead(st.TopicAppID, sectionID, a.clock()); readErr == errTopicChanged {
				return a.topicChanged(ctx, t, st), nil
			} else if readErr != nil {
				return nil, &ext.Error{Code: "internal", Message: t.topics.storeUnavailable}
			}
			st.TopicSection = sectionID
		} else if drillID, ok := strings.CutPrefix(r.Action, topicDrillSelectPrefix); ok {
			if st.TopicAppID == 0 || drillID == "" {
				return nil, invalid(t.invalidAction)
			}
			st.TopicView = topicViewDrills
			topic, getErr := a.stores.topics.Get(st.TopicAppID, "")
			if getErr != nil {
				return nil, &ext.Error{Code: "internal", Message: t.topics.storeUnavailable}
			}
			if topic == nil || topic.drillIndex(drillID) < 0 {
				return a.topicChanged(ctx, t, st), nil
			}
			st.TopicDrillID = drillID
			st.TopicDrillPick = 0
		} else if answer, ok := strings.CutPrefix(r.Action, topicDrillAnswerPrefix); ok {
			return a.topicDrillAnswerAction(ctx, t, st, answer)
		} else if rawTile, ok := strings.CutPrefix(r.Action, mahjongDiscardPrefix); ok {
			return a.mahjongDiscardAction(t, st, rawTile)
		} else if missedHand, ok := strings.CutPrefix(r.Action, mahjongRetryMissedPrefix); ok {
			if !st.Mahjong {
				return nil, invalid(t.invalidAction)
			}
			analysis, parseErr := AnalyzeMahjongHand(missedHand, "")
			if parseErr != nil {
				return nil, invalid(t.invalidAction)
			}
			st.MahjongMode = mahjongModeTrainer
			st.MahjongHand = analysis.Hand
			st.MahjongPick = ""
		} else if presetID, ok := strings.CutPrefix(r.Action, mahjongPresetPrefix); ok {
			if !st.Mahjong {
				return nil, invalid(t.invalidAction)
			}
			idx := slices.IndexFunc(mahjongClassicPresets, func(p mahjongPreset) bool { return p.id == presetID })
			if idx < 0 {
				return nil, invalid(t.invalidAction)
			}
			st.MahjongMode = mahjongModeAnalyzer
			st.MahjongAnalyzeHand = mahjongClassicPresets[idx].hand
			st.MahjongAnalyzeVis = mahjongClassicPresets[idx].visible
		} else if res, handled, colErr := a.handleCollectionAction(ctx, r, t, &st); handled {
			return res, colErr
		} else {
			from, rawID, ok := strings.Cut(r.Action, "-game-")
			if from == "wish" {
				from = wishSection
			}
			id, parseErr := strconv.ParseUint(rawID, 10, 32)
			if !ok || parseErr != nil || id == 0 || (from != recentSection && from != librarySection && from != wishSection && from != storeSection && from != tonightSection) {
				return nil, invalid(t.invalidAction)
			}
			return pushPage(pageState{AppID: uint32(id), From: from}), nil
		}
	}
	view := a.page(ctx, t, st, refresh)
	if refresh && r.Hub != nil {
		_ = r.Hub.Invalidate(summaryID)
	}
	return &wire.ActionResult{View: view}, nil
}

func window(total int, index *int) (start, end int) {
	*index = min(max(0, (total-1)/pageSize), max(0, *index))
	start = *index * pageSize
	return start, min(start+pageSize, total)
}

func addPager(t *text, section *wire.Section, kind string, start, end, total int) {
	if start > 0 {
		section.Items = append(section.Items, button(t.previous, kind+"-previous"))
	}
	if end < total {
		section.Items = append(section.Items, button(t.next, kind+"-next"))
	}
	if total > pageSize {
		section.Footer = joinText(section.Footer, fmt.Sprintf(t.showing, start+1, end, total))
	}
}

func button(title, action string) wire.Component {
	return wire.Component{Type: wire.ComponentButton, Title: title, Action: &wire.Action{ID: action}}
}

func aiComposeRow(t *text, title, action string) wire.Component {
	return wire.Component{
		Type:      wire.ComponentRow,
		Key:       action,
		Title:     title,
		Icon:      wire.NavIconBolt,
		IconColor: "blue",
		Badge:     &wire.Badge{Text: t.aiBadge, Color: "blue"},
		Action:    &wire.Action{ID: action},
	}
}

func empty(message string) wire.Component {
	return wire.Component{Type: wire.ComponentEmpty, Title: message}
}

func emptyWithIcon(message, icon string) wire.Component {
	return wire.Component{Type: wire.ComponentEmpty, Title: message, Icon: icon}
}

func joinText(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + " " + b
}
