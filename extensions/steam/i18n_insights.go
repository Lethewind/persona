package main

type coopViewText struct {
	pick, choose, compare, selected, included, skipped, unavailable, solo, emptyMode, multiplayer, coop, localCoop, groupPlayed string
	title, titleWithFriend, subtitle                                                                                            string
	sharedCount, coopCount, listSection                                                                                         string
	combinedTime, everyonePlayed, coopUnknown                                                                                   string
	noSharedGames, privateLibrary                                                                                               string
	friendsRadarTitle, friendsTapHint                                                                                           string
	noActiveFriends, moreActiveFriends                                                                                          string
	modeLabel, modeAll, modeOnlineCoop                                                                                          string
	modePvP, modeLocal, lanCoop                                                                                                 string
}

func englishCoopView() coopViewText {
	return coopViewText{
		pick: "Choose friends", choose: "Choose 1–4 friends", compare: "Compare libraries", selected: "Selected", included: "Compared with %d of %d friends", skipped: "Skipped: %s · %s", unavailable: "Library unavailable", solo: "Single-player", emptyMode: "No matches on this page.", multiplayer: "Multiplayer", coop: "Co-op", localCoop: "Local Co-op", groupPlayed: "All played",
		title:             "Shared co-op games",
		titleWithFriend:   "Shared with %s",
		subtitle:          "Shared ownership, with modes listed by the Steam Store.",
		sharedCount:       "Shared games",
		coopCount:         "Multiplayer on this page",
		listSection:       "Games in common",
		combinedTime:      "Combined %s",
		everyonePlayed:    "Both played",
		coopUnknown:       "Unclassified",
		noSharedGames:     "No games in common across the visible libraries.",
		privateLibrary:    "This friend's Steam game library is private or unavailable.",
		friendsRadarTitle: "Friends Radar",
		friendsTapHint:    "Tap a friend to view shared co-op games.",
		noActiveFriends:   "No friends are currently online or in game.",
		moreActiveFriends: "More friends are online or in game.",
		modeLabel:         "Mode",
		modeAll:           "All",
		modeOnlineCoop:    "Online Co-op",
		modePvP:           "PvP",
		modeLocal:         "Local",
		lanCoop:           "LAN Co-op",
	}
}

func chineseCoopView() coopViewText {
	return coopViewText{
		pick: "选择好友", choose: "选择 1–4 位好友", compare: "查看共同游戏", selected: "已选", included: "已对比 %d / %d 位好友的游戏库", skipped: "已跳过 %s · %s", unavailable: "暂时无法读取游戏库", solo: "单人游戏", emptyMode: "本页暂无该模式的游戏。", multiplayer: "多人联机", coop: "合作", localCoop: "本地同屏合作", groupPlayed: "所有人都玩过",
		title:             "共同联机游戏",
		titleWithFriend:   "与 %s 的共同游戏",
		subtitle:          "按共同拥有的游戏对比，联机方式来自 Steam 商店。",
		sharedCount:       "共同拥有",
		coopCount:         "本页支持多人",
		listSection:       "共同游戏",
		combinedTime:      "合计 %s",
		everyonePlayed:    "双方都玩过",
		coopUnknown:       "未分类",
		noSharedGames:     "可见的游戏库中暂无共同游戏。",
		privateLibrary:    "该好友的 Steam 游戏库为私密或暂不可访问。",
		friendsRadarTitle: "好友开黑雷达",
		friendsTapHint:    "点击好友即可查看共同联机游戏。",
		noActiveFriends:   "当前没有在线或正在游玩的好友。",
		moreActiveFriends: "还有其他在线或正在游玩的好友。",
		modeLabel:         "联机方式",
		modeAll:           "全部",
		modeOnlineCoop:    "在线合作",
		modePvP:           "对战",
		modeLocal:         "本地多人",
		lanCoop:           "局域网合作",
	}
}

type recapText struct {
	coverage, noStatus                             string
	title, period, invalidArgs, noBaseline, window string
	topGames, addedTime, newGames, annotations     string
	progress, backlog, movedInto, consumption      string
	periods                                        map[recapPeriod]string
}

func englishRecap() recapText {
	return recapText{
		title: "Playtime recap", period: "Period", invalidArgs: "Use month, quarter, year or all, with top_n from 1 to 20.",
		noBaseline: "No comparison baseline yet. A local start snapshot and a comparable library at least 24 hours later are needed to track changes automatically.",
		coverage:   "Local baseline: %d comparable games (%d then, %d now). New games' lifetime hours are excluded.", noStatus: "No comparable backlog history.",
		window: "Observed %s through %s (UTC).", topGames: "Most played in this period", addedTime: "Playtime added", newGames: "New in library",
		annotations: "Current local annotations", progress: "Backlog progress", backlog: "Backlog", movedInto: "%d moved in", consumption: "Backlog started or completed",
		periods: map[recapPeriod]string{recapMonth: "Monthly", recapQuarter: "Quarterly", recapYear: "Yearly", recapAll: "All time"},
	}
}

func chineseRecap() recapText {
	return recapText{
		title: "游玩复盘", period: "周期", invalidArgs: "请选择 month、quarter、year 或 all，top_n 可设为 1–20。",
		noBaseline: "暂无对比基准。需要本地周期起点快照和至少 24 小时后的可比记录，才能自动累计游玩增量。",
		coverage:   "两次均在库 %d 款（基准 %d 款，当前 %d 款）。新入库游戏的历史时长不计入增量。", noStatus: "吃灰进度暂无对比基准。",
		window: "本地基准 %s，统计至 %s（UTC）。", topGames: "区间内最常玩", addedTime: "新增游玩时长", newGames: "新入库游戏",
		annotations: "当前本机标注", progress: "吃灰消化与进度", backlog: "待消化", movedInto: "%d 款移入", consumption: "吃灰消化率",
		periods: map[recapPeriod]string{recapMonth: "月度", recapQuarter: "季度", recapYear: "年度", recapAll: "全部"},
	}
}

type insightsText struct {
	tabRecap, tabAchievements, tabValue string

	hoursUnit             string
	trendTitle            string
	trendSeries           string
	trendFooter           string
	topGamesSeries        string
	backlogConsumedDetail string

	achTitle                string
	achScannedLabel         string
	achCoverage, achUnknown string
	achCandidateDetail      string
	achUnlockedLabel        string
	achCompletionDetail     string
	achPerfectedLabel       string
	achSprintLabel          string
	achScopeHint            string
	achPartialNotice        string
	perfectedTitle          string
	perfectedSubtitle       string
	perfectedEmpty          string
	perfectedEmptyDetail    string
	sprintTitle             string
	sprintSubtitle          string
	sprintPinned            string
	sprintLeftBadge         string
	sprintClickHint         string
	sprintEmpty             string
	sprintEmptyDetail       string

	valueTitle             string
	valuePricedLabel       string
	valueUnpricedDetail    string
	valueKnownTotalLabel   string
	valueRegionDetail      string
	valueBestRateLabel     string
	valueRankedLabel       string
	valueMinPlaytimeDetail string
	hydrateValueButton     string
	hydrateValueToast      string
	valueCacheNote         string
	valueAllCachedNote     string
	valueRankingTitle      string
	valueBestBadge         string
	valueRankingFooter     string
	valueEmptyTitle        string
	valueEmptyDetail       string
	achCompletionGauge     string
	achPerfectedGauge      string
	valueColGame           string
	valueColHours          string
	valueColPrice          string
	valueColRate           string
	valueTableCaption      string
}

func englishInsights() insightsText {
	return insightsText{
		tabRecap:              "Recap",
		tabAchievements:       "Achievements",
		tabValue:              "Value",
		hoursUnit:             "h",
		trendTitle:            "Library lifetime playtime",
		trendSeries:           "Total hours",
		trendFooter:           "%s → %s (UTC) · %d snapshots. Totals reflect changes in ownership, not just recent play.",
		topGamesSeries:        "Playtime",
		backlogConsumedDetail: "%d of %d backlog games started or completed",
		achTitle:              "Achievement showcase",
		achScannedLabel:       "Scanned games",
		achCoverage:           "Scanned %d / %d owned games.", achUnknown: "Owned total unavailable. Only scanned games are shown.",
		achCandidateDetail:     "Up to %d games",
		achUnlockedLabel:       "Unlocked",
		achCompletionDetail:    "%.0f%% across scanned",
		achPerfectedLabel:      "100% Perfected",
		achSprintLabel:         "Sprint games",
		achScopeHint:           "Scans up to 12 games, starting with pinned targets, then recent and most-played games.",
		achPartialNotice:       "Progress loaded for %d of %d candidate games.",
		perfectedTitle:         "100% Perfected showcase",
		perfectedSubtitle:      "%d achievements · %s",
		perfectedEmpty:         "No 100% perfected games among scanned titles yet.",
		perfectedEmptyDetail:   "Complete every achievement in a recently played or top-played game to feature it here.",
		sprintTitle:            "Achievement sprint board",
		sprintPinned:           "%d pinned",
		sprintSubtitle:         "%d / %d unlocked · %d left",
		sprintLeftBadge:        "%d left",
		sprintClickHint:        "Pinned targets come first, followed by games at least 75% complete. Open a game to adjust your targets.",
		sprintEmpty:            "No active sprints yet.",
		sprintEmptyDetail:      "Pin a locked achievement in game details or reach 75% completion to start a sprint.",
		valueTitle:             "Library value & cost per hour",
		valuePricedLabel:       "Priced paid games",
		valueUnpricedDetail:    "%d unpriced · %d free · %d priced in other currencies and excluded.",
		valueKnownTotalLabel:   "Known library value",
		valueRegionDetail:      "%s · %s (cached)",
		valueBestRateLabel:     "Best cost / hour",
		valueRankedLabel:       "Ranked games",
		valueMinPlaytimeDetail: "Played ≥ 1 h & paid",
		hydrateValueButton:     "Fetch top games' prices",
		hydrateValueToast:      "Updated cached prices for top played games (%d priced).",
		valueCacheNote:         "Value and hourly cost use cached prices for paid games in this currency only, not purchase history.",
		valueAllCachedNote:     "All visible library games have locally cached prices for this region.",
		valueRankingTitle:      "Best value ranking",
		valueBestBadge:         "Best value",
		valueRankingFooter:     "Includes paid games with cached prices and at least 1 hour played. Tap a game for full details.",
		valueEmptyTitle:        "No priced games with 1+ hour played in local cache yet.",
		valueEmptyDetail:       "Click \"Fetch top games' prices\" above to look up current Store prices for your top played games.",
		achCompletionGauge:     "Sample completion",
		achPerfectedGauge:      "Perfected in sample",
		valueColGame:           "Game",
		valueColHours:          "Hours",
		valueColPrice:          "Price",
		valueColRate:           "Cost/h",
		valueTableCaption:      "Estimates in %s using cached Store prices. Click a column header to sort.",
	}
}

func chineseInsights() insightsText {
	return insightsText{
		tabRecap:              "游玩复盘",
		tabAchievements:       "成就冲刺",
		tabValue:              "性价比",
		hoursUnit:             "小时",
		trendTitle:            "游戏库累计时长",
		trendSeries:           "累计时长",
		trendFooter:           "%s → %s（UTC）· %d 次快照。总时长受游戏进出库影响，不代表期间新增游玩。",
		topGamesSeries:        "游玩时长",
		backlogConsumedDetail: "已消化 %d / %d 款期初吃灰游戏",
		achTitle:              "成就展示与冲刺",
		achScannedLabel:       "已扫描游戏",
		achCoverage:           "已扫描 %d / 共拥有 %d 款游戏。", achUnknown: "暂时无法确认拥有总数，仅展示已扫描样本。",
		achCandidateDetail:     "最多 %d 款游戏",
		achUnlockedLabel:       "已解锁成就",
		achCompletionDetail:    "已扫样本达成 %.0f%%",
		achPerfectedLabel:      "100% 完美通关",
		achSprintLabel:         "冲刺候选",
		achScopeHint:           "最多统计 12 款游戏，优先查看已钉住的目标，再看近期游玩和总时长最高的游戏。",
		achPartialNotice:       "已读取 %d / %d 款候选游戏的成就进度。",
		perfectedTitle:         "100% 完美通关展示柜",
		perfectedSubtitle:      "全 %d 项成就 · 游玩 %s",
		perfectedEmpty:         "当前扫描的游戏中暂无 100% 全成就游戏。",
		perfectedEmptyDetail:   "在近期游玩或常玩游戏中解锁全部成就后，会自动展示在这里。",
		sprintTitle:            "成就冲刺榜",
		sprintPinned:           "已钉住 %d 项",
		sprintSubtitle:         "已解锁 %d / %d · 还差 %d 项",
		sprintLeftBadge:        "差 %d 项",
		sprintClickHint:        "已钉住的目标排在前面，其次是进度达到 75% 的游戏。点击游戏可调整目标。",
		sprintEmpty:            "暂无冲刺目标。",
		sprintEmptyDetail:      "在游戏详情里钉住未解锁成就，或将成就进度推进到 75%，即可开始冲刺。",
		valueTitle:             "库值与单小时性价比",
		valuePricedLabel:       "已计价付费游戏",
		valueUnpricedDetail:    "未计价 %d · 免费 %d · 跨币种排除 %d。",
		valueKnownTotalLabel:   "已知缓存库值",
		valueRegionDetail:      "%s 区 · %s（本地缓存）",
		valueBestRateLabel:     "最优单小时成本",
		valueRankedLabel:       "上榜游戏",
		valueMinPlaytimeDetail: "已玩 ≥ 1 小时且有标价",
		hydrateValueButton:     "补充常玩游戏价格",
		hydrateValueToast:      "已补充常玩游戏商店价格（当前已缓存 %d 款报价）。",
		valueCacheNote:         "库价值与每小时成本只计入同币种的付费游戏，按已缓存的商店价格估算，不代表实际花费。",
		valueAllCachedNote:     "当前区域下可见游戏库已全部拥有本地缓存报价。",
		valueRankingTitle:      "单小时性价比榜单",
		valueBestBadge:         "最值回票价",
		valueRankingFooter:     "按当前商店缓存价 ÷ 总游玩小时计算（仅统计已玩满 1 小时的付费游戏），点击可查看游戏详情。",
		valueEmptyTitle:        "本地缓存中暂无已玩满 1 小时的计价游戏。",
		valueEmptyDetail:       "点击上方「补充常玩游戏价格」，按需拉取最常玩游戏的商店价格即可生成榜单。",
		achCompletionGauge:     "样本达成率",
		achPerfectedGauge:      "样本全成就占比",
		valueColGame:           "游戏",
		valueColHours:          "时长 (h)",
		valueColPrice:          "参考价",
		valueColRate:           "每小时",
		valueTableCaption:      "按本机缓存商店价估算（%s），点击列标题可排序。",
	}
}

type memoryText struct {
	favorites, genres, backlog, annotations, playing, recent string
	topRated, lowRated, dropped, lastPlayed                  string
	milestone, completed, achievements, hours, separator     string
}

func englishMemory() memoryText {
	return memoryText{
		favorites: "Most-played Steam games include %s.", genres: "Frequently played Steam genres include %s, based on available Store details.",
		topRated: "Top-rated Steam games include %s.", lowRated: "Low-rated or dropped Steam games include %s.", dropped: "dropped",
		backlog:     "Visible Steam library has %d waiting or paused, %d marked playing, %d completed, and %d dropped.",
		annotations: "Local Steam annotations mark %d waiting or paused, %d playing, %d completed, and %d dropped.",
		playing:     "Currently working through %s on Steam.", recent: "Recently played %s on Steam.",
		lastPlayed: " Last played on %s (UTC).",
		milestone:  "Steam milestone for %s (%s).", completed: "marked completed", achievements: "%d/%d achievements unlocked", hours: "%d h played", separator: ", ",
	}
}

func chineseMemory() memoryText {
	return memoryText{
		favorites: "Steam 最常玩的游戏包括 %s。", genres: "根据已有商店资料，Steam 常玩的游戏类型包括 %s。",
		topRated: "Steam 个人高分游戏包括 %s。", lowRated: "Steam 个人低分或已搁置的游戏包括 %s。", dropped: "已搁置",
		backlog:     "可见 Steam 游戏库中有 %d 款待玩或暂停、%d 款标注为正在推进、%d 款已通关、%d 款已搁置。",
		annotations: "Steam 本机标注中有 %d 款待玩或暂停、%d 款正在推进、%d 款已通关、%d 款已搁置。",
		playing:     "正在推进 Steam 游戏《%s》。", recent: "近两周玩过 Steam 游戏《%s》。",
		lastPlayed: "上次游玩日期为 %s（UTC）。",
		milestone:  "Steam 游戏《%s》的里程碑（%s）。", completed: "已标注通关", achievements: "已解锁 %d/%d 项成就", hours: "已玩 %d 小时", separator: "、",
	}
}
