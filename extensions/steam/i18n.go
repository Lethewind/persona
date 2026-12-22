package main

import (
	"fmt"
	"strings"
)

type text struct {
	storeLanguage                                                       string
	invalidPage, invalidAction                                          string
	overview, status, refresh, back, details, store                     string
	recent, recentTime, totalTime, owned, library, wishlist, discounted string
	search, sort, byPlaytime, byLastPlayed, byName, previous, next      string
	showing, capped                                                     string
	playStatusAll, playStatusPlayed, playStatusUnplayed                 string
	noRecent, noGames, noMatches, noFilteredMatches                     string
	noPlayedGames, noUnplayedGames, missingGame, noWishes               string
	lastPlayedRow, lastPlayedLabel, lastPlayedSteamDetail               string
	lastPlayedNever, lastPlayedUnknown                                  string
	noPrice, priceUnchecked, freeToPlay                                 string
	inGameBadge, freeBadge, unpricedBadge, pricePendingBadge            string
	achievements, noAchievements, unlocked, game, playing, unknown      string
	minutes, hoursMinutes, discount, atLeast, stale                     string
	friendsPlaying, noFriendsPlaying, moreFriendsPlaying, unknownFriend string
	invalidFriendSelection                                              string
	statusViaUnconfigured, statusViaPublic, statusViaWebAPIKey          string
	states                                                              map[string]string
	problems                                                            map[problem]string

	recentNews, noRecentNews, communityHub string
	aiBadge, composeHint                   string
	ai                                     aiText
	tabs                                   workspaceTabsText
	overviewUI                             overviewUIText
	libraryFilters                         libraryFilterText
	tonight                                tonightText
	coopUI                                 coopViewText
	achDetail                              achievementDetailText
	backlog                                backlogText
	wishTarget                             wishlistTargetText
	wishRadar                              wishlistRadarText
	wishHistory                            wishlistHistoryText
	sale                                   saleBudgetText
	recap                                  recapText
	insights                               insightsText
	memory                                 memoryText
	guide                                  setupGuideText
	storeUI                                publicStoreText
	storage                                storageText
	topics                                 topicsText
	mahjong                                mahjongText

	inboxPrice, inboxGiveaway, inboxRelease, inboxDemo, inboxRoundup string
	inboxGiveawayHint, inboxReleaseHint, inboxDemoHint               string
	inboxThreshold, inboxTarget, inboxNewLow, inboxUnits, inboxTop   string
}

type aiText struct {
	collaborative, hostRestricted     string
	dataDenied, offline, unsupported  string
	connectorOff, promptOff, toolsOff string
	discoveryOff, guideOff            string
	unknown, publishFailed            string
}

type workspaceTabsText struct {
	overview, library, wishlist, store, topics, insights, settings string
}

type overviewUIText struct {
	playingCount, dealsSpotlight, viewAllWishlist, recommend string
	nowPlayingSection, continueSection, focusNoRecent        string
	exploreStore, exploreStoreHint                           string
	tonightLink, updatesLink, updatesPrompt, updatesHint     string
	guidesTitle, progressTitle, addedPlaytime, addedGames    string
	guideAction, discoverSection                             string
}

var english = text{
	storeLanguage: "english",
	invalidPage:   "Invalid Steam page state.", invalidAction: "Invalid Steam page action.",
	overview: "Steam overview", status: "Player status", refresh: "Refresh", back: "Back",
	details: "Game details", store: "Open in Steam Store",
	recent: "Recently played", recentTime: "Last 2 weeks", totalTime: "Total playtime", owned: "Owned games",
	library: "Game library", wishlist: "Wishlist", discounted: "Wishlist discounts",
	search: "Search your library", sort: "Sort library",
	byPlaytime: "Playtime", byLastPlayed: "Last played", byName: "Name",
	playStatusAll: "All", playStatusPlayed: "Played", playStatusUnplayed: "Unplayed 0m",
	previous: "Previous", next: "Next", showing: "%d–%d of %d", capped: "This snapshot includes %d of %d titles.",
	noRecent: "No games played in the last two weeks.", noGames: "No owned games are visible.",
	noMatches: "No games match this search.", noFilteredMatches: "No games match this search and filter.",
	noPlayedGames: "No played games in your library yet.", noUnplayedGames: "No unplayed (0 min) games in your library.",
	lastPlayedRow: "Last played %s", lastPlayedLabel: "Last played", lastPlayedSteamDetail: "Steam (UTC)",
	lastPlayedNever: "Never played", lastPlayedUnknown: "Not recorded",
	missingGame: "This game is unavailable in the current list.",
	noWishes:    "The wishlist is empty.", noPrice: "No price listed in this region.", priceUnchecked: "Price unavailable.", freeToPlay: "Free to play",
	inGameBadge: "In game", freeBadge: "Free", unpricedBadge: "Unpriced", pricePendingBadge: "Pending",
	achievements: "Achievements", noAchievements: "Steam lists no achievements for this game.", unlocked: "%d of %d unlocked",
	game: "App %d", playing: "Playing %s", unknown: "Status unavailable",
	recentNews: "Recent official updates", noRecentNews: "No recent official game updates were found.",
	communityHub: "Steam Community Hub",
	aiBadge:      "AI",
	composeHint:  "Opens an editable draft in a new Persona conversation. Steam tools and skills may be unavailable there.",
	ai: aiText{
		collaborative:  "Steam access is confirmed for this conversation.",
		hostRestricted: "Steam is set up, but this conversation cannot use its tools or skills.",
		dataDenied:     "Steam cannot share this data. Check your profile privacy and account access.",
		offline:        "Persona is offline. Reconnect to use AI. Saved guides are still available.",
		unsupported:    "This version does not support Steam collaboration. Update Persona and the Hub.",
		connectorOff:   "Steam connector is off. Open Steam settings to enable it under Contributions.",
		promptOff:      "Quick prompt is off. Open Steam settings to enable it under Contributions.",
		toolsOff:       "Research tools are off. Open Steam settings to enable them, then check the discovery skill under Contributions.",
		discoveryOff:   "Research tools are on, but the discovery skill is off. Open Steam settings to enable it under Contributions.",
		guideOff:       "Guide skill is off. Open Steam settings to enable it under Contributions.",
		unknown:        "Cannot verify Steam access right now. Try again later.",
		publishFailed:  "Skill could not be published. Open Steam settings and check the extension.",
	},
	tabs: workspaceTabsText{
		overview: "Today",
		library:  "Library",
		wishlist: "Wishlist",
		store:    "Discover",
		topics:   "My guides",
		insights: "Insights & recap",
		settings: "Steam settings",
	},
	overviewUI: overviewUIText{
		playingCount:      "Playing",
		dealsSpotlight:    "Notable wishlist deals",
		viewAllWishlist:   "All wishlist",
		recommend:         "Discover new games with AI",
		nowPlayingSection: "Playing now",
		continueSection:   "Jump back in",
		focusNoRecent:     "Pick your next game",
		exploreStore:      "Explore Steam Store",
		exploreStoreHint:  "Browse specials, top sellers, and upcoming releases.",
		tonightLink:       "Filter & shuffle",
		updatesLink:       "All updates",
		updatesPrompt:     "Check recent official updates",
		updatesHint:       "Patch notes and announcements for your games.",
		guidesTitle:       "Recent guides",
		progressTitle:     "Recent progress",
		addedPlaytime:     "Added playtime",
		addedGames:        "+%d new",
		guideAction:       "Guide",
		discoverSection:   "Discover more",
	},
	libraryFilters: englishLibraryFilter(),
	tonight:        englishTonight(),
	coopUI:         englishCoopView(),
	achDetail:      englishAchievementDetail(),
	sale:           englishSaleBudget(),
	wishTarget:     englishWishlistTarget(),
	wishRadar:      englishWishlistRadar(),
	wishHistory:    englishWishlistHistory(),
	recap:          englishRecap(),
	insights:       englishInsights(),
	memory:         englishMemory(),
	guide:          englishSetupGuide(),
	storeUI:        englishPublicStore(),
	storage:        englishStorage(),
	topics:         englishTopics(),
	mahjong:        englishMahjong(),
	inboxPrice:     "Wishlist price alert", inboxGiveaway: "100% off", inboxRelease: "Released on Steam", inboxDemo: "Demo available",
	inboxRoundup: "Top wishlist deals", inboxGiveawayHint: "Check the Steam Store page to claim this limited-time offer.",
	inboxReleaseHint: "This wishlist game has launched. Open its Steam Store page for details.", inboxDemoHint: "Open the Steam Store page to try the free demo.",
	inboxThreshold: "At least %d%% off", inboxTarget: "Target price reached", inboxNewLow: "New locally observed low",
	inboxUnits: "%d Steam price units in %s", inboxTop: "%d wishlist games on sale in %s. Top %d offers.",
	minutes: "%d min", hoursMinutes: "%d h %d min", discount: "%d%% off", atLeast: "%d+", stale: "Showing cached data.",
	friendsPlaying: "Friends in game", noFriendsPlaying: "No friends with visible in-game activity.",
	moreFriendsPlaying: "More friends are playing.", unknownFriend: "Steam friend",
	invalidFriendSelection: "Select a friend by 17-digit SteamID64 or exact nickname, or provide 1–5 distinct SteamID64s.",
	statusViaUnconfigured:  "Public Store research (account not configured)",
	statusViaPublic:        "Public read-only (no sign-in session · wishlist & research)",
	statusViaWebAPIKey:     "Web API key (read-only · no sign-in session)",
	states: map[string]string{
		"offline": "Offline", "online": "Online", "busy": "Busy", "away": "Away",
		"snooze": "Snoozing", "looking_to_trade": "Looking to trade", "looking_to_play": "Looking to play", "invisible": "Invisible",
	},
	problems: map[problem]string{
		problemSetup:                "Enter your Steam profile URL or SteamID64 in Settings › Extensions › Steam.",
		problemKeyRequired:          "Add a personal Steam Web API key in Settings › Extensions › Steam to read your profile, library, recent games, achievements and friends.",
		problemKeyRequiredForVanity: "Enter a 17-digit SteamID64 or a /profiles/ URL, or add a personal Steam Web API key to resolve this vanity name.",
		problemInvalidID:            "Check the Steam profile URL, SteamID64 or vanity name.",
		problemCountry:              "Leave the Steam Store country blank or enter an assigned two-letter ISO 3166-1 code.",
		problemKey:                  "Steam rejected the Web API key. Check the saved secret in Settings › Extensions › Steam.",
		problemPrivate:              "This Steam profile is private. Make the profile public to see its activity.",
		problemGameDetails:          "Steam did not share these games. Check Game details visibility in Steam.",
		problemAchievements:         "Steam did not share achievement progress. Availability depends on Steam privacy settings and whether the game supports achievements.",
		problemWishlist:             "Steam did not share a wishlist. It may be private, empty or unavailable.",
		problemMissing:              "Steam did not return this item for the selected Store country.",
		problemRateLimited:          "Steam is rate limiting requests. Try again in a moment.",
		problemTimeout:              "Steam took too long to respond. Try again in a moment.",
		problemNetwork:              "Steam is temporarily unavailable. Try again in a moment.",
		problemResponse:             "Steam returned an unexpected response. Try again in a moment.",
		problemCanceled:             "The Steam request was canceled.",
		problemBacklogStore:         "Persona could not access your local Steam backlog.",
		problemWishlistTargetStore:  "Persona could not access your local Steam wishlist target prices.",
		problemRecapStore:           "Persona could not access your local playtime history.",

		problemGlobalAchievements:     "Steam did not share global unlock rates for this game.",
		problemAchievementSchema:      "Steam did not share this game's achievement names and hidden status.",
		problemAchievementDetails:     "Steam did not share complete personal achievement details. Any global rankings are for all players.",
		problemAchievementUnlockTimes: "Steam did not share timestamps for some unlocked achievements.",
		problemGameNews:               "Steam did not share news for this game.",

		problemDiscoveryDisabled: "Steam game research is off (discovery_tools_enabled). You can enable it in Settings › Extensions › Steam.",
		problemDiscoveryTagArgs:  "Use a Steam language code, a tag query of up to 100 characters and a limit from 1 to 50.",
		problemDiscoverySearch:   "Use a valid search sort and language, up to eight tags, supported platforms and a nonnegative regional budget with up to two decimal places.",
		problemDiscoveryDetails:  "Provide one appid or a list of up to %d positive appids, with an optional Steam language code.",
		problemUnknownStoreTag:   "One or more Steam tags could not be resolved. Look up the exact names with steam_store_tags or use numeric tag IDs.",
		problemBuiltInTags:       "Using the built-in list of common Steam tags.",
		problemStoreSearchFailed: "Steam Store search is unavailable and there is no usable cached result for these filters. Try again shortly.",
		problemPartialLibrary:    "Steam returned only part of the library. Ownership is unknown for titles outside that snapshot.",

		problemFriendsDisabled:  "Friends Radar is off by default. Enable it in the Steam extension settings.",
		problemFriendList:       "Steam did not share the friends list. Check Friends List visibility in Steam and the saved Web API key in the extension settings.",
		problemFriendState:      "Steam did not share friend presence in Web API key mode. Check the key and profile visibility in Steam.",
		problemFriendListCap:    "The friends radar checked up to 2,000 friends.",
		problemFriendUnverified: "The visible friends list did not verify one or more selected SteamIDs. Their libraries were skipped.",
		problemFriendName:       "No visible friend has that exact nickname. Check the name or use their SteamID64.",
		problemFriendNameDup:    "More than one visible friend uses that nickname. Select a friend by SteamID64.",
		problemFriendLibrary:    "Steam did not share one or more selected friends' game libraries. Check their Game details visibility. The intersection uses the libraries Steam shared.",
		problemFriendLibraryCap: "The intersection uses up to 20,000 visible games per account. One or more libraries are incomplete.",
		problemCoopStore:        "Some Store categories could not be checked. Games with unknown multiplayer support are included.",
	},
	backlog: englishBacklog(),
}

var chinese = text{
	storeLanguage: "schinese",
	invalidPage:   "Steam 页面状态无效。", invalidAction: "Steam 页面操作无效。",
	overview: "Steam 概况", status: "玩家状态", refresh: "刷新", back: "返回",
	details: "游戏详情", store: "打开 Steam 商店",
	recent: "最近游玩", recentTime: "近两周", totalTime: "总游玩时长", owned: "拥有游戏",
	library: "游戏库", wishlist: "愿望单", discounted: "愿望单打折",
	search: "搜索游戏库", sort: "游戏库排序",
	byPlaytime: "游玩时长", byLastPlayed: "最近玩过", byName: "名称",
	playStatusAll: "全部", playStatusPlayed: "已玩过", playStatusUnplayed: "吃灰未玩（0 分钟）",
	previous: "上一页", next: "下一页", showing: "第 %d–%d 项，共 %d 项", capped: "此快照包含 %d 款游戏，共 %d 款。",
	noRecent: "近两周没有游玩记录。", noGames: "没有可见的游戏。",
	noMatches: "没有符合搜索条件的游戏。", noFilteredMatches: "没有符合当前搜索和筛选条件的游戏。",
	noPlayedGames: "游戏库里还没有已玩过的游戏。", noUnplayedGames: "游戏库里没有 0 分钟未玩的游戏。",
	lastPlayedRow: "上次游玩 %s", lastPlayedLabel: "上次游玩", lastPlayedSteamDetail: "Steam 官方（UTC）",
	lastPlayedNever: "未玩过", lastPlayedUnknown: "暂无记录",
	missingGame: "当前列表中没有这款游戏。",
	noWishes:    "愿望单为空。", noPrice: "此地区没有挂牌价格。", priceUnchecked: "暂时无法获取价格。", freeToPlay: "免费游玩",
	inGameBadge: "正在游玩", freeBadge: "免费", unpricedBadge: "未定价", pricePendingBadge: "待查价",
	achievements: "成就", noAchievements: "Steam 没有列出这款游戏的成就。", unlocked: "已解锁 %d / %d",
	game: "应用 %d", playing: "游戏中 · %s", unknown: "状态不可用",
	recentNews: "近期官方更新", noRecentNews: "暂未找到近期官方游戏更新。",
	communityHub: "Steam 社区中心",
	aiBadge:      "AI",
	composeHint:  "打开全新 Persona 对话，草稿可编辑。新对话中可能无法使用 Steam 工具和技能。",
	ai: aiText{
		collaborative:  "已确认当前对话可使用 Steam 协作功能。",
		hostRestricted: "Steam 已在本地就绪，但当前对话无法使用其工具或技能。",
		dataDenied:     "Steam 无法提供这项资料，请检查个人资料隐私设置和账号权限。",
		offline:        "Persona 当前离线，重新连接后可使用 AI。已保存的攻略仍可阅读。",
		unsupported:    "当前版本不支持 Steam 协作，请更新 Persona 客户端和 Hub。",
		connectorOff:   "Steam 连接器已关闭。打开 Steam 扩展设置，在贡献列表中启用。",
		promptOff:      "快捷指令已关闭。打开 Steam 扩展设置，在贡献列表中启用。",
		toolsOff:       "调研工具已关闭。打开 Steam 扩展设置启用工具，再到贡献列表检查游戏发现技能。",
		discoveryOff:   "调研工具已开启，游戏发现技能未开启。打开 Steam 扩展设置，在贡献列表中启用技能。",
		guideOff:       "攻略技能未开启。打开 Steam 扩展设置，在贡献列表中启用技能。",
		unknown:        "暂时无法确认 Steam 访问权限，请稍后再试。",
		publishFailed:  "技能发布失败。打开 Steam 扩展设置，检查扩展状态。",
	},
	tabs: workspaceTabsText{
		overview: "今天",
		library:  "游戏库",
		wishlist: "愿望单",
		store:    "发现",
		topics:   "我的攻略",
		insights: "洞察与复盘",
		settings: "Steam 设置",
	},
	overviewUI: overviewUIText{
		playingCount:      "正在游玩",
		dealsSpotlight:    "值得关注的优惠",
		viewAllWishlist:   "全部愿望单",
		recommend:         "让 AI 发现新游戏",
		nowPlayingSection: "正在游玩",
		continueSection:   "最近在玩",
		focusNoRecent:     "挑选下一款游戏",
		exploreStore:      "发现 Steam 商店",
		exploreStoreHint:  "浏览近期特惠、热销与新品，找到下一款想玩的游戏。",
		tonightLink:       "筛选与换一组",
		updatesLink:       "全部更新",
		updatesPrompt:     "查看常玩游戏的近期官方更新",
		updatesHint:       "官方补丁说明与版本公告。",
		guidesTitle:       "最近攻略",
		progressTitle:     "近期进展",
		addedPlaytime:     "新增游玩",
		addedGames:        "新增 %d 款",
		guideAction:       "攻略",
		discoverSection:   "发现更多",
	},
	libraryFilters: chineseLibraryFilter(),
	tonight:        chineseTonight(),
	coopUI:         chineseCoopView(),
	achDetail:      chineseAchievementDetail(),
	sale:           chineseSaleBudget(),
	wishTarget:     chineseWishlistTarget(),
	wishRadar:      chineseWishlistRadar(),
	wishHistory:    chineseWishlistHistory(),
	recap:          chineseRecap(),
	insights:       chineseInsights(),
	memory:         chineseMemory(),
	guide:          chineseSetupGuide(),
	storeUI:        chinesePublicStore(),
	storage:        chineseStorage(),
	topics:         chineseTopics(),
	mahjong:        chineseMahjong(),
	inboxPrice:     "愿望单价格提醒", inboxGiveaway: "喜加一", inboxRelease: "Steam 已发售", inboxDemo: "免费试玩已开放",
	inboxRoundup: "愿望单大促精选", inboxGiveawayHint: "前往 Steam 商店页面查看并领取限时免费优惠。",
	inboxReleaseHint: "这款愿望单游戏已发售，可前往 Steam 商店查看。", inboxDemoHint: "前往 Steam 商店页面下载免费试玩。",
	inboxThreshold: "折扣达到 %d%%", inboxTarget: "已达到目标价", inboxNewLow: "本机观测新低",
	inboxUnits: "%d Steam 价格单位（%s）", inboxTop: "%d 款愿望单游戏在 %s 区打折，精选 %d 款。",
	minutes: "%d 分钟", hoursMinutes: "%d 小时 %d 分钟", discount: "优惠 %d%%", atLeast: "%d+", stale: "当前显示缓存数据。",
	friendsPlaying: "好友在玩", noFriendsPlaying: "当前没有好友公开显示正在游玩。",
	moreFriendsPlaying: "还有其他好友正在游玩。", unknownFriend: "Steam 好友",
	invalidFriendSelection: "请用单个 17 位 SteamID64 或完整昵称指定好友，也可提供 1–5 个不重复的 SteamID64。",
	statusViaUnconfigured:  "公开商店调研（未配置账号）",
	statusViaPublic:        "公开只读（无登录会话 · 愿望单与调研）",
	statusViaWebAPIKey:     "Web API 密钥（只读 · 无登录会话）",
	states: map[string]string{
		"offline": "离线", "online": "在线", "busy": "忙碌", "away": "离开",
		"snooze": "暂离", "looking_to_trade": "想交易", "looking_to_play": "想玩游戏", "invisible": "隐身",
	},
	problems: map[problem]string{
		problemSetup:                "请在「设置 › 扩展 › Steam」填写 Steam 个人主页链接或 SteamID64。",
		problemKeyRequired:          "请在「设置 › 扩展 › Steam」添加个人 Steam Web API 密钥，以读取个人资料、游戏库、近期游玩、成就和好友。",
		problemKeyRequiredForVanity: "请填写 17 位 SteamID64 或 /profiles/ 主页链接，或添加个人 Steam Web API 密钥以解析自定义名称。",
		problemInvalidID:            "请检查 Steam 个人主页链接、SteamID64 或自定义名称。",
		problemCountry:              "请留空以自动识别 Steam 商店区域，或填写有效的两位 ISO 3166-1 国家代码。",
		problemKey:                  "Steam 拒绝了 Web API 密钥，请在「设置 › 扩展 › Steam」检查已保存的密钥。",
		problemPrivate:              "此 Steam 个人资料为私密状态。公开资料后可查看游戏活动。",
		problemGameDetails:          "Steam 未共享这些游戏。请检查 Steam 中「游戏详情」的可见性。",
		problemAchievements:         "Steam 未共享成就进度。可见范围取决于 Steam 隐私设置及游戏是否支持成就。",
		problemWishlist:             "Steam 未共享愿望单。愿望单可能为私密、为空或暂不可访问。",
		problemMissing:              "Steam 未返回所选商店地区的此项目。",
		problemRateLimited:          "Steam 正在限制请求频率，请稍后重试。",
		problemTimeout:              "Steam 响应超时，请稍后重试。",
		problemNetwork:              "Steam 暂时不可用，请稍后重试。",
		problemResponse:             "Steam 返回了无法识别的数据，请稍后重试。",
		problemCanceled:             "Steam 请求已取消。",
		problemBacklogStore:         "Persona 无法访问本机 Steam 游戏标注。",
		problemWishlistTargetStore:  "Persona 无法访问本机 Steam 愿望单目标价。",
		problemRecapStore:           "Persona 无法访问本机 Steam 游玩历史。",

		problemGlobalAchievements:     "Steam 未共享这款游戏的全球成就达成率。",
		problemAchievementSchema:      "Steam 未共享这款游戏的成就名称和隐藏状态。",
		problemAchievementDetails:     "Steam 未共享完整的个人成就明细。全球榜单适用于所有玩家。",
		problemAchievementUnlockTimes: "Steam 未共享部分已解锁成就的解锁时间。",
		problemGameNews:               "Steam 未共享这款游戏的更新消息。",

		problemDiscoveryDisabled: "Steam 游戏调研已关闭（discovery_tools_enabled）。可在「设置 › 扩展 › Steam」开启。",
		problemDiscoveryTagArgs:  "请使用 Steam 语言代码，输入最多 100 字的标签关键词，并将返回上限设为 1–50。",
		problemDiscoverySearch:   "请使用有效的排序、语言和平台，提供最多 8 个标签，以及最多两位小数的非负地区预算。",
		problemDiscoveryDetails:  "请提供一个 appid，或最多 %d 个正整数 appids，可选填 Steam 语言代码。",
		problemUnknownStoreTag:   "无法识别一个或多个 Steam 标签。请用 steam_store_tags 查询准确名称，或直接提供标签 ID。",
		problemBuiltInTags:       "当前使用内置的 Steam 常用标签。",
		problemStoreSearchFailed: "Steam 商店搜索暂不可用，且这组筛选条件没有可用的缓存结果。请稍后重试。",
		problemPartialLibrary:    "Steam 只返回了部分游戏库，无法确认快照以外游戏的拥有状态。",

		problemFriendsDisabled:  "好友开黑雷达默认关闭，请在 Steam 扩展设置中开启。",
		problemFriendList:       "Steam 未共享好友列表。请检查 Steam 的好友列表隐私设置和扩展的 Web API 密钥。",
		problemFriendState:      "Steam 未通过 Web API 密钥模式共享好友状态。请检查密钥和 Steam 资料的可见性。",
		problemFriendListCap:    "好友开黑雷达最多检查 2,000 位好友。",
		problemFriendUnverified: "可见的好友列表无法确认部分所选 SteamID 的好友身份，已跳过其游戏库。",
		problemFriendName:       "可见好友中没有完全匹配的昵称。请检查昵称，或使用好友的 SteamID64。",
		problemFriendNameDup:    "多位可见好友使用相同的昵称，请使用 SteamID64 指定好友。",
		problemFriendLibrary:    "Steam 未共享部分所选好友的游戏库。请检查对方的「游戏详情」可见性。交集使用 Steam 已共享的游戏库。",
		problemFriendLibraryCap: "每个账号最多使用 20,000 款可见游戏计算交集，部分游戏库数据不完整。",
		problemCoopStore:        "暂时无法确认部分商店类别，结果保留联机支持情况未知的游戏。",
	},
	backlog: chineseBacklog(),
}

func textFor(locale string) *text {
	language, _, _ := strings.Cut(strings.ToLower(strings.ReplaceAll(locale, "_", "-")), "-")
	if language == "" || language == "zh" {
		return &chinese
	}
	return &english
}

func (t *text) message(issue problem, stale bool) string {
	if issue == "" {
		if stale {
			return t.stale
		}
		return ""
	}
	message := t.problems[issue]
	if message == "" {
		message = t.problems[problemResponse]
	}
	if stale {
		return t.stale + " " + message
	}
	return message
}

func (t *text) presence(p *player) string {
	if p != nil {
		if p.Playing != "" {
			return fmt.Sprintf(t.playing, p.Playing)
		}
		if p.PlayApp != 0 {
			return fmt.Sprintf(t.playing, t.gameName(p.PlayApp, ""))
		}
		if state := t.states[p.State]; state != "" {
			return state
		}
	}
	return t.unknown
}

func (t *text) gameName(appID uint32, name string) string {
	if name != "" {
		return name
	}
	return fmt.Sprintf(t.game, appID)
}

func (t *text) playtime(n uint64) string {
	if n < 60 {
		return fmt.Sprintf(t.minutes, n)
	}
	return fmt.Sprintf(t.hoursMinutes, n/60, n%60)
}
