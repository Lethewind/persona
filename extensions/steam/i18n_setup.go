package main

import "fmt"

type setupGuideText struct {
	// Shared links, badges, and settings path.
	settingsPath string
	openSettings string
	linkProfile  string
	linkAPIKey   string
	linkPrivacy  string
	zeroSession  string
	readOnly     string
	actionNeeded string
	privateBadge string
	keyRejected  string
	invalidID    string
	important    string
	publicBadge  string
	uncheckBadge string

	// Unconfigured onboarding guide (problemSetup).
	introSection      string
	introTitle        string
	introSubtitle     string
	tierNoKeyLabel    string
	tierNoKeyValue    string
	tierWithKeyLabel  string
	tierWithKeyValue  string
	step1Section      string
	step1Title        string
	step1Detail       string
	step2Section      string
	step2PublicBadge  string
	step2PublicTitle  string
	step2PublicDetail string
	step2KeyBadge     string
	step2KeyTitle     string
	step2KeyDetail    string
	step3Section      string
	step3PublicTitle  string
	step3PublicDetail string
	step3PlayTitle    string
	step3PlayDetail   string
	step4Section      string
	step4Title        string
	step4Detail       string

	// Public / zero-API-key mode banner (SteamID64 without steam_api_key).
	publicTitle        string
	publicSubtitle     string
	publicActiveBadge  string
	publicUnlockTitle  string
	publicUnlockDetail string

	// Targeted recovery: problemKeyRequiredForVanity.
	vanityTitle     string
	vanitySubtitle  string
	vanityOptABadge string
	vanityOptATitle string
	vanityOptADesc  string
	vanityOptBBadge string
	vanityOptBTitle string
	vanityOptBDesc  string

	// Targeted recovery: problemPrivate & problemGameDetails.
	privacySectionTitle    string
	privacyProfileTitle    string
	privacyProfileDetail   string
	privacyGamesTitle      string
	privacyGamesDetail     string
	privacyPlaytimeTitle   string
	privacyPlaytimeDetail  string
	gameDetailsCompactHint string

	// Targeted recovery: problemKey.
	keyTitle          string
	keySubtitle       string
	keyCheckTitle     string
	keyCheckDetail    string
	keySettingsTitle  string
	keySettingsDetail string

	// Targeted recovery: problemInvalidID.
	invalidIDTitle          string
	invalidIDSubtitle       string
	invalidIDFormatsTitle   string
	invalidIDFormatsDetail  string
	invalidIDSettingsTitle  string
	invalidIDSettingsDetail string

	// Compact steam-summary overview card states.
	cardSetupTitle      string
	cardSetupDetail     string
	cardSetupBadge      string
	cardPublicFooter    string
	cardPrivateFooter   string
	cardVanityTitle     string
	cardVanityDetail    string
	cardVanityBadge     string
	cardKeyTitle        string
	cardKeyDetail       string
	cardKeyBadge        string
	cardInvalidIDTitle  string
	cardInvalidIDDetail string
	cardInvalidIDBadge  string
	cardCountryTitle    string
	cardCountryDetail   string
	cardCountryBadge    string
}

func englishSetupGuide() setupGuideText {
	return setupGuideText{
		settingsPath: "Settings › Extensions › Steam",
		openSettings: "Open Settings",
		linkProfile:  "Open my Steam profile",
		linkAPIKey:   "Get Steam Web API Key",
		linkPrivacy:  "Open Steam Privacy Settings",
		zeroSession:  "Zero-session",
		readOnly:     "Read-only",
		actionNeeded: "Action needed",
		privateBadge: "Private",
		keyRejected:  "Key rejected",
		invalidID:    "Invalid ID",
		important:    "Important",
		publicBadge:  "Public",
		uncheckBadge: "Uncheck",

		introSection:      "Zero-session setup",
		introTitle:        "Connect your Steam account",
		introSubtitle:     "Persona uses zero-session read-only access — no Steam account login or session token is stored on the server, avoiding remote-login security alerts.",
		tierNoKeyLabel:    "No API key",
		tierNoKeyValue:    "Wishlist, target price alerts & Store discovery",
		tierWithKeyLabel:  "With Web API key",
		tierWithKeyValue:  "Profile, library, playtime, achievements & friends",
		step1Section:      "Step 1 · Get your SteamID",
		step1Title:        "Paste your Steam profile URL or SteamID64",
		step1Detail:       "Paste your full Steam profile URL (for example, https://steamcommunity.com/profiles/7656119.../ or https://steamcommunity.com/id/yourname/), or enter your 17-digit SteamID64 or custom ID directly.",
		step2Section:      "Step 2 · Personal read-only Web API Key (optional)",
		step2PublicBadge:  "Zero API key",
		step2PublicTitle:  "Wishlist & Store research work with zero API key",
		step2PublicDetail: "With only a 17-digit SteamID64 (or /profiles/... URL), Wishlist, Target Price Alerts, and Store Game Discovery work right away.",
		step2KeyBadge:     "Full library",
		step2KeyTitle:     "Unlock library, playtime, achievements & friends",
		step2KeyDetail:    "Register a personal read-only Web API Key at Steam to unlock Profile, Owned Library, Recent Playtime, Playtime Recap, Achievements, and Friends Radar. Any domain label such as localhost works; requires a non-limited Steam account (US$5+ spend). Read-only only — creates no Steam login session.",
		step3Section:      "Step 3 · Set Steam Privacy to Public",
		step3PublicTitle:  "Set My profile and Game details to Public",
		step3PublicDetail: "Steam Web API only reads data visible under your Steam privacy settings. Set Friends List to Public too if you later enable Friends Radar.",
		step3PlayTitle:    "Uncheck \"Always keep my total playtime private\"",
		step3PlayDetail:   "Be sure to uncheck \"Always keep my total playtime private even if users can see my game details\" — otherwise Steam reports 0 or empty playtime.",
		step4Section:      "Step 4 · Save in Settings & Refresh",
		step4Title:        "Open Settings › Extensions › Steam",
		step4Detail:       "Paste your Steam profile URL or SteamID64 (and optional Web API key), save your changes, then return here and tap Refresh.",

		publicTitle:        "Public read-only mode · Wishlist & Store Research active",
		publicSubtitle:     "Zero-session public access is active — Wishlist, target price alerts, and Store discovery work without an API key.",
		publicActiveBadge:  "Wishlist active",
		publicUnlockTitle:  "Unlock full library, playtime & achievements",
		publicUnlockDetail: "Add a personal read-only Web API Key in Settings › Extensions › Steam (any domain label such as localhost works) to unlock Profile, Owned Library, Recent Playtime, Playtime Recap, Achievements, and Friends Radar. Set My profile & Game details to Public and uncheck \"Always keep my total playtime private even if users can see my game details\".",

		vanityTitle:     "Custom profile URL requires a Web API Key",
		vanitySubtitle:  "Steam requires a Web API key to resolve custom /id/ URLs or vanity names. Update Settings › Extensions › Steam using either option below:",
		vanityOptABadge: "Option A · Zero key",
		vanityOptATitle: "Switch to your 17-digit SteamID64 or /profiles/ URL",
		vanityOptADesc:  "Open your Steam profile to copy your 17-digit SteamID64 or /profiles/... URL and use Wishlist & Store Discovery immediately with zero API key.",
		vanityOptBBadge: "Option B · Full library",
		vanityOptBTitle: "Add a personal read-only Web API Key",
		vanityOptBDesc:  "Register a personal Web API key (any domain label like localhost works) to resolve your custom URL and unlock Profile, Library, Playtime, Achievements, and Friends Radar.",

		privacySectionTitle:    "Check Steam privacy settings",
		privacyProfileTitle:    "My profile → Public",
		privacyProfileDetail:   "Required so Persona can read your public Steam profile, status, and wishlist.",
		privacyGamesTitle:      "Game details → Public",
		privacyGamesDetail:     "Required to display your owned library, recent games, wishlist, and achievement progress.",
		privacyPlaytimeTitle:   "Uncheck \"Always keep my total playtime private\"",
		privacyPlaytimeDetail:  "Uncheck \"Always keep my total playtime private even if users can see my game details\" — otherwise playtime reads as 0 or empty.",
		gameDetailsCompactHint: "Set Game details to Public in Steam and uncheck \"Always keep my total playtime private even if users can see my game details\".",

		keyTitle:          "Steam rejected the Web API Key",
		keySubtitle:       "Steam refused the saved Web API key. Re-check or regenerate your personal key, then update it in Settings › Extensions › Steam.",
		keyCheckTitle:     "Verify or regenerate your personal key",
		keyCheckDetail:    "Confirm you copied the complete key without extra spaces and that it has not been revoked on Steam. You can also leave the key blank and use a 17-digit SteamID64 for public Wishlist mode.",
		keySettingsTitle:  "Update in Settings › Extensions › Steam",
		keySettingsDetail: "Save the updated Personal Steam Web API key (optional), then return here and tap Refresh.",

		invalidIDTitle:          "Check your Steam profile URL or SteamID",
		invalidIDSubtitle:       "Persona could not recognize or find that Steam account. Open your Steam profile to copy the exact URL, then update Settings › Extensions › Steam.",
		invalidIDFormatsTitle:   "Accepted formats",
		invalidIDFormatsDetail:  "https://steamcommunity.com/profiles/7656119.../ · https://steamcommunity.com/id/yourname/ · 17-digit SteamID64 · custom vanity name (with Web API key).",
		invalidIDSettingsTitle:  "Update in Settings › Extensions › Steam",
		invalidIDSettingsDetail: "Paste a valid Steam profile URL or 17-digit SteamID64, save, then return here and tap Refresh.",

		cardSetupTitle:      "Connect Steam",
		cardSetupDetail:     "Zero-session read-only setup · Tap to view guide",
		cardSetupBadge:      "Setup",
		cardPublicFooter:    "Public read-only mode · Wishlist active. Add a Web API key in Settings › Extensions › Steam for full library.",
		cardPrivateFooter:   "Profile is private · Set My profile & Game details to Public and uncheck hide total playtime.",
		cardVanityTitle:     "Custom URL needs API key",
		cardVanityDetail:    "Switch to a 17-digit SteamID64 or add a Web API key in Settings.",
		cardVanityBadge:     "Setup",
		cardKeyTitle:        "Web API key rejected",
		cardKeyDetail:       "Re-check or regenerate your key in Settings › Extensions › Steam.",
		cardKeyBadge:        "Key error",
		cardInvalidIDTitle:  "Invalid SteamID or URL",
		cardInvalidIDDetail: "Check your Steam profile URL or SteamID64 in Settings.",
		cardInvalidIDBadge:  "Check ID",
		cardCountryTitle:    "Invalid Store region",
		cardCountryDetail:   "Choose Automatic or a valid ISO country code in Settings.",
		cardCountryBadge:    "Settings",
	}
}

func chineseSetupGuide() setupGuideText {
	return setupGuideText{
		settingsPath: "设置 › 扩展 › Steam",
		openSettings: "前往设置",
		linkProfile:  "打开我的 Steam 个人主页",
		linkAPIKey:   "前往申请 Steam Web API 密钥",
		linkPrivacy:  "打开 Steam 隐私设置",
		zeroSession:  "零会话安全",
		readOnly:     "仅只读",
		actionNeeded: "需要调整",
		privateBadge: "私密",
		keyRejected:  "密钥无效",
		invalidID:    "格式有误",
		important:    "重要提醒",
		publicBadge:  "设为公开",
		uncheckBadge: "取消勾选",

		introSection:      "零会话接入指引",
		introTitle:        "连接你的 Steam 账号",
		introSubtitle:     "Persona 采用零会话只读访问 —— 服务端不登录 Steam 账号、不保存登录令牌，彻底避免异地登录触发安全告警（红信）。",
		tierNoKeyLabel:    "免密钥可用",
		tierNoKeyValue:    "愿望单、目标价提醒与商店游戏调研",
		tierWithKeyLabel:  "补充 API 密钥",
		tierWithKeyValue:  "个人资料、游戏库、游玩时长、成就与好友雷达",
		step1Section:      "第 1 步 · 获取你的 SteamID",
		step1Title:        "粘贴 Steam 个人主页链接或填写 SteamID64",
		step1Detail:       "支持直接粘贴完整 Steam 主页链接（例如 https://steamcommunity.com/profiles/7656119.../ 或 https://steamcommunity.com/id/yourname/），也可直接填写 17 位 SteamID64 或自定义 ID。",
		step2Section:      "第 2 步 · 申请个人只读 Web API 密钥（可选）",
		step2PublicBadge:  "免密钥",
		step2PublicTitle:  "仅填 SteamID64 即可立即可用愿望单与商店调研",
		step2PublicDetail: "仅填写 17 位 SteamID64（或 /profiles/... 链接），无需 API 密钥即可立即使用愿望单、目标价提醒与商店游戏调研。",
		step2KeyBadge:     "解锁全功能",
		step2KeyTitle:     "解锁游戏库、游玩时长、成就与好友雷达",
		step2KeyDetail:    "在 Steam 申请个人只读 Web API 密钥可解锁个人资料、拥有游戏库、近期游玩、游玩复盘、成就与好友开黑雷达。域名栏填 localhost 等任意标识即可；需非受限 Steam 账号（累计消费满 5 美元）；仅用于只读查询，不会产生 Steam 登录会话。",
		step3Section:      "第 3 步 · 将 Steam 隐私设为公开",
		step3PublicTitle:  "将「我的个人资料」与「游戏详情」设为公开",
		step3PublicDetail: "Steam Web API 仅读取你公开的数据；若后续开启「好友开黑雷达」，也请将「好友列表」设为公开。",
		step3PlayTitle:    "务必取消勾选隐藏总游玩时间",
		step3PlayDetail:   "请务必取消勾选「即使在我公开游戏详情时，仍将我的总游戏时间设为私密」，否则 Steam 返回的游玩时长将为空或 0。",
		step4Section:      "第 4 步 · 在设置中保存并刷新",
		step4Title:        "前往「设置 › 扩展 › Steam」填写并保存",
		step4Detail:       "打开「设置 › 扩展 › Steam」，粘贴 Steam 个人主页链接或 SteamID64（以及可选的 Web API 密钥）并保存，然后回到本页点击「刷新」。",

		publicTitle:        "公开只读模式 · 愿望单与商店调研已就绪",
		publicSubtitle:     "当前使用零会话公开只读访问 —— 愿望单、目标价提醒与商店调研无需 API 密钥即可使用。",
		publicActiveBadge:  "愿望单已就绪",
		publicUnlockTitle:  "补充个人只读密钥，解锁完整游戏库与时长",
		publicUnlockDetail: "在「设置 › 扩展 › Steam」补充个人只读 Web API 密钥（申请时域名填 localhost 即可），即可解锁个人资料、拥有游戏库、近期游玩、游玩复盘、成就与好友雷达。同时请在 Steam 公开「我的个人资料」与「游戏详情」，并取消勾选「即使在我公开游戏详情时，仍将我的总游戏时间设为私密」。",

		vanityTitle:     "自定义主页链接需要 Web API 密钥",
		vanitySubtitle:  "Steam 需要 Web API 密钥才能解析自定义 /id/ 链接或自定义名称。请在「设置 › 扩展 › Steam」任选以下一种方式：",
		vanityOptABadge: "方案 A · 免密钥",
		vanityOptATitle: "改用 17 位 SteamID64 或 /profiles/ 链接",
		vanityOptADesc:  "打开你的 Steam 主页复制 17 位 SteamID64 或 /profiles/... 链接，无需 API 密钥即可立即使用愿望单与商店调研。",
		vanityOptBBadge: "方案 B · 全功能",
		vanityOptBTitle: "补充个人只读 Web API 密钥",
		vanityOptBDesc:  "申请个人只读 Web API 密钥（域名填 localhost 即可），自动解析自定义主页链接并解锁个人资料、游戏库、游玩时长、成就与好友雷达。",

		privacySectionTitle:    "检查 Steam 隐私设置",
		privacyProfileTitle:    "我的个人资料 → 公开",
		privacyProfileDetail:   "公开后 Persona 才能读取你的 Steam 资料、在线状态与愿望单。",
		privacyGamesTitle:      "游戏详情 → 公开",
		privacyGamesDetail:     "公开后才可读取拥有游戏库、近期游玩、愿望单与成就进度。",
		privacyPlaytimeTitle:   "务必取消勾选隐藏总游玩时间",
		privacyPlaytimeDetail:  "请务必取消勾选「即使在我公开游戏详情时，仍将我的总游戏时间设为私密」，否则游玩时长将显示为空或 0。",
		gameDetailsCompactHint: "请在 Steam 将「游戏详情」设为公开，并务必取消勾选「即使在我公开游戏详情时，仍将我的总游戏时间设为私密」。",

		keyTitle:          "Steam 拒绝了当前 Web API 密钥",
		keySubtitle:       "Steam 未接受已保存的 Web API 密钥。请核对或重新生成个人密钥，并在「设置 › 扩展 › Steam」更新保存。",
		keyCheckTitle:     "核对或重新生成个人密钥",
		keyCheckDetail:    "请确认完整复制了密钥、无多余空格，且未在 Steam 后台吊销。若只需公开愿望单与商店调研，也可清空密钥并填写 17 位 SteamID64。",
		keySettingsTitle:  "前往「设置 › 扩展 › Steam」更新",
		keySettingsDetail: "更新并保存「个人 Steam Web API 密钥（可选）」，然后回到本页点击「刷新」。",

		invalidIDTitle:          "请检查 Steam 主页链接或 SteamID",
		invalidIDSubtitle:       "Persona 无法识别或找到该 Steam 账号。请打开你的 Steam 个人主页复制完整链接，然后在「设置 › 扩展 › Steam」更新保存。",
		invalidIDFormatsTitle:   "支持的格式",
		invalidIDFormatsDetail:  "https://steamcommunity.com/profiles/7656119.../ · https://steamcommunity.com/id/yourname/ · 17 位 SteamID64 · 自定义名称（需配合 Web API 密钥）。",
		invalidIDSettingsTitle:  "前往「设置 › 扩展 › Steam」修改",
		invalidIDSettingsDetail: "重新粘贴有效的 Steam 主页链接或 17 位 SteamID64 并保存，然后回到本页点击「刷新」。",

		cardSetupTitle:      "连接 Steam",
		cardSetupDetail:     "零会话只读配置 · 点击查看接入引导",
		cardSetupBadge:      "待配置",
		cardPublicFooter:    "公开只读模式 · 愿望单已就绪；在「设置 › 扩展 › Steam」补充 Web API 密钥可解锁完整游戏库。",
		cardPrivateFooter:   "资料为私密 · 请在 Steam 公开个人资料与游戏详情，并取消勾选隐藏总游玩时间。",
		cardVanityTitle:     "自定义链接需 API 密钥",
		cardVanityDetail:    "改填 17 位 SteamID64 或在设置中补充 Web API 密钥。",
		cardVanityBadge:     "需调整",
		cardKeyTitle:        "Web API 密钥无效",
		cardKeyDetail:       "请在「设置 › 扩展 › Steam」核对或重新生成密钥。",
		cardKeyBadge:        "密钥异常",
		cardInvalidIDTitle:  "SteamID 或链接无效",
		cardInvalidIDDetail: "请在设置中核对 Steam 主页链接或 17 位 SteamID64。",
		cardInvalidIDBadge:  "需核对",
		cardCountryTitle:    "商店区域设置无效",
		cardCountryDetail:   "请在设置中选择自动识别或有效的两位国家代码。",
		cardCountryBadge:    "需核对",
	}
}

type storageGroupText struct {
	title    string
	subtitle string
}

type storageText struct {
	title            string
	subtitle         string
	totalLocal       string
	essentialData    string
	protectedDetail  string
	cacheUsed        string
	cacheUsageLabel  string
	ofLimitFmt       string
	clearCache       string
	confirmClear     string
	clearedNotice    string
	clearFailed      string
	adjustLimit      string
	essentialSection string
	essentialFooter  string
	cacheSection     string
	cacheFooter      string
	entryOne         string
	entryMany        string
	fileOne          string
	fileMany         string
	essentialGroups  map[string]storageGroupText
	cacheGroups      map[string]storageGroupText
}

func (s *storageText) entryCount(n int) string {
	if n == 1 && s.entryOne != "" {
		return fmt.Sprintf(s.entryOne, n)
	}
	return fmt.Sprintf(s.entryMany, n)
}

func (s *storageText) fileCount(n int) string {
	if n == 1 && s.fileOne != "" {
		return fmt.Sprintf(s.fileOne, n)
	}
	return fmt.Sprintf(s.fileMany, n)
}

func englishStorage() storageText {
	return storageText{
		title:            "Storage & cache",
		subtitle:         "Essential local data is protected. Rebuildable snapshots and cover images stay within your disk cache limit.",
		totalLocal:       "Total local data",
		essentialData:    "Essential data",
		protectedDetail:  "Protected",
		cacheUsed:        "Cache used",
		cacheUsageLabel:  "Cache limit",
		ofLimitFmt:       "of %s (%s)",
		clearCache:       "Clear cache",
		confirmClear:     "Clear rebuildable Steam snapshots and cached images? Your ratings, notes, price targets, and history will be kept.",
		clearedNotice:    "Rebuildable cache cleared. Essential data was kept.",
		clearFailed:      "Could not clear the Steam cache.",
		adjustLimit:      "Adjust cache limit",
		essentialSection: "Essential data",
		essentialFooter:  "These protected local files store your personal ratings, notes, price targets, and history. They are never removed when clearing cache or reaching the cache limit.",
		cacheSection:     "Rebuildable cache",
		cacheFooter:      "Steam serves cached snapshots first and refreshes in the background, automatically evicting the least recently used files when usage exceeds the configured limit.",
		entryOne:         "%d entry",
		entryMany:        "%d entries",
		fileOne:          "%d file",
		fileMany:         "%d files",
		essentialGroups: map[string]storageGroupText{
			"backlog":          {title: "Game statuses, ratings & notes", subtitle: "Personal backlog progress and annotations"},
			"wishlist_targets": {title: "Wishlist price targets", subtitle: "Per-game local price alert thresholds"},
			"inbox":            {title: "Inbox alert state", subtitle: "Deduplication cursors and daily alert caps"},
			"history":          {title: "Price & playtime history", subtitle: "Observed local lows and playtime recap baselines"},
			"topics":           {title: "Saved game topics", subtitle: "Local game guides, searchable Wiki tables, and drill progress"},
			"collections":      {title: "Game collections", subtitle: "Candidates, scene rules and private notes"},
			"preferences":      {title: "Player preferences", subtitle: "Likes, dislikes and hard exclusions"},
			"guides":           {title: "Living guides & Wiki", subtitle: "Chapters, entries, personal notes and reading progress"},
			"workspace":        {title: "Collaboration references", subtitle: "Object bindings and temporary focus references"},
		},
		cacheGroups: map[string]storageGroupText{
			imageCacheDir:      {title: "Covers & avatars", subtitle: "Cached game artwork and player avatars"},
			artworkCacheGroup:  {title: "Official cover path index", subtitle: "Official game cover image index"},
			accountCacheGroup:  {title: "Account, library & recent games", subtitle: "Profile, owned library, and recent playtime snapshots"},
			wishlistCacheGroup: {title: "Wishlist & prices", subtitle: "Wishlist items and regional Store price quotes"},
			gameCacheGroup:     {title: "Achievements & official updates", subtitle: "Achievement schemas, unlock rates, and game news"},
			publicCacheGroup:   {title: "Public Store browse & search", subtitle: "Featured highlights, search results, and Store metadata"},
			friendsCacheGroup:  {title: "Friends Radar", subtitle: "Opt-in friend roster and presence snapshots"},
		},
	}
}

func chineseStorage() storageText {
	return storageText{
		title:            "存储与缓存",
		subtitle:         "必要数据受保护，清理缓存不会删除；可重建快照与封面图片会自动控制在缓存上限内。",
		totalLocal:       "总本地占用",
		essentialData:    "必要数据",
		protectedDetail:  "受保护",
		cacheUsed:        "缓存已用",
		cacheUsageLabel:  "缓存上限",
		ofLimitFmt:       "上限 %s（%s）",
		clearCache:       "清理缓存",
		confirmClear:     "清理可重建的 Steam 快照与图片缓存？你的评分、备注、目标价与历史记录都会完整保留。",
		clearedNotice:    "已清理可重建缓存，必要数据已完整保留。",
		clearFailed:      "暂时无法清理 Steam 缓存。",
		adjustLimit:      "调整缓存上限",
		essentialSection: "必要数据",
		essentialFooter:  "这些受保护的本机文件保存你的个人评分、备注、愿望单目标价与历史记录，清理缓存或达到缓存上限时绝不会被删除。",
		cacheSection:     "缓存数据",
		cacheFooter:      "Steam 会优先展示已缓存的快照并在后台自动刷新；当缓存超出配置的上限时，会自动淘汰最久未使用的文件。",
		entryOne:         "%d 条",
		entryMany:        "%d 条",
		fileOne:          "%d 个文件",
		fileMany:         "%d 个文件",
		essentialGroups: map[string]storageGroupText{
			"backlog":          {title: "游戏状态、评分与备注", subtitle: "本机游玩进度、个人评分、备注与标签"},
			"wishlist_targets": {title: "愿望单目标价", subtitle: "每款游戏的本机降价目标提醒"},
			"inbox":            {title: "收件箱提醒状态", subtitle: "已提醒记录与每日提醒上限"},
			"history":          {title: "价格与游玩历史", subtitle: "本机观测最低价与游玩复盘基线"},
			"topics":           {title: "游戏专题", subtitle: "本机攻略、速查 Wiki 与练习题进度"},
			"collections":      {title: "游戏清单", subtitle: "候选、场景规则和私人备注"},
			"preferences":      {title: "玩家偏好", subtitle: "喜好、避开项与硬排除规则"},
			"guides":           {title: "活攻略与 Wiki", subtitle: "章节、词条、私人笔记和阅读进度"},
			"workspace":        {title: "协作引用", subtitle: "工作对象绑定与临时焦点引用"},
		},
		cacheGroups: map[string]storageGroupText{
			imageCacheDir:      {title: "封面与头像图片", subtitle: "本地缓存的游戏封面与玩家头像"},
			artworkCacheGroup:  {title: "官方封面路径索引", subtitle: "官方游戏封面图片索引"},
			accountCacheGroup:  {title: "账号、游戏库与最近游玩", subtitle: "个人资料、拥有游戏库与近期游玩快照"},
			wishlistCacheGroup: {title: "愿望单与价格快照", subtitle: "愿望单条目与区域商店报价快照"},
			gameCacheGroup:     {title: "成就与官方更新", subtitle: "成就架构、达成率与官方更新公告"},
			publicCacheGroup:   {title: "公开商店浏览与搜索", subtitle: "精选特惠、热销榜单、搜索与商店详情"},
			friendsCacheGroup:  {title: "好友开黑雷达", subtitle: "可选开启的好友名单与在线状态快照"},
		},
	}
}
