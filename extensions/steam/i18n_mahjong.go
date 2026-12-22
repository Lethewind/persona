package main

type mahjongText struct {
	hubStatsFmt string

	pageTitle    string
	pageSubtitle string
	modeTrainer  string
	modeAnalyzer string

	statAttempts        string
	statHitRate         string
	statStreak          string
	statBestStreak      string
	statShanten         string
	statBestDiscard     string
	statBestUkeire      string
	statVisibleDeducted string

	handSectionTitle   string
	mpszCodeLabel      string
	tiles14Badge       string
	tiles13Badge       string
	suitMan            string
	suitPin            string
	suitSou            string
	suitHonors         string
	shantenAgari       string
	shantenAgariShort  string
	shantenTenpai      string
	shantenTenpaiShort string
	shanten1           string
	shanten2           string
	shanten3           string
	nShantenFmt        string

	pickDiscardTitle      string
	pickDiscardFooter     string
	discardChoiceFmt      string
	discardChoiceMultiFmt string

	resultSectionTitle       string
	bestBadge                string
	suboptimalBadge          string
	feedbackOptimalTitle     string
	feedbackOptimalDetail    string
	feedbackSuboptimalTitle  string
	feedbackSuboptimalDetail string
	optimalToast             string
	suboptimalToast          string
	recordFailed             string
	yourPickTag              string

	colDiscard             string
	colShanten             string
	colUkeire              string
	colUkeireTiles         string
	colRemaining           string
	ukeireCountFmt         string
	analyzerTableCaption   string
	analyzerVisibleCaption string

	nextHandBtn      string
	analyzeInWWYDBtn string
	askAIBtn         string
	reviewRequires14 string

	missedSectionTitle   string
	missedRowSubtitleFmt string
	retryLabel           string

	analyzerFormTitle       string
	handInputLabel          string
	handInputPlaceholder    string
	handInputDetail         string
	visibleInputLabel       string
	visibleInputPlaceholder string
	visibleInputDetail      string
	analyzeBtn              string
	clearBtn                string
	analyzerEmptyTitle      string
	analyzerEmptyDetail     string
	analyzerResultTitle     string
	visibleDeductedNote     string
	hand13Note              string
	invalidInputBadge       string
	invalidInputTitle       string
	invalidInputDetailFmt   string

	presetsTitle       string
	presetBtnFmt       string
	presetShapeTitle   string
	presetChiitoiTitle string
	presetKokushiTitle string
}

func englishMahjong() mahjongText {
	return mahjongText{
		hubStatsFmt: "%d drills · %.0f%% hit",

		pageTitle:    "Riichi Mahjong Trainer",
		pageSubtitle: "Local deterministic shanten & ukeire calculator for Mahjong Soul / Riichi Mahjong drills and WWYD analysis.",
		modeTrainer:  "Trainer",
		modeAnalyzer: "WWYD Solver",

		statAttempts:        "Attempts",
		statHitRate:         "Optimal Hit",
		statStreak:          "Streak",
		statBestStreak:      "Best Streak",
		statShanten:         "Shanten",
		statBestDiscard:     "Best Discard",
		statBestUkeire:      "Ukeire",
		statVisibleDeducted: "Visible Deducted",

		handSectionTitle:   "Current 14-tile hand",
		mpszCodeLabel:      "MPSZ",
		tiles14Badge:       "14 tiles",
		tiles13Badge:       "13 tiles",
		suitMan:            "Manzu (m)",
		suitPin:            "Pinzu (p)",
		suitSou:            "Souzu (s)",
		suitHonors:         "Honors (z)",
		shantenAgari:       "Agari (Complete hand)",
		shantenAgariShort:  "Agari",
		shantenTenpai:      "Tenpai (0-shanten)",
		shantenTenpaiShort: "Tenpai",
		shanten1:           "1-shanten",
		shanten2:           "2-shanten",
		shanten3:           "3-shanten",
		nShantenFmt:        "%d-shanten",

		pickDiscardTitle:      "Choose your discard",
		pickDiscardFooter:     "Select the tile that maximizes tile efficiency (lowest shanten, then highest ukeire).",
		discardChoiceFmt:      "Discard %s",
		discardChoiceMultiFmt: "Discard %s (×%d)",

		resultSectionTitle:       "Discard evaluation & ukeire ranking",
		bestBadge:                "Best",
		suboptimalBadge:          "Suboptimal",
		feedbackOptimalTitle:     "Best discard: %s",
		feedbackOptimalDetail:    "%s · %d ukeire (%d kinds)",
		feedbackSuboptimalTitle:  "You cut %s — best: %s",
		feedbackSuboptimalDetail: "Yours: %s (%d ukeire) · Best: %s (%d ukeire)",
		optimalToast:             "Optimal discard! Streak updated.",
		suboptimalToast:          "Recorded. Compare ukeire counts below.",
		recordFailed:             "Could not save Mahjong drill stats.",
		yourPickTag:              "You",

		colDiscard:             "Discard",
		colShanten:             "Shanten",
		colUkeire:              "Ukeire",
		colUkeireTiles:         "Improving Tiles",
		colRemaining:           "Remaining",
		ukeireCountFmt:         "%d (%d kinds)",
		analyzerTableCaption:   "★ marks optimal discards ranked by shanten, ukeire count, and tile kinds.",
		analyzerVisibleCaption: "★ marks optimal discards · %d visible tiles deducted from remaining copies.",

		nextHandBtn:      "Next Hand",
		analyzeInWWYDBtn: "Analyze in WWYD",
		askAIBtn:         "Ask AI for Tactical Review",
		reviewRequires14: "AI tactical review requires a valid 14-tile MPSZ hand.",

		missedSectionTitle:   "Review missed hands",
		missedRowSubtitleFmt: "%s · Tap to retry in Trainer",
		retryLabel:           "Retry",

		analyzerFormTitle:       "Custom MPSZ WWYD Analyzer",
		handInputLabel:          "Hand (13 or 14 tiles, MPSZ)",
		handInputPlaceholder:    "e.g. 12345m234p6789s55z (0m/0p/0s = red 5)",
		handInputDetail:         "Suits: m=man, p=pin, s=sou, z=honors (1–7z). Red fives 0m/0p/0s supported.",
		visibleInputLabel:       "Visible tiles (optional)",
		visibleInputPlaceholder: "e.g. 33m666m (discards, melds, dora indicators)",
		visibleInputDetail:      "Deducts already-visible copies from remaining ukeire counts.",
		analyzeBtn:              "Analyze Hand",
		clearBtn:                "Clear",
		analyzerEmptyTitle:      "Enter a hand or pick a preset",
		analyzerEmptyDetail:     "Paste any 13- or 14-tile MPSZ hand above, or tap one of the classic WWYD hands below for instant local ukeire rankings.",
		analyzerResultTitle:     "Analysis result",
		visibleDeductedNote:     "Deducted %d visible tiles (%s) from remaining ukeire counts.",
		hand13Note:              "13-tile hand: showing exact shanten and improving draws. Add a 14th drawn tile for full WWYD discard ranking and AI tactical review.",
		invalidInputBadge:       "Invalid MPSZ",
		invalidInputTitle:       "Could not parse hand input",
		invalidInputDetailFmt:   "Check your MPSZ hand or visible tiles: %s",

		presetsTitle:       "Classic WWYD examples",
		presetBtnFmt:       "%s — %s",
		presetShapeTitle:   "1-shanten shape",
		presetChiitoiTitle: "Chiitoi vs Standard (red 5)",
		presetKokushiTitle: "Kokushi Musou",
	}
}

func chineseMahjong() mahjongText {
	return mahjongText{
		hubStatsFmt: "%d 题 · %.0f%% 命中",

		pageTitle:    "日麻牌效练习台",
		pageSubtitle: "雀魂 / 立直麻将本地向听与有效进张计算器，支持牌效练习与何切手牌分析。",
		modeTrainer:  "牌效练习",
		modeAnalyzer: "何切分析",

		statAttempts:        "累计题数",
		statHitRate:         "最优切命中率",
		statStreak:          "当前连胜",
		statBestStreak:      "最高连胜",
		statShanten:         "当前向听",
		statBestDiscard:     "最优切",
		statBestUkeire:      "有效进张",
		statVisibleDeducted: "已扣可见牌",

		handSectionTitle:   "当前 14 张手牌",
		mpszCodeLabel:      "MPSZ 牌谱",
		tiles14Badge:       "14 张",
		tiles13Badge:       "13 张",
		suitMan:            "万子 (m)",
		suitPin:            "筒子 (p)",
		suitSou:            "索子 (s)",
		suitHonors:         "字牌 (z)",
		shantenAgari:       "和牌（已完成牌型）",
		shantenAgariShort:  "和牌",
		shantenTenpai:      "听牌（0 向听）",
		shantenTenpaiShort: "听牌",
		shanten1:           "一向听",
		shanten2:           "两向听",
		shanten3:           "三向听",
		nShantenFmt:        "%d 向听",

		pickDiscardTitle:      "选择你的切牌",
		pickDiscardFooter:     "选择牌效最优的切牌（优先降低向听数，其次最大化有效进张枚数）。",
		discardChoiceFmt:      "切 %s",
		discardChoiceMultiFmt: "切 %s（×%d）",

		resultSectionTitle:       "何切点评与精确进张排行",
		bestBadge:                "最优切",
		suboptimalBadge:          "非最优",
		feedbackOptimalTitle:     "最优切：%s",
		feedbackOptimalDetail:    "%s · %d 枚有效进张（%d 种）",
		feedbackSuboptimalTitle:  "你切了 %s — 最优切：%s",
		feedbackSuboptimalDetail: "你的选择：%s（%d 枚有效进张）· 最优切：%s（%d 枚有效进张）",
		optimalToast:             "命中最优切！连胜已更新。",
		suboptimalToast:          "已记录作答，可对比下方精确进张排行。",
		recordFailed:             "暂时无法保存日麻练习战绩。",
		yourPickTag:              "你的选择",

		colDiscard:             "切牌",
		colShanten:             "向听数",
		colUkeire:              "有效进张",
		colUkeireTiles:         "进张牌",
		colRemaining:           "剩余枚数",
		ukeireCountFmt:         "%d 枚 (%d 种)",
		analyzerTableCaption:   "★ 表示最优切，按向听数、有效进张枚数与进张种数排序。",
		analyzerVisibleCaption: "★ 表示最优切 · 已扣除 %d 张场况可见牌。",

		nextHandBtn:      "下一题",
		analyzeInWWYDBtn: "在何切分析器中打开",
		askAIBtn:         "请 AI 点评这手牌",
		reviewRequires14: "请 AI 战术点评需要有效的 14 张 MPSZ 手牌。",

		missedSectionTitle:   "错题回顾",
		missedRowSubtitleFmt: "%s · 点击在练习台重练",
		retryLabel:           "重练",

		analyzerFormTitle:       "自定义 MPSZ 何切分析器",
		handInputLabel:          "手牌（13 或 14 张 MPSZ）",
		handInputPlaceholder:    "例如 12345m234p6789s55z（0m/0p/0s 表示赤五）",
		handInputDetail:         "花色：m=万、p=筒、s=索、z=字牌(1–7z)，支持赤宝牌 0m/0p/0s。",
		visibleInputLabel:       "场况可见牌（可选）",
		visibleInputPlaceholder: "例如 33m666m（舍牌、副露、宝牌指示牌）",
		visibleInputDetail:      "从剩余有效进张枚数中扣除场上已现牌。",
		analyzeBtn:              "开始何切分析",
		clearBtn:                "清空",
		analyzerEmptyTitle:      "输入手牌或选用经典牌型",
		analyzerEmptyDetail:     "在上方输入任意 13 或 14 张 MPSZ 手牌，或点击下方经典何切示例，立即本地计算向听与进张。",
		analyzerResultTitle:     "分析结果",
		visibleDeductedNote:     "已从剩余有效进张中扣除 %d 张场况可见牌（%s）。",
		hand13Note:              "当前为 13 张手牌：已计算精确向听数与有效进张。补入第 14 张摸牌后可查看完整何切排行并请 AI 点评。",
		invalidInputBadge:       "格式无效",
		invalidInputTitle:       "无法解析输入的牌谱",
		invalidInputDetailFmt:   "请检查 MPSZ 手牌或可见牌格式：%s",

		presetsTitle:       "经典何切示例",
		presetBtnFmt:       "%s — %s",
		presetShapeTitle:   "一向听复合牌型",
		presetChiitoiTitle: "七对与面子手抉择（含赤五）",
		presetKokushiTitle: "国士无双",
	}
}
