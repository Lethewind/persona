package main

type publicStoreText struct {
	connectSection            string
	connectTitle              string
	connectSubtitle           string
	connectToday              string
	connectLibrary            string
	publicStoreBadge          string
	setupSteps                string
	searchPlaceholder         string
	recommend                 string
	searchSection             string
	searchSectionQuery        string
	filteredSectionTitle      string
	noSearchResults           string
	noFilterResults           string
	clearSearch               string
	resetFilters              string
	searchUnavailable         string
	specialsSection           string
	topSellersSection         string
	comingSoonSection         string
	newReleasesSection        string
	freeSection               string
	highlightsSection         string
	highlightsEmpty           string
	categoryEmpty             string
	retry                     string
	catSpecials               string
	catTopSellers             string
	catComingSoon             string
	catNewReleases            string
	catFree                   string
	platformAll               string
	platformDeck              string
	tagAll                    string
	tagCoop                   string
	tagRoguelike              string
	tagRPG                    string
	tagIndie                  string
	eventsSection             string
	eventsFooter              string
	eventActiveOne            string
	eventActiveMany           string
	eventUpcomingOne          string
	eventUpcomingMany         string
	eventSpringSale           string
	eventSummerSale           string
	eventAutumnSale           string
	eventWinterSale           string
	eventNextFest             string
	eventFallbackSale         string
	detailTitle               string
	openStorePageBtn          string
	aboutSection              string
	showFullAbout             string
	collapseAbout             string
	screenshotsSection        string
	screenshotLabel           string
	reviewsLabel              string
	reviewsCountOne           string
	reviewsCountMany          string
	noReviews                 string
	deckLabel                 string
	deckVerified              string
	deckPlayable              string
	deckUnsupported           string
	deckUnknown               string
	compareRegionsBtn         string
	hideRegionsBtn            string
	regionalSection           string
	regionalTableCaption      string
	regionalPartialNote       string
	colRegion                 string
	colFinalPrice             string
	colOriginalPrice          string
	colDiscount               string
	regionNames               map[string]string
	metadataSection           string
	developers                string
	publishers                string
	genres                    string
	features                  string
	languages                 string
	dlcLabel                  string
	dlcCountOne               string
	dlcCountMany              string
	dlcHint                   string
	featSinglePlayer          string
	featMultiplayer           string
	featOnlineCoop            string
	featLocalCoop             string
	featCoop                  string
	featControllerFull        string
	featControllerPartial     string
	featAchievements          string
	featCloud                 string
	featWorkshop              string
	featTradingCards          string
	pcReqSection              string
	pcReqMinimum              string
	pcReqRecommended          string
	releaseDate               string
	platforms                 string
	targetDesc                string
	accountTargetDesc         string
	confirmClearTarget        string
	detailFallbackNote        string
	inLibraryBadge            string
	onWishlistBadge           string
	ownershipOwnedNote        string
	ownershipWishlistNote     string
	tabOverview               string
	tabAbout                  string
	tabMedia                  string
	reviewsPosNegFmt          string
	regionalLocalCurrencyNote string
	regionalSortedNote        string
}

func englishPublicStore() publicStoreText {
	return publicStoreText{
		connectSection:       "Public Store mode",
		connectTitle:         "Browse Steam Store · No account needed",
		connectToday:         "Read your saved guides or practice Mahjong Soul. Add a Steam profile and Web API key to see recent games here.",
		connectLibrary:       "Your guides are available without an account. To see owned games, add your Steam profile and Web API key and make your game details public.",
		connectSubtitle:      "Zero-account public Store mode — no Steam login session, zero ban risk. Paste your Steam profile URL or SteamID64 (and optional read-only Web API key) in Settings › Extensions › Steam to unlock Wishlist, Library, Playtime, and Achievements.",
		publicStoreBadge:     "Public Store",
		setupSteps:           "Setup steps",
		searchPlaceholder:    "Search Steam Store games",
		recommend:            "Find new games on Steam with AI",
		searchSection:        "Store search results",
		searchSectionQuery:   "Search · %s",
		filteredSectionTitle: "Store discovery · %s",
		noSearchResults:      "No Steam Store games matched this search.",
		noFilterResults:      "No Steam Store games matched these filters.",
		clearSearch:          "Clear search",
		resetFilters:         "Reset filters",
		searchUnavailable:    "Steam Store search is temporarily unavailable.",
		specialsSection:      "Featured specials",
		topSellersSection:    "Top sellers",
		comingSoonSection:    "Coming soon",
		newReleasesSection:   "New releases",
		freeSection:          "Free & giveaways",
		highlightsSection:    "Public Store highlights",
		highlightsEmpty:      "Steam Store highlights are temporarily unavailable. You can still search games above or tap Refresh to retry.",
		categoryEmpty:        "No Steam Store titles are listed in this category right now.",
		retry:                "Retry",
		catSpecials:          "Specials",
		catTopSellers:        "Top Sellers",
		catComingSoon:        "Coming Soon",
		catNewReleases:       "New Releases",
		catFree:              "Free",
		platformAll:          "All",
		platformDeck:         "Steam Deck",
		tagAll:               "All tags",
		tagCoop:              "Co-op",
		tagRoguelike:         "Roguelike",
		tagRPG:               "RPG",
		tagIndie:             "Indie",
		eventsSection:        "Steam Sales & Next Fest",
		eventsFooter:         "Official Steam seasonal sale and Next Fest dates (UTC).",
		eventActiveOne:       "Active · 1 day left",
		eventActiveMany:      "Active · %d days left",
		eventUpcomingOne:     "In 1 day",
		eventUpcomingMany:    "In %d days",
		eventSpringSale:      "Steam Spring Sale %s",
		eventSummerSale:      "Steam Summer Sale %s",
		eventAutumnSale:      "Steam Autumn Sale %s",
		eventWinterSale:      "Steam Winter Sale %s",
		eventNextFest:        "Steam Next Fest · %s %s",
		eventFallbackSale:    "Steam Event",
		detailTitle:          "Store game",
		openStorePageBtn:     "Steam Store Page",
		aboutSection:         "About this game",
		showFullAbout:        "Show full description",
		collapseAbout:        "Show less",
		screenshotsSection:   "Screenshots",
		screenshotLabel:      "Screenshot %d",
		reviewsLabel:         "Player reviews",
		reviewsCountOne:      "1 review",
		reviewsCountMany:     "%s reviews",
		noReviews:            "No reviews yet",
		deckLabel:            "Steam Deck",
		deckVerified:         "Verified",
		deckPlayable:         "Playable",
		deckUnsupported:      "Unsupported",
		deckUnknown:          "Unknown",
		compareRegionsBtn:    "Compare regional prices (CN / HK / JP / US)",
		hideRegionsBtn:       "Hide regional prices",
		regionalSection:      "Regional price comparison",
		regionalTableCaption: "Live Steam Store prices across major regions.",
		regionalPartialNote:  "Some regional quotes are cached or temporarily unavailable.",
		colRegion:            "Region",
		colFinalPrice:        "Final price",
		colOriginalPrice:     "Original",
		colDiscount:          "Discount",
		regionNames: map[string]string{
			"CN": "China (CN)",
			"HK": "Hong Kong (HK)",
			"JP": "Japan (JP)",
			"US": "United States (US)",
		},
		metadataSection:           "Game details",
		developers:                "Developers",
		publishers:                "Publishers",
		genres:                    "Genres",
		features:                  "Key features",
		languages:                 "Supported languages",
		dlcLabel:                  "Downloadable content (DLC)",
		dlcCountOne:               "1 DLC",
		dlcCountMany:              "%d DLCs",
		dlcHint:                   "Available add-ons and expansions on Steam Store",
		featSinglePlayer:          "Single-player",
		featMultiplayer:           "Multi-player",
		featOnlineCoop:            "Online Co-op",
		featLocalCoop:             "Local Co-op",
		featCoop:                  "Co-op",
		featControllerFull:        "Full Controller Support",
		featControllerPartial:     "Partial Controller Support",
		featAchievements:          "Steam Achievements",
		featCloud:                 "Steam Cloud",
		featWorkshop:              "Steam Workshop",
		featTradingCards:          "Steam Trading Cards",
		pcReqSection:              "PC system requirements",
		pcReqMinimum:              "Minimum",
		pcReqRecommended:          "Recommended",
		releaseDate:               "Release date",
		platforms:                 "Platforms",
		targetDesc:                "Saved locally on this device — no Steam account required. If the current Store price already meets your target, it is highlighted immediately here.",
		accountTargetDesc:         "Saved locally for your Steam account. If the current Store price already meets your target, it is highlighted immediately here.",
		confirmClearTarget:        "Remove the local price target for this game?",
		detailFallbackNote:        "Showing basic Store info. Open the official Steam Store page for complete details.",
		inLibraryBadge:            "In Library",
		onWishlistBadge:           "On Wishlist",
		ownershipOwnedNote:        "Already in your Steam library.",
		ownershipWishlistNote:     "On your Steam wishlist.",
		tabOverview:               "Overview",
		tabAbout:                  "About",
		tabMedia:                  "Screenshots",
		reviewsPosNegFmt:          "%s positive · %s negative",
		regionalLocalCurrencyNote: "Prices are shown in each region's local currency without cross-currency conversion.",
		regionalSortedNote:        "Sorted by %s price (lowest first).",
	}
}

func chinesePublicStore() publicStoreText {
	return publicStoreText{
		connectSection:       "公开商店模式",
		connectTitle:         "免账号浏览 Steam 商店",
		connectToday:         "现在就可以查看本地攻略或练习雀魂。添加 Steam 个人主页和 Web API 密钥后，这里会显示最近玩过的游戏。",
		connectLibrary:       "无需配置账号即可查看本地攻略。要查看已拥有的游戏，请添加 Steam 个人主页和 Web API 密钥，并公开游戏详情。",
		connectSubtitle:      "当前处于零账号公开商店模式 —— 无需登录 Steam、零风控风险。前往「设置 › 扩展 › Steam」粘贴个人主页链接或 SteamID64（及可选只读 Web API 密钥），即可解锁愿望单、游戏库、游玩时长与成就。",
		publicStoreBadge:     "公开商店",
		setupSteps:           "查看获取步骤",
		searchPlaceholder:    "搜索 Steam 商店游戏",
		recommend:            "让 AI 在商店找新游戏",
		searchSection:        "商店搜索结果",
		searchSectionQuery:   "搜索 · %s",
		filteredSectionTitle: "商店发现 · %s",
		noSearchResults:      "未找到匹配的 Steam 商店游戏。",
		noFilterResults:      "没有符合当前筛选条件的 Steam 商店游戏。",
		clearSearch:          "清除搜索",
		resetFilters:         "重置筛选",
		searchUnavailable:    "Steam 商店搜索暂不可用。",
		specialsSection:      "精选特惠",
		topSellersSection:    "热销商品",
		comingSoonSection:    "即将推出",
		newReleasesSection:   "新品发布",
		freeSection:          "免费与喜加一",
		highlightsSection:    "公开商店精选",
		highlightsEmpty:      "Steam 商店精选暂不可用，你仍可在上方搜索游戏或点击刷新重试。",
		categoryEmpty:        "当前分栏暂无可展示的 Steam 商店游戏。",
		retry:                "重试",
		catSpecials:          "特惠",
		catTopSellers:        "热销",
		catComingSoon:        "即将推出",
		catNewReleases:       "新品",
		catFree:              "免费喜加一",
		platformAll:          "全部平台",
		platformDeck:         "Steam Deck",
		tagAll:               "全部标签",
		tagCoop:              "合作",
		tagRoguelike:         "肉鸽",
		tagRPG:               "RPG",
		tagIndie:             "独立",
		eventsSection:        "Steam 官方大促与新品节",
		eventsFooter:         "依据 Steam 官方公布的大促与新品节日程计算（UTC）。",
		eventActiveOne:       "进行中 · 剩 1 天",
		eventActiveMany:      "进行中 · 剩 %d 天",
		eventUpcomingOne:     "1 天后开始",
		eventUpcomingMany:    "%d 天后开始",
		eventSpringSale:      "Steam %s 春季特卖",
		eventSummerSale:      "Steam %s 夏季特卖",
		eventAutumnSale:      "Steam %s 秋季特卖",
		eventWinterSale:      "Steam %s 冬季特卖",
		eventNextFest:        "Steam 新品节 · %s 年 %s",
		eventFallbackSale:    "Steam 官方活动",
		detailTitle:          "商店游戏详情",
		openStorePageBtn:     "查看 Steam 商店页",
		aboutSection:         "关于这款游戏",
		showFullAbout:        "展开完整介绍",
		collapseAbout:        "收起介绍",
		screenshotsSection:   "游戏截图",
		screenshotLabel:      "截图 %d",
		reviewsLabel:         "玩家评测",
		reviewsCountOne:      "1 篇评测",
		reviewsCountMany:     "%s 篇评测",
		noReviews:            "暂无评测",
		deckLabel:            "Steam Deck",
		deckVerified:         "已验证",
		deckPlayable:         "可玩",
		deckUnsupported:      "不支持",
		deckUnknown:          "未知",
		compareRegionsBtn:    "对比多区价格（CN / HK / JP / US）",
		hideRegionsBtn:       "收起多区比价",
		regionalSection:      "多区价格对比",
		regionalTableCaption: "各主要区域 Steam 商店实时报价对比。",
		regionalPartialNote:  "部分区域报价来自缓存或暂不可用。",
		colRegion:            "地区",
		colFinalPrice:        "现价",
		colOriginalPrice:     "原价",
		colDiscount:          "折扣",
		regionNames: map[string]string{
			"CN": "中国大陆 (CN)",
			"HK": "中国香港 (HK)",
			"JP": "日本 (JP)",
			"US": "美国 (US)",
		},
		metadataSection:           "游戏信息",
		developers:                "开发商",
		publishers:                "发行商",
		genres:                    "类型",
		features:                  "支持特性",
		languages:                 "支持语言",
		dlcLabel:                  "DLC 扩展内容",
		dlcCountOne:               "1 个 DLC",
		dlcCountMany:              "共 %d 个 DLC",
		dlcHint:                   "可在 Steam 商店页查看全部扩展包与 DLC",
		featSinglePlayer:          "单人",
		featMultiplayer:           "多人",
		featOnlineCoop:            "在线合作",
		featLocalCoop:             "本地合作",
		featCoop:                  "合作",
		featControllerFull:        "完全支持控制器",
		featControllerPartial:     "部分支持控制器",
		featAchievements:          "Steam 成就",
		featCloud:                 "Steam 云",
		featWorkshop:              "Steam 创意工坊",
		featTradingCards:          "Steam 集换式卡牌",
		pcReqSection:              "PC 系统配置要求",
		pcReqMinimum:              "最低配置",
		pcReqRecommended:          "推荐配置",
		releaseDate:               "发售日期",
		platforms:                 "支持平台",
		targetDesc:                "仅保存在本机，无需连接 Steam 账号；若当前商店售价已达到目标价，将在此立即高亮提示。",
		accountTargetDesc:         "保存在你当前 Steam 账号的本机目标价中；若当前商店售价已达到目标价，将在此立即高亮提示。",
		confirmClearTarget:        "确认清除这款游戏的本机目标价监控？",
		detailFallbackNote:        "当前显示基础商店信息，可前往 Steam 官方商店页查看完整详情。",
		inLibraryBadge:            "已在库中",
		onWishlistBadge:           "已在愿望单",
		ownershipOwnedNote:        "这款游戏已在你的 Steam 游戏库中。",
		ownershipWishlistNote:     "这款游戏已在你的 Steam 愿望单中。",
		tabOverview:               "概览",
		tabAbout:                  "简介与配置",
		tabMedia:                  "截图",
		reviewsPosNegFmt:          "%s 好评 · %s 差评",
		regionalLocalCurrencyNote: "各区报价均以当地币种展示，不跨币种直接比较或折算。",
		regionalSortedNote:        "已按 %s 报价从低到高排序。",
	}
}
