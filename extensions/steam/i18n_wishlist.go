package main

type wishlistTargetText struct {
	watchList, watchAdd, watchSave, watchRemove, watchOnly, watchOff  string
	detailTitle, marketOverview, currentPrice, observedLow, noHistory string
	regionCurrency, viewInStore, comingSoon, unreleasedHint, unpriced string
	wasPriceDiscount, sectionTitle, description, legacyHint           string
	priceLabel, placeholder, inputDetail, save, clear, confirmClear   string
	savedToast, cleared, invalidPrice, accountChanged                 string
	currencyChanged, savedDevice, savedOnly, unverified               string
	monitoring, paused                                                string
	rowHint, metBadge, metBannerTitle, metBannerDetail                string
	editBtn, setBtn, reconfirmBtn, cancelEdit                         string
	reconfirmBadge, monitoringBadge, pausedBadge, savedBadge          string
	statusLabel, sideInfoTitle, sampleRangeLabel                      string
}

func englishWishlistTarget() wishlistTargetText {
	return wishlistTargetText{
		watchList: "Local price watchlist", watchAdd: "Watch price locally", watchSave: "Save and watch locally", watchRemove: "Stop watching",
		watchOnly: "Tracking prices and discounts", watchOff: "Local prices refresh here. Background alerts are off.",
		detailTitle:      "Wishlist game",
		marketOverview:   "Price & store info",
		currentPrice:     "Current price",
		observedLow:      "Lowest recorded here",
		noHistory:        "No local history",
		regionCurrency:   "Store region / currency",
		viewInStore:      "View in Steam Store",
		comingSoon:       "Coming soon",
		unreleasedHint:   "Not yet released; you can preset a target price",
		unpriced:         "No price listed",
		wasPriceDiscount: "Was %s · %d%% off",
		sectionTitle:     "Target price alert",
		description:      "Save a target to highlight matching prices here. Turn on Steam Inbox events for background wishlist checks.",
		legacyHint:       "Currently loaded from legacy settings; saving stores it locally for this account.",
		priceLabel:       "Target alert price (%s)",
		placeholder:      "e.g. 99 or 19.99",
		inputDetail:      "Enter a positive amount in %s (up to two decimal places).",
		save:             "Save target price",
		clear:            "Clear target price",
		confirmClear:     "Remove the target price alert for this wishlist game?",
		savedToast:       "Target price saved (≤ %s).",
		cleared:          "Target price cleared.",
		invalidPrice:     "Enter a positive target price with at most two decimal places (for example, 99 or 19.99).",
		accountChanged:   "Your Steam account changed. Reopen this game to update its target price.",
		currencyChanged:  "The Store currency changed. Reopen this game and enter a target in the new currency.",
		savedDevice:      "Saved only on this device. No Steam account is connected for background alerts.",
		savedOnly:        "Saved only. This game is not on the wishlist checked by Steam Inbox.",
		unverified:       "Paused · Your target is saved, but the wishlist could not be verified.",
		monitoring:       "Monitoring · Steam Inbox checks this target during price updates.",
		paused:           "Paused · Your target is saved. Turn on Steam Inbox events to monitor it.",
		rowHint:          "Target ≤ %s",
		metBadge:         "Target met",
		metBannerTitle:   "Target price reached",
		metBannerDetail:  "Current Steam Store price is at or below your target (%s).",
		editBtn:          "Edit target price",
		setBtn:           "Set target price",
		reconfirmBtn:     "Reconfirm target in %s",
		cancelEdit:       "Cancel",
		reconfirmBadge:   "Reconfirm",
		monitoringBadge:  "Monitoring",
		pausedBadge:      "Paused",
		savedBadge:       "Saved",
		statusLabel:      "Alert status",
		sideInfoTitle:    "Wishlist info",
		sampleRangeLabel: "Recorded range",
	}
}

func chineseWishlistTarget() wishlistTargetText {
	return wishlistTargetText{
		watchList: "本地价格关注清单", watchAdd: "加入本地价格关注", watchSave: "保存并加入本地关注", watchRemove: "移出本地关注",
		watchOnly: "跟踪价格与折扣变化", watchOff: "在此刷新价格，后台提醒未开启。",
		detailTitle:      "愿望单游戏详情",
		marketOverview:   "价格与商店行情",
		currentPrice:     "当前售价",
		observedLow:      "自记录以来最低价",
		noHistory:        "暂无历史记录",
		regionCurrency:   "商店区域 / 币种",
		viewInStore:      "在 Steam 商店查看",
		comingSoon:       "即将推出",
		unreleasedHint:   "待发售，可提前预设目标价",
		unpriced:         "暂无报价",
		wasPriceDiscount: "原价 %s · 优惠 %d%%",
		sectionTitle:     "目标价提醒",
		description:      "保存目标价后，本页会标出已达标的报价。开启 Steam 收件箱事件后才会在后台检查愿望单。",
		legacyHint:       "当前沿用旧配置中的目标价，保存后将转为本机账号独立管理。",
		priceLabel:       "目标提醒价格（%s）",
		placeholder:      "例如 99 或 19.99",
		inputDetail:      "直接输入 %s 正常金额（正数，最多两位小数）。",
		save:             "保存目标价",
		clear:            "清除目标价",
		confirmClear:     "确认清除这款愿望单游戏的目标价提醒？",
		savedToast:       "已保存目标价（≤ %s）。",
		cleared:          "已清除目标价提醒。",
		invalidPrice:     "请输入有效的正数金额（最多两位小数，例如 99 或 19.99）。",
		accountChanged:   "Steam 账号已切换，请重新打开愿望单详情再修改目标价。",
		currencyChanged:  "商店币种已变更，请重新打开游戏详情，用新币种填写目标价。",
		savedDevice:      "已保存，未监控。目标价仅保存在本机，尚未连接 Steam 账号。",
		savedOnly:        "已保存，未监控。这款游戏不在收件箱检查的愿望单中。",
		unverified:       "已暂停 · 目标价已保存，暂时无法确认愿望单状态。",
		monitoring:       "监控中 · Steam 收件箱更新价格时会检查是否达标。",
		paused:           "已暂停 · 目标价已保存，开启 Steam 收件箱事件后才会监控。",
		rowHint:          "目标价 ≤ %s",
		metBadge:         "已达目标价",
		metBannerTitle:   "已达到目标价",
		metBannerDetail:  "当前 Steam 商店售价已低于或等于你设定的目标价（%s）。",
		editBtn:          "修改目标价",
		setBtn:           "设置目标价",
		reconfirmBtn:     "用 %s 重新确认",
		cancelEdit:       "收起编辑",
		reconfirmBadge:   "需重确认",
		monitoringBadge:  "监控中",
		pausedBadge:      "已暂停",
		savedBadge:       "已保存",
		statusLabel:      "监控状态",
		sideInfoTitle:    "愿望单资料",
		sampleRangeLabel: "记录区间",
	}
}

type wishlistRadarText struct {
	sectionTitle     string
	statTotal        string
	statDiscounted   string
	statTargetMet    string
	statLocalLow     string
	statFree         string
	noDealsHint      string
	localLowBadge    string
	tiedLowBadge     string
	giveawayBadge    string
	filterAll        string
	filterDiscounted string
	filterTargetMet  string
	filterHasTarget  string
	emptyDiscounted  string
	emptyTargetMet   string
	emptyHasTarget   string
}

func englishWishlistRadar() wishlistRadarText {
	return wishlistRadarText{
		sectionTitle:     "Deal Radar spotlight",
		statTotal:        "Wishlist",
		statDiscounted:   "Discounted",
		statTargetMet:    "Target met",
		statLocalLow:     "New recorded lows",
		statFree:         "Free / Giveaway",
		noDealsHint:      "No active wishlist deals right now. Open any game below to set a target price.",
		localLowBadge:    "New recorded low",
		tiedLowBadge:     "Tied recorded low",
		giveawayBadge:    "Free",
		filterAll:        "All",
		filterDiscounted: "Discounted",
		filterTargetMet:  "Target met",
		filterHasTarget:  "Has target",
		emptyDiscounted:  "No wishlist games are currently discounted.",
		emptyTargetMet:   "No wishlist games have reached your target price yet.",
		emptyHasTarget:   "No target prices set yet. Open any wishlist game to set one.",
	}
}

func chineseWishlistRadar() wishlistRadarText {
	return wishlistRadarText{
		sectionTitle:     "促销雷达精选",
		statTotal:        "愿望单总数",
		statDiscounted:   "打折中",
		statTargetMet:    "已达目标价",
		statLocalLow:     "本次新低",
		statFree:         "限时免费 / 免费",
		noDealsHint:      "当前愿望单暂无促销，点击下方任意游戏即可设置目标价持续追踪。",
		localLowBadge:    "本次新低",
		tiedLowBadge:     "持平记录最低价",
		giveawayBadge:    "限时免费",
		filterAll:        "全部",
		filterDiscounted: "打折中",
		filterTargetMet:  "已达目标价",
		filterHasTarget:  "已设目标价",
		emptyDiscounted:  "当前愿望单中没有正在打折的游戏。",
		emptyTargetMet:   "当前愿望单中还没有达到目标价的游戏。",
		emptyHasTarget:   "还没有为愿望单游戏设置目标价，点击任意游戏即可设置。",
	}
}

type wishlistHistoryText struct {
	sectionTitle     string
	scope            string
	lowDetail        string
	observedSeries   string
	targetSeries     string
	chartDetail      string
	collectingTitle  string
	collectingDetail string
	targetPrice      string
	notSet           string
	setTargetHint    string
	targetMetBelow   string
	targetGap        string
	currencyMismatch string
	observations     string
	obsNone          string
	obsSingle        string
	obsRange         string
}

func englishWishlistHistory() wishlistHistoryText {
	return wishlistHistoryText{
		sectionTitle:     "Local price history",
		scope:            "Only prices recorded here for this region and currency are compared. This is not Steam’s full price history.",
		lowDetail:        "First seen %s · Daily snapshots kept: %d",
		observedSeries:   "Observed price",
		targetSeries:     "Target price",
		chartDetail:      "Observed %s to %s (%s)",
		collectingTitle:  "Observing prices locally",
		collectingDetail: "A price trend chart appears after 2 or more daily snapshots in this region.",
		targetPrice:      "Target price",
		notSet:           "Not set",
		setTargetHint:    "Set below to track drops",
		targetMetBelow:   "Target met · %s below",
		targetGap:        "%s above target",
		currencyMismatch: "Paused · Reconfirm your %s target by entering and saving a new amount in %s.",
		observations:     "Snapshots",
		obsNone:          "No snapshots yet",
		obsSingle:        "Observed on %s",
		obsRange:         "%s – %s",
	}
}

func chineseWishlistHistory() wishlistHistoryText {
	return wishlistHistoryText{
		sectionTitle:     "本机价格走势",
		scope:            "仅比较本机在该地区、该币种下记录的报价，不能据此判断 Steam 历史最低价。",
		lowDetail:        "首次出现于 %s · 保留 %d 天样本",
		observedSeries:   "观测价格",
		targetSeries:     "目标价",
		chartDetail:      "观测区间 %s 至 %s（%s）",
		collectingTitle:  "正在本机观测价格",
		collectingDetail: "本机累计记录至少 2 次不同日期的同区报价后，将自动展示价格走势图。",
		targetPrice:      "目标价",
		notSet:           "未设置",
		setTargetHint:    "可在下方设置降价提醒",
		targetMetBelow:   "已达标 · 低于目标 %s",
		targetGap:        "距目标还差 %s",
		currencyMismatch: "已暂停 · 原 %s 目标价需重新确认，请用 %s 重新填写并保存。",
		observations:     "观测样本",
		obsNone:          "暂未记录",
		obsSingle:        "已记录 %s",
		obsRange:         "%s 至 %s",
	}
}

type saleBudgetText struct {
	title, amount, calculate, collapse, changed, invalid, order string
	total, left, saved, excluded, unknown, empty                string
}

func englishSaleBudget() saleBudgetText {
	return saleBudgetText{
		title: "Sale budget", amount: "Budget (%s)", calculate: "Plan purchases", collapse: "Collapse", changed: "Store currency changed. Enter a new budget.", invalid: "Enter a positive budget with up to two decimal places.", order: "Next in list order",
		total: "Total (%d games)", left: "Remaining", saved: "Savings", excluded: "Excluded: %d free · %d unpriced · %d other currencies.", unknown: "%d missing original prices are not counted toward savings.", empty: "No priced games fit this budget.",
	}
}

func chineseSaleBudget() saleBudgetText {
	return saleBudgetText{
		title: "大促预算", amount: "本次预算（%s）", calculate: "计算购买组合", collapse: "收起", changed: "商店币种已变化，请重新输入预算。", invalid: "请输入大于零的预算，最多保留两位小数。", order: "按清单顺序选入",
		total: "合计（%d 款）", left: "剩余预算", saved: "共节省", excluded: "已排除：免费 %d 款 · 无现价 %d 款 · 跨币种 %d 款。", unknown: "另有 %d 款缺少原价，未计入节省额。", empty: "暂无符合预算的在售游戏。",
	}
}
