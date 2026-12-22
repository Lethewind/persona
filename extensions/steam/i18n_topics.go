package main

type topicsText struct {
	hubTitle                string
	hubSubtitle             string
	localBadge              string
	featuredSection         string
	libraryGallerySection   string
	customSection           string
	readyBadge              string
	pin, unpin, pinned      string
	resumeFmt               string
	featuredBadge           string
	mahjongTableBadge       string
	mahjongFeaturedSubtitle string
	featuredEnterHint       string
	libraryTilePlaytimeFmt  string
	storeUnavailable        string
	countsFmt               string
	updatedOn               string
	appIDLabel              string
	appIDPlaceholder        string
	appIDDetail             string
	gameNameLabel           string
	gameNamePlaceholder     string
	buildCustomBtn          string
	invalidAppID            string
	contextSaveFailed       string

	gameHubTitle             string
	gameInfoTitle            string
	inLibraryBadge           string
	noGuideStatus            string
	playtimeLabel            string
	recentPlaytimeLabel      string
	guideContentsLabel       string
	openTopicBtn             string
	openGameHubBtn           string
	openMahjongHubBtn        string
	legacyHubBtn             string
	buildTopicBtn            string
	refreshWithAI            string
	playtimeBadgeFmt         string
	landingSubtitle          string
	landingGuideHint         string
	mahjongLandingSubtitle   string
	landingActionsTitle      string
	landingStoreDetail       string
	landingPlaytimeTitle     string
	landingPlaytimeDetailFmt string

	mahjongShowcaseTitle        string
	mahjongPracticeSection      string
	mahjongGuideSection         string
	mahjongWebEnterTableBtn     string
	mahjongWebStandardTitle     string
	mahjongWebStandardSubtitle  string
	mahjongNativeTrainerBtn     string
	mahjongNativeAnalyzerTitle  string
	mahjongNativeAnalyzerDetail string
	mahjongBestStreakFmt        string

	modeSections string
	modeTables   string
	modeDrills   string
	modeSources  string

	patchStaleBadge string
	patchStaleTitle string

	sectionsListTitle string
	activeSection     string
	noSections        string
	sectionKinds      map[string]string

	wikiSearchLabel       string
	wikiSearchBtn         string
	wikiSearchPlaceholder string
	wikiQueryBannerFmt    string
	wikiClearSearch       string
	noTables              string
	noTableMatches        string
	tableTruncatedFmt     string
	tableTagsFmt          string

	noDrills           string
	drillQuestionLabel string
	drillAttemptsLabel string
	drillAccuracyLabel string
	drillPerItemFmt    string
	drillDifficultyFmt string
	drillCorrectBadge  string
	drillYourPickBadge string
	drillCorrectTitle  string
	drillWrongTitle    string
	drillCorrectToast  string
	drillWrongToast    string
	drillPrevBtn       string
	drillNextBtn       string
	drillsListTitle    string
	drillActiveBadge   string
	drillAttemptFailed string
	itemChanged        string

	sourcesTitle       string
	noSources          string
	manageTitle        string
	metaAppID          string
	metaUpdated        string
	metaSyncedNews     string
	metaTags           string
	metaModules        string
	openGameDetailBtn  string
	deleteTopicBtn     string
	confirmDeleteTopic string
	deletedToast       string
	deleteFailed       string
}

func englishTopics() topicsText {
	return topicsText{
		hubTitle:                "Game Topics",
		hubSubtitle:             "Open a game to browse saved guides, reference tables, and practice drills.",
		localBadge:              "Saved",
		featuredSection:         "Featured & built game hubs",
		libraryGallerySection:   "From your Steam library",
		customSection:           "Create a guide for another game",
		readyBadge:              "Topic Ready",
		pin:                     "Pin guide",
		unpin:                   "Unpin guide",
		pinned:                  "Pinned",
		resumeFmt:               "Resume: %s",
		featuredBadge:           "Featured",
		mahjongTableBadge:       "Mahjong Table",
		mahjongFeaturedSubtitle: "14-tile Riichi efficiency drills & WWYD hand analyzer",
		featuredEnterHint:       "Open game workspace & build a guide",
		libraryTilePlaytimeFmt:  "Played %s",
		storeUnavailable:        "Could not read saved game topics.",
		countsFmt:               "%d chapters · %d tables · %d drills",
		updatedOn:               "Updated %s",
		appIDLabel:              "Steam Store URL or Game ID",
		appIDPlaceholder:        "e.g. 2868840",
		appIDDetail:             "Paste a Steam Store game link or enter its Steam ID.",
		gameNameLabel:           "Game name (optional)",
		gameNamePlaceholder:     "e.g. Slay the Spire 2",
		buildCustomBtn:          "Build Guide with AI",
		invalidAppID:            "Enter a valid Steam Store /app/<id> link or game ID.",
		contextSaveFailed:       "Could not prepare the game guide request.",

		gameHubTitle:             "Game Topic",
		gameInfoTitle:            "Game Info",
		inLibraryBadge:           "In Library",
		noGuideStatus:            "No guide saved yet",
		playtimeLabel:            "Playtime",
		recentPlaytimeLabel:      "Last 2 weeks",
		guideContentsLabel:       "Contents",
		openTopicBtn:             "Open Topic",
		openGameHubBtn:           "Open Game Topic",
		openMahjongHubBtn:        "Open Mahjong Table & Topic",
		legacyHubBtn:             "Classic topics & drills",
		buildTopicBtn:            "Generate Strategy Guide with AI",
		refreshWithAI:            "Refresh Guide with AI",
		playtimeBadgeFmt:         "Played %s",
		landingSubtitle:          "No saved guide yet",
		landingGuideHint:         "Ask for a strategy guide, quick-reference tables and drills, or open the Store page below.",
		mahjongLandingSubtitle:   "Riichi Mahjong tile-efficiency drills & hand analyzer",
		landingActionsTitle:      "Get started",
		landingStoreDetail:       "Check current price, reviews, screenshots, and regional quotes.",
		landingPlaytimeTitle:     "View Playtime & Achievements",
		landingPlaytimeDetailFmt: "In your Steam library · %s played",

		mahjongShowcaseTitle:        "Practice & Analysis",
		mahjongPracticeSection:      "My Practice",
		mahjongGuideSection:         "Guide & More",
		mahjongWebEnterTableBtn:     "Enter 2.5D Mahjong Table",
		mahjongWebStandardTitle:     "Standard Hand Analyzer & Drills",
		mahjongWebStandardSubtitle:  "Analyze custom 14-tile hands & track saved practice stats",
		mahjongNativeTrainerBtn:     "Start Efficiency Drills",
		mahjongNativeAnalyzerTitle:  "WWYD Hand Analyzer",
		mahjongNativeAnalyzerDetail: "Evaluate any 14-tile hand and compare discard efficiency",
		mahjongBestStreakFmt:        "Best %d",

		modeSections: "Guide",
		modeTables:   "Tables",
		modeDrills:   "Drills",
		modeSources:  "Sources",

		patchStaleBadge: "Revise with AI",
		patchStaleTitle: "Update since this guide",

		sectionsListTitle: "Chapters",
		activeSection:     "Reading",
		noSections:        "No guide chapters have been saved for this topic yet.",
		sectionKinds: map[string]string{
			"overview":     "Overview",
			"builds":       "Builds",
			"tips":         "Tips",
			"achievements": "Achievements",
			"custom":       "Guide",
		},

		wikiSearchLabel:       "Keyword search",
		wikiSearchBtn:         "Search",
		wikiSearchPlaceholder: "Search Wiki tables by keyword",
		wikiQueryBannerFmt:    "Filtered Wiki tables by %q",
		wikiClearSearch:       "Clear search",
		noTables:              "No Wiki reference tables have been saved for this topic yet.",
		noTableMatches:        "No Wiki tables match %q.",
		tableTruncatedFmt:     "Showing %d of %d columns and %d of %d rows. Use keyword search to narrow results.",
		tableTagsFmt:          "Tags: %s",

		noDrills:           "No decision drills have been saved for this topic yet.",
		drillQuestionLabel: "Question",
		drillAttemptsLabel: "Attempts",
		drillAccuracyLabel: "Accuracy",
		drillPerItemFmt:    "This drill: %d/%d correct",
		drillDifficultyFmt: "Difficulty: %s",
		drillCorrectBadge:  "Correct",
		drillYourPickBadge: "Your pick",
		drillCorrectTitle:  "Correct!",
		drillWrongTitle:    "Not quite — best choice is %s.",
		drillCorrectToast:  "Correct choice recorded.",
		drillWrongToast:    "Attempt recorded. Check the explanation below.",
		drillPrevBtn:       "Previous question",
		drillNextBtn:       "Next question",
		drillsListTitle:    "All drills",
		drillActiveBadge:   "Current",
		drillAttemptFailed: "Could not record drill attempt.",
		itemChanged:        "This guide has changed. Please review the refreshed content and try again.",

		sourcesTitle:       "Reference sources",
		noSources:          "No external reference sources have been recorded for this topic.",
		manageTitle:        "Topic details & actions",
		metaAppID:          "Steam AppID",
		metaUpdated:        "Last updated",
		metaSyncedNews:     "Synced official news",
		metaTags:           "Tags",
		metaModules:        "Modules",
		openGameDetailBtn:  "Open Game Detail",
		deleteTopicBtn:     "Delete topic",
		confirmDeleteTopic: "Delete this saved local game topic, including its guide chapters, Wiki tables, and drill stats?",
		deletedToast:       "Game topic deleted.",
		deleteFailed:       "Could not delete this game topic.",
	}
}

func chineseTopics() topicsText {
	return topicsText{
		hubTitle:                "游戏专题",
		hubSubtitle:             "选择游戏查看已保存的攻略、速查表与决策练习。",
		localBadge:              "已保存",
		featuredSection:         "精选与已建游戏专题",
		libraryGallerySection:   "来自你的 Steam 游戏库",
		customSection:           "为其他游戏创建攻略",
		readyBadge:              "攻略已就绪",
		pin:                     "固定攻略",
		unpin:                   "取消固定",
		pinned:                  "已固定",
		resumeFmt:               "续读：%s",
		featuredBadge:           "精选",
		mahjongTableBadge:       "牌桌练习台",
		mahjongFeaturedSubtitle: "14 张日麻牌效练习与何切手牌分析",
		featuredEnterHint:       "进入游戏专题 · 可一键生成攻略",
		libraryTilePlaytimeFmt:  "总游玩 %s",
		storeUnavailable:        "暂时无法读取已保存的游戏专题。",
		countsFmt:               "%d 章节 · %d 速查表 · %d 练习题",
		updatedOn:               "更新于 %s",
		appIDLabel:              "Steam 商店链接或游戏编号",
		appIDPlaceholder:        "例如 2868840",
		appIDDetail:             "粘贴 Steam 商店游戏链接，或输入游戏编号。",
		gameNameLabel:           "游戏名称（可选）",
		gameNamePlaceholder:     "例如 杀戮尖塔 2",
		buildCustomBtn:          "用 AI 生成攻略",
		invalidAppID:            "请输入有效的 Steam 商店 /app/<id> 链接或游戏编号。",
		contextSaveFailed:       "暂时无法准备该游戏的攻略请求。",

		gameHubTitle:             "游戏专题",
		gameInfoTitle:            "游戏资料",
		inLibraryBadge:           "已在库中",
		noGuideStatus:            "暂未建立攻略",
		playtimeLabel:            "总游玩",
		recentPlaytimeLabel:      "近两周",
		guideContentsLabel:       "攻略内容",
		openTopicBtn:             "打开专题",
		openGameHubBtn:           "进入游戏专题页",
		openMahjongHubBtn:        "进入雀魂牌桌与专题",
		legacyHubBtn:             "经典专题与练习",
		buildTopicBtn:            "用 AI 生成专属攻略",
		refreshWithAI:            "用 AI 修订攻略",
		playtimeBadgeFmt:         "已玩 %s",
		landingSubtitle:          "暂未建立攻略",
		landingGuideHint:         "可以请 AI 整理攻略、速查表与决策练习，也可以先查看商店与游玩记录。",
		mahjongLandingSubtitle:   "立直麻将牌效练习与何切分析工作台",
		landingActionsTitle:      "开始使用",
		landingStoreDetail:       "查看价格、评价、截图与跨区报价。",
		landingPlaytimeTitle:     "查看游玩记录与成就",
		landingPlaytimeDetailFmt: "已在你的游戏库中 · 总游玩 %s",

		mahjongShowcaseTitle:        "上桌练习与分析",
		mahjongPracticeSection:      "我的练习",
		mahjongGuideSection:         "攻略与更多",
		mahjongWebEnterTableBtn:     "进入 2.5D 雀魂牌桌",
		mahjongWebStandardTitle:     "标准视图：何切分析与练习",
		mahjongWebStandardSubtitle:  "输入自定义 14 张手牌分析进张，并记录历史战绩",
		mahjongNativeTrainerBtn:     "开始牌效练习",
		mahjongNativeAnalyzerTitle:  "何切手牌分析",
		mahjongNativeAnalyzerDetail: "评估任意 14 张手牌，对比最优切与有效进张",
		mahjongBestStreakFmt:        "最高 %d 连胜",

		modeSections: "章节",
		modeTables:   "速查表",
		modeDrills:   "决策练习",
		modeSources:  "来源",

		patchStaleBadge: "AI 修订攻略",
		patchStaleTitle: "游戏更新晚于攻略",

		sectionsListTitle: "章节目录",
		activeSection:     "阅读中",
		noSections:        "该专题尚未保存任何攻略章节。",
		sectionKinds: map[string]string{
			"overview":     "总览",
			"builds":       "构筑",
			"tips":         "技巧",
			"achievements": "成就",
			"custom":       "攻略",
		},

		wikiSearchLabel:       "关键词搜索",
		wikiSearchBtn:         "搜索",
		wikiSearchPlaceholder: "按关键词搜索速查表",
		wikiQueryBannerFmt:    "已按关键词 %q 过滤速查表",
		wikiClearSearch:       "清除搜索",
		noTables:              "该专题尚未保存任何速查 Wiki 表。",
		noTableMatches:        "没有匹配 %q 的速查表内容。",
		tableTruncatedFmt:     "当前展示 %d/%d 列、%d/%d 行，可使用关键词搜索缩小范围。",
		tableTagsFmt:          "标签：%s",

		noDrills:           "该专题尚未保存任何决策练习题。",
		drillQuestionLabel: "当前题号",
		drillAttemptsLabel: "累计作答",
		drillAccuracyLabel: "总正确率",
		drillPerItemFmt:    "本题战绩：%d/%d 正确",
		drillDifficultyFmt: "难度：%s",
		drillCorrectBadge:  "正解",
		drillYourPickBadge: "你的选择",
		drillCorrectTitle:  "回答正确！",
		drillWrongTitle:    "回答有误 — 最佳选项为 %s。",
		drillCorrectToast:  "回答正确，已记录练习成绩。",
		drillWrongToast:    "已记录本次作答，可查看下方解析。",
		drillPrevBtn:       "上一题",
		drillNextBtn:       "下一题",
		drillsListTitle:    "全部练习题",
		drillActiveBadge:   "当前",
		drillAttemptFailed: "暂时无法记录练习作答。",
		itemChanged:        "攻略内容已变化，请查看刷新后的内容再试。",

		sourcesTitle:       "参考来源",
		noSources:          "该专题尚未记录外部参考来源。",
		manageTitle:        "专题信息与管理",
		metaAppID:          "Steam AppID",
		metaUpdated:        "最后更新",
		metaSyncedNews:     "已同步官方更新",
		metaTags:           "标签",
		metaModules:        "启用模块",
		openGameDetailBtn:  "打开游戏详情",
		deleteTopicBtn:     "删除专题",
		confirmDeleteTopic: "确定要删除这个本地保存的游戏专题（含攻略章节、速查表与练习记录）吗？",
		deletedToast:       "已删除该游戏专题。",
		deleteFailed:       "暂时无法删除该游戏专题。",
	}
}
