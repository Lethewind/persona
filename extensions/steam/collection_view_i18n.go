package main

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
)

type collectionPresetSpec struct {
	ID           string
	Scenario     collection.Scenario
	Players      int
	Title        string
	Subtitle     string
	DefaultName  string
	DefaultLikes string
	DefaultAvoid string
	Badge        string
	Icon         string
	Color        string
}

type collectionText struct {
	myCollections       string
	prefProfile         string
	librarySectionTitle string
	libraryOpenAll      string
	libraryCollections  string
	libraryPrefsSub     string
	libraryEmptySub     string
	libraryActiveFmt    string
	libraryHardExclFmt  string
	todayShortcut       string

	listTitle            string
	listSubtitle         string
	scopeAccountBadge    string
	scopePublicBadge     string
	activeCountFmt       string
	factActiveLists      string
	factShortlisted      string
	factHardExcludes     string
	newCollectionBtn     string
	emptyTitle           string
	emptyDetail          string
	presetsSectionTitle  string
	quickPresetsTitle    string
	activeSectionTitle   string
	archivedSectionTitle string
	showArchivedFmt      string
	hideArchivedBtn      string
	archivedBadge        string
	archivedNotice       string
	archiveBtn           string
	archiveConfirm       string
	unarchiveBtn         string
	editRulesAction      string
	updatedOnFmt         string
	updatedLabel         string
	playersCountFmt      string
	playersWithPeersFmt  string
	soloLabel            string
	countsCompactFmt     string
	countsFullFmt        string
	shortlistCountFmt    string

	createTitle           string
	createSubtitle        string
	createNameLabel       string
	createNamePlaceholder string
	createScenarioLabel   string
	createPlayersLabel    string
	createLikesLabel      string
	createLikesHint       string
	createAvoidLabel      string
	createAvoidHint       string
	createFriendsTitle    string
	createFriendsHint     string
	createFriendsCountFmt string
	createInheritedFmt    string
	createNoInherited     string
	createSubmitBtn       string
	createNameRequired    string
	createTeamTooBig      string
	createdToast          string

	stateAll         string
	stateCandidate   string
	stateShortlisted string
	statePlayed      string
	stateRejected    string
	stateFilterLabel string
	stateEmptyAll    string
	stateEmptyGroup  string

	detailOverviewTitle   string
	detailActionsTitle    string
	detailInheritedTitle  string
	detailInheritedBadge  string
	detailInheritedSubFmt string
	detailAddGameBtn      string
	detailEditPrefsBtn    string
	detailEditTeamBtn     string
	detailManageBtn       string
	detailLockedBadge     string
	detailRuleExcluded    string
	detailCoopReady       string
	detailReasonPrefix    string
	detailRejectPrefix    string
	detailNotePrefix      string
	detailMatchPrefix     string
	detailWarnGenre       string
	sourcePlayerConfirmed string
	sourceAISuggestion    string
	sourceRuleMatch       string
	sourceListRecord      string

	actionShortlist      string
	actionPlayed         string
	actionBackCandidate  string
	actionReject         string
	actionRestore        string
	actionRestoreConfirm string
	actionInspect        string
	actionLock           string
	actionUnlock         string
	actionOpenStore      string
	actionOpenLibrary    string
	actionWatchAdd       string
	actionWatchRemove    string
	actionEditTarget     string
	toastShortlisted     string
	toastPlayed          string
	toastCandidate       string
	toastRejected        string
	toastRestored        string
	toastNoteSaved       string
	toastLocked          string
	toastUnlocked        string
	toastArchived        string
	toastUnarchived      string
	toastAddedGame       string
	toastWatchAdded      string
	toastWatchRemoved    string
	toastTeamUpdated     string
	toastRuleUpdated     string
	toastConflict        string
	toastUnavailable     string

	addGameTitle         string
	addGameSubtitle      string
	addGameAppIDLabel    string
	addGameReasonLabel   string
	addGameReasonHint    string
	addGameSubmitBtn     string
	addGameFromLibTitle  string
	addGameFromWishTitle string
	addGameAlreadyIn     string
	addGameInvalidAppID  string
	addGameDuplicate     string

	itemDetailTitle  string
	itemStateSection string
	itemNoteSection  string
	itemNoteLabel    string
	itemNoteHint     string
	itemSaveNoteBtn  string
	itemPriceSection string
	itemLinksSection string

	rejectTitle        string
	rejectSubtitle     string
	rejectQuickTitle   string
	rejectReasonLabel  string
	rejectReasonHint   string
	rejectSubmitBtn    string
	rejectRequired     string
	rejectQuickReasons []string

	teamTitle        string
	teamSubtitle     string
	teamPlayersLabel string
	teamSaveBtn      string
	teamRadarOff     string
	teamNoFriends    string
	teamSelectedFmt  string

	coopSectionTitle      string
	coopLinkFriendsBtn    string
	coopNoMembersHint     string
	coopRadarOffHint      string
	coopRosterUnavailable string
	coopScopeFullFmt      string
	coopScopePartialFmt   string
	coopScopePrivateFmt   string
	coopScopeTruncatedFmt string
	coopScopeUnlinkedFmt  string
	coopStatChecked       string
	coopStatMatched       string
	coopStatPending       string
	coopStatRejected      string
	coopOwnConfirmedFmt   string
	coopOwnUnknownFmt     string
	coopOwnPrivateSuffix  string
	coopOwnRejectedFmt    string
	coopOnlineConfirmed   string
	coopOnlineRejected    string
	coopOnlineUnknown     string
	coopCapConfirmedFmt   string
	coopCapRejectedFmt    string
	coopCapUnknown        string

	priceSectionTitle     string
	priceWatchedCountFmt  string
	priceTargetMetFmt     string
	priceMismatchNote     string
	priceOpenWishlistBtn  string
	priceChangedBadge     string
	priceChangedFmt       string
	priceChangedFromFmt   string
	priceCurrentFmt       string
	priceTargetLabelFmt   string
	priceTargetMetLabel   string
	priceWatchedLabel     string
	priceUnwatchedLabel   string
	priceNewLowLabel      string
	priceTiedLowLabel     string
	priceCurrencyMismatch string
	priceUnavailable      string

	prefsPageTitle         string
	prefsPageSubtitle      string
	prefsGlobalTitle       string
	prefsGlobalBadge       string
	prefsGlobalSub         string
	prefsHardGuardTitle    string
	prefsHardGuardDetail   string
	prefsHardGuardBadge    string
	prefsDevicesTitle      string
	prefsLanguageTitle     string
	prefsHardExcludesTitle string
	prefsGlobalLikesTitle  string
	prefsGlobalAvoidTitle  string
	prefsAddGlobalTitle    string
	prefsRuleKindLabel     string
	prefsRuleTagLabel      string
	prefsRuleTagHint       string
	prefsRuleLike          string
	prefsRuleAvoid         string
	prefsRuleHardExclude   string
	prefsAddRuleBtn        string
	prefsRemoveBtn         string
	prefsRemoveHardConfirm string
	prefsEnabledBadge      string
	prefsTapToEnable       string
	prefsEmptyRules        string

	prefsSceneBannerTitle string
	prefsSceneTitleFmt    string
	prefsSceneBadge       string
	prefsSceneSub         string
	prefsSceneCollections string
	prefsSceneNoLists     string
	prefsSceneAddTitle    string
	prefsSceneQuickTitle  string
	prefsEffectiveTitle   string
	prefsEffectiveSub     string
	prefsEffectiveGlobal  string
	prefsEffectiveScene   string
	prefsSessionTitle     string
	prefsSessionDetail    string
	prefsTagRequired      string

	wishlistSaleRowTitle    string
	wishlistSaleCreateSub   string
	wishlistSaleActiveFmt   string
	wishlistSaleNoBudgetFmt string
	wishlistSaleBadge       string
	wishlistSaleStartBadge  string

	backlogSectionTitle   string
	backlogTonightHeading string
	backlogRecapHeading   string
	backlogRecapDeltaFmt  string
	backlogOpenTonightBtn string
	backlogOpenRecapBtn   string
	backlogEntryTitle     string
	backlogEntryCreateSub string
	backlogEntryActiveFmt string
	backlogEntryBadge     string
	backlogNoSteamHint    string

	achRouteEntryTitle string
	achRouteActiveFmt  string
	achRouteEmptySub   string
	achRouteBadgeFmt   string

	workspaceSectionTitle  string
	discoverCollectionsSub string
	discoverGuidesSub      string

	scenarios map[collection.Scenario]string
	tagLabels map[string]string
	presets   []collectionPresetSpec
}

func collectionTextFor(t *text) collectionText {
	if t != nil && t.storeLanguage == "english" {
		return englishCollectionText
	}
	return chineseCollectionText
}

func (ct collectionText) scenarioLabel(sc collection.Scenario) string {
	if label := ct.scenarios[sc]; label != "" {
		return label
	}
	return ct.scenarios[collection.Custom]
}

func (ct collectionText) tagLabel(tag string) string {
	norm := strings.ToLower(strings.TrimSpace(tag))
	if label := ct.tagLabels[norm]; label != "" {
		return label
	}
	return tag
}

func (ct collectionText) formatTags(tags []string, limit int) string {
	if len(tags) == 0 {
		return ""
	}
	shown := tags
	extra := 0
	if limit > 0 && len(tags) > limit {
		shown = tags[:limit]
		extra = len(tags) - limit
	}
	labels := make([]string, 0, len(shown))
	for _, tag := range shown {
		labels = append(labels, ct.tagLabel(tag))
	}
	out := strings.Join(labels, " · ")
	if extra > 0 {
		out += fmt.Sprintf(" +%d", extra)
	}
	return out
}

var chineseCollectionText = collectionText{
	myCollections:       "我的清单",
	prefProfile:         "偏好档案",
	librarySectionTitle: "清单与偏好",
	libraryOpenAll:      "管理全部",
	libraryCollections:  "按联机、单人、通勤或购买场景整理游戏，长期保留你的筛选决策",
	libraryPrefsSub:     "管理全局喜欢/避开标签、设备、语言与不可静默放宽的全局硬排除",
	libraryEmptySub:     "10 秒按场景建好第一份清单，无需依赖 AI",
	libraryActiveFmt:    "%d 份活跃清单 · %d 款重点备选",
	libraryHardExclFmt:  "%d 条硬排除",
	todayShortcut:       "我的清单",

	listTitle:            "我的清单",
	listSubtitle:         "围绕真实游玩场景长期维护候选、重点备选与排除记录，脱离 AI 也能随时管理",
	scopeAccountBadge:    "账号独立保存",
	scopePublicBadge:     "本机公共清单",
	activeCountFmt:       "%d 份活跃",
	factActiveLists:      "活跃清单",
	factShortlisted:      "重点备选",
	factHardExcludes:     "全局硬排除",
	newCollectionBtn:     "新建清单",
	emptyTitle:           "还没有场景游戏清单",
	emptyDetail:          "挑一个常见场景 10 秒建好第一份清单，记录想玩、重点备选与明确不想玩的理由。",
	presetsSectionTitle:  "一键按场景新建",
	quickPresetsTitle:    "快捷新建场景清单",
	activeSectionTitle:   "活跃清单",
	archivedSectionTitle: "已归档清单",
	showArchivedFmt:      "展开已归档清单（%d）",
	hideArchivedBtn:      "收起已归档清单",
	archivedBadge:        "已归档",
	archivedNotice:       "此清单已归档，当前仅可浏览；恢复后可继续添加游戏与调整状态。",
	archiveBtn:           "归档清单",
	archiveConfirm:       "确认归档这份清单？归档后仍可随时展开并恢复。",
	unarchiveBtn:         "恢复清单",
	editRulesAction:      "偏好与规则",
	updatedOnFmt:         "更新于 %s",
	updatedLabel:         "更新",
	playersCountFmt:      "%d 人联机",
	playersWithPeersFmt:  "%d 人联机 · 已关联 %d 位好友",
	soloLabel:            "单人",
	countsCompactFmt:     "重点 %d · 候选 %d",
	countsFullFmt:        "候选 %d · 重点 %d · 已玩 %d · 排除 %d",
	shortlistCountFmt:    "%d 款",

	createTitle:           "新建场景清单",
	createSubtitle:        "选好场景、人数和几个核心偏好即可创建；后续可随时补充游戏与细化规则",
	createNameLabel:       "清单名称",
	createNamePlaceholder: "例如：三人周五联机",
	createScenarioLabel:   "游玩场景",
	createPlayersLabel:    "游玩人数",
	createLikesLabel:      "当前清单软偏好（逗号分隔，可选）",
	createLikesHint:       "例如：在线合作, 轻松, 60-120分钟",
	createAvoidLabel:      "当前清单尽量避开（逗号分隔，可选）",
	createAvoidHint:       "例如：高强度刷取, 长剧情",
	createFriendsTitle:    "关联联机好友（可选，最多 4 位）",
	createFriendsHint:     "不选好友也可以先按人数创建；选择后会在清单内核对共有游戏库",
	createFriendsCountFmt: "已选 %d 位好友",
	createInheritedFmt:    "将自动继承全局硬排除：%s（AI 不可静默放宽）",
	createNoInherited:     "当前尚未设置全局硬排除，可随时在「偏好档案」中添加。",
	createSubmitBtn:       "创建清单",
	createNameRequired:    "请填写清单名称。",
	createTeamTooBig:      "所选好友人数必须少于总游玩人数（算上你自己）。",
	createdToast:          "清单已创建",

	stateAll:         "全部",
	stateCandidate:   "候选",
	stateShortlisted: "重点备选",
	statePlayed:      "已玩过",
	stateRejected:    "已排除",
	stateFilterLabel: "按状态筛选",
	stateEmptyAll:    "清单里还没有游戏，点击「添加游戏」从游戏库、愿望单或 AppID 加入。",
	stateEmptyGroup:  "这个状态下暂时没有游戏。",

	detailOverviewTitle:   "清单工作台",
	detailActionsTitle:    "清单操作",
	detailInheritedTitle:  "已继承全局硬排除",
	detailInheritedBadge:  "全局规则",
	detailInheritedSubFmt: "%s · 默认对本清单生效，AI 不可静默放宽或删除",
	detailAddGameBtn:      "添加游戏",
	detailEditPrefsBtn:    "偏好与场景规则",
	detailEditTeamBtn:     "调整联机队友",
	detailManageBtn:       "管理偏好档案",
	detailLockedBadge:     "玩家确认",
	detailRuleExcluded:    "命中排除规则",
	detailCoopReady:       "联机就绪",
	detailReasonPrefix:    "理由",
	detailRejectPrefix:    "排除理由",
	detailNotePrefix:      "备注",
	detailMatchPrefix:     "匹配",
	detailWarnGenre:       "缺少类型信息，请人工核对排除项",
	sourcePlayerConfirmed: "玩家确认",
	sourceAISuggestion:    "AI 建议",
	sourceRuleMatch:       "规则匹配",
	sourceListRecord:      "清单记录",

	actionShortlist:      "标为重点备选",
	actionPlayed:         "标为已玩过",
	actionBackCandidate:  "移回候选",
	actionReject:         "排除并填理由",
	actionRestore:        "恢复为候选",
	actionRestoreConfirm: "确认将这款游戏从已排除恢复为候选？",
	actionInspect:        "备注与状态详情",
	actionLock:           "标记为玩家确认（锁定）",
	actionUnlock:         "取消玩家锁定",
	actionOpenStore:      "查看商店页与目标价",
	actionOpenLibrary:    "查看库内详情",
	actionWatchAdd:       "本地关注价格",
	actionWatchRemove:    "取消本地关注",
	actionEditTarget:     "设置目标价",
	toastShortlisted:     "已标为重点备选",
	toastPlayed:          "已标为已玩过",
	toastCandidate:       "已移回候选",
	toastRejected:        "已移入已排除",
	toastRestored:        "已恢复为候选",
	toastNoteSaved:       "私人备注已保存",
	toastLocked:          "已标记为玩家确认",
	toastUnlocked:        "已取消锁定",
	toastArchived:        "清单已归档",
	toastUnarchived:      "清单已恢复",
	toastAddedGame:       "已加入清单候选",
	toastWatchAdded:      "已加入本地价格关注",
	toastWatchRemoved:    "已取消本地价格关注（保留已存目标价）",
	toastTeamUpdated:     "联机队伍已更新",
	toastRuleUpdated:     "偏好规则已更新",
	toastConflict:        "清单刚刚有其他更新，已为你刷新最新内容，请重试。",
	toastUnavailable:     "暂时无法读取或保存清单数据。",

	addGameTitle:         "添加游戏到清单",
	addGameSubtitle:      "可直接从你的游戏库或愿望单点选加入，也可以手动输入 Steam AppID",
	addGameAppIDLabel:    "Steam AppID",
	addGameReasonLabel:   "加入理由（可选）",
	addGameReasonHint:    "例如：支持三人在线合作、每局 40 分钟",
	addGameSubmitBtn:     "加入候选",
	addGameFromLibTitle:  "从游戏库快速加入",
	addGameFromWishTitle: "从愿望单快速加入",
	addGameAlreadyIn:     "已在清单中",
	addGameInvalidAppID:  "请输入有效的正整数 Steam AppID。",
	addGameDuplicate:     "这款游戏已经在当前清单中。",

	itemDetailTitle:  "条目详情与备注",
	itemStateSection: "状态流转",
	itemNoteSection:  "我的私人备注",
	itemNoteLabel:    "私人备注（仅你可见，AI 不可覆盖）",
	itemNoteHint:     "写下联机体验、卡关点或等折扣的想法…",
	itemSaveNoteBtn:  "保存备注",
	itemPriceSection: "本地价格与关注联动",
	itemLinksSection: "相关页面",

	rejectTitle:       "排除这款游戏",
	rejectSubtitle:    "记录明确理由，避免后续重复推荐；随时可手动恢复",
	rejectQuickTitle:  "一键选用常见理由",
	rejectReasonLabel: "排除理由（必填）",
	rejectReasonHint:  "例如：重复刷取太多、有恐怖元素、不适合 3 人",
	rejectSubmitBtn:   "确认排除",
	rejectRequired:    "请先选择或填写排除理由。",
	rejectQuickReasons: []string{
		"重复刷取过多，太肝",
		"包含恐怖或惊悚元素",
		"人数或联机方式不合适",
		"单局节奏过长，不够轻松",
		"当前价格偏高，暂不考虑",
	},

	teamTitle:        "调整联机队友与人数",
	teamSubtitle:     "好友游戏库仅在本地核对交集，页面不展示好友 SteamID",
	teamPlayersLabel: "总游玩人数（含自己）",
	teamSaveBtn:      "保存队伍设置",
	teamRadarOff:     "好友开黑雷达已关闭，请在 Steam 扩展设置中开启后再选择好友；你仍可按总人数保存。",
	teamNoFriends:    "暂未读取到可见好友列表，你仍可先设置总游玩人数。",
	teamSelectedFmt:  "已选 %d 位好友",

	coopSectionTitle:      "多人联机覆盖",
	coopLinkFriendsBtn:    "关联好友核对共有库",
	coopNoMembersHint:     "当前仅按 %d 人条件整理，未关联具体好友。关联好友后可诚实核对共有拥有状态与在线合作支持。",
	coopRadarOffHint:      "好友开黑雷达当前关闭，暂不读取好友游戏库；已保存的候选与规则仍可正常维护。",
	coopRosterUnavailable: "暂时无法读取好友列表或游戏库快照，拥有状态保持未知。",
	coopScopeFullFmt:      "已核对你和 %d 位好友的游戏库（共 %d/%d 人完整覆盖）",
	coopScopePartialFmt:   "已核对你和 %d 位好友的游戏库，另 %d 位好友拥有状态未知",
	coopScopePrivateFmt:   "已核对你和 %d 位好友的游戏库，另 %d 位好友拥有状态未知（其中 %d 位因私密库或不可访问已跳过）",
	coopScopeTruncatedFmt: "已核对你和 %d 位好友的游戏库（部分游戏库快照不完整，未命中游戏按未知处理）",
	coopScopeUnlinkedFmt:  "已核对你和 %d 位好友的游戏库，另有 %d 位成员未关联账号（拥有状态未知）",
	coopStatChecked:       "核对人数",
	coopStatMatched:       "三项均已确认",
	coopStatPending:       "待核实",
	coopStatRejected:      "不满足",
	coopOwnConfirmedFmt:   "全员已确认拥有 (%d/%d)",
	coopOwnUnknownFmt:     "部分确认 (%d/%d) · %d 人未知",
	coopOwnPrivateSuffix:  "含私密库跳过",
	coopOwnRejectedFmt:    "部分未拥有 (%d/%d)",
	coopOnlineConfirmed:   "在线合作已确认",
	coopOnlineRejected:    "非在线合作",
	coopOnlineUnknown:     "在线合作待确认",
	coopCapConfirmedFmt:   "%d 人上限已确认",
	coopCapRejectedFmt:    "人数上限不符",
	coopCapUnknown:        "人数上限待确认",

	priceSectionTitle:     "本地价格关注",
	priceWatchedCountFmt:  "本地关注 %d 款",
	priceTargetMetFmt:     "%d 款已达目标价",
	priceMismatchNote:     "部分游戏目标价币种与当前商店币种不一致，请在商店页重新确认。",
	priceOpenWishlistBtn:  "前往愿望单与价格关注",
	priceChangedBadge:     "价格已变化",
	priceChangedFmt:       "价格已变化 · 当前 %s",
	priceChangedFromFmt:   "价格已变化（入单时约 %s → 当前 %s）",
	priceCurrentFmt:       "现价 %s",
	priceTargetLabelFmt:   "目标 ≤ %s",
	priceTargetMetLabel:   "已达目标价",
	priceWatchedLabel:     "已本地关注",
	priceUnwatchedLabel:   "未关注价格",
	priceNewLowLabel:      "新本地低价",
	priceTiedLowLabel:     "持平本地低价",
	priceCurrencyMismatch: "币种变化待确认",
	priceUnavailable:      "当前现价待刷新",

	prefsPageTitle:         "偏好档案",
	prefsPageSubtitle:      "清晰区分全局长期规则、当前清单场景规则与单次临时条件，一切由你掌控",
	prefsGlobalTitle:       "全局偏好与硬排除",
	prefsGlobalBadge:       "影响全部清单",
	prefsGlobalSub:         "适用于当前账号下的每一份场景清单",
	prefsHardGuardTitle:    "全局硬排除保护规则",
	prefsHardGuardDetail:   "全局硬排除默认继承到所有清单，AI 不可静默放宽或删除；仅你本人确认后才可移除。",
	prefsHardGuardBadge:    "不可静默放宽",
	prefsDevicesTitle:      "常用游玩设备",
	prefsLanguageTitle:     "语言要求",
	prefsHardExcludesTitle: "全局硬排除（绝不推荐）",
	prefsGlobalLikesTitle:  "全局喜欢标签",
	prefsGlobalAvoidTitle:  "全局尽量避开",
	prefsAddGlobalTitle:    "添加全局偏好或硬排除",
	prefsRuleKindLabel:     "规则层级与类型",
	prefsRuleTagLabel:      "标签或条件名称",
	prefsRuleTagHint:       "例如：合作、解谜、恐怖、强制 PvP",
	prefsRuleLike:          "喜欢（软偏好）",
	prefsRuleAvoid:         "不喜欢（尽量避开）",
	prefsRuleHardExclude:   "全局硬排除（硬性禁止）",
	prefsAddRuleBtn:        "添加全局规则",
	prefsRemoveBtn:         "移除",
	prefsRemoveHardConfirm: "确认移除硬排除「%s」？移除后该规则将不再自动过滤相关游戏。",
	prefsEnabledBadge:      "已启用",
	prefsTapToEnable:       "点击启用",
	prefsEmptyRules:        "暂未添加规则",

	prefsSceneBannerTitle: "仅作用于当前清单",
	prefsSceneTitleFmt:    "当前清单规则 · %s",
	prefsSceneBadge:       "仅影响本清单",
	prefsSceneSub:         "仅作用于这一份清单，不会改写你的全局偏好档案",
	prefsSceneCollections: "按清单配置场景规则",
	prefsSceneNoLists:     "还没有清单；创建清单后可为每份清单单独设置人数、时长、节奏等场景条件。",
	prefsSceneAddTitle:    "为本清单添加场景条件",
	prefsSceneQuickTitle:  "常用场景条件快捷开关",
	prefsEffectiveTitle:   "当前生效规则总览",
	prefsEffectiveSub:     "由全局偏好与本清单条件合并计算；全局硬排除始终优先",
	prefsEffectiveGlobal:  "来自全局（不可放宽）",
	prefsEffectiveScene:   "来自本清单",
	prefsSessionTitle:     "单次临时条件",
	prefsSessionDetail:    "单次找游戏时的临时要求（例如「今晚只有 40 分钟」）只作用于当下那一轮，不会自动写回你的长期偏好档案。",
	prefsTagRequired:      "请输入标签名称（1–48 个字符）。",

	wishlistSaleRowTitle:    "大促购买清单",
	wishlistSaleCreateSub:   "按本地预算与目标价整理本次大促要买的游戏",
	wishlistSaleActiveFmt:   "预算 %s · %d 重点备选 · %d 候选",
	wishlistSaleNoBudgetFmt: "%d 重点备选 · %d 候选 · 点击设置本地预算",
	wishlistSaleBadge:       "购买清单",
	wishlistSaleStartBadge:  "新建",

	backlogSectionTitle:   "吃灰补完计划",
	backlogTonightHeading: "本清单今晚推荐",
	backlogRecapHeading:   "本清单月度复盘",
	backlogRecapDeltaFmt:  "%s – %s · 对比 %d 款 · 新增 %s",
	backlogOpenTonightBtn: "筛选今晚游玩",
	backlogOpenRecapBtn:   "完整洞察与复盘",
	backlogEntryTitle:     "吃灰补完清单",
	backlogEntryCreateSub: "挑几款库存游戏，联动今晚游玩与月度复盘",
	backlogEntryActiveFmt: "%d 重点备选 · %d 候选 · %d 已玩过",
	backlogEntryBadge:     "补完清单",
	backlogNoSteamHint:    "打开游戏库加载游玩记录后，可在此直接看到今晚推荐与月度进展。",

	achRouteEntryTitle: "成就冲刺路线",
	achRouteActiveFmt:  "%d 款游戏共钉选 %d 项成就目标 · 核对真实解锁进度",
	achRouteEmptySub:   "在游戏详情钉选未解锁成就，追踪真实冲刺进度",
	achRouteBadgeFmt:   "%d 项钉选",

	workspaceSectionTitle:  "清单与活攻略",
	discoverCollectionsSub: "把发现的好游戏收进联机、大促或独享清单",
	discoverGuidesSub:      "按游玩阶段维护防剧透攻略与本地 Wiki",

	scenarios: map[collection.Scenario]string{
		collection.Coop:    "多人联机",
		collection.Solo:    "单人轻松",
		collection.Deck:    "Deck 通勤",
		collection.Sale:    "购买决策",
		collection.Backlog: "吃灰补完",
		collection.Custom:  "自定义清单",
	},
	tagLabels: map[string]string{
		"pc":              "PC",
		"steam deck":      "Steam Deck",
		"chinese":         "需要中文",
		"horror":          "恐怖",
		"forced pvp":      "强制 PvP",
		"heavy grind":     "重度刷刷刷",
		"gacha":           "抽卡氪金",
		"online co-op":    "在线合作",
		"relaxed":         "轻松节奏",
		"short session":   "短局 60 分钟内",
		"budget friendly": "预算友好",
		"co-op":           "合作",
		"puzzle":          "解谜",
		"strategy":        "策略",
		"backlog":         "吃灰补完",
	},
	presets: []collectionPresetSpec{
		{
			ID: "coop3", Scenario: collection.Coop, Players: 3,
			Title: "三人联机", Subtitle: "3 人 · 在线合作 · 轻松开黑",
			DefaultName: "三人周五联机", DefaultLikes: "online co-op, relaxed, short session", DefaultAvoid: "heavy grind",
			Badge: "3 人", Icon: "person", Color: "blue",
		},
		{
			ID: "solo", Scenario: collection.Solo, Players: 1,
			Title: "单人放松", Subtitle: "1 人 · 不费脑 · 随时可停",
			DefaultName: "单人放松清单", DefaultLikes: "relaxed, puzzle", DefaultAvoid: "heavy grind",
			Badge: "单人", Icon: "sofa", Color: "green",
		},
		{
			ID: "deck", Scenario: collection.Deck, Players: 1,
			Title: "Deck 通勤", Subtitle: "掌机友好 · 碎片短局 · 随时暂停",
			DefaultName: "Steam Deck 通勤", DefaultLikes: "steam deck, short session", DefaultAvoid: "",
			Badge: "掌机", Icon: "car", Color: "teal",
		},
		{
			ID: "backlog", Scenario: collection.Backlog, Players: 1,
			Title: "吃灰补完", Subtitle: "从已购库里挑 3 款本月通关",
			DefaultName: "本月吃灰补完", DefaultLikes: "backlog, short session", DefaultAvoid: "",
			Badge: "补完", Icon: "clock", Color: "amber",
		},
		{
			ID: "sale", Scenario: collection.Sale, Players: 1,
			Title: "购买决策", Subtitle: "结合目标价与预算挑大促必买",
			DefaultName: "大促购买备选", DefaultLikes: "budget friendly", DefaultAvoid: "",
			Badge: "预算", Icon: "tag", Color: "purple",
		},
		{
			ID: "custom", Scenario: collection.Custom, Players: 1,
			Title: "自定义清单", Subtitle: "自由设定名称、人数与场景规则",
			DefaultName: "", DefaultLikes: "", DefaultAvoid: "",
			Badge: "自定义", Icon: "plus", Color: "indigo",
		},
	},
}

var englishCollectionText = collectionText{
	myCollections:       "My Collections",
	prefProfile:         "Preference Profile",
	librarySectionTitle: "Collections & Preferences",
	libraryOpenAll:      "Manage all",
	libraryCollections:  "Organize games by co-op, solo, Deck, or sale scenarios with persistent picks",
	libraryPrefsSub:     "Manage global likes, avoids, devices, language, and protected hard exclusions",
	libraryEmptySub:     "Create your first scenario list in 10 seconds without AI",
	libraryActiveFmt:    "%d active lists · %d shortlisted",
	libraryHardExclFmt:  "%d hard excludes",
	todayShortcut:       "My Collections",

	listTitle:            "My Collections",
	listSubtitle:         "Maintain scenario-based game lists, shortlists, and explicit exclusions independently of AI",
	scopeAccountBadge:    "Account-scoped",
	scopePublicBadge:     "Local public scope",
	activeCountFmt:       "%d active",
	factActiveLists:      "Active lists",
	factShortlisted:      "Shortlisted",
	factHardExcludes:     "Hard excludes",
	newCollectionBtn:     "New collection",
	emptyTitle:           "No game collections yet",
	emptyDetail:          "Pick a common scenario to create your first list in seconds, keeping candidates, shortlists, and exclusion reasons.",
	presetsSectionTitle:  "Start from a scenario",
	quickPresetsTitle:    "Quick create by scenario",
	activeSectionTitle:   "Active collections",
	archivedSectionTitle: "Archived collections",
	showArchivedFmt:      "Show archived (%d)",
	hideArchivedBtn:      "Hide archived",
	archivedBadge:        "Archived",
	archivedNotice:       "This collection is archived and read-only. Reopen it to add games or update states.",
	archiveBtn:           "Archive collection",
	archiveConfirm:       "Archive this collection? You can reopen it anytime.",
	unarchiveBtn:         "Reopen collection",
	editRulesAction:      "Rules & preferences",
	updatedOnFmt:         "Updated %s",
	updatedLabel:         "Updated",
	playersCountFmt:      "%d-player co-op",
	playersWithPeersFmt:  "%d players · %d friends linked",
	soloLabel:            "Solo",
	countsCompactFmt:     "Shortlist %d · Candidates %d",
	countsFullFmt:        "Candidates %d · Shortlist %d · Played %d · Excluded %d",
	shortlistCountFmt:    "%d picks",

	createTitle:           "New Scenario Collection",
	createSubtitle:        "Choose a scenario, player count, and a few soft preferences; refine games and rules anytime",
	createNameLabel:       "Collection name",
	createNamePlaceholder: "e.g. Friday 3-Player Co-op",
	createScenarioLabel:   "Scenario",
	createPlayersLabel:    "Players",
	createLikesLabel:      "Scene preferences (comma-separated, optional)",
	createLikesHint:       "e.g. online co-op, relaxed, short session",
	createAvoidLabel:      "Scene avoids (comma-separated, optional)",
	createAvoidHint:       "e.g. heavy grind",
	createFriendsTitle:    "Link co-op friends (optional, up to 4)",
	createFriendsHint:     "You can start with just a player count or link friends to verify shared libraries",
	createFriendsCountFmt: "%d friends selected",
	createInheritedFmt:    "Inherits global hard exclusions: %s (cannot be relaxed silently)",
	createNoInherited:     "No global hard exclusions yet. You can add them anytime in Preference Profile.",
	createSubmitBtn:       "Create collection",
	createNameRequired:    "Enter a collection name.",
	createTeamTooBig:      "Selected friends must be fewer than total players (including yourself).",
	createdToast:          "Collection created",

	stateAll:         "All",
	stateCandidate:   "Candidates",
	stateShortlisted: "Shortlisted",
	statePlayed:      "Played",
	stateRejected:    "Excluded",
	stateFilterLabel: "Filter by state",
	stateEmptyAll:    "No games in this collection yet. Use Add game to pick from your library, wishlist, or AppID.",
	stateEmptyGroup:  "No games in this state yet.",

	detailOverviewTitle:   "Collection Workbench",
	detailActionsTitle:    "Collection actions",
	detailInheritedTitle:  "Inherited global hard exclusions",
	detailInheritedBadge:  "Global rules",
	detailInheritedSubFmt: "%s · Active on every collection; AI cannot silently relax or remove them",
	detailAddGameBtn:      "Add game",
	detailEditPrefsBtn:    "Preferences & scene rules",
	detailEditTeamBtn:     "Edit co-op squad",
	detailManageBtn:       "Preference Profile",
	detailLockedBadge:     "User confirmed",
	detailRuleExcluded:    "Matches exclusion",
	detailCoopReady:       "Co-op verified",
	detailReasonPrefix:    "Reason",
	detailRejectPrefix:    "Excluded because",
	detailNotePrefix:      "Note",
	detailMatchPrefix:     "Matches",
	detailWarnGenre:       "Missing genre data; verify exclusions manually",
	sourcePlayerConfirmed: "Player confirmed",
	sourceAISuggestion:    "AI suggestion",
	sourceRuleMatch:       "Deterministic rule",
	sourceListRecord:      "List entry",

	actionShortlist:      "Shortlist",
	actionPlayed:         "Mark played",
	actionBackCandidate:  "To candidates",
	actionReject:         "Exclude...",
	actionRestore:        "Restore",
	actionRestoreConfirm: "Restore this excluded game back to candidates?",
	actionInspect:        "Notes & details",
	actionLock:           "Confirm & lock decision",
	actionUnlock:         "Unlock decision",
	actionOpenStore:      "Open Store & price target",
	actionOpenLibrary:    "Open library detail",
	actionWatchAdd:       "Watch price locally",
	actionWatchRemove:    "Stop local price watch",
	actionEditTarget:     "Set target price",
	toastShortlisted:     "Marked as shortlisted",
	toastPlayed:          "Marked as played",
	toastCandidate:       "Moved to candidates",
	toastRejected:        "Moved to excluded",
	toastRestored:        "Restored to candidates",
	toastNoteSaved:       "Personal note saved",
	toastLocked:          "Decision locked",
	toastUnlocked:        "Decision unlocked",
	toastArchived:        "Collection archived",
	toastUnarchived:      "Collection reopened",
	toastAddedGame:       "Added to candidates",
	toastWatchAdded:      "Local price watch enabled",
	toastWatchRemoved:    "Local price watch paused (saved target kept)",
	toastTeamUpdated:     "Co-op squad updated",
	toastRuleUpdated:     "Preference rules updated",
	toastConflict:        "This collection changed elsewhere. Refreshed to latest state; please retry.",
	toastUnavailable:     "Collection storage is unavailable right now.",

	addGameTitle:         "Add Game to Collection",
	addGameSubtitle:      "Pick directly from your library or wishlist, or add any game by Steam AppID",
	addGameAppIDLabel:    "Steam AppID",
	addGameReasonLabel:   "Decision reason (optional)",
	addGameReasonHint:    "e.g. Great 3-player online co-op in 45 min sessions",
	addGameSubmitBtn:     "Add candidate",
	addGameFromLibTitle:  "Quick add from Library",
	addGameFromWishTitle: "Quick add from Wishlist",
	addGameAlreadyIn:     "Already in list",
	addGameInvalidAppID:  "Enter a valid numeric Steam AppID.",
	addGameDuplicate:     "This game is already in the collection.",

	itemDetailTitle:  "Entry Details & Notes",
	itemStateSection: "State transitions",
	itemNoteSection:  "Personal note",
	itemNoteLabel:    "Private note (yours only; AI cannot overwrite)",
	itemNoteHint:     "Jot down co-op notes, impressions, or deal reminders…",
	itemSaveNoteBtn:  "Save note",
	itemPriceSection: "Local price & watch link",
	itemLinksSection: "Open game page",

	rejectTitle:       "Exclude Game",
	rejectSubtitle:    "Save an explicit reason so it stays out of recommendations; you can restore it anytime",
	rejectQuickTitle:  "Quick reasons",
	rejectReasonLabel: "Exclusion reason (required)",
	rejectReasonHint:  "e.g. Too grindy, horror elements, wrong player count",
	rejectSubmitBtn:   "Confirm exclusion",
	rejectRequired:    "Choose or enter a reason for excluding this game.",
	rejectQuickReasons: []string{
		"Too grindy or repetitive",
		"Contains horror elements",
		"Player count or co-op mode does not fit",
		"Sessions run too long",
		"Price is currently too high",
	},

	teamTitle:        "Edit Co-op Squad",
	teamSubtitle:     "Friend libraries are checked locally; friend SteamIDs are never shown in list projections",
	teamPlayersLabel: "Total players (including you)",
	teamSaveBtn:      "Save squad",
	teamRadarOff:     "Friends Radar is off. Enable it in Steam settings to link friends, or save a player count only.",
	teamNoFriends:    "No visible friends available right now; you can still save the player count.",
	teamSelectedFmt:  "%d friends selected",

	coopSectionTitle:      "Co-op Coverage",
	coopLinkFriendsBtn:    "Link friends to verify ownership",
	coopNoMembersHint:     "Organized for %d players without linked friends. Link friends to verify shared library ownership and online co-op.",
	coopRadarOffHint:      "Friends Radar is disabled; friend libraries are not queried. Saved items and rules remain editable.",
	coopRosterUnavailable: "Friend roster or library snapshot unavailable; ownership remains unknown.",
	coopScopeFullFmt:      "Checked your library and %d friends (%d/%d players covered)",
	coopScopePartialFmt:   "Checked your library and %d friends; %d friend(s) have unknown ownership",
	coopScopePrivateFmt:   "Checked your library and %d friends; %d unknown (%d skipped due to private/unavailable library)",
	coopScopeTruncatedFmt: "Checked your library and %d friends (library snapshot truncated; unmatched games stay unknown)",
	coopScopeUnlinkedFmt:  "Checked your library and %d friends; %d seat(s) unlinked (ownership unknown)",
	coopStatChecked:       "Checked",
	coopStatMatched:       "All verified",
	coopStatPending:       "Pending",
	coopStatRejected:      "Does not fit",
	coopOwnConfirmedFmt:   "All confirmed owned (%d/%d)",
	coopOwnUnknownFmt:     "Partial (%d/%d) · %d unknown",
	coopOwnPrivateSuffix:  "private library skipped",
	coopOwnRejectedFmt:    "Not owned by all (%d/%d)",
	coopOnlineConfirmed:   "Online co-op confirmed",
	coopOnlineRejected:    "No online co-op",
	coopOnlineUnknown:     "Online co-op unverified",
	coopCapConfirmedFmt:   "%d-player limit verified",
	coopCapRejectedFmt:    "Player limit mismatch",
	coopCapUnknown:        "Player limit unverified",

	priceSectionTitle:     "Local Price Watch",
	priceWatchedCountFmt:  "%d watched locally",
	priceTargetMetFmt:     "%d met target",
	priceMismatchNote:     "Some target currencies differ from the current Store currency; reconfirm on the Store page.",
	priceOpenWishlistBtn:  "Open Wishlist & price watches",
	priceChangedBadge:     "Price changed",
	priceChangedFmt:       "Price changed · now %s",
	priceChangedFromFmt:   "Price changed (was %s → now %s)",
	priceCurrentFmt:       "Now %s",
	priceTargetLabelFmt:   "Target ≤ %s",
	priceTargetMetLabel:   "Target met",
	priceWatchedLabel:     "Watched locally",
	priceUnwatchedLabel:   "Not watched",
	priceNewLowLabel:      "New local low",
	priceTiedLowLabel:     "Tied local low",
	priceCurrencyMismatch: "Currency reconfirm needed",
	priceUnavailable:      "Current price pending",

	prefsPageTitle:         "Preference Profile",
	prefsPageSubtitle:      "Keep global rules, per-collection scene rules, and one-off constraints clearly separated",
	prefsGlobalTitle:       "Global Preferences & Hard Exclusions",
	prefsGlobalBadge:       "Applies to all lists",
	prefsGlobalSub:         "Inherited across every collection under this account",
	prefsHardGuardTitle:    "Protected global hard exclusions",
	prefsHardGuardDetail:   "Global hard exclusions inherit into all collections by default. AI cannot silently relax or remove them.",
	prefsHardGuardBadge:    "Protected",
	prefsDevicesTitle:      "Devices",
	prefsLanguageTitle:     "Language requirement",
	prefsHardExcludesTitle: "Global hard exclusions (never recommend)",
	prefsGlobalLikesTitle:  "Global liked tags",
	prefsGlobalAvoidTitle:  "Global avoided tags",
	prefsAddGlobalTitle:    "Add global rule or hard exclusion",
	prefsRuleKindLabel:     "Rule type",
	prefsRuleTagLabel:      "Tag or constraint",
	prefsRuleTagHint:       "e.g. co-op, puzzle, horror, forced pvp",
	prefsRuleLike:          "Like (soft preference)",
	prefsRuleAvoid:         "Avoid (soft dislike)",
	prefsRuleHardExclude:   "Global hard exclusion (strict)",
	prefsAddRuleBtn:        "Add global rule",
	prefsRemoveBtn:         "Remove",
	prefsRemoveHardConfirm: "Remove hard exclusion %q? Collections will no longer filter it automatically.",
	prefsEnabledBadge:      "Active",
	prefsTapToEnable:       "Tap to enable",
	prefsEmptyRules:        "No rules added yet",

	prefsSceneBannerTitle: "Scoped to this collection only",
	prefsSceneTitleFmt:    "Current Collection Rules · %s",
	prefsSceneBadge:       "This list only",
	prefsSceneSub:         "Scoped strictly to this collection without modifying your global profile",
	prefsSceneCollections: "Configure per-collection rules",
	prefsSceneNoLists:     "No collections yet. Create a list to customize players, pace, or scene rules per collection.",
	prefsSceneAddTitle:    "Add rule to this collection",
	prefsSceneQuickTitle:  "Quick scene rules",
	prefsEffectiveTitle:   "Effective combined rules",
	prefsEffectiveSub:     "Resolved from global profile + this collection; global hard exclusions always take precedence",
	prefsEffectiveGlobal:  "From global (cannot relax)",
	prefsEffectiveScene:   "From this collection",
	prefsSessionTitle:     "One-off session constraints",
	prefsSessionDetail:    "Temporary constraints for a single pick (e.g. \"only 40 minutes tonight\") stay transient and never overwrite your long-term profile.",
	prefsTagRequired:      "Enter a tag between 1 and 48 characters.",

	wishlistSaleRowTitle:    "Sale purchase list",
	wishlistSaleCreateSub:   "Plan sale picks with your local budget and target prices",
	wishlistSaleActiveFmt:   "Budget %s · %d shortlisted · %d candidates",
	wishlistSaleNoBudgetFmt: "%d shortlisted · %d candidates · tap to set budget",
	wishlistSaleBadge:       "Sale list",
	wishlistSaleStartBadge:  "Start",

	backlogSectionTitle:   "Backlog clearing plan",
	backlogTonightHeading: "Tonight's picks from this list",
	backlogRecapHeading:   "Monthly observed recap",
	backlogRecapDeltaFmt:  "%s – %s · %d compared · +%s",
	backlogOpenTonightBtn: "Open Tonight's Pick",
	backlogOpenRecapBtn:   "Full Insights & recap",
	backlogEntryTitle:     "Backlog clearing list",
	backlogEntryCreateSub: "Organize owned games with Tonight's Pick and monthly recap",
	backlogEntryActiveFmt: "%d shortlisted · %d candidates · %d played",
	backlogEntryBadge:     "Backlog",
	backlogNoSteamHint:    "Load your Steam library to see Tonight's picks and monthly recap progress for this list.",

	achRouteEntryTitle: "Achievement route",
	achRouteActiveFmt:  "%d games · %d pinned targets · check real Steam progress",
	achRouteEmptySub:   "Pin locked achievements in game details to track sprint targets",
	achRouteBadgeFmt:   "%d pinned",

	workspaceSectionTitle:  "Collections & guides",
	discoverCollectionsSub: "Organize finds into co-op, sale, or solo collections",
	discoverGuidesSub:      "Maintain spoiler-safe living guides and local Wikis",

	scenarios: map[collection.Scenario]string{
		collection.Coop:    "Co-op",
		collection.Solo:    "Solo Relax",
		collection.Deck:    "Deck Commute",
		collection.Sale:    "Purchase Plan",
		collection.Backlog: "Backlog Clear",
		collection.Custom:  "Custom",
	},
	tagLabels: map[string]string{
		"pc":              "PC",
		"steam deck":      "Steam Deck",
		"chinese":         "Chinese required",
		"horror":          "Horror",
		"forced pvp":      "Forced PvP",
		"heavy grind":     "Heavy grind",
		"gacha":           "Gacha",
		"online co-op":    "Online Co-op",
		"relaxed":         "Relaxed pace",
		"short session":   "Short session (≤60m)",
		"budget friendly": "Budget friendly",
		"co-op":           "Co-op",
		"puzzle":          "Puzzle",
		"strategy":        "Strategy",
		"backlog":         "Backlog clear",
	},
	presets: []collectionPresetSpec{
		{
			ID: "coop3", Scenario: collection.Coop, Players: 3,
			Title: "3-Player Co-op", Subtitle: "3 players · Online co-op · Relaxed",
			DefaultName: "Friday 3-Player Co-op", DefaultLikes: "online co-op, relaxed, short session", DefaultAvoid: "heavy grind",
			Badge: "3P", Icon: "person", Color: "blue",
		},
		{
			ID: "solo", Scenario: collection.Solo, Players: 1,
			Title: "Solo Relax", Subtitle: "1 player · Low stress · Pause anytime",
			DefaultName: "Solo Relax List", DefaultLikes: "relaxed, puzzle", DefaultAvoid: "heavy grind",
			Badge: "Solo", Icon: "sofa", Color: "green",
		},
		{
			ID: "deck", Scenario: collection.Deck, Players: 1,
			Title: "Deck Commute", Subtitle: "Handheld-friendly · Short bursts",
			DefaultName: "Steam Deck Commute", DefaultLikes: "steam deck, short session", DefaultAvoid: "",
			Badge: "Deck", Icon: "car", Color: "teal",
		},
		{
			ID: "backlog", Scenario: collection.Backlog, Players: 1,
			Title: "Backlog Clear", Subtitle: "Pick 3 owned games to finish this month",
			DefaultName: "Monthly Backlog Clear", DefaultLikes: "backlog, short session", DefaultAvoid: "",
			Badge: "Backlog", Icon: "clock", Color: "amber",
		},
		{
			ID: "sale", Scenario: collection.Sale, Players: 1,
			Title: "Sale Decisions", Subtitle: "Target prices & budget picks",
			DefaultName: "Sale Watch Picks", DefaultLikes: "budget friendly", DefaultAvoid: "",
			Badge: "Sale", Icon: "tag", Color: "purple",
		},
		{
			ID: "custom", Scenario: collection.Custom, Players: 1,
			Title: "Custom List", Subtitle: "Set your own name, size, and rules",
			DefaultName: "", DefaultLikes: "", DefaultAvoid: "",
			Badge: "Custom", Icon: "plus", Color: "indigo",
		},
	},
}
