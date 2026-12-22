package main

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	tabTopics = "topics"

	topicViewSections = "sections"
	topicViewTables   = "tables"
	topicViewDrills   = "drills"
	topicViewSources  = "sources"

	topicViewModelKey = "topic_tab"

	topicViewAction          = "topic-view"
	topicViewField           = "topic_view"
	topicSearchAction        = "topic-wiki-search"
	topicClearSearchAction   = "topic-wiki-clear"
	topicRefreshAction       = "topic-refresh-ai"
	topicPinAction           = "topic-pin"
	topicUnpinAction         = "topic-unpin"
	topicDeleteAction        = "topic-delete"
	topicBuildSubmitAction   = "topic-build-submit"
	topicBuildAppIDField     = "topic_appid"
	topicBuildNameField      = "topic_name"
	openTopicPrefix          = "open-topic-"
	buildTopicPrefix         = "build-topic-"
	topicSelectSectionPrefix = "topic-section-id-"
	topicDrillSelectPrefix   = "topic-drill-select-id-"
	topicDrillAnswerPrefix   = "topic-drill-answer-"

	topicLibraryStartersLimit = 6
	maxWireTableCols          = 8
	maxWireTableRows          = 100

	mahjongTrainerModule = "mahjong_trainer"

	// Prompt IDs and texts MUST match extensions/steam/persona-extension.json
	// contributes.prompts character-for-character for Persona Core checkOpenURL compliance.
	gameRecommendPromptID   = "steam-game-recommend"
	gameRecommendPromptText = "请用 steam-game-discovery 技能搜索 Steam 商店，结合我的游戏库、游玩历史、评分和愿望单，按类型、心情、预算和平台（含 Steam Deck）推荐 3–5 款游戏，排除已拥有的游戏。偏好不全时，先根据可用的游戏库信息推荐，再请我补充。若当前对话无法使用技能或工具，请停止调研并说明限制。仅在返回 discovery_disabled 时提示我开启 Steam 扩展的 discovery_tools_enabled。"
	topicBuildPromptID      = "steam-topic-build"
	topicBuildPromptText    = "请用 steam_topic_context 读取 topic_build 的游戏，结合可用的 Steam 游玩进度和可靠攻略来源，用 steam_topic_upsert 保存一个结构化专题。"
	topicRefreshPromptID    = "steam-topic-refresh"
	topicRefreshPromptText  = "请用 steam_topic_context 读取 topic_refresh 的游戏。检查已有专题、近期官方更新和可用的成就进度，用 steam_topic_upsert 更新需要修订的内容。"
)

type topicShowcaseGame struct {
	appID  uint32
	enName string
	zhName string
}

var topicShowcaseGames = []topicShowcaseGame{
	{appID: mahjongSoulAppID, enName: "Mahjong Soul", zhName: "雀魂麻将"},
	{appID: 646570, enName: "Slay the Spire", zhName: "杀戮尖塔"},
}

var storeAppURLPattern = regexp.MustCompile(`(?i)(?:^|/)app/(\d+)(?:[/?#]|$)`)

func validTopicView(v string) bool {
	switch v {
	case topicViewSections, topicViewTables, topicViewDrills, topicViewSources:
		return true
	default:
		return false
	}
}

func normalizedTopicView(v string) string {
	if validTopicView(v) {
		return v
	}
	return topicViewSections
}

func topicComposeURL(promptID, exactText string) string {
	return "persona://compose?prompt=" + url.QueryEscape(promptID) + "&text=" + url.QueryEscape(exactText)
}

func parseTopicAppIDInput(raw string) (uint32, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	if id, err := strconv.ParseUint(trimmed, 10, 32); err == nil && id > 0 {
		return uint32(id), true
	}
	if m := storeAppURLPattern.FindStringSubmatch(trimmed); len(m) == 2 {
		if id, err := strconv.ParseUint(m[1], 10, 32); err == nil && id > 0 {
			return uint32(id), true
		}
	}
	return 0, false
}

func (a *app) hasTopic(appID uint32) bool {
	if a == nil || a.steamData == nil || a.stores.topics == nil || appID == 0 {
		return false
	}
	topic, err := a.stores.topics.Get(appID, "")
	return err == nil && topic != nil
}

func topicEntryButton(t *text, appID uint32, hasTopic bool) wire.Component {
	id := appIDText(appID)
	title := t.topics.openGameHubBtn
	switch {
	case hasTopic:
		title = t.topics.openTopicBtn
	case appID == mahjongSoulAppID:
		title = t.topics.openMahjongHubBtn
	}
	return wire.Component{
		Type:   wire.ComponentButton,
		Key:    "open-topic-" + id,
		Title:  title,
		Action: &wire.Action{ID: openTopicPrefix + id},
	}
}

// cachedAccountGames returns cached recent and library games without making any network calls.
func (d *steamData) cachedAccountGames() (recent, library []game) {
	if d == nil || d.keyReadIssue() != "" {
		return nil, nil
	}
	id := d.config.SteamID
	if d.config.steamIDIsVanity {
		resolved := d.vanity.Peek(id, vanityTTL)
		if resolved == nil || !validSteamID(*resolved) {
			return nil, nil
		}
		id = *resolved
	}
	if profile := d.profile.Peek(id, maxStaleAge); profile == nil || !profile.Public || profile.SteamID != id {
		return nil, nil
	}
	if list := d.recent.Peek(id, maxStaleAge); list != nil {
		recent = list.Games
	}
	if list := d.library.Peek(id, maxStaleAge); list != nil {
		library = list.Games
	}
	return recent, library
}

func (d *steamData) cachedTopicStarters(limit int, saved map[uint32]bool) []game {
	recent, library := d.cachedAccountGames()
	if len(recent) == 0 && len(library) == 0 {
		return nil
	}
	seen := make(map[uint32]bool, limit)
	out := make([]game, 0, limit)
	add := func(g game) {
		if len(out) >= limit || g.AppID == 0 || seen[g.AppID] || saved[g.AppID] {
			return
		}
		seen[g.AppID] = true
		out = append(out, g)
	}
	for _, g := range recent {
		add(g)
	}
	if len(out) < limit && len(library) > 0 {
		sorted := slices.Clone(library)
		slices.SortFunc(sorted, comparePlaytime)
		for _, g := range sorted {
			add(g)
		}
	}
	return out
}

func (d *steamData) cachedOwnedGame(appID uint32) (game, string, bool) {
	recent, library := d.cachedAccountGames()
	if i := slices.IndexFunc(library, func(g game) bool { return g.AppID == appID }); i >= 0 {
		return library[i], librarySection, true
	}
	if i := slices.IndexFunc(recent, func(g game) bool { return g.AppID == appID }); i >= 0 {
		return recent[i], recentSection, true
	}
	return game{}, "", false
}

func (d *steamData) cachedOwnedDetailSource(appID uint32) string {
	_, source, _ := d.cachedOwnedGame(appID)
	return source
}

func showcaseGameName(t *text, sc topicShowcaseGame) string {
	if t.storeLanguage == "schinese" {
		return sc.zhName
	}
	return sc.enName
}

func (a *app) resolveTopicGameTitle(t *text, appID uint32, savedName string) string {
	if strings.TrimSpace(savedName) != "" {
		return t.gameName(appID, savedName)
	}
	if a != nil && a.steamData != nil {
		if owned, _, ok := a.steamData.cachedOwnedGame(appID); ok && owned.Name != "" {
			return t.gameName(appID, owned.Name)
		}
		if a.publicStore != nil {
			if known, ok := a.publicStore.lookupKnown(appID); ok && known.Name != "" {
				return t.gameName(appID, known.Name)
			}
		}
	}
	for _, sc := range topicShowcaseGames {
		if sc.appID == appID {
			return showcaseGameName(t, sc)
		}
	}
	return t.gameName(appID, "")
}

func (a *app) resolveCachedGameName(appID uint32) string {
	if a != nil && a.steamData != nil && a.stores.topics != nil {
		if topic, err := a.stores.topics.Get(appID, ""); err == nil && topic != nil && topic.GameName != "" {
			return topic.GameName
		}
	}
	if a != nil && a.steamData != nil {
		recent, library := a.steamData.cachedAccountGames()
		for _, list := range [][]game{recent, library} {
			if i := slices.IndexFunc(list, func(g game) bool { return g.AppID == appID }); i >= 0 && list[i].Name != "" {
				return list[i].Name
			}
		}
		if a.publicStore != nil {
			if known, ok := a.publicStore.lookupKnown(appID); ok && known.Name != "" {
				return known.Name
			}
		}
	}
	for _, item := range topicShowcaseGames {
		if item.appID == appID {
			return item.enName
		}
	}
	return ""
}

// latestCachedOfficialNews reads only cached official Steam news for appID with zero network calls.
func (a *app) latestCachedOfficialNews(appID uint32) *gameNewsItem {
	if a == nil || a.publicData == nil || appID == 0 {
		return nil
	}
	var latest *gameNewsItem
	for _, summary := range []bool{false, true} {
		key := fmt.Sprintf("%d/true/%t", appID, summary)
		items := a.publicData.news.Peek(key, maxStaleAge)
		if items == nil {
			continue
		}
		for i := range *items {
			post := (*items)[i]
			if post.Date <= 0 {
				continue
			}
			if latest == nil || post.Date > latest.Date {
				cp := post
				latest = &cp
			}
		}
	}
	return latest
}

func (a *app) newerGuidePatch(topic *GameTopic) *gameNewsItem {
	latest := a.latestCachedOfficialNews(topic.AppID)
	if latest == nil || topic.UpdatedAt.IsZero() || latest.Date <= topic.UpdatedAt.Unix() {
		return nil
	}
	return latest
}

func mahjongPracticeSections(t *text, stats MahjongPracticeStats, meta uiReqMeta) []wire.Section {
	var launchItems []wire.Component
	if meta.isWeb() {
		launchItems = []wire.Component{
			{
				Type:   wire.ComponentButton,
				Key:    "topic-mahjong-open-trainer",
				Title:  t.topics.mahjongWebEnterTableBtn,
				Action: &wire.Action{ID: openMahjongAction},
			},
			detailActionRow(
				"topic-mahjong-open-analyzer",
				t.topics.mahjongWebStandardTitle,
				t.topics.mahjongWebStandardSubtitle,
				wire.NavIconChart,
				"blue",
				openMahjongAnalyzerAction,
			),
		}
	} else {
		launchItems = []wire.Component{
			{
				Type:   wire.ComponentButton,
				Key:    "topic-mahjong-open-trainer",
				Title:  t.topics.mahjongNativeTrainerBtn,
				Action: &wire.Action{ID: openMahjongAction},
			},
			detailActionRow(
				"topic-mahjong-open-analyzer",
				t.topics.mahjongNativeAnalyzerTitle,
				t.topics.mahjongNativeAnalyzerDetail,
				wire.NavIconChart,
				"blue",
				openMahjongAnalyzerAction,
			),
		}
	}

	out := []wire.Section{{
		Key:       "topic-mahjong-launch",
		Title:     t.topics.mahjongShowcaseTitle,
		Icon:      wire.NavIconExtension,
		IconColor: "indigo",
		Items:     launchItems,
	}}

	if stats.TotalAttempts > 0 {
		hitRatio := float64(stats.OptimalHits) / float64(stats.TotalAttempts)
		hitColor := wire.ColorAmber
		if hitRatio >= 0.70 {
			hitColor = wire.ColorGreen
		}
		tiles := []wire.Tile{
			gaugeTile(
				"topic-mahjong-hit-gauge",
				t.mahjong.statHitRate,
				fmt.Sprintf("%d / %d", stats.OptimalHits, stats.TotalAttempts),
				"",
				"",
				hitColor,
				hitRatio,
			),
			{
				Key:   "topic-mahjong-attempts-tile",
				Title: truncateRunes(t.mahjong.statAttempts, 40),
				Value: strconv.Itoa(stats.TotalAttempts),
				Icon:  wire.NavIconChart,
				Color: wire.ColorIndigo,
			},
			{
				Key:      "topic-mahjong-streak-tile",
				Title:    truncateRunes(t.mahjong.statStreak, 40),
				Subtitle: truncateRunes(fmt.Sprintf(t.topics.mahjongBestStreakFmt, stats.BestStreak), 80),
				Value:    strconv.Itoa(stats.CurrentStreak),
				Icon:     wire.NavIconStar,
				Color:    wire.ColorAmber,
			},
		}
		out = append(out, wire.Section{
			Key:       "topic-mahjong-stats-section",
			Title:     t.topics.mahjongPracticeSection,
			Icon:      wire.NavIconGauge,
			IconColor: "green",
			Items: []wire.Component{{
				Type:       wire.ComponentGrid,
				Key:        "topic-mahjong-stats",
				MaxColumns: 3,
				Tiles:      tiles,
			}},
		})
	}

	return out
}

func (a *app) openMahjongFromTopic(r *ext.UIRequest) *wire.ActionResult {
	if strings.EqualFold(r.Platform, wire.PlatformWeb) && r.Action == openMahjongAction {
		return &wire.ActionResult{Push: &wire.Push{UI: "mahjong-table"}}
	}
	st := pageState{Mahjong: true, MahjongMode: mahjongModeAnalyzer}
	if r.Action == openMahjongAction {
		st.MahjongMode = mahjongModeTrainer
		a.nextMahjongDrill(&st)
	}
	return pushPage(st)
}

func (a *app) topicsTab(d *steamData, t *text, st pageState, publicOnly bool) *wire.View {
	epoch := d.cache.disk.Generation()
	var topics []GameTopicSummary
	var listErr error
	var mahjongStats MahjongPracticeStats
	if d.stores.topics != nil {
		topics, listErr = d.stores.topics.List()
		mahjongStats, _ = d.stores.topics.MahjongStats()
	}

	headerSection := wire.Section{
		Key:  "topics-hub-intro",
		Span: wire.SectionSpanFull,
		Link: &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
		Items: []wire.Component{{
			Type:     wire.ComponentHeader,
			Key:      "topics-hub-header",
			Title:    t.topics.hubTitle,
			Subtitle: t.topics.hubSubtitle,
			Badges:   []wire.Badge{{Text: t.topics.localBadge, Tone: wire.TonePositive}},
		}},
	}

	var artworkIDs []uint32
	featuredSeen := make(map[uint32]bool, len(topics)+len(topicShowcaseGames))
	featuredTiles := make([]wire.Tile, 0, len(topics)+len(topicShowcaseGames))

	for _, item := range topics {
		if item.AppID == 0 || featuredSeen[item.AppID] {
			continue
		}
		featuredSeen[item.AppID] = true
		artworkIDs = append(artworkIDs, item.AppID)

		id := appIDText(item.AppID)
		counts := fmt.Sprintf(t.topics.countsFmt, item.Sections, item.Tables, item.Drills)
		tile := wire.Tile{
			Key:    "topic-tile-" + id,
			Title:  truncateRunes(t.gameName(item.AppID, item.GameName), 40),
			Image:  &wire.ImageSource{Ref: appHeaderRef(item.AppID)},
			Action: &wire.Action{ID: openTopicPrefix + id},
		}
		if item.AppID == mahjongSoulAppID {
			tile.Badge = &wire.Badge{Text: t.topics.mahjongTableBadge, Tone: wire.TonePositive}
			if mahjongStats.TotalAttempts > 0 {
				pct := float64(mahjongStats.OptimalHits) * 100 / float64(mahjongStats.TotalAttempts)
				tile.Subtitle = truncateRunes(fmt.Sprintf(t.mahjong.hubStatsFmt, mahjongStats.TotalAttempts, pct), 80)
				tile.Value = truncateRunes(t.topics.readyBadge, 40)
			} else if item.Sections > 0 || item.Tables > 0 || item.Drills > 0 {
				tile.Subtitle = truncateRunes(counts, 80)
				tile.Value = truncateRunes(t.topics.readyBadge, 40)
			} else {
				tile.Subtitle = truncateRunes(t.topics.mahjongFeaturedSubtitle, 80)
				tile.Value = truncateRunes(t.topics.readyBadge, 40)
			}
		} else {
			tile.Badge = &wire.Badge{Text: t.topics.readyBadge, Tone: wire.TonePositive}
			if item.Sections > 0 || item.Tables > 0 || item.Drills > 0 {
				tile.Subtitle = truncateRunes(counts, 80)
			} else if item.Subtitle != "" {
				tile.Subtitle = truncateRunes(item.Subtitle, 80)
			} else {
				tile.Subtitle = truncateRunes(t.topics.readyBadge, 80)
			}
			if !item.UpdatedAt.IsZero() {
				tile.Value = item.UpdatedAt.UTC().Format(time.DateOnly)
			}
		}
		if item.LastSectionTitle != "" {
			tile.Subtitle = truncateRunes(fmt.Sprintf(t.topics.resumeFmt, item.LastSectionTitle), 80)
			tile.Value = item.LastReadAt.UTC().Format(time.DateOnly)
		}
		if item.Pinned {
			tile.Badge = &wire.Badge{Text: t.topics.pinned, Tone: wire.TonePositive}
		}
		featuredTiles = append(featuredTiles, tile)
	}

	for _, sc := range topicShowcaseGames {
		if featuredSeen[sc.appID] {
			continue
		}
		featuredSeen[sc.appID] = true
		artworkIDs = append(artworkIDs, sc.appID)

		id := appIDText(sc.appID)
		tile := wire.Tile{
			Key:    "topic-tile-" + id,
			Title:  truncateRunes(showcaseGameName(t, sc), 40),
			Image:  &wire.ImageSource{Ref: appHeaderRef(sc.appID)},
			Action: &wire.Action{ID: openTopicPrefix + id},
		}
		if sc.appID == mahjongSoulAppID {
			tile.Badge = &wire.Badge{Text: t.topics.mahjongTableBadge, Tone: wire.TonePositive}
			if mahjongStats.TotalAttempts > 0 {
				pct := float64(mahjongStats.OptimalHits) * 100 / float64(mahjongStats.TotalAttempts)
				tile.Subtitle = truncateRunes(fmt.Sprintf(t.mahjong.hubStatsFmt, mahjongStats.TotalAttempts, pct), 80)
			} else {
				tile.Subtitle = truncateRunes(t.topics.mahjongFeaturedSubtitle, 80)
			}
		} else {
			tile.Badge = &wire.Badge{Text: t.topics.featuredBadge, Color: "blue"}
			tile.Subtitle = truncateRunes(t.topics.featuredEnterHint, 80)
		}
		featuredTiles = append(featuredTiles, tile)
	}

	featuredItems := make([]wire.Component, 0, 2)
	if listErr != nil {
		featuredItems = append(featuredItems, emptyWithIcon(t.topics.storeUnavailable, wire.NavIconWarning))
	}
	if len(featuredTiles) > 0 {
		featuredItems = append(featuredItems, wire.Component{
			Type:       wire.ComponentGrid,
			Key:        "topics-featured-grid",
			MaxColumns: 3,
			Tiles:      featuredTiles,
		})
	}
	featuredSection := wire.Section{
		Key:   "topics-gallery-featured",
		Title: t.topics.featuredSection,
		Icon:  wire.NavIconDoc,
		Span:  wire.SectionSpanFull,
		Items: featuredItems,
	}

	sections := []wire.Section{headerSection, featuredSection}

	if !publicOnly {
		cachedPicks := d.cachedTopicStarters(topicLibraryStartersLimit, featuredSeen)
		if len(cachedPicks) > 0 {
			libTiles := make([]wire.Tile, 0, len(cachedPicks))
			for _, g := range cachedPicks {
				id := appIDText(g.AppID)
				artworkIDs = append(artworkIDs, g.AppID)
				tile := wire.Tile{
					Key:      "topic-lib-tile-" + id,
					Title:    truncateRunes(t.gameName(g.AppID, g.Name), 40),
					Subtitle: truncateRunes(fmt.Sprintf(t.topics.libraryTilePlaytimeFmt, t.playtime(uint64(g.PlaytimeForever))), 80),
					Image:    &wire.ImageSource{Ref: appHeaderRef(g.AppID)},
					Action:   &wire.Action{ID: openTopicPrefix + id},
				}
				if g.Playtime2Weeks > 0 {
					tile.Value = truncateRunes(t.recentTime+" · "+t.playtime(uint64(g.Playtime2Weeks)), 40)
				}
				libTiles = append(libTiles, tile)
			}
			sections = append(sections, wire.Section{
				Key:   "topics-gallery-library",
				Title: t.topics.libraryGallerySection,
				Icon:  wire.NavIconList,
				Span:  wire.SectionSpanFull,
				Items: []wire.Component{{
					Type:       wire.ComponentGrid,
					Key:        "topics-library-grid",
					MaxColumns: 3,
					Tiles:      libTiles,
				}},
			})
		}
	}

	customSection := wire.Section{
		Key:       "topics-custom-entry",
		Title:     t.topics.customSection,
		Icon:      wire.NavIconBolt,
		IconColor: "blue",
		Span:      wire.SectionSpanFull,
		Items: []wire.Component{
			{
				Type:        wire.ComponentField,
				Key:         "topic-build-appid",
				Kind:        wire.FieldKindText,
				Name:        topicBuildAppIDField,
				Label:       t.topics.appIDLabel,
				Placeholder: t.topics.appIDPlaceholder,
				Detail:      t.topics.appIDDetail,
			},
			{
				Type:        wire.ComponentField,
				Key:         "topic-build-name",
				Kind:        wire.FieldKindText,
				Name:        topicBuildNameField,
				Label:       t.topics.gameNameLabel,
				Placeholder: t.topics.gameNamePlaceholder,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "topic-build-submit",
				Title:  t.topics.buildCustomBtn,
				Action: &wire.Action{ID: topicBuildSubmitAction, Submit: true},
			},
		},
	}
	sections = append(sections, customSection)

	if a.images != nil && len(artworkIDs) > 0 {
		a.images.prewarmArtwork(artworkIDs, epoch)
	}

	st.Tab = tabTopics
	return &wire.View{
		Title:    t.tabs.topics,
		Layout:   wire.LayoutColumns,
		State:    ext.EncodeState(st),
		Sections: sections,
	}
}

func (a *app) topicDetailPage(ctx context.Context, d *steamData, t *text, st pageState) *wire.View {
	meta := uiReqMetaFrom(ctx)
	id := appIDText(st.TopicAppID)
	if a.images != nil && st.TopicAppID != 0 {
		a.images.prewarmArtwork([]uint32{st.TopicAppID}, d.cache.disk.Generation())
	}

	var topic *GameTopic
	var getErr error
	var mahjongStats MahjongPracticeStats
	if d.stores.topics != nil {
		topic, getErr = d.stores.topics.Get(st.TopicAppID, "")
		mahjongStats, _ = d.stores.topics.MahjongStats()
	}
	if getErr != nil {
		return &wire.View{
			Title: truncateRunes(a.resolveTopicGameTitle(t, st.TopicAppID, ""), 120),
			State: ext.EncodeState(st),
			Sections: []wire.Section{{
				Key:   "topic-overview",
				Title: t.topics.gameHubTitle,
				Icon:  wire.NavIconDoc,
				Link:  &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
				Items: []wire.Component{
					emptyWithIcon(t.topics.storeUnavailable, wire.NavIconWarning),
					button(t.refresh, "refresh"),
				},
			}},
		}
	}

	ownedGame, ownedFrom, isOwned := d.cachedOwnedGame(st.TopicAppID)

	if topic == nil {
		return a.unbuiltTopicDetailPage(meta, t, st, ownedGame, ownedFrom, isOwned, mahjongStats)
	}

	subView := normalizedTopicView(st.TopicView)
	st.TopicView = subView
	if st.TopicSection == "" {
		st.TopicSection = topic.LastSectionID
	}
	title := a.resolveTopicGameTitle(t, topic.AppID, topic.GameName)
	hasMahjong := slices.Contains(topic.Modules, mahjongTrainerModule) || topic.AppID == mahjongSoulAppID

	subtitle := strings.TrimSpace(topic.Subtitle)
	if subtitle == "" && !topic.UpdatedAt.IsZero() {
		subtitle = fmt.Sprintf(t.topics.updatedOn, topic.UpdatedAt.UTC().Format(time.DateOnly))
	}

	badges := []wire.Badge{{Text: t.topics.localBadge, Tone: wire.TonePositive}}
	if hasMahjong {
		badges = append(badges, wire.Badge{Text: t.topics.mahjongTableBadge, Tone: wire.TonePositive})
	}

	var headerFacts []wire.Fact
	if isOwned {
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconClock,
			Label: t.topics.playtimeLabel,
			Value: t.playtime(uint64(ownedGame.PlaytimeForever)),
		})
	}
	if len(topic.Sections) > 0 || len(topic.Tables) > 0 || len(topic.Drills) > 0 {
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconDoc,
			Label: t.topics.guideContentsLabel,
			Value: fmt.Sprintf(t.topics.countsFmt, len(topic.Sections), len(topic.Tables), len(topic.Drills)),
		})
	}

	pin := button(t.topics.pin, topicPinAction)
	if topic.Pinned {
		pin = button(t.topics.unpin, topicUnpinAction)
	}
	headerExtras := []wire.Component{pin}
	if latest := a.newerGuidePatch(topic); latest != nil {
		hint := wire.Component{
			Type:     wire.ComponentRow,
			Key:      "topic-patch-stale-" + id,
			Title:    t.topics.patchStaleTitle,
			Subtitle: joinWithDot(time.Unix(latest.Date, 0).UTC().Format(time.DateOnly), truncateRunes(latest.Title, 80)),
			Icon:     wire.NavIconInfo,
		}
		if a.ai.availability(topicRefreshAction).canCompose() {
			hint.Badge = &wire.Badge{Text: t.topics.patchStaleBadge, Tone: wire.ToneNeutral}
			hint.Action = &wire.Action{ID: topicRefreshAction}
		}
		headerExtras = append(headerExtras, hint)
	}

	var sideFacts []wire.Component
	if isOwned {
		sideFacts = append(sideFacts, detailMetaRow("topic-side-playtime-"+id, t.topics.playtimeLabel, t.playtime(uint64(ownedGame.PlaytimeForever)), wire.NavIconClock))
		if ownedGame.Playtime2Weeks > 0 {
			sideFacts = append(sideFacts, detailMetaRow("topic-side-recent-"+id, t.topics.recentPlaytimeLabel, t.playtime(uint64(ownedGame.Playtime2Weeks)), wire.NavIconClock))
		}
	}
	if !topic.UpdatedAt.IsZero() {
		sideFacts = append(sideFacts, detailMetaRow("topic-side-updated-"+id, t.topics.metaUpdated, topic.UpdatedAt.UTC().Format(time.DateOnly), wire.NavIconCalendar))
	}
	if len(topic.Tags) > 0 {
		sideFacts = append(sideFacts, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "topic-side-tags-" + id,
			Title:    t.topics.metaTags,
			Subtitle: truncateRunes(strings.Join(topic.Tags, " · "), 160),
			Icon:     wire.NavIconTag,
		})
	}

	sideLinks := []wire.Component{
		detailActionRow("topic-side-store-"+id, t.storeUI.openStorePageBtn, "", wire.NavIconTag, "green", openStorePagePrefix+id),
	}
	if isOwned {
		sideLinks = append(sideLinks, detailActionRow("topic-side-game-"+id, t.topics.landingPlaytimeTitle, "", wire.NavIconClock, "indigo", ownedFrom+"-game-"+id))
	}
	sideLinks = append(sideLinks, aiComposeRow(t, t.topics.refreshWithAI, topicRefreshAction))

	sideSpec := gameDetailSideSpec{
		Key:      "topic-side-info",
		Title:    t.topics.gameInfoTitle,
		Icon:     wire.NavIconInfo,
		AppID:    topic.AppID,
		CoverKey: "topic-hero-" + id,
		CoverAlt: title,
		Facts:    sideFacts,
		Links:    sideLinks,
	}

	tables := topic.Tables
	if st.TopicQuery != "" && d.stores.topics != nil {
		if filtered, err := d.stores.topics.Get(st.TopicAppID, st.TopicQuery); err == nil && filtered != nil {
			tables = filtered.Tables
		}
	}

	sortableTables := meta.supportsLocalVisible()
	buildGuideSecs := func() []wire.Section {
		var secs []wire.Section
		if hasMahjong {
			secs = append(secs, mahjongPracticeSections(t, mahjongStats, meta)...)
		}
		secs = append(secs, topicGuideSections(t, topic, &st)...)
		return secs
	}

	var mainSections []wire.Section
	var model *wire.DataModel
	useLocalTabs := false

	if meta.supportsLocalVisible() {
		guideSecs := withSectionVisible(buildGuideSecs(), modelEqExpr(topicViewModelKey, topicViewSections))
		tableSecs := withSectionVisible(topicTablesSections(t, tables, st.TopicQuery, sortableTables, true), modelEqExpr(topicViewModelKey, topicViewTables))
		drillSecs := withSectionVisible(topicDrillsSections(t, topic, &st), modelEqExpr(topicViewModelKey, topicViewDrills))
		sourceSecs := withSectionVisible(a.topicSourcesSections(d, t, topic), modelEqExpr(topicViewModelKey, topicViewSources))

		totalItems := len(headerExtras) + 2 + len(sideFacts) + len(sideLinks) +
			countWireSectionItems(guideSecs) +
			countWireSectionItems(tableSecs) +
			countWireSectionItems(drillSecs) +
			countWireSectionItems(sourceSecs)

		if totalItems <= v15LocalMultiTabItemBudget {
			useLocalTabs = true
			headerExtras = append(headerExtras, pillsControlBar(
				"topic-subview",
				topicViewModelKey,
				"",
				[]wire.ControlBarOption{
					pillOption(t.topics.modeSections, topicViewSections),
					pillOption(t.topics.modeTables, topicViewTables),
					pillOption(t.topics.modeDrills, topicViewDrills),
					pillOption(t.topics.modeSources, topicViewSources),
				},
			))
			mainSections = append(mainSections, guideSecs...)
			mainSections = append(mainSections, tableSecs...)
			mainSections = append(mainSections, drillSecs...)
			mainSections = append(mainSections, sourceSecs...)
			model = stringDataModel(map[string]string{topicViewModelKey: subView})
			pin.Action.ValueBindings = detailTabBindings(model)
		}
	}

	if !useLocalTabs {
		headerExtras = append(headerExtras, wire.Component{
			Type:   wire.ComponentSegmented,
			Key:    "topic-subview",
			Name:   topicViewField,
			Value:  subView,
			Action: &wire.Action{ID: topicViewAction},
			Choices: []wire.Choice{
				{Value: topicViewSections, Title: t.topics.modeSections},
				{Value: topicViewTables, Title: t.topics.modeTables},
				{Value: topicViewDrills, Title: t.topics.modeDrills},
				{Value: topicViewSources, Title: t.topics.modeSources},
			},
		})
		switch subView {
		case topicViewTables:
			mainSections = append(mainSections, topicTablesSections(t, tables, st.TopicQuery, sortableTables, false)...)
		case topicViewDrills:
			mainSections = append(mainSections, topicDrillsSections(t, topic, &st)...)
		case topicViewSources:
			mainSections = append(mainSections, a.topicSourcesSections(d, t, topic)...)
		default:
			mainSections = append(mainSections, buildGuideSecs()...)
		}
	}

	identity := gameDetailIdentity{
		AppID:        topic.AppID,
		Title:        title,
		Subtitle:     subtitle,
		Badges:       badges,
		Facts:        headerFacts,
		BackTitle:    t.back,
		SectionKey:   "topic-overview",
		SectionTitle: t.topics.gameHubTitle,
		SectionIcon:  wire.NavIconDoc,
		HeaderKey:    "topic-header-" + id,
		ExtraItems:   headerExtras,
	}

	view := buildGameDetailView(t, meta, identity, mainSections, sideSpec, ext.EncodeState(st), model)
	if !useLocalTabs && (subView == topicViewTables || st.TopicQuery != "") {
		view.Search = &wire.Search{
			Placeholder: t.topics.wikiSearchPlaceholder,
			Value:       st.TopicQuery,
			Action:      wire.Action{ID: topicSearchAction},
		}
	}
	return view
}

func (a *app) unbuiltTopicDetailPage(
	meta uiReqMeta,
	t *text,
	st pageState,
	ownedGame game,
	ownedFrom string,
	isOwned bool,
	mahjongStats MahjongPracticeStats,
) *wire.View {
	id := appIDText(st.TopicAppID)
	title := a.resolveTopicGameTitle(t, st.TopicAppID, "")
	isMahjong := st.TopicAppID == mahjongSoulAppID

	badges := make([]wire.Badge, 0, 2)
	if isMahjong {
		badges = append(badges, wire.Badge{Text: t.topics.mahjongTableBadge, Tone: wire.TonePositive})
	} else if isOwned {
		badges = append(badges, wire.Badge{Text: t.topics.inLibraryBadge, Tone: wire.TonePositive})
	}

	var headerFacts []wire.Fact
	if isOwned {
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconClock,
			Label: t.topics.playtimeLabel,
			Value: t.playtime(uint64(ownedGame.PlaytimeForever)),
		})
	}
	if isMahjong && mahjongStats.TotalAttempts > 0 {
		pct := float64(mahjongStats.OptimalHits) * 100 / float64(mahjongStats.TotalAttempts)
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconStar,
			Label: t.topics.mahjongPracticeSection,
			Value: fmt.Sprintf(t.mahjong.hubStatsFmt, mahjongStats.TotalAttempts, pct),
		})
	}

	subtitle := t.topics.landingSubtitle
	if isMahjong {
		subtitle = t.topics.mahjongLandingSubtitle
	}

	var sideFacts []wire.Component
	if isOwned {
		sideFacts = append(sideFacts, detailMetaRow("topic-side-playtime-"+id, t.topics.playtimeLabel, t.playtime(uint64(ownedGame.PlaytimeForever)), wire.NavIconClock))
		if ownedGame.Playtime2Weeks > 0 {
			sideFacts = append(sideFacts, detailMetaRow("topic-side-recent-"+id, t.topics.recentPlaytimeLabel, t.playtime(uint64(ownedGame.Playtime2Weeks)), wire.NavIconClock))
		}
	} else if !isMahjong {
		sideFacts = append(sideFacts, detailMetaRow("topic-side-status-"+id, t.topics.guideContentsLabel, t.topics.noGuideStatus, wire.NavIconDoc))
	}

	var mainSections []wire.Section
	var sideLinks []wire.Component
	if isMahjong {
		mainSections = append(mainSections, mahjongPracticeSections(t, mahjongStats, meta)...)
		mainSections = append(mainSections, wire.Section{
			Key:   "topic-landing-actions",
			Title: t.topics.mahjongGuideSection,
			Icon:  wire.NavIconDoc,
			Items: []wire.Component{
				aiComposeRow(t, t.topics.buildTopicBtn, buildTopicPrefix+id),
			},
		})
		sideLinks = append(sideLinks, detailActionRow(
			"topic-open-store-"+id,
			t.storeUI.openStorePageBtn,
			"",
			wire.NavIconTag,
			"green",
			openStorePagePrefix+id,
		))
		if isOwned {
			sideLinks = append(sideLinks, detailActionRow(
				"topic-open-game-"+id,
				t.topics.landingPlaytimeTitle,
				"",
				wire.NavIconClock,
				"indigo",
				ownedFrom+"-game-"+id,
			))
		}
	} else {
		actionItems := []wire.Component{
			{
				Type:  wire.ComponentText,
				Key:   "topic-landing-hint-" + id,
				Text:  t.topics.landingGuideHint,
				Style: "secondary",
			},
			aiComposeRow(t, t.topics.buildTopicBtn, buildTopicPrefix+id),
			detailActionRow(
				"topic-open-store-"+id,
				t.storeUI.openStorePageBtn,
				t.topics.landingStoreDetail,
				wire.NavIconTag,
				"green",
				openStorePagePrefix+id,
			),
		}
		if isOwned {
			actionItems = append(actionItems, detailActionRow(
				"topic-open-game-"+id,
				t.topics.landingPlaytimeTitle,
				fmt.Sprintf(t.topics.landingPlaytimeDetailFmt, t.playtime(uint64(ownedGame.PlaytimeForever))),
				wire.NavIconClock,
				"indigo",
				ownedFrom+"-game-"+id,
			))
		}
		mainSections = append(mainSections, wire.Section{
			Key:       "topic-landing-actions",
			Title:     t.topics.landingActionsTitle,
			Icon:      wire.NavIconBolt,
			IconColor: "blue",
			Items:     actionItems,
		})
	}

	identity := gameDetailIdentity{
		AppID:        st.TopicAppID,
		Title:        title,
		Subtitle:     subtitle,
		Badges:       badges,
		Facts:        headerFacts,
		BackTitle:    t.back,
		SectionKey:   "topic-overview",
		SectionTitle: t.topics.gameHubTitle,
		SectionIcon:  wire.NavIconDoc,
		HeaderKey:    "topic-header-" + id,
	}
	sideSpec := gameDetailSideSpec{
		Key:      "topic-side-info",
		Title:    t.topics.gameInfoTitle,
		Icon:     wire.NavIconInfo,
		AppID:    st.TopicAppID,
		CoverKey: "topic-hero-" + id,
		CoverAlt: title,
		Facts:    sideFacts,
		Links:    sideLinks,
	}

	return buildGameDetailView(t, meta, identity, mainSections, sideSpec, ext.EncodeState(st), nil)
}

func topicGuideSections(t *text, topic *GameTopic, st *pageState) []wire.Section {
	if len(topic.Sections) == 0 {
		st.TopicSection = ""
		return []wire.Section{{
			Title: t.topics.modeSections,
			Icon:  wire.NavIconDoc,
			Items: []wire.Component{{
				Type:  wire.ComponentEmpty,
				Key:   "topic-sections-empty",
				Title: t.topics.noSections,
				Icon:  wire.NavIconDoc,
			}},
		}}
	}

	selectedIdx := max(0, topic.sectionIndex(st.TopicSection))
	selected := topic.Sections[selectedIdx]
	st.TopicSection = selected.ID

	var out []wire.Section
	if len(topic.Sections) > 1 {
		pickerItems := make([]wire.Component, 0, len(topic.Sections))
		for i, sec := range topic.Sections {
			kindLabel := t.topics.sectionKinds[sec.Kind]
			if kindLabel == "" {
				kindLabel = sec.Kind
			}
			row := wire.Component{
				Type:      wire.ComponentRow,
				Key:       fmt.Sprintf("topic-sec-pick-%d", i),
				Title:     truncateRunes(sec.Title, 120),
				Value:     kindLabel,
				Icon:      wire.NavIconDoc,
				IconColor: "blue",
				Action:    &wire.Action{ID: topicSelectSectionPrefix + sec.ID},
			}
			if i == selectedIdx {
				row.Badge = &wire.Badge{Text: t.topics.activeSection, Tone: wire.TonePositive}
			}
			pickerItems = append(pickerItems, row)
		}
		out = append(out, wire.Section{
			Key:     "topic-sections-picker",
			Title:   t.topics.sectionsListTitle,
			Icon:    wire.NavIconList,
			Columns: 2,
			Items:   pickerItems,
		})
	}

	kindLabel := t.topics.sectionKinds[selected.Kind]
	if kindLabel == "" {
		kindLabel = selected.Kind
	}
	footer := kindLabel
	if !selected.UpdatedAt.IsZero() {
		footer = joinText(footer, "· "+fmt.Sprintf(t.topics.updatedOn, selected.UpdatedAt.UTC().Format(time.DateOnly)))
	}
	out = append(out, wire.Section{
		Key:    "topic-section-body",
		Title:  truncateRunes(selected.Title, 120),
		Icon:   wire.NavIconDoc,
		Footer: footer,
		Items: []wire.Component{
			safeStoreMarkdown("topic-section-md-"+appIDText(topic.AppID), selected.Markdown),
		},
	})
	return out
}

func columnLooksNumeric(rows [][]string, col int) bool {
	seen := false
	for _, r := range rows {
		if col >= len(r) {
			continue
		}
		val := strings.TrimSpace(r[col])
		if val == "" {
			continue
		}
		if _, err := strconv.ParseFloat(val, 64); err != nil {
			return false
		}
		seen = true
	}
	return seen
}

func topicTablesSections(t *text, tables []TopicTable, query string, sortable, inlineSearch bool) []wire.Section {
	var out []wire.Section
	if inlineSearch && (len(tables) > 0 || query != "") {
		searchItems := []wire.Component{
			{
				Type:        wire.ComponentField,
				Key:         "topic-wiki-search-input",
				Kind:        wire.FieldKindText,
				Name:        "q",
				Label:       t.topics.wikiSearchLabel,
				Value:       query,
				Placeholder: t.topics.wikiSearchPlaceholder,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "topic-wiki-search-submit",
				Title:  t.topics.wikiSearchBtn,
				Action: &wire.Action{ID: topicSearchAction, Submit: true},
			},
		}
		if query != "" {
			searchItems = append(searchItems,
				wire.Component{
					Type:   wire.ComponentButton,
					Key:    "topic-wiki-clear",
					Title:  t.topics.wikiClearSearch,
					Action: &wire.Action{ID: topicClearSearchAction},
				},
				wire.Component{
					Type:  wire.ComponentText,
					Key:   "topic-wiki-query-banner",
					Text:  fmt.Sprintf(t.topics.wikiQueryBannerFmt, truncateRunes(query, 40)),
					Style: "secondary",
				},
			)
		}
		out = append(out, wire.Section{
			Key:   "topic-wiki-search",
			Items: searchItems,
		})
	} else if query != "" {
		out = append(out, wire.Section{
			Key: "topic-wiki-query",
			Items: []wire.Component{
				{
					Type:  wire.ComponentText,
					Key:   "topic-wiki-query-banner",
					Text:  fmt.Sprintf(t.topics.wikiQueryBannerFmt, truncateRunes(query, 40)),
					Style: "secondary",
				},
				{
					Type:   wire.ComponentButton,
					Key:    "topic-wiki-clear",
					Title:  t.topics.wikiClearSearch,
					Action: &wire.Action{ID: topicClearSearchAction},
				},
			},
		})
	}

	if len(tables) == 0 {
		msg := t.topics.noTables
		icon := wire.NavIconList
		if query != "" {
			msg = fmt.Sprintf(t.topics.noTableMatches, truncateRunes(query, 40))
			icon = wire.NavIconSearch
		}
		out = append(out, wire.Section{
			Key:   "topic-tables-empty-section",
			Title: t.topics.modeTables,
			Icon:  icon,
			Items: []wire.Component{{
				Type:  wire.ComponentEmpty,
				Key:   "topic-tables-empty",
				Title: msg,
				Icon:  icon,
			}},
		})
		return out
	}

	for idx, tbl := range tables {
		colCount := min(len(tbl.Columns), maxWireTableCols)
		if colCount == 0 {
			continue
		}
		rowCount := min(len(tbl.Rows), maxWireTableRows)
		rows := make([][]string, rowCount)
		for r := 0; r < rowCount; r++ {
			row := make([]string, colCount)
			for c := 0; c < colCount; c++ {
				if c < len(tbl.Rows[r]) {
					row[c] = truncateRunes(tbl.Rows[r][c], wire.StringMost)
				}
			}
			rows[r] = row
		}
		cols := make([]wire.TableColumn, colCount)
		for c := 0; c < colCount; c++ {
			align := wire.TableAlignStart
			if columnLooksNumeric(rows, c) {
				align = wire.TableAlignEnd
			}
			cols[c] = wire.TableColumn{
				Title: truncateRunes(tbl.Columns[c], 200),
				Align: align,
			}
		}

		var footer string
		if len(tbl.Columns) > maxWireTableCols || len(tbl.Rows) > maxWireTableRows {
			footer = fmt.Sprintf(t.topics.tableTruncatedFmt, colCount, len(tbl.Columns), rowCount, len(tbl.Rows))
		}
		if len(tbl.Tags) > 0 {
			footer = joinText(footer, fmt.Sprintf(t.topics.tableTagsFmt, truncateRunes(strings.Join(tbl.Tags, ", "), 200)))
		}
		out = append(out, wire.Section{
			Key:    fmt.Sprintf("topic-table-sec-%d", idx),
			Title:  truncateRunes(tbl.Title, 120),
			Icon:   wire.NavIconList,
			Footer: footer,
			Items: []wire.Component{{
				Type:     wire.ComponentTable,
				Key:      fmt.Sprintf("topic-table-%d", idx),
				Columns:  cols,
				Rows:     rows,
				Sortable: sortable,
			}},
		})
	}
	return out
}

func topicDrillsSections(t *text, topic *GameTopic, st *pageState) []wire.Section {
	if len(topic.Drills) == 0 {
		st.TopicDrillID, st.TopicDrillRevision, st.TopicDrillPick = "", "", 0
		return []wire.Section{{
			Title: t.topics.modeDrills,
			Icon:  wire.NavIconStar,
			Items: []wire.Component{{
				Type:  wire.ComponentEmpty,
				Key:   "topic-drills-empty",
				Title: t.topics.noDrills,
				Icon:  wire.NavIconStar,
			}},
		}}
	}

	idx := max(topic.drillIndex(st.TopicDrillID), 0)
	drill := topic.Drills[idx]
	revision := topicDigest(drill)
	if st.TopicDrillRevision != revision || st.TopicDrillPick > len(drill.Choices) {
		st.TopicDrillPick = 0
	}
	st.TopicDrillID, st.TopicDrillRevision = drill.ID, revision

	var totalAttempts, totalCorrect int
	for _, d := range topic.Drills {
		if prog, ok := topic.DrillStats[d.ID]; ok {
			totalAttempts += prog.Attempts
			totalCorrect += prog.Correct
		}
	}
	accuracyStat := wire.Stat{Label: t.topics.drillAccuracyLabel, Value: "—"}
	if totalAttempts > 0 {
		pct := float64(totalCorrect) * 100 / float64(totalAttempts)
		accuracyStat.Value = fmt.Sprintf("%.0f%%", pct)
		accuracyStat.Detail = fmt.Sprintf("%d / %d", totalCorrect, totalAttempts)
		if pct >= 70 {
			accuracyStat.Tone = wire.TonePositive
		} else {
			accuracyStat.Tone = wire.ToneCaution
		}
	}

	summarySection := wire.Section{
		Key: "topic-drills-summary",
		Items: []wire.Component{{
			Type: wire.ComponentStatGrid,
			Key:  "topic-drills-stats",
			Stats: []wire.Stat{
				{Label: t.topics.drillQuestionLabel, Value: fmt.Sprintf("%d / %d", idx+1, len(topic.Drills))},
				{Label: t.topics.drillAttemptsLabel, Value: strconv.Itoa(totalAttempts)},
				accuracyStat,
			},
		}},
	}

	drillItems := make([]wire.Component, 0, len(drill.Choices)+6)
	var metaParts []string
	if drill.Difficulty != "" {
		metaParts = append(metaParts, fmt.Sprintf(t.topics.drillDifficultyFmt, drill.Difficulty))
	}
	if prog, ok := topic.DrillStats[drill.ID]; ok && prog.Attempts > 0 {
		metaParts = append(metaParts, fmt.Sprintf(t.topics.drillPerItemFmt, prog.Correct, prog.Attempts))
	}
	if len(metaParts) > 0 {
		drillItems = append(drillItems, wire.Component{
			Type:  wire.ComponentText,
			Key:   "topic-drill-meta",
			Text:  strings.Join(metaParts, " · "),
			Style: "secondary",
		})
	}
	drillItems = append(drillItems, safeStoreMarkdown("topic-drill-prompt-"+appIDText(topic.AppID), drill.Prompt))

	answered := st.TopicDrillPick > 0
	picked := st.TopicDrillPick - 1
	for ci, choice := range drill.Choices {
		letter := choiceLabel(ci)
		row := wire.Component{
			Type:      wire.ComponentRow,
			Key:       fmt.Sprintf("topic-drill-choice-%d", ci),
			Title:     truncateRunes(fmt.Sprintf("%s. %s", letter, choice), 400),
			Icon:      wire.NavIconList,
			IconColor: "blue",
			Action:    &wire.Action{ID: fmt.Sprintf("%s%d:%s:%s", topicDrillAnswerPrefix, ci, revision, drill.ID)},
		}
		if answered {
			switch {
			case ci == drill.AnswerIndex:
				row.Icon = wire.NavIconCheck
				row.IconColor = "green"
				row.Badge = &wire.Badge{Text: t.topics.drillCorrectBadge, Tone: wire.TonePositive}
			case ci == picked:
				row.Icon = wire.NavIconWarning
				row.IconColor = "red"
				row.Badge = &wire.Badge{Text: t.topics.drillYourPickBadge, Tone: wire.ToneDanger}
			default:
				row.IconColor = "gray"
			}
		}
		drillItems = append(drillItems, row)
	}

	if answered {
		feedback := wire.Component{
			Type: wire.ComponentRow,
			Key:  "topic-drill-feedback",
		}
		if picked == drill.AnswerIndex {
			feedback.Title = t.topics.drillCorrectTitle
			feedback.Icon = wire.NavIconCheck
			feedback.IconColor = "green"
			feedback.Badge = &wire.Badge{Text: t.topics.drillCorrectBadge, Tone: wire.TonePositive}
		} else {
			feedback.Title = fmt.Sprintf(t.topics.drillWrongTitle, choiceLabel(drill.AnswerIndex))
			feedback.Icon = wire.NavIconWarning
			feedback.IconColor = "red"
			feedback.Badge = &wire.Badge{Text: t.topics.drillYourPickBadge, Tone: wire.ToneDanger}
		}
		drillItems = append(drillItems, feedback)
		if strings.TrimSpace(drill.Explanation) != "" {
			drillItems = append(drillItems, safeStoreMarkdown("topic-drill-explanation-"+appIDText(topic.AppID), drill.Explanation))
		}
	}

	if idx > 0 {
		drillItems = append(drillItems, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "topic-drill-prev",
			Title:  t.topics.drillPrevBtn,
			Action: &wire.Action{ID: topicDrillSelectPrefix + topic.Drills[idx-1].ID},
		})
	}
	if idx < len(topic.Drills)-1 {
		drillItems = append(drillItems, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "topic-drill-next",
			Title:  t.topics.drillNextBtn,
			Action: &wire.Action{ID: topicDrillSelectPrefix + topic.Drills[idx+1].ID},
		})
	}

	activeSection := wire.Section{
		Title: truncateRunes(drill.Title, 120),
		Icon:  wire.NavIconStar,
		Items: drillItems,
	}

	out := []wire.Section{summarySection, activeSection}
	if len(topic.Drills) > 1 {
		listItems := make([]wire.Component, 0, len(topic.Drills))
		for di, item := range topic.Drills {
			row := wire.Component{
				Type:      wire.ComponentRow,
				Key:       fmt.Sprintf("topic-drill-list-%d", di),
				Title:     truncateRunes(fmt.Sprintf("%d. %s", di+1, item.Title), 120),
				Icon:      wire.NavIconStar,
				IconColor: "amber",
				Action:    &wire.Action{ID: topicDrillSelectPrefix + item.ID},
			}
			if prog, ok := topic.DrillStats[item.ID]; ok && prog.Attempts > 0 {
				row.Value = fmt.Sprintf("%d/%d", prog.Correct, prog.Attempts)
			}
			if di == idx {
				row.Badge = &wire.Badge{Text: t.topics.drillActiveBadge, Tone: wire.TonePositive}
			}
			listItems = append(listItems, row)
		}
		out = append(out, wire.Section{
			Title: t.topics.drillsListTitle,
			Icon:  wire.NavIconList,
			Items: listItems,
		})
	}
	return out
}

func choiceLabel(idx int) string {
	if idx >= 0 && idx < 26 {
		return string(rune('A' + idx))
	}
	return strconv.Itoa(idx + 1)
}

func (a *app) topicSourcesSections(d *steamData, t *text, topic *GameTopic) []wire.Section {
	id := appIDText(topic.AppID)
	srcSection := wire.Section{
		Title: t.topics.sourcesTitle,
		Icon:  wire.NavIconLink,
	}
	if len(topic.Sources) == 0 {
		srcSection.Items = []wire.Component{{
			Type:  wire.ComponentEmpty,
			Key:   "topic-sources-empty",
			Title: t.topics.noSources,
			Icon:  wire.NavIconLink,
		}}
	} else {
		for i, src := range topic.Sources {
			if wire.CheckHTTPS(src.URL, "link") == nil {
				srcSection.Items = append(srcSection.Items, wire.Component{
					Type:  wire.ComponentLink,
					Key:   fmt.Sprintf("topic-source-%d", i),
					Title: truncateRunes(src.Title, 160),
					URL:   src.URL,
				})
			} else {
				srcSection.Items = append(srcSection.Items, wire.Component{
					Type:     wire.ComponentRow,
					Key:      fmt.Sprintf("topic-source-%d", i),
					Title:    truncateRunes(src.Title, 160),
					Subtitle: truncateRunes(src.URL, 200),
					Icon:     wire.NavIconLink,
				})
			}
			if strings.TrimSpace(src.Note) != "" {
				srcSection.Items = append(srcSection.Items, wire.Component{
					Type:  wire.ComponentText,
					Key:   fmt.Sprintf("topic-source-note-%d", i),
					Text:  truncateRunes(src.Note, 512),
					Style: "secondary",
				})
			}
		}
	}

	manageItems := []wire.Component{
		{
			Type:  wire.ComponentRow,
			Key:   "topic-meta-appid-" + id,
			Title: t.topics.metaAppID,
			Value: id,
			Icon:  wire.NavIconInfo,
		},
	}
	if !topic.UpdatedAt.IsZero() {
		manageItems = append(manageItems, wire.Component{
			Type:  wire.ComponentRow,
			Key:   "topic-meta-updated-" + id,
			Title: t.topics.metaUpdated,
			Value: topic.UpdatedAt.UTC().Format("2006-01-02 15:04 UTC"),
			Icon:  wire.NavIconClock,
		})
	}
	if topic.LastSyncedNewsAt > 0 {
		manageItems = append(manageItems, wire.Component{
			Type:  wire.ComponentRow,
			Key:   "topic-meta-synced-" + id,
			Title: t.topics.metaSyncedNews,
			Value: time.Unix(topic.LastSyncedNewsAt, 0).UTC().Format(time.DateOnly),
			Icon:  wire.NavIconDoc,
		})
	}
	if len(topic.Tags) > 0 {
		manageItems = append(manageItems, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "topic-meta-tags-" + id,
			Title:    t.topics.metaTags,
			Subtitle: truncateRunes(strings.Join(topic.Tags, " · "), 300),
			Icon:     wire.NavIconTag,
		})
	}
	if len(topic.Modules) > 0 {
		manageItems = append(manageItems, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "topic-meta-modules-" + id,
			Title:    t.topics.metaModules,
			Subtitle: truncateRunes(strings.Join(topic.Modules, " · "), 300),
			Icon:     wire.NavIconExtension,
		})
	}

	manageItems = append(manageItems, wire.Component{
		Type:   wire.ComponentButton,
		Key:    "topic-open-store-" + id,
		Title:  t.storeUI.openStorePageBtn,
		Action: &wire.Action{ID: openStorePagePrefix + id},
	})
	if detailFrom := d.cachedOwnedDetailSource(topic.AppID); detailFrom != "" {
		manageItems = append(manageItems, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "topic-open-game-" + id,
			Title:  t.topics.openGameDetailBtn,
			Action: &wire.Action{ID: detailFrom + "-game-" + id},
		})
	}
	manageItems = append(manageItems,
		wire.Component{
			Type:   wire.ComponentButton,
			Key:    "topic-manage-refresh-" + id,
			Title:  t.topics.refreshWithAI,
			Action: &wire.Action{ID: topicRefreshAction},
		},
		wire.Component{
			Type:  wire.ComponentButton,
			Key:   "topic-delete-" + id,
			Title: t.topics.deleteTopicBtn,
			Role:  wire.ButtonRoleDestructive,
			Action: &wire.Action{
				ID:      topicDeleteAction,
				Confirm: t.topics.confirmDeleteTopic,
			},
		},
	)

	manageSection := wire.Section{
		Key:   "topic-manage",
		Title: t.topics.manageTitle,
		Icon:  wire.NavIconInfo,
		Items: manageItems,
	}
	return []wire.Section{srcSection, manageSection}
}

func (a *app) triggerTopicCompose(t *text, kind string, appID uint32, gameName, notes string) (*wire.ActionResult, error) {
	if a.stores.topics == nil {
		return nil, &ext.Error{Code: "internal", Message: t.topics.contextSaveFailed}
	}
	gameName = cleanText(cmp.Or(strings.TrimSpace(gameName), a.resolveCachedGameName(appID)), maxTopicTitleRunes)
	notes = cleanText(strings.TrimSpace(notes), 1000)
	if err := a.stores.topics.SetContext(ActiveTopicContext{
		Kind:     kind,
		AppID:    appID,
		GameName: gameName,
		Notes:    notes,
	}, a.clock()); err != nil {
		return nil, &ext.Error{Code: "internal", Message: t.topics.contextSaveFailed}
	}
	if kind == "topic_refresh" {
		return &wire.ActionResult{OpenURL: topicComposeURL(topicRefreshPromptID, topicRefreshPromptText)}, nil
	}
	return &wire.ActionResult{OpenURL: topicComposeURL(topicBuildPromptID, topicBuildPromptText)}, nil
}

func (a *app) topicRefreshComposeAction(t *text, st pageState) (*wire.ActionResult, error) {
	if st.TopicAppID == 0 {
		return nil, invalid(t.invalidAction)
	}
	var gameName, notes string
	if a.stores.topics != nil {
		if topic, err := a.stores.topics.Get(st.TopicAppID, ""); err == nil && topic != nil {
			gameName = topic.GameName
			if latest := a.newerGuidePatch(topic); latest != nil {
				notes = fmt.Sprintf("Newer official update detected: %s (%s)",
					truncateRunes(latest.Title, 120),
					time.Unix(latest.Date, 0).UTC().Format(time.DateOnly))
			}
		}
	}
	return a.triggerTopicCompose(t, "topic_refresh", st.TopicAppID, gameName, notes)
}

func (a *app) topicBuildSubmitComposeAction(r *ext.UIRequest, t *text) (*wire.ActionResult, error) {
	appID, ok := parseTopicAppIDInput(r.Values[topicBuildAppIDField])
	if !ok {
		return nil, invalid(t.topics.invalidAppID)
	}
	gameName := cleanText(r.Values[topicBuildNameField], maxTopicTitleRunes)
	return a.triggerTopicCompose(t, "topic_build", appID, gameName, "")
}

func (a *app) topicChanged(ctx context.Context, t *text, st pageState) *wire.ActionResult {
	st.TopicDrillPick = 0
	return &wire.ActionResult{View: a.topicDetailPage(ctx, a.steamData, t, st), Toast: t.topics.itemChanged}
}

func (a *app) topicDrillAnswerAction(ctx context.Context, t *text, st pageState, answer string) (*wire.ActionResult, error) {
	if st.TopicAppID == 0 || a.stores.topics == nil {
		return nil, invalid(t.invalidAction)
	}
	st.TopicView = topicViewDrills
	rawChoice, target, _ := strings.Cut(answer, ":")
	choiceIdx, err := strconv.Atoi(rawChoice)
	if err != nil || choiceIdx < 0 || choiceIdx >= maxTopicChoices {
		return nil, invalid(t.invalidAction)
	}
	if target != st.TopicDrillRevision+":"+st.TopicDrillID {
		return a.topicChanged(ctx, t, st), nil
	}
	correct, err := a.stores.topics.RecordDrillAttempt(st.TopicAppID, st.TopicDrillID, st.TopicDrillRevision, choiceIdx, a.clock())
	if err == errTopicChanged {
		return a.topicChanged(ctx, t, st), nil
	}
	if err != nil {
		return nil, &ext.Error{Code: "internal", Message: t.topics.drillAttemptFailed}
	}
	st.TopicDrillPick = choiceIdx + 1
	toast := t.topics.drillWrongToast
	if correct {
		toast = t.topics.drillCorrectToast
	}
	return &wire.ActionResult{
		View:  a.topicDetailPage(ctx, a.steamData, t, st),
		Toast: toast,
	}, nil
}

func (a *app) topicDeleteConfirmAction(ctx context.Context, t *text, st pageState) (*wire.ActionResult, error) {
	if st.TopicAppID == 0 || a.stores.topics == nil {
		return nil, invalid(t.invalidAction)
	}
	if _, err := a.stores.topics.Delete(st.TopicAppID, "", "", a.clock()); err != nil {
		return nil, &ext.Error{Code: "internal", Message: t.topics.deleteFailed}
	}
	if st.Pushed {
		return &wire.ActionResult{Pop: true, Toast: t.topics.deletedToast}, nil
	}
	st.clearSubViews()
	st.Tab = tabTopics
	return &wire.ActionResult{
		View:  a.page(ctx, t, st, false),
		Toast: t.topics.deletedToast,
	}, nil
}
