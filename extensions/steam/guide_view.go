package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	guideHubAction           = "open-guides"
	guideOpenPrefix          = "guide-open-"
	guideCreateSubmitAction  = "guide-create-submit"
	guideStartCustomAction   = "guide-start-custom"
	guideTabAction           = "guide-tab"
	guideTabField            = "guide_tab"
	guideTabModelKey         = "guide_tab"
	guideChapterSelectPrefix = "guide-chapter-"
	guidePinToggleAction     = "guide-pin-toggle"
	guideStageAdvanceAction  = "guide-stage-advance"
	guideStageSelectPrefix   = "guide-stage-set-"
	guideSpoilerSaveAction   = "guide-spoiler-save"
	guideSpoilerField        = "guide_spoiler_policy"
	guideStagePresetField    = "guide_stage_preset"
	guideFocusGoalField      = "guide_focus_goal"
	guideCustomAppIDField    = "guide_custom_appid"

	guideTabGuide   = "guide"
	guideTabWiki    = "wiki"
	guideTabBuilds  = "builds"
	guideTabMine    = "mine"
	guideTabUpdates = "updates"

	guidePresetJustStarted = "just_started"
	guidePresetMidProgress = "mid_progress"
	guidePresetChallenge   = "stuck_challenge"
	guidePresetPostGame    = "post_game"

	guideWikiSearchAction  = "guide-wiki-search"
	guideWikiClearAction   = "guide-wiki-clear"
	guideWikiKindPrefix    = "guide-wiki-kind-"
	guideWikiNextAction    = "guide-wiki-next"
	guideWikiPrevAction    = "guide-wiki-prev"
	guideWikiQueryField    = "guide_wiki_q"
	guideWikiKindField     = "guide_wiki_kind"
	guideEntryOpenPrefix   = "guide-entry-open-"
	guideBuildOpenPrefix   = "guide-build-open-"
	guideFavTogglePrefix   = "guide-fav-toggle-"
	guideNoteSaveAction    = "guide-note-save"
	guideNoteEditPrefix    = "guide-note-edit-"
	guideNoteCancelAction  = "guide-note-cancel"
	guideNoteIDField       = "guide_note_id"
	guideNoteTargetField   = "guide_note_target"
	guideNoteBodyField     = "guide_note_body"
	guidePatchTrackAction  = "guide-patch-track"
	guideReviewEntryPrefix = "guide-review-entry-"
	guideReviewAllAction   = "guide-review-all"

	guideWikiPageSize    = 10
	guideHubStarterLimit = 6
	guideMaxIDRunes      = 128
	guideMaxNoteRunes    = 4000
	guideMaxGoalRunes    = 240
)

type guideUIText struct {
	entryButton         string
	hubTitle            string
	hubSubtitle         string
	localWorkspaceBadge string
	activeGuidesFmt     string
	patchAlertBadgeFmt  string
	continueSection     string
	resumeLabel         string
	noGuidesTitle       string
	noGuidesDetail      string
	startersSection     string
	starterAction       string
	customSection       string
	customAppIDLabel    string
	customAppIDHint     string
	customSubmitBtn     string
	invalidAppID        string
	accountUnavailable  string
	migrationFailed     string
	storeUnavailable    string
	guideNotFound       string
	conflictToast       string
	savedToast          string

	// E32 Creation form
	newGuideBadge       string
	newGuideSubtitle    string
	createFormTitle     string
	createFormHint      string
	stageQuestion       string
	presetJustStarted   string
	presetMidProgress   string
	presetChallenge     string
	presetPostGame      string
	spoilerQuestion     string
	spoilerCurrentOnly  string
	spoilerAllowNext    string
	spoilerUnrestricted string
	focusGoalLabel      string
	focusGoalHint       string
	createSubmitBtn     string
	createdToast        string

	// Default skeleton titles
	stageOpeningTitle   string
	stageMidgameTitle   string
	stageChallengeTitle string
	stageEndgameTitle   string
	starterChapterFmt   string
	starterChapterBody  string
	starterGoalHeading  string

	// E32 Built workspace
	workspaceTitle    string
	tabGuide          string
	tabWiki           string
	tabBuilds         string
	tabMine           string
	tabUpdates        string
	resumeCardTitle   string
	currentStageLabel string
	stageProgressFmt  string
	nextStepLabel     string
	nextStepAdvance   string
	nextStepComplete  string
	advanceStageBtn   string
	advancedToastFmt  string
	atFinalStageToast string
	pinBtn            string
	unpinBtn          string
	pinnedBadge       string
	chaptersTitle     string
	activeChapter     string
	noChapters        string
	linkedEntries     string
	lockedStagesHint  string
	sideSummaryTitle  string
	metaStage         string
	metaSpoiler       string
	metaRevision      string
	metaUpdated       string
	metaEntries       string
	metaNotes         string
	openGuidesHub     string

	// E33 Wiki
	wikiSearchTitle    string
	wikiQueryLabel     string
	wikiQueryHint      string
	wikiKindLabel      string
	wikiSearchBtn      string
	wikiClearBtn       string
	wikiAllKinds       string
	wikiResultsFmt     string
	wikiEmpty          string
	wikiNoMatchesFmt   string
	wikiAliasesLabel   string
	wikiSummaryTitle   string
	wikiRulesTitle     string
	wikiRelatedTitle   string
	wikiNoRelated      string
	wikiVerifiedFmt    string
	wikiFavoriteBtn    string
	wikiUnfavoriteBtn  string
	wikiFavoritedBadge string
	wikiKinds          map[guide.Kind]string
	wikiBuildKind      string
	backToWiki         string

	// E34 Builds & Tables
	buildsSectionTitle  string
	buildsEmpty         string
	buildIdeaLabel      string
	buildPriorityLabel  string
	buildRotationLabel  string
	buildRequiredLabel  string
	buildAlternatives   string
	buildWeaknesses     string
	buildAvoidWhen      string
	buildLinkedEntries  string
	buildVersionLabel   string
	encountersTitle     string
	encountersEmpty     string
	encounterRelatedFmt string
	tablesSectionTitle  string
	tablesEmpty         string
	tableCaptionFmt     string
	tableLinkedJump     string
	tableMobileHint     string
	buildDetailTitle    string

	// E35 Notes, Favorites & Spoiler Settings
	notesSectionTitle     string
	notesOwnershipNotice  string
	notesEmpty            string
	noteAddTitle          string
	noteEditTitle         string
	noteTargetLabel       string
	noteTargetGeneral     string
	noteTargetChapterFmt  string
	noteTargetEntryFmt    string
	noteBodyLabel         string
	noteBodyHint          string
	noteSaveBtn           string
	noteUpdateBtn         string
	noteCancelBtn         string
	noteEditAction        string
	noteDetachedBadge     string
	noteSavedToast        string
	noteEmptyError        string
	favoritesSectionTitle string
	favoritesEmpty        string
	progressSectionTitle  string
	spoilerSectionTitle   string
	spoilerCurrentDesc    string
	spoilerSaveBtn        string
	spoilerSavedToast     string
	spoilerHonestTitle    string
	spoilerHonestBody     string

	// E36 Patch verification & sources
	updatesSectionTitle    string
	patchNoNews            string
	patchNewDetected       string
	patchPendingFmt        string
	patchVerifiedAll       string
	patchLockedPendingNote string
	patchCheckBtn          string
	patchCheckedToast      string
	patchMarkReviewedBtn   string
	patchMarkAllBtn        string
	patchMarkedToast       string
	patchBadgePending      string
	patchBadgeVerified     string
	patchBadgeRevised      string
	patchBadgeNew          string
	patchAffectedTitle     string
	patchNoCandidates      string
	patchVersionLabel      string
	sourcesSectionTitle    string
	sourcesEmpty           string
	sourcePublishedFmt     string
	sourceVersionFmt       string

	// E41 Achievement route
	achRouteTitle       string
	achRoutePinnedFmt   string
	achRouteUnknownSub  string
	achRouteProgressFmt string
	achRouteAllDone     string
	achRouteOpenGameBtn string
	achRouteHiddenName  string
}

func guideTextFor(t *text) guideUIText {
	if t != nil && t.storeLanguage == "schinese" {
		return chineseGuideUI()
	}
	return englishGuideUI()
}

func chineseGuideUI() guideUIText {
	return guideUIText{
		entryButton:         "我的攻略 / Wiki",
		hubTitle:            "我的攻略 / Wiki",
		hubSubtitle:         "按游玩阶段持续生长的本地活攻略与防剧透 Wiki，无需联网也可随时续读与记笔记。",
		localWorkspaceBadge: "本地工作台",
		activeGuidesFmt:     "%d 份活攻略",
		patchAlertBadgeFmt:  "%d 份待核查补丁",
		continueSection:     "继续阅读",
		resumeLabel:         "继续阅读",
		noGuidesTitle:       "还没有建立活攻略",
		noGuidesDetail:      "从下方选择一款常玩游戏或输入 Steam AppID，无需 AI 即可先搭好分阶段攻略骨架。",
		startersSection:     "为游戏建立攻略",
		starterAction:       "开始建立",
		customSection:       "按 AppID 或商店链接新建",
		customAppIDLabel:    "Steam AppID 或商店链接",
		customAppIDHint:     "例如 646570 或 https://store.steampowered.com/app/646570/",
		customSubmitBtn:     "进入新建向导",
		invalidAppID:        "请输入有效的正整数 Steam AppID 或商店链接。",
		accountUnavailable:  "暂时无法确认 Steam 账号，攻略未更改。请检查网络和账号设置后刷新重试。",
		migrationFailed:     "部分经典专题暂时未能导入。原内容仍保留在「经典专题与练习」中，请刷新重试。",
		storeUnavailable:    "暂时无法访问本地活攻略存储。",
		guideNotFound:       "当前进度下未找到该条目，或已被剧透保护隐藏。",
		conflictToast:       "攻略内容已更新，请刷新后重试。",
		savedToast:          "已保存修改。",

		newGuideBadge:       "新建工作台",
		newGuideSubtitle:    "先确认你目前的游玩进度与剧透边界，立即生成本地可编辑的分阶段攻略骨架（无需 AI）。",
		createFormTitle:     "初始化你的活攻略",
		createFormHint:      "所有选择仅保存在本机，后续可随时推进阶段、调整剧透策略，并记录不会被 AI 覆盖的私人笔记。",
		stageQuestion:       "你目前玩到哪里？",
		presetJustStarted:   "刚开始",
		presetMidProgress:   "已经玩了一段时间",
		presetChallenge:     "正在挑战某个难点",
		presetPostGame:      "已通关，准备深入研究",
		spoilerQuestion:     "希望看到多少内容？",
		spoilerCurrentOnly:  "只看当前进度",
		spoilerAllowNext:    "可以提示下一阶段",
		spoilerUnrestricted: "不限制剧透",
		focusGoalLabel:      "当前目标或卡点（可选）",
		focusGoalHint:       "例如：刚进入第二章，想先摸清核心机制与配装",
		createSubmitBtn:     "创建活攻略骨架",
		createdToast:        "活攻略工作台已建立。",

		stageOpeningTitle:   "入门与准备",
		stageMidgameTitle:   "中期推进",
		stageChallengeTitle: "Boss 与难点攻坚",
		stageEndgameTitle:   "通关后与进阶",
		starterChapterFmt:   "%s · 当前行动清单",
		starterChapterBody:  "这是为你建立的 **%s** 本地活攻略骨架。\n\n- 当前阶段：**%s**\n- 随着你推进流程，点击顶部「我到下一阶段了」即可逐步解锁后续阶段内容。\n- 随时在「笔记与设置」中记录个人心得，私人笔记归你所有，后续 AI 修订也不会覆盖。",
		starterGoalHeading:  "\n\n### 当前关注目标\n\n%s",

		workspaceTitle:    "活攻略工作台",
		tabGuide:          "目录与续读",
		tabWiki:           "Wiki",
		tabBuilds:         "构筑与速查",
		tabMine:           "笔记与设置",
		tabUpdates:        "补丁与来源",
		resumeCardTitle:   "继续阅读",
		currentStageLabel: "当前阶段",
		stageProgressFmt:  "阶段 %d / %d",
		nextStepLabel:     "下一步行动",
		nextStepAdvance:   "完成本阶段目标后，可一键推进到下一阶段并解锁对应攻略与词条。",
		nextStepComplete:  "已到达当前规划的最后阶段，可自由深挖进阶构筑与全量词条。",
		advanceStageBtn:   "我到下一阶段了",
		advancedToastFmt:  "已推进到阶段：%s",
		atFinalStageToast: "已在最后一个阶段。",
		pinBtn:            "固定到顶部",
		unpinBtn:          "取消固定",
		pinnedBadge:       "已固定",
		chaptersTitle:     "已解锁章节目录",
		activeChapter:     "阅读中",
		noChapters:        "当前阶段还没有章节正文。",
		linkedEntries:     "本节关联词条",
		lockedStagesHint:  "后续阶段的章节与词条已由防剧透层过滤，不会出现在当前视图中。",
		sideSummaryTitle:  "攻略概览",
		metaStage:         "游玩阶段",
		metaSpoiler:       "剧透偏好",
		metaRevision:      "内容版本",
		metaUpdated:       "最近修订",
		metaEntries:       "可见词条",
		metaNotes:         "私人笔记",
		openGuidesHub:     "全部活攻略",

		wikiSearchTitle:    "防剧透 Wiki 检索",
		wikiQueryLabel:     "搜索标题、别名或正文",
		wikiQueryHint:      "输入机制名、别名、Boss 或道具关键词",
		wikiKindLabel:      "词条分类",
		wikiSearchBtn:      "检索",
		wikiClearBtn:       "清除筛选",
		wikiAllKinds:       "全部",
		wikiResultsFmt:     "共 %d 条可见词条（第 %d–%d 条）",
		wikiEmpty:          "当前阶段暂无可见 Wiki 词条。",
		wikiNoMatchesFmt:   "当前防剧透范围内没有匹配「%s」的词条。",
		wikiAliasesLabel:   "常用别名",
		wikiSummaryTitle:   "一句话摘要",
		wikiRulesTitle:     "详细规则与说明",
		wikiRelatedTitle:   "关联词条与构筑",
		wikiNoRelated:      "暂无当前阶段可见的关联内容。",
		wikiVerifiedFmt:    "适用补丁 %s",
		wikiFavoriteBtn:    "收藏词条",
		wikiUnfavoriteBtn:  "取消收藏",
		wikiFavoritedBadge: "已收藏",
		wikiKinds: map[guide.Kind]string{
			guide.Mechanic:  "机制",
			guide.Boss:      "Boss",
			guide.Item:      "物品",
			guide.Character: "角色",
			guide.Quest:     "任务",
			guide.General:   "通用",
		},
		wikiBuildKind: "构筑",
		backToWiki:    "返回 Wiki",

		buildsSectionTitle:  "推荐构筑与流派",
		buildsEmpty:         "当前阶段暂无已收录的构筑方案。",
		buildIdeaLabel:      "核心思路",
		buildPriorityLabel:  "优先级",
		buildRotationLabel:  "操作循环",
		buildRequiredLabel:  "必需条件",
		buildAlternatives:   "可替代组件",
		buildWeaknesses:     "主要弱点",
		buildAvoidWhen:      "不适用场景",
		buildLinkedEntries:  "关联词条",
		buildVersionLabel:   "适用补丁",
		encountersTitle:     "Boss 与核心机制速查",
		encountersEmpty:     "当前阶段暂无已解锁的 Boss 或核心机制词条。",
		encounterRelatedFmt: "%d 项关联",
		tablesSectionTitle:  "结构化速查对比表",
		tablesEmpty:         "当前阶段暂无速查对比表。",
		tableCaptionFmt:     "共 %d 行（稳定行 ID，支持局部修订）",
		tableLinkedJump:     "快捷查看关联词条",
		tableMobileHint:     "移动端已自动切换为分层卡片排版，避免宽表挤压。",
		buildDetailTitle:    "构筑详情",

		notesSectionTitle:     "私人笔记",
		notesOwnershipNotice:  "私人笔记归玩家所有，AI 修订与攻略重建均不会覆盖你的记录。",
		notesEmpty:            "还没有写下私人笔记，随时在下方记录打法心得或备忘。",
		noteAddTitle:          "写一条私人笔记",
		noteEditTitle:         "编辑私人笔记",
		noteTargetLabel:       "关联位置",
		noteTargetGeneral:     "整份攻略",
		noteTargetChapterFmt:  "章节 · %s",
		noteTargetEntryFmt:    "词条 · %s",
		noteBodyLabel:         "笔记内容",
		noteBodyHint:          "记录你的实战体会、替换思路或备忘...",
		noteSaveBtn:           "保存笔记",
		noteUpdateBtn:         "更新笔记",
		noteCancelBtn:         "取消编辑",
		noteEditAction:        "编辑",
		noteDetachedBadge:     "已保留（原条目已移除）",
		noteSavedToast:        "私人笔记已保存。",
		noteEmptyError:        "请填写笔记内容。",
		favoritesSectionTitle: "已收藏词条",
		favoritesEmpty:        "还没有收藏任何当前可见词条。",
		progressSectionTitle:  "进度与防剧透设置",
		spoilerSectionTitle:   "剧透保护策略",
		spoilerCurrentDesc:    "当前策略决定数据投影层向页面与工具输出的可见阶段范围，未解锁内容不会进入视图。",
		spoilerSaveBtn:        "应用剧透设置",
		spoilerSavedToast:     "防剧透设置已更新。",
		spoilerHonestTitle:    "已切回防剧透模式（重要说明）",
		spoilerHonestBody:     "系统会立即过滤后续呈现的攻略、Wiki 与工具资料；但此前不限制剧透时产生的既有聊天记录可能已包含旧内容，建议后续开启全新无剧透讨论。",

		updatesSectionTitle:    "补丁更新与核查状态",
		patchNoNews:            "暂无新缓存的官方补丁公告。",
		patchNewDetected:       "发现新的官方更新，尚未核查影响范围。",
		patchPendingFmt:        "有 %d 个可见条目待核实",
		patchVerifiedAll:       "已核实本次官方更新",
		patchLockedPendingNote: "还有未解锁阶段的待核实条目；推进进度后会自动显示，当前不剧透具体名称。",
		patchCheckBtn:          "检查影响范围",
		patchCheckedToast:      "已完成缓存补丁影响范围扫描。",
		patchMarkReviewedBtn:   "标记已核实",
		patchMarkAllBtn:        "全部标记已核实",
		patchMarkedToast:       "已更新补丁核查记录。",
		patchBadgePending:      "待核实",
		patchBadgeVerified:     "已核实",
		patchBadgeRevised:      "已修订",
		patchBadgeNew:          "有新补丁",
		patchAffectedTitle:     "受影响可见条目",
		patchNoCandidates:      "本次官方更新未命中当前可见词条。",
		patchVersionLabel:      "补丁日期 / ID",
		sourcesSectionTitle:    "参考资料与来源",
		sourcesEmpty:           "当前阶段暂无可展示的参考来源。",
		sourcePublishedFmt:     "发布于 %s",
		sourceVersionFmt:       "适用版本 %s",

		achRouteTitle:       "成就冲刺路线",
		achRoutePinnedFmt:   "已钉选 %d 项冲刺目标",
		achRouteUnknownSub:  "已保存本机钉选目标；打开游戏详情加载 Steam 真实解锁进度。",
		achRouteProgressFmt: "Steam 已解锁 %d / %d · 待完成钉选 %d 项",
		achRouteAllDone:     "当前钉选目标已全部解锁！",
		achRouteOpenGameBtn: "在游戏详情管理成就钉选",
		achRouteHiddenName:  "隐藏成就（解锁后显示）",
	}
}

func englishGuideUI() guideUIText {
	return guideUIText{
		entryButton:         "My guides / Wiki",
		hubTitle:            "My guides & Wiki",
		hubSubtitle:         "Living stage-by-stage guides and spoiler-safe Wiki stored locally for instant resume and personal notes.",
		localWorkspaceBadge: "Local workspace",
		activeGuidesFmt:     "%d living guides",
		patchAlertBadgeFmt:  "%d need patch check",
		continueSection:     "Continue reading",
		resumeLabel:         "Resume",
		noGuidesTitle:       "No living guides yet",
		noGuidesDetail:      "Pick a game below or enter a Steam AppID to create a staged local guide workspace without AI.",
		startersSection:     "Start a guide",
		starterAction:       "Set up",
		customSection:       "Start by AppID or Store URL",
		customAppIDLabel:    "Steam AppID or Store URL",
		customAppIDHint:     "e.g. 646570 or https://store.steampowered.com/app/646570/",
		customSubmitBtn:     "Continue to setup",
		invalidAppID:        "Enter a valid positive Steam AppID or Store URL.",
		accountUnavailable:  "Could not verify your Steam account. Your guides are unchanged. Check your connection and account settings, then refresh to retry.",
		migrationFailed:     "Some classic topics could not be imported. The originals are unchanged. Refresh to retry.",
		storeUnavailable:    "Local living guide storage is unavailable right now.",
		guideNotFound:       "This item is unavailable at your current spoiler progress.",
		conflictToast:       "Guide content changed elsewhere. Refresh and try again.",
		savedToast:          "Saved.",

		newGuideBadge:       "New workspace",
		newGuideSubtitle:    "Choose your current progress and spoiler boundary to initialize a local staged guide skeleton (no AI required).",
		createFormTitle:     "Initialize your living guide",
		createFormHint:      "Your choices stay local. Advance stages, adjust spoiler filters, and keep personal notes that AI revisions never overwrite.",
		stageQuestion:       "Where are you in this game?",
		presetJustStarted:   "Just getting started",
		presetMidProgress:   "Played for a while",
		presetChallenge:     "Working through a tough spot",
		presetPostGame:      "Finished, going deeper",
		spoilerQuestion:     "How much should be shown?",
		spoilerCurrentOnly:  "Current stage only",
		spoilerAllowNext:    "Hint next stage",
		spoilerUnrestricted: "No spoiler limit",
		focusGoalLabel:      "Current goal or blocker (optional)",
		focusGoalHint:       "e.g. Reached Act 2, want to map core mechanics and builds",
		createSubmitBtn:     "Create living guide",
		createdToast:        "Living guide workspace created.",

		stageOpeningTitle:   "Getting started",
		stageMidgameTitle:   "Mid-game progression",
		stageChallengeTitle: "Bosses & tough spots",
		stageEndgameTitle:   "Post-game & mastery",
		starterChapterFmt:   "%s · Active checklist",
		starterChapterBody:  "Your local living guide workspace for **%s** is ready.\n\n- Current stage: **%s**\n- Click **I reached the next stage** whenever you progress to unlock later chapters and Wiki entries.\n- Add personal notes anytime under **Notes & settings** — personal notes belong to you and are never overwritten by AI revisions.",
		starterGoalHeading:  "\n\n### Current focus\n\n%s",

		workspaceTitle:    "Living guide workspace",
		tabGuide:          "Guide",
		tabWiki:           "Wiki",
		tabBuilds:         "Builds",
		tabMine:           "Notes",
		tabUpdates:        "Updates",
		resumeCardTitle:   "Continue reading",
		currentStageLabel: "Current stage",
		stageProgressFmt:  "Stage %d of %d",
		nextStepLabel:     "Next action",
		nextStepAdvance:   "Once you clear this stage, advance in one click to unlock the next chapters and Wiki entries.",
		nextStepComplete:  "You have reached the final planned stage and can browse all unlocked entries and builds.",
		advanceStageBtn:   "I reached the next stage",
		advancedToastFmt:  "Advanced to stage: %s",
		atFinalStageToast: "Already at the final stage.",
		pinBtn:            "Pin to top",
		unpinBtn:          "Unpin",
		pinnedBadge:       "Pinned",
		chaptersTitle:     "Unlocked chapters",
		activeChapter:     "Reading",
		noChapters:        "No chapters in this stage yet.",
		linkedEntries:     "Linked Wiki entries",
		lockedStagesHint:  "Later chapters and entries are filtered at the data projection layer and excluded from this view.",
		sideSummaryTitle:  "Guide overview",
		metaStage:         "Stage",
		metaSpoiler:       "Spoiler policy",
		metaRevision:      "Revision",
		metaUpdated:       "Last revised",
		metaEntries:       "Visible entries",
		metaNotes:         "Personal notes",
		openGuidesHub:     "All living guides",

		wikiSearchTitle:    "Spoiler-safe Wiki search",
		wikiQueryLabel:     "Search titles, aliases, or rules",
		wikiQueryHint:      "Mechanic name, alias, Boss, or item keyword",
		wikiKindLabel:      "Category",
		wikiSearchBtn:      "Search",
		wikiClearBtn:       "Clear",
		wikiAllKinds:       "All",
		wikiResultsFmt:     "%d visible entries (showing %d–%d)",
		wikiEmpty:          "No Wiki entries are visible at this stage yet.",
		wikiNoMatchesFmt:   "No visible entries match %q under your spoiler settings.",
		wikiAliasesLabel:   "Aliases",
		wikiSummaryTitle:   "At a glance",
		wikiRulesTitle:     "Detailed rules & conditions",
		wikiRelatedTitle:   "Related entries & builds",
		wikiNoRelated:      "No related items are visible at your current stage.",
		wikiVerifiedFmt:    "Patch %s",
		wikiFavoriteBtn:    "Favorite",
		wikiUnfavoriteBtn:  "Unfavorite",
		wikiFavoritedBadge: "Favorited",
		wikiKinds: map[guide.Kind]string{
			guide.Mechanic:  "Mechanic",
			guide.Boss:      "Boss",
			guide.Item:      "Item",
			guide.Character: "Character",
			guide.Quest:     "Quest",
			guide.General:   "General",
		},
		wikiBuildKind: "Build",
		backToWiki:    "Back to Wiki",

		buildsSectionTitle:  "Builds & loadouts",
		buildsEmpty:         "No structured builds are unlocked for this stage yet.",
		buildIdeaLabel:      "Core idea",
		buildPriorityLabel:  "Priority",
		buildRotationLabel:  "Rotation",
		buildRequiredLabel:  "Requirements",
		buildAlternatives:   "Alternatives",
		buildWeaknesses:     "Key weaknesses",
		buildAvoidWhen:      "Avoid when",
		buildLinkedEntries:  "Linked entries",
		buildVersionLabel:   "Applicable patch",
		encountersTitle:     "Bosses & core mechanics",
		encountersEmpty:     "No Boss or Mechanic entries are unlocked yet.",
		encounterRelatedFmt: "%d related",
		tablesSectionTitle:  "Structured reference tables",
		tablesEmpty:         "No reference tables are unlocked yet.",
		tableCaptionFmt:     "%d rows (stable row IDs for targeted revisions)",
		tableLinkedJump:     "Jump to linked entry",
		tableMobileHint:     "Layered card layout enabled for compact screens.",
		buildDetailTitle:    "Build details",

		notesSectionTitle:     "Personal notes",
		notesOwnershipNotice:  "Personal notes belong to you and are never overwritten by AI revisions or guide rebuilds.",
		notesEmpty:            "No personal notes yet. Jot down tactics, reminders, or substitutions below.",
		noteAddTitle:          "Add personal note",
		noteEditTitle:         "Edit personal note",
		noteTargetLabel:       "Attach to",
		noteTargetGeneral:     "Whole guide",
		noteTargetChapterFmt:  "Chapter · %s",
		noteTargetEntryFmt:    "Entry · %s",
		noteBodyLabel:         "Note",
		noteBodyHint:          "Write your own tactics, reminders, or alternatives...",
		noteSaveBtn:           "Save note",
		noteUpdateBtn:         "Update note",
		noteCancelBtn:         "Cancel edit",
		noteEditAction:        "Edit",
		noteDetachedBadge:     "Preserved (target removed)",
		noteSavedToast:        "Personal note saved.",
		noteEmptyError:        "Enter note content before saving.",
		favoritesSectionTitle: "Favorited entries",
		favoritesEmpty:        "No favorited entries visible yet.",
		progressSectionTitle:  "Progress & spoiler settings",
		spoilerSectionTitle:   "Spoiler protection",
		spoilerCurrentDesc:    "Controls which stages enter the projected view and tools. Locked stages are excluded before rendering.",
		spoilerSaveBtn:        "Apply spoiler policy",
		spoilerSavedToast:     "Spoiler policy updated.",
		spoilerHonestTitle:    "Switched back to spoiler-safe mode",
		spoilerHonestBody:     "Future guide, Wiki, and tool views will filter locked stages immediately, but prior chat history may still contain earlier spoilers. Start a fresh spoiler-free discussion next time.",

		updatesSectionTitle:    "Patch updates & verification",
		patchNoNews:            "No new cached official patch notes.",
		patchNewDetected:       "New official update detected — impact scope not checked yet.",
		patchPendingFmt:        "%d visible items pending verification",
		patchVerifiedAll:       "Latest official update verified",
		patchLockedPendingNote: "Additional pending items exist in locked stages and will appear automatically once unlocked.",
		patchCheckBtn:          "Check impact scope",
		patchCheckedToast:      "Scanned cached official update for affected entries.",
		patchMarkReviewedBtn:   "Mark verified",
		patchMarkAllBtn:        "Verify all visible",
		patchMarkedToast:       "Patch verification updated.",
		patchBadgePending:      "Pending",
		patchBadgeVerified:     "Verified",
		patchBadgeRevised:      "Revised",
		patchBadgeNew:          "New patch",
		patchAffectedTitle:     "Affected visible entries",
		patchNoCandidates:      "No visible entries matched this official update.",
		patchVersionLabel:      "Patch date / ID",
		sourcesSectionTitle:    "Sources & references",
		sourcesEmpty:           "No sources are visible at this stage yet.",
		sourcePublishedFmt:     "Published %s",
		sourceVersionFmt:       "Version %s",

		achRouteTitle:       "Achievement route",
		achRoutePinnedFmt:   "%d pinned sprint targets",
		achRouteUnknownSub:  "Local pinned targets saved. Open game details to load real Steam unlock progress.",
		achRouteProgressFmt: "Steam unlocked %d / %d · %d pinned remaining",
		achRouteAllDone:     "All pinned targets unlocked!",
		achRouteOpenGameBtn: "Manage pins in game details",
		achRouteHiddenName:  "Hidden achievement (locked)",
	}
}

func validGuideTab(v string) bool {
	switch v {
	case guideTabGuide, guideTabWiki, guideTabBuilds, guideTabMine, guideTabUpdates:
		return true
	default:
		return false
	}
}

func normalizedGuideTab(v string) string {
	if validGuideTab(v) {
		return v
	}
	return guideTabGuide
}

func validGuideWikiKind(v string) bool {
	return v == "" || guide.Kind(v).Valid()
}

func validGuideStagePreset(v string) bool {
	switch v {
	case guidePresetJustStarted, guidePresetMidProgress, guidePresetChallenge, guidePresetPostGame:
		return true
	default:
		return false
	}
}

func validGuideSpoilerPolicy(v string) bool {
	switch guide.SpoilerPolicy(v) {
	case guide.CurrentStageOnly, guide.AllowNextStage, guide.Unrestricted:
		return true
	default:
		return false
	}
}

func (a *app) guideStore() *GuideStore {
	a.initWorkspace()
	return a.guides
}

func (a *app) guideScope(ctx context.Context, refresh bool) (workspace.Scope, error) {
	scope, _, err := a.collectionCaller(ctx, refresh)
	return scope, err
}

func guideRequestID(prefix string) string {
	var raw [6]byte
	_, _ = rand.Read(raw[:])
	return prefix + "_" + hex.EncodeToString(raw[:])
}

func (a *app) importLegacyGuide(scope workspace.Scope, appID uint32) (bool, error) {
	if a.stores.topics == nil {
		return false, nil
	}
	topic, err := a.stores.topics.Get(appID, "")
	if err != nil || topic == nil {
		return false, err
	}
	_, err = a.guideStore().ImportLegacy(*topic, scope)
	return err == nil, err
}

func (a *app) importAllLegacyGuides(scope workspace.Scope, existing []guideHubSummary) (bool, error) {
	if a.stores.topics == nil {
		return false, nil
	}
	summaries, err := a.stores.topics.List()
	if err != nil || len(summaries) == 0 {
		return false, err
	}
	saved := make(map[uint32]bool, len(existing))
	for _, item := range existing {
		saved[item.AppID] = true
	}
	var failures []error
	var changed bool
	for _, summary := range summaries {
		if saved[summary.AppID] {
			continue
		}
		imported, err := a.importLegacyGuide(scope, summary.AppID)
		if err != nil {
			failures = append(failures, err)
		}
		changed = changed || imported
	}
	return changed, errors.Join(failures...)
}

type guideHubSummary struct {
	AppID           uint32
	GameName        string
	CurrentStage    string
	StageTitle      string
	StageIndex      int
	TotalStages     int
	LastChapterID   string
	LastChapterName string
	SpoilerPolicy   guide.SpoilerPolicy
	Pinned          bool
	LastReadAt      time.Time
	UpdatedAt       time.Time
	VisibleChapters int
	VisibleEntries  int
	VisibleBuilds   int
	NotesCount      int
	PatchStatus     guidePatchStatus
	HasPatchNews    bool
}

func (a *app) listScopeGuides(scope workspace.Scope) ([]guideHubSummary, error) {
	guides, err := a.guideStore().List(scope)
	if err != nil {
		return nil, err
	}
	out := make([]guideHubSummary, 0, len(guides))
	for _, snapshot := range guides {
		book, queries := snapshot.book, snapshot.queries
		view := queries.view
		stageIdx := max(0, slices.IndexFunc(book.Stages, func(s guide.Stage) bool { return s.ID == view.CurrentStage }))
		stageTitle := stageTitleInView(view, view.CurrentStage)
		lastChap := resolveResumeChapter(view, "")
		lastChapName := ""
		if lastChap != nil {
			lastChapName = lastChap.Title
		}
		patchStatus, hasPatch := queries.LatestUpdate(a)
		visibleNotes := visiblePersonalNotes(book.PersonalNotes, view)
		out = append(out, guideHubSummary{
			AppID:           view.AppID,
			GameName:        view.GameName,
			CurrentStage:    view.CurrentStage,
			StageTitle:      stageTitle,
			StageIndex:      stageIdx,
			TotalStages:     len(book.Stages),
			LastChapterID:   view.LastChapterID,
			LastChapterName: lastChapName,
			SpoilerPolicy:   book.ReaderState.SpoilerPolicy,
			Pinned:          book.ReaderState.Pinned,
			LastReadAt:      book.ReaderState.LastReadAt,
			UpdatedAt:       book.UpdatedAt,
			VisibleChapters: len(view.Chapters),
			VisibleEntries:  len(view.Entries),
			VisibleBuilds:   len(view.Builds),
			NotesCount:      len(visibleNotes),
			PatchStatus:     patchStatus,
			HasPatchNews:    hasPatch,
		})
	}
	slices.SortFunc(out, func(left, right guideHubSummary) int {
		if left.Pinned != right.Pinned {
			if left.Pinned {
				return -1
			}
			return 1
		}
		if c := right.LastReadAt.Compare(left.LastReadAt); c != 0 {
			return c
		}
		if c := right.UpdatedAt.Compare(left.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(left.AppID, right.AppID)
	})
	return out, nil
}

func stageTitleInView(view guide.View, stageID string) string {
	for _, s := range view.Stages {
		if s.ID == stageID {
			return s.Title
		}
	}
	if len(view.Stages) > 0 {
		return view.Stages[len(view.Stages)-1].Title
	}
	return stageID
}

func resolveResumeChapter(view guide.View, requestedID string) *guide.Chapter {
	if len(view.Chapters) == 0 {
		return nil
	}
	for _, targetID := range []string{requestedID, view.LastChapterID} {
		if targetID == "" {
			continue
		}
		for i := range view.Chapters {
			if view.Chapters[i].ID == targetID {
				return &view.Chapters[i]
			}
		}
	}
	for i := range view.Chapters {
		if view.Chapters[i].Stage == view.CurrentStage {
			return &view.Chapters[i]
		}
	}
	return &view.Chapters[0]
}

func guideSpoilerLabel(gt guideUIText, policy guide.SpoilerPolicy) string {
	switch policy {
	case guide.AllowNextStage:
		return gt.spoilerAllowNext
	case guide.Unrestricted:
		return gt.spoilerUnrestricted
	default:
		return gt.spoilerCurrentOnly
	}
}

func guideSpoilerTone(policy guide.SpoilerPolicy) string {
	switch policy {
	case guide.Unrestricted:
		return wire.ToneCaution
	default:
		return wire.TonePositive
	}
}

func guideUnavailablePage(t *text, gt guideUIText, st pageState, message string) *wire.View {
	return &wire.View{
		Title: gt.hubTitle,
		State: ext.EncodeState(st),
		Sections: []wire.Section{{
			Link:  &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
			Items: []wire.Component{emptyWithIcon(message, wire.NavIconWarning), button(t.refresh, "refresh")},
		}},
	}
}

func (a *app) guideWorkspacePage(ctx context.Context, d *steamData, t *text, st pageState, refresh bool) *wire.View {
	gt := guideTextFor(t)
	scope, err := a.guideScope(ctx, refresh)
	if err != nil {
		return guideUnavailablePage(t, gt, st, gt.accountUnavailable)
	}
	if st.GuideHub {
		return a.guideHubPage(d, t, gt, scope, st)
	}
	if st.GuideAppID != 0 {
		ref, err := guideRef(scope, st.GuideAppID)
		if err != nil {
			return guideUnavailablePage(t, gt, st, gt.invalidAppID)
		}
		book, _, err := a.guideStore().Read(scope, ref)
		if errors.Is(err, workspace.ErrNotFound) {
			imported, importErr := a.importLegacyGuide(scope, st.GuideAppID)
			if importErr != nil {
				return guideUnavailablePage(t, gt, st, gt.migrationFailed)
			}
			if !imported {
				return a.guideCreatePage(ctx, d, t, gt, st)
			}
			book, _, err = a.guideStore().Read(scope, ref)
		}
		if err != nil {
			return guideUnavailablePage(t, gt, st, gt.storeUnavailable)
		}
		queries := queriesForGuide(book)
		if st.GuideEntryID != "" {
			return a.guideEntryDetailPage(ctx, d, t, gt, queries, book, st)
		}
		if st.GuideBuildID != "" {
			return a.guideBuildDetailPage(ctx, d, t, gt, queries, book, st)
		}
		return a.guideDetailPage(ctx, d, t, gt, queries, book, st)
	}
	return a.guideHubPage(d, t, gt, scope, st)
}

func (a *app) guideHubPage(d *steamData, t *text, gt guideUIText, scope workspace.Scope, st pageState) *wire.View {
	epoch := d.cache.disk.Generation()
	guides, err := a.listScopeGuides(scope)
	if err != nil {
		return guideUnavailablePage(t, gt, st, gt.storeUnavailable)
	}
	changed, importErr := a.importAllLegacyGuides(scope, guides)
	if changed {
		guides, err = a.listScopeGuides(scope)
		if err != nil {
			return guideUnavailablePage(t, gt, st, gt.storeUnavailable)
		}
	}

	patchAlerts := 0
	savedIDs := make(map[uint32]bool, len(guides))
	var artworkIDs []uint32
	for _, item := range guides {
		savedIDs[item.AppID] = true
		artworkIDs = append(artworkIDs, item.AppID)
		if item.HasPatchNews && !item.PatchStatus.Complete {
			patchAlerts++
		}
	}

	badges := []wire.Badge{{Text: gt.localWorkspaceBadge, Tone: wire.TonePositive}}
	if len(guides) > 0 {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf(gt.activeGuidesFmt, len(guides)), Color: "blue"})
	}
	if patchAlerts > 0 {
		badges = append(badges, wire.Badge{Text: fmt.Sprintf(gt.patchAlertBadgeFmt, patchAlerts), Tone: wire.ToneCaution})
	}

	sections := []wire.Section{{
		Key:  "guides-hub-intro",
		Span: wire.SectionSpanFull,
		Link: &wire.SectionLink{Title: t.back, Action: wire.Action{ID: "back"}},
		Items: []wire.Component{{
			Type:     wire.ComponentHeader,
			Key:      "guides-hub-header",
			Title:    gt.hubTitle,
			Subtitle: gt.hubSubtitle,
			Badges:   badges,
		}},
	}}
	if importErr != nil {
		sections = append(sections, wire.Section{
			Key:   "guides-import-warning",
			Link:  &wire.SectionLink{Title: t.refresh, Action: wire.Action{ID: "refresh"}},
			Items: []wire.Component{emptyWithIcon(gt.migrationFailed, wire.NavIconWarning)},
		})
	}

	if len(guides) > 0 {
		rows := make([]wire.Component, 0, len(guides))
		for _, item := range guides {
			id := appIDText(item.AppID)
			gameTitle := a.resolveTopicGameTitle(t, item.AppID, item.GameName)
			subParts := []string{item.StageTitle}
			if item.LastChapterName != "" {
				subParts = append(subParts, gt.resumeLabel+" · "+truncateRunes(item.LastChapterName, 48))
			}
			subParts = append(subParts, guideSpoilerLabel(gt, item.SpoilerPolicy))
			row := wire.Component{
				Type:      wire.ComponentRow,
				Key:       "guide-hub-item-" + id,
				Title:     truncateRunes(gameTitle, 80),
				Subtitle:  truncateRunes(strings.Join(subParts, " · "), 160),
				Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(item.AppID), Aspect: wire.ThumbnailAspectWide},
				Action:    &wire.Action{ID: guideOpenPrefix + id},
			}
			switch {
			case item.HasPatchNews && len(item.PatchStatus.Pending) > 0:
				row.Badge = &wire.Badge{Text: fmt.Sprintf("%s %d", gt.patchBadgePending, len(item.PatchStatus.Pending)), Tone: wire.ToneCaution}
			case item.HasPatchNews && !item.PatchStatus.Complete:
				row.Badge = &wire.Badge{Text: gt.patchBadgeNew, Tone: wire.ToneCaution}
			case item.Pinned:
				row.Badge = &wire.Badge{Text: gt.pinnedBadge, Tone: wire.TonePositive}
			default:
				row.Value = fmt.Sprintf("%d/%d", item.StageIndex+1, max(1, item.TotalStages))
			}
			rows = append(rows, row)
		}
		sections = append(sections, wire.Section{
			Key:       "guides-hub-active",
			Title:     gt.continueSection,
			Icon:      wire.NavIconDoc,
			IconColor: "blue",
			Span:      wire.SectionSpanFull,
			Columns:   2,
			Items:     rows,
		})
	} else {
		sections = append(sections, wire.Section{
			Key:  "guides-hub-empty",
			Span: wire.SectionSpanFull,
			Items: []wire.Component{{
				Type:   wire.ComponentEmpty,
				Key:    "guides-hub-empty-state",
				Title:  gt.noGuidesTitle,
				Detail: gt.noGuidesDetail,
				Icon:   wire.NavIconDoc,
			}},
		})
	}

	starters := d.cachedTopicStarters(guideHubStarterLimit, savedIDs)
	starterItems := make([]wire.Component, 0, len(starters)+len(topicShowcaseGames))
	seenStarter := make(map[uint32]bool, len(savedIDs)+len(starters))
	for _, g := range starters {
		if g.AppID == 0 || savedIDs[g.AppID] || seenStarter[g.AppID] {
			continue
		}
		seenStarter[g.AppID] = true
		artworkIDs = append(artworkIDs, g.AppID)
		id := appIDText(g.AppID)
		starterItems = append(starterItems, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "guide-starter-" + id,
			Title:     truncateRunes(t.gameName(g.AppID, g.Name), 80),
			Subtitle:  t.totalTime + " · " + t.playtime(uint64(g.PlaytimeForever)),
			Value:     gt.starterAction,
			Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(g.AppID), Aspect: wire.ThumbnailAspectWide},
			Action:    &wire.Action{ID: guideOpenPrefix + id},
		})
	}
	if len(starterItems) < 3 {
		for _, sc := range topicShowcaseGames {
			if savedIDs[sc.appID] || seenStarter[sc.appID] {
				continue
			}
			seenStarter[sc.appID] = true
			artworkIDs = append(artworkIDs, sc.appID)
			id := appIDText(sc.appID)
			starterItems = append(starterItems, wire.Component{
				Type:      wire.ComponentRow,
				Key:       "guide-starter-" + id,
				Title:     showcaseGameName(t, sc),
				Subtitle:  gt.newGuideBadge,
				Value:     gt.starterAction,
				Thumbnail: &wire.Thumbnail{Ref: appCapsuleRef(sc.appID), Aspect: wire.ThumbnailAspectWide},
				Action:    &wire.Action{ID: guideOpenPrefix + id},
			})
		}
	}
	if len(starterItems) > 0 {
		sections = append(sections, wire.Section{
			Key:       "guides-hub-starters",
			Title:     gt.startersSection,
			Icon:      wire.NavIconStar,
			IconColor: "amber",
			Columns:   2,
			Items:     starterItems,
		})
	}

	sections = append(sections, wire.Section{
		Key:   "guides-hub-custom",
		Title: gt.customSection,
		Icon:  wire.NavIconSearch,
		Items: []wire.Component{
			{
				Type:        wire.ComponentField,
				Key:         "guide-custom-appid",
				Kind:        wire.FieldKindText,
				Name:        guideCustomAppIDField,
				Label:       gt.customAppIDLabel,
				Placeholder: gt.customAppIDHint,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "guide-custom-submit",
				Title:  gt.customSubmitBtn,
				Action: &wire.Action{ID: guideStartCustomAction, Submit: true},
			},
		},
	})

	if a.images != nil && len(artworkIDs) > 0 {
		a.images.prewarmArtwork(artworkIDs, epoch)
	}
	return &wire.View{
		Title:    gt.hubTitle,
		Layout:   wire.LayoutColumns,
		State:    ext.EncodeState(st),
		Sections: sections,
	}
}

func (a *app) guideCreatePage(ctx context.Context, d *steamData, t *text, gt guideUIText, st pageState) *wire.View {
	meta := uiReqMetaFrom(ctx)
	id := appIDText(st.GuideAppID)
	title := a.resolveTopicGameTitle(t, st.GuideAppID, "")
	ownedGame, ownedFrom, isOwned := d.cachedOwnedGame(st.GuideAppID)

	badges := []wire.Badge{{Text: gt.newGuideBadge, Color: "blue"}}
	var headerFacts []wire.Fact
	if isOwned {
		badges = append(badges, wire.Badge{Text: t.topics.inLibraryBadge, Tone: wire.TonePositive})
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconClock,
			Label: t.topics.playtimeLabel,
			Value: t.playtime(uint64(ownedGame.PlaytimeForever)),
		})
	}

	defaultPreset := guidePresetJustStarted
	if isOwned && ownedGame.PlaytimeForever >= 600 {
		defaultPreset = guidePresetMidProgress
	}

	mainSections := []wire.Section{{
		Key:       "guide-create-form",
		Title:     gt.createFormTitle,
		Icon:      wire.NavIconDoc,
		IconColor: "blue",
		Footer:    gt.createFormHint,
		Items: []wire.Component{
			{
				Type:  wire.ComponentField,
				Key:   "guide-create-stage",
				Kind:  wire.FieldKindChoice,
				Name:  guideStagePresetField,
				Label: gt.stageQuestion,
				Value: defaultPreset,
				Choices: []wire.Choice{
					{Value: guidePresetJustStarted, Title: gt.presetJustStarted},
					{Value: guidePresetMidProgress, Title: gt.presetMidProgress},
					{Value: guidePresetChallenge, Title: gt.presetChallenge},
					{Value: guidePresetPostGame, Title: gt.presetPostGame},
				},
			},
			{
				Type:  wire.ComponentField,
				Key:   "guide-create-spoiler",
				Kind:  wire.FieldKindChoice,
				Name:  guideSpoilerField,
				Label: gt.spoilerQuestion,
				Value: string(guide.CurrentStageOnly),
				Choices: []wire.Choice{
					{Value: string(guide.CurrentStageOnly), Title: gt.spoilerCurrentOnly},
					{Value: string(guide.AllowNextStage), Title: gt.spoilerAllowNext},
					{Value: string(guide.Unrestricted), Title: gt.spoilerUnrestricted},
				},
			},
			{
				Type:        wire.ComponentField,
				Key:         "guide-create-goal",
				Kind:        wire.FieldKindText,
				Name:        guideFocusGoalField,
				Label:       gt.focusGoalLabel,
				Placeholder: gt.focusGoalHint,
			},
			{
				Type:   wire.ComponentButton,
				Key:    "guide-create-submit",
				Title:  gt.createSubmitBtn,
				Action: &wire.Action{ID: guideCreateSubmitAction, Submit: true},
			},
		},
	}}

	var sideFacts []wire.Component
	if isOwned {
		sideFacts = append(sideFacts, detailMetaRow("guide-create-playtime-"+id, t.topics.playtimeLabel, t.playtime(uint64(ownedGame.PlaytimeForever)), wire.NavIconClock))
	}
	sideFacts = append(sideFacts, detailMetaRow("guide-create-mode-"+id, gt.metaSpoiler, gt.spoilerCurrentOnly, wire.NavIconLock))

	sideLinks := []wire.Component{
		detailActionRow("guide-create-store-"+id, t.storeUI.openStorePageBtn, "", wire.NavIconTag, "green", openStorePagePrefix+id),
	}
	if isOwned {
		sideLinks = append(sideLinks, detailActionRow("guide-create-game-"+id, t.topics.landingPlaytimeTitle, "", wire.NavIconClock, "indigo", ownedFrom+"-game-"+id))
	}
	sideLinks = append(sideLinks, detailActionRow("guide-create-hub", gt.openGuidesHub, "", wire.NavIconList, "blue", guideHubAction))

	identity := gameDetailIdentity{
		AppID:        st.GuideAppID,
		Title:        title,
		Subtitle:     gt.newGuideSubtitle,
		Badges:       badges,
		Facts:        headerFacts,
		BackTitle:    t.back,
		SectionKey:   "guide-create-overview",
		SectionTitle: gt.workspaceTitle,
		SectionIcon:  wire.NavIconDoc,
		HeaderKey:    "guide-create-header-" + id,
	}
	sideSpec := gameDetailSideSpec{
		Key:      "guide-create-side",
		Title:    gt.sideSummaryTitle,
		Icon:     wire.NavIconInfo,
		AppID:    st.GuideAppID,
		CoverKey: "guide-cover-" + id,
		CoverAlt: title,
		Facts:    sideFacts,
		Links:    sideLinks,
	}

	if a.images != nil {
		a.images.prewarmArtwork([]uint32{st.GuideAppID}, d.cache.disk.Generation())
	}
	return buildGameDetailView(t, meta, identity, mainSections, sideSpec, ext.EncodeState(st), nil)
}

func buildGuideSkeleton(appID uint32, gameName string, preset string, policy guide.SpoilerPolicy, goal string, gt guideUIText, now time.Time) guide.Guide {
	stages := []guide.Stage{
		{ID: "opening", Title: gt.stageOpeningTitle},
		{ID: "midgame", Title: gt.stageMidgameTitle},
		{ID: "challenge", Title: gt.stageChallengeTitle},
		{ID: "endgame", Title: gt.stageEndgameTitle},
	}
	currentStage := "opening"
	stageTitle := gt.stageOpeningTitle
	switch preset {
	case guidePresetMidProgress:
		currentStage, stageTitle = "midgame", gt.stageMidgameTitle
	case guidePresetChallenge:
		currentStage, stageTitle = "challenge", gt.stageChallengeTitle
	case guidePresetPostGame:
		currentStage, stageTitle = "endgame", gt.stageEndgameTitle
	}
	if !validGuideSpoilerPolicy(string(policy)) {
		policy = guide.CurrentStageOnly
	}
	chapterID := "chap-" + currentStage
	body := fmt.Sprintf(gt.starterChapterBody, gameName, stageTitle)
	goal = cleanText(goal, guideMaxGoalRunes)
	if goal != "" {
		body += fmt.Sprintf(gt.starterGoalHeading, goal)
	}
	nowUTC := now.UTC()
	book := guide.Guide{
		AppID:     appID,
		GameName:  cleanText(gameName, 160),
		Revision:  1,
		UpdatedAt: nowUTC,
		Content: guide.Content{
			Stages: stages,
			Chapters: []guide.Chapter{{
				ID:        chapterID,
				Stage:     currentStage,
				Kind:      "guide",
				Title:     truncateRunes(fmt.Sprintf(gt.starterChapterFmt, stageTitle), 160),
				Body:      body,
				UpdatedAt: nowUTC,
			}},
		},
		ReaderState: guide.ReaderState{
			CurrentStage:  currentStage,
			SpoilerPolicy: policy,
			LastChapterID: chapterID,
			LastReadAt:    nowUTC,
		},
	}
	if goal != "" {
		book.PersonalNotes = []guide.PersonalNote{{
			ID:        "note-initial-goal",
			ChapterID: chapterID,
			Body:      goal,
		}}
	}
	return book
}

func (a *app) guideDetailPage(ctx context.Context, d *steamData, t *text, gt guideUIText, queries guideQueries, book guide.Guide, st pageState) *wire.View {
	meta := uiReqMetaFrom(ctx)
	viewData := queries.view
	id := appIDText(viewData.AppID)
	title := a.resolveTopicGameTitle(t, viewData.AppID, viewData.GameName)
	ownedGame, ownedFrom, isOwned := d.cachedOwnedGame(viewData.AppID)

	subTab := normalizedGuideTab(st.GuideTab)
	if st.GuideSpoilerNotice && st.GuideTab == "" {
		subTab = guideTabMine
	}
	st.GuideTab = subTab
	if subTab != guideTabMine {
		st.GuideSpoilerNotice = false
	}

	stageIdx := max(0, slices.IndexFunc(book.Stages, func(s guide.Stage) bool { return s.ID == viewData.CurrentStage }))
	totalStages := max(1, len(book.Stages))
	hasNextStage := stageIdx < totalStages-1
	hasLockedStages := len(viewData.Stages) < totalStages
	stageTitle := stageTitleInView(viewData, viewData.CurrentStage)
	activeChap := resolveResumeChapter(viewData, st.GuideChapterID)
	if activeChap != nil {
		st.GuideChapterID = activeChap.ID
	}

	patchStatus, hasPatchNews := queries.LatestUpdate(a)
	entryPatchState := guideEntryPatchStates(queries, viewData)
	visibleNotes := visiblePersonalNotes(book.PersonalNotes, viewData)

	badges := []wire.Badge{
		{Text: stageTitle, Color: "blue"},
		{Text: guideSpoilerLabel(gt, book.ReaderState.SpoilerPolicy), Tone: guideSpoilerTone(book.ReaderState.SpoilerPolicy)},
	}
	if book.ReaderState.Pinned {
		badges = append(badges, wire.Badge{Text: gt.pinnedBadge, Tone: wire.TonePositive})
	}
	if patchBadge := guideHeaderPatchBadge(gt, patchStatus, hasPatchNews); patchBadge != nil {
		badges = append(badges, *patchBadge)
	}

	headerFacts := []wire.Fact{
		{Icon: wire.NavIconGauge, Label: gt.currentStageLabel, Value: fmt.Sprintf(gt.stageProgressFmt, stageIdx+1, totalStages)},
		{Icon: wire.NavIconFile, Label: gt.metaEntries, Value: strconv.Itoa(len(viewData.Entries))},
		{Icon: wire.NavIconEdit, Label: gt.metaNotes, Value: strconv.Itoa(len(visibleNotes))},
	}
	if isOwned {
		headerFacts = append(headerFacts, wire.Fact{
			Icon:  wire.NavIconClock,
			Label: t.topics.playtimeLabel,
			Value: t.playtime(uint64(ownedGame.PlaytimeForever)),
		})
	}

	// Primary Resume + Next Action Card right in the header extras
	headerExtras := []wire.Component{workspaceRow(t, guideDiscussAction)}
	pinTitle := gt.pinBtn
	if book.ReaderState.Pinned {
		pinTitle = gt.unpinBtn
	}
	if activeChap != nil {
		resumeSub := stageTitle
		if hasNextStage {
			resumeSub += " · " + gt.nextStepAdvance
		} else {
			resumeSub += " · " + gt.nextStepComplete
		}
		headerExtras = append(headerExtras, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "guide-resume-card-" + id,
			Title:     truncateRunes(gt.resumeCardTitle+" · "+activeChap.Title, 120),
			Subtitle:  truncateRunes(resumeSub, 180),
			Icon:      wire.NavIconPlay,
			IconColor: "blue",
			Badge:     &wire.Badge{Text: gt.activeChapter, Tone: wire.TonePositive},
			Action:    &wire.Action{ID: guideChapterSelectPrefix + activeChap.ID},
		})
	}
	if hasNextStage {
		headerExtras = append(headerExtras, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "guide-stage-advance",
			Title:  gt.advanceStageBtn,
			Action: &wire.Action{ID: guideStageAdvanceAction},
		})
	}

	// Build each of the 5 tab section groups strictly from spoiler-safe projected data
	guideSecs := a.guideReadingSections(gt, viewData, book, activeChap, stageIdx, totalStages, hasLockedStages, entryPatchState)
	if achRoute := a.guideAchievementRouteSection(d, t, gt, viewData.AppID, ownedFrom, isOwned); achRoute != nil {
		guideSecs = append(guideSecs, *achRoute)
	}
	wikiSecs := a.guideWikiSections(t, gt, queries, book, st, entryPatchState, meta.supportsLocalVisible())
	buildSecs := a.guideBuildsAndTablesSections(gt, queries, meta, entryPatchState)
	mineSecs := a.guideMineSections(gt, viewData, book, st, stageIdx, totalStages, hasNextStage)
	// Clear the one-shot honest spoiler warning after rendering it once so
	// v15 local tab switches and subsequent actions are never hijacked back
	// to the Mine tab.
	st.GuideSpoilerNotice = false
	updateSecs := a.guideUpdatesAndSourcesSections(gt, queries, book, patchStatus, hasPatchNews, entryPatchState)

	// Side pane (desktop split) / footer metadata (mobile stack)
	ratio := float64(stageIdx+1) / float64(totalStages)
	sideFacts := []wire.Component{
		{
			Type:   wire.ComponentProgress,
			Key:    "guide-side-progress-" + id,
			Label:  stageTitle,
			Ratio:  pluginkit.Ratio(ratio),
			Detail: fmt.Sprintf(gt.stageProgressFmt, stageIdx+1, totalStages),
		},
		detailMetaRow("guide-side-spoiler-"+id, gt.metaSpoiler, guideSpoilerLabel(gt, book.ReaderState.SpoilerPolicy), wire.NavIconLock),
		detailMetaRow("guide-side-rev-"+id, gt.metaRevision, fmt.Sprintf("r%d", viewData.Revision), wire.NavIconInfo),
	}
	if !book.UpdatedAt.IsZero() {
		sideFacts = append(sideFacts, detailMetaRow("guide-side-updated-"+id, gt.metaUpdated, book.UpdatedAt.UTC().Format(time.DateOnly), wire.NavIconCalendar))
	}
	sideLinks := []wire.Component{
		detailActionRow("guide-pin-toggle", pinTitle, "", wire.NavIconStar, "amber", guidePinToggleAction),
		detailActionRow("guide-side-hub-"+id, gt.openGuidesHub, "", wire.NavIconList, "blue", guideHubAction),
		detailActionRow("guide-side-store-"+id, t.storeUI.openStorePageBtn, "", wire.NavIconTag, "green", openStorePagePrefix+id),
	}
	if isOwned {
		sideLinks = append(sideLinks, detailActionRow("guide-side-game-"+id, t.topics.landingPlaytimeTitle, "", wire.NavIconClock, "indigo", ownedFrom+"-game-"+id))
	}

	var mainSections []wire.Section
	var model *wire.DataModel
	useLocalTabs := false

	if meta.supportsLocalVisible() {
		visGuide := withSectionVisible(guideSecs, modelEqExpr(guideTabModelKey, guideTabGuide))
		visWiki := withSectionVisible(wikiSecs, modelEqExpr(guideTabModelKey, guideTabWiki))
		visBuilds := withSectionVisible(buildSecs, modelEqExpr(guideTabModelKey, guideTabBuilds))
		visMine := withSectionVisible(mineSecs, modelEqExpr(guideTabModelKey, guideTabMine))
		visUpdates := withSectionVisible(updateSecs, modelEqExpr(guideTabModelKey, guideTabUpdates))

		totalItems := len(headerExtras) + 2 + len(sideFacts) + len(sideLinks) +
			countWireSectionItems(visGuide) +
			countWireSectionItems(visWiki) +
			countWireSectionItems(visBuilds) +
			countWireSectionItems(visMine) +
			countWireSectionItems(visUpdates)

		if totalItems <= v15LocalMultiTabItemBudget {
			useLocalTabs = true
			headerExtras = append(headerExtras, pillsControlBar(
				"guide-subview",
				guideTabModelKey,
				"",
				[]wire.ControlBarOption{
					pillOption(gt.tabGuide, guideTabGuide),
					pillOption(gt.tabWiki, guideTabWiki),
					pillOption(gt.tabBuilds, guideTabBuilds),
					pillOption(gt.tabMine, guideTabMine),
					pillOption(gt.tabUpdates, guideTabUpdates),
				},
			))
			mainSections = append(mainSections, visGuide...)
			mainSections = append(mainSections, visWiki...)
			mainSections = append(mainSections, visBuilds...)
			mainSections = append(mainSections, visMine...)
			mainSections = append(mainSections, visUpdates...)
			model = stringDataModel(map[string]string{guideTabModelKey: subTab})
			// Preserve active v15 tab across server actions.
			tabBind := detailTabBindings(model)
			for i := range sideLinks {
				if sideLinks[i].Key == "guide-pin-toggle" && sideLinks[i].Action != nil {
					sideLinks[i].Action.ValueBindings = tabBind
				}
			}
		}
	}

	if !useLocalTabs {
		headerExtras = append(headerExtras, wire.Component{
			Type:   wire.ComponentSegmented,
			Key:    "guide-subview",
			Name:   guideTabField,
			Value:  subTab,
			Action: &wire.Action{ID: guideTabAction},
			Choices: []wire.Choice{
				{Value: guideTabGuide, Title: gt.tabGuide},
				{Value: guideTabWiki, Title: gt.tabWiki},
				{Value: guideTabBuilds, Title: gt.tabBuilds},
				{Value: guideTabMine, Title: gt.tabMine},
				{Value: guideTabUpdates, Title: gt.tabUpdates},
			},
		})
		switch subTab {
		case guideTabWiki:
			mainSections = append(mainSections, wikiSecs...)
		case guideTabBuilds:
			mainSections = append(mainSections, buildSecs...)
		case guideTabMine:
			mainSections = append(mainSections, mineSecs...)
		case guideTabUpdates:
			mainSections = append(mainSections, updateSecs...)
		default:
			mainSections = append(mainSections, guideSecs...)
		}
	}

	subtitle := strings.TrimSpace(book.Subtitle)
	if subtitle == "" {
		subtitle = fmt.Sprintf("%s · %s", stageTitle, guideSpoilerLabel(gt, book.ReaderState.SpoilerPolicy))
	}

	identity := gameDetailIdentity{
		AppID:        viewData.AppID,
		Title:        title,
		Subtitle:     subtitle,
		Badges:       badges,
		Facts:        headerFacts,
		BackTitle:    t.back,
		SectionKey:   "guide-overview",
		SectionTitle: gt.workspaceTitle,
		SectionIcon:  wire.NavIconDoc,
		HeaderKey:    "guide-header-" + id,
		ExtraItems:   headerExtras,
	}
	sideSpec := gameDetailSideSpec{
		Key:      "guide-side-info",
		Title:    gt.sideSummaryTitle,
		Icon:     wire.NavIconInfo,
		AppID:    viewData.AppID,
		CoverKey: "guide-cover-" + id,
		CoverAlt: title,
		Facts:    sideFacts,
		Links:    sideLinks,
	}

	if a.images != nil {
		a.images.prewarmArtwork([]uint32{viewData.AppID}, d.cache.disk.Generation())
	}
	return buildGameDetailView(t, meta, identity, mainSections, sideSpec, ext.EncodeState(st), model)
}

func (a *app) countLocalGuides(d *steamData) int {
	if a == nil || d == nil {
		return 0
	}
	scope, _, ok := d.collectionScopeLocal()
	if !ok {
		return 0
	}
	guides, _ := a.guideStore().List(scope)
	return len(guides)
}

func (a *app) guideAchievementRouteSection(d *steamData, t *text, gt guideUIText, appID uint32, ownedFrom string, isOwned bool) *wire.Section {
	if a == nil || d == nil || appID == 0 || d.backlog == nil {
		return nil
	}
	_, account, ok := d.collectionScopeLocal()
	if !ok || !validSteamID(account) {
		return nil
	}
	entry, _, err := d.backlog.Get(account, appID)
	if err != nil || len(entry.PinnedAchievements) == 0 {
		return nil
	}
	id := appIDText(appID)
	var states map[string]achievementState
	if a.workspaceProfile(account) {
		history := d.hunter.Peek(account+"/"+id, achievementsTTL)
		states = achievementPersonalRead{legacy: history}.states()
	}
	items := make([]wire.Component, 0, len(entry.PinnedAchievements)+3)
	if len(states) == 0 {
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       "guide-ach-route-unknown",
			Title:     fmt.Sprintf(gt.achRoutePinnedFmt, len(entry.PinnedAchievements)),
			Subtitle:  gt.achRouteUnknownSub,
			Icon:      wire.NavIconStar,
			IconColor: wire.ColorAmber,
			Badge:     &wire.Badge{Text: t.achDetail.pinned, Tone: wire.ToneCaution},
		})
	} else {
		unlocked := unlockedCount(states)
		total := len(states)
		active := pendingAchievementPins(entry.PinnedAchievements, states)
		ratio := float64(unlocked) / float64(max(1, total))
		tone := wire.ToneNeutral
		if ratio >= 0.75 || len(active) == 0 {
			tone = wire.TonePositive
		}
		detail := fmt.Sprintf(gt.achRouteProgressFmt, unlocked, total, len(active))
		if len(active) == 0 {
			detail = gt.achRouteAllDone
		}
		items = append(items, wire.Component{
			Type:   wire.ComponentProgress,
			Key:    "guide-ach-route-progress",
			Style:  wire.ProgressStyleBar,
			Label:  t.achievements,
			Value:  fmt.Sprintf("%d / %d", unlocked, total),
			Ratio:  pluginkit.Ratio(ratio),
			Detail: detail,
			Tone:   tone,
		})
		schema := a.publicData.schemas.Peek(id+"/"+t.storeLanguage, profileTTL)
		for idx, pinID := range active {
			ranked := a.client.rankedAchievement(pinID, nil, 0, schema)
			title := ranked.Name
			if title == "" {
				title = gt.achRouteHiddenName
			}
			row := wire.Component{
				Type:      wire.ComponentRow,
				Key:       fmt.Sprintf("guide-ach-pin-%d", idx),
				Title:     truncateRunes(title, 100),
				Icon:      wire.NavIconStar,
				IconColor: wire.ColorAmber,
				Badge:     &wire.Badge{Text: t.achDetail.pinned, Tone: wire.TonePositive},
			}
			if ranked.Hidden != nil && *ranked.Hidden {
				row.Icon = wire.NavIconLock
				row.IconColor = wire.ColorGray
				row.Subtitle = t.achDetail.hiddenDetail
			} else if ranked.Description != "" {
				row.Subtitle = truncateRunes(ranked.Description, 140)
			}
			items = append(items, row)
		}
	}
	if isOwned {
		items = append(items, detailActionRow("guide-ach-open-game-"+id, gt.achRouteOpenGameBtn, "", wire.NavIconStar, wire.ColorAmber, ownedFrom+"-game-"+id))
	}
	return &wire.Section{
		Key:       "guide-achievement-route",
		Title:     gt.achRouteTitle,
		Icon:      wire.NavIconStar,
		IconColor: wire.ColorAmber,
		Items:     items,
	}
}

func (a *app) guideReadingSections(
	gt guideUIText,
	viewData guide.View,
	book guide.Guide,
	activeChap *guide.Chapter,
	_ int,
	_ int,
	hasLockedStages bool,
	entryPatchState map[string]guidePatchBadgeKind,
) []wire.Section {
	var out []wire.Section
	if len(viewData.Chapters) == 0 || activeChap == nil {
		return []wire.Section{{
			Key:   "guide-chapters-empty",
			Title: gt.tabGuide,
			Icon:  wire.NavIconDoc,
			Items: []wire.Component{emptyWithIcon(gt.noChapters, wire.NavIconDoc)},
		}}
	}

	// Active chapter body first for instant reading comfort
	chapFooter := stageTitleInView(viewData, activeChap.Stage)
	if !activeChap.UpdatedAt.IsZero() {
		chapFooter = joinText(chapFooter, "· "+activeChap.UpdatedAt.UTC().Format(time.DateOnly))
	}
	bodyItems := []wire.Component{
		safeStoreMarkdown("guide-chapter-md-"+activeChap.ID, activeChap.Body),
	}
	out = append(out, wire.Section{
		Key:    "guide-chapter-body",
		Title:  truncateRunes(activeChap.Title, 120),
		Icon:   wire.NavIconDoc,
		Footer: chapFooter,
		Items:  bodyItems,
	})

	// Linked visible entries in this chapter
	if len(activeChap.EntryIDs) > 0 {
		entryMap := indexVisibleEntries(viewData.Entries)
		linkedRows := make([]wire.Component, 0, len(activeChap.EntryIDs))
		for _, eid := range activeChap.EntryIDs {
			entry, ok := entryMap[eid]
			if !ok {
				continue
			}
			linkedRows = append(linkedRows, guideEntryRow(gt, entry, book.ReaderState.FavoriteIDs, entryPatchState[entry.ID], "chap-link-"))
		}
		if len(linkedRows) > 0 {
			out = append(out, wire.Section{
				Key:     "guide-chapter-linked",
				Title:   gt.linkedEntries,
				Icon:    wire.NavIconBolt,
				Columns: 2,
				Items:   linkedRows,
			})
		}
	}

	// Chapter directory (unlocked chapters only!)
	if len(viewData.Chapters) > 1 || hasLockedStages {
		pickerItems := make([]wire.Component, 0, len(viewData.Chapters))
		for _, chap := range viewData.Chapters {
			row := wire.Component{
				Type:      wire.ComponentRow,
				Key:       "guide-chap-pick-" + chap.ID,
				Title:     truncateRunes(chap.Title, 120),
				Value:     stageTitleInView(viewData, chap.Stage),
				Icon:      wire.NavIconDoc,
				IconColor: "blue",
				Action:    &wire.Action{ID: guideChapterSelectPrefix + chap.ID},
			}
			if chap.ID == activeChap.ID {
				row.Badge = &wire.Badge{Text: gt.activeChapter, Tone: wire.TonePositive}
			}
			pickerItems = append(pickerItems, row)
		}
		dirSec := wire.Section{
			Key:     "guide-chapters-dir",
			Title:   gt.chaptersTitle,
			Icon:    wire.NavIconList,
			Columns: 2,
			Items:   pickerItems,
		}
		if hasLockedStages {
			dirSec.Footer = gt.lockedStagesHint
		}
		out = append(out, dirSec)
	}

	return out
}

func (a *app) handleGuideAction(ctx context.Context, r *ext.UIRequest, t *text, st *pageState) (*wire.ActionResult, bool, error) {
	if r.Action == guideHubAction {
		return pushPage(pageState{GuideHub: true}), true, nil
	}
	if !strings.HasPrefix(r.Action, "guide-") {
		return nil, false, nil
	}
	if rawID, ok := strings.CutPrefix(r.Action, guideOpenPrefix); ok {
		id, parseErr := strconv.ParseUint(rawID, 10, 32)
		if parseErr != nil || id == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		return pushPage(pageState{GuideAppID: uint32(id)}), true, nil
	}
	gt := guideTextFor(t)
	scope, err := a.guideScope(ctx, false)
	if err != nil {
		return nil, true, &ext.Error{Code: "unavailable", Message: gt.accountUnavailable}
	}

	switch r.Action {
	case guideDiscussAction:
		ref, err := guideRef(scope, st.GuideAppID)
		if err != nil || st.GuideBuildID != "" {
			return nil, true, invalid(t.invalidAction)
		}
		queries, err := a.guideStore().Queries(scope, ref)
		if err != nil {
			return nil, true, invalid(t.invalidAction)
		}
		focus := "summary"
		if st.GuideEntryID != "" {
			if _, err := queries.Entry(st.GuideEntryID); err != nil {
				return nil, true, invalid(t.invalidAction)
			}
			focus = guideEntryKey("wiki", st.GuideEntryID)
		} else if st.GuideChapterID != "" && normalizedGuideTab(st.GuideTab) == guideTabGuide {
			if _, err := queries.Chapter(st.GuideChapterID); err != nil {
				return nil, true, invalid(t.invalidAction)
			}
			focus = guideEntryKey("chapter", st.GuideChapterID)
		}
		return a.openWorkspace(r, ref, workspace.ObjectID(focus))
	case guideStartCustomAction:
		if !st.GuideHub {
			return nil, true, invalid(t.invalidAction)
		}
		appID, ok := parseTopicAppIDInput(r.Values[guideCustomAppIDField])
		if !ok {
			return nil, true, invalid(gt.invalidAppID)
		}
		return pushPage(pageState{GuideAppID: appID}), true, nil

	case guideCreateSubmitAction:
		if st.GuideAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		preset := r.Values[guideStagePresetField]
		if !validGuideStagePreset(preset) {
			preset = guidePresetJustStarted
		}
		policy := guide.SpoilerPolicy(r.Values[guideSpoilerField])
		if !validGuideSpoilerPolicy(string(policy)) {
			policy = guide.CurrentStageOnly
		}
		goal := r.Values[guideFocusGoalField]
		gameName := a.resolveTopicGameTitle(t, st.GuideAppID, "")
		ref, err := guideRef(scope, st.GuideAppID)
		if err != nil {
			return nil, true, invalid(gt.invalidAppID)
		}
		book := buildGuideSkeleton(st.GuideAppID, gameName, preset, policy, goal, gt, a.clock())
		if _, _, err := a.guideStore().Create(scope, ref, guideRequestID("create"), book); err != nil {
			return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
		}
		st.GuideTab = guideTabGuide
		st.GuideChapterID = book.ReaderState.LastChapterID
		return &wire.ActionResult{
			View:  a.page(ctx, t, *st, false),
			Toast: gt.createdToast,
		}, true, nil

	case guideTabAction:
		tab := r.Values[guideTabField]
		if st.GuideAppID == 0 || !validGuideTab(tab) {
			return nil, true, invalid(t.invalidAction)
		}
		st.GuideTab = tab
		st.GuideSpoilerNotice = false
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil

	case guidePinToggleAction:
		if st.GuideAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		if tab := r.Values[guideTabModelKey]; validGuideTab(tab) {
			st.GuideTab = tab
		}
		ref, book, err := a.readGuideForEdit(scope, st.GuideAppID)
		if err != nil {
			return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
		}
		reader := book.ReaderState
		reader.Pinned = !reader.Pinned
		if err := a.commitGuidePlayerEdit(scope, ref, guide.PlayerEdit{Reader: &reader}); err != nil {
			return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
		}
		return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.savedToast}, true, nil

	case guideStageAdvanceAction:
		return a.handleGuideStageAdvance(ctx, r, t, gt, scope, st)

	case guideSpoilerSaveAction:
		return a.handleGuideSpoilerSave(ctx, r, t, gt, scope, st)

	case guideWikiSearchAction:
		if st.GuideAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		kind := r.Values[guideWikiKindField]
		if !validGuideWikiKind(kind) {
			return nil, true, invalid(t.invalidAction)
		}
		st.GuideTab = guideTabWiki
		st.GuideWikiQuery = a.viewQuery(r.Values[guideWikiQueryField])
		st.GuideWikiKind = kind
		st.GuideWikiOffset = 0
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil

	case guideWikiClearAction:
		if st.GuideAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		st.GuideTab = guideTabWiki
		st.GuideWikiQuery = ""
		st.GuideWikiKind = ""
		st.GuideWikiOffset = 0
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil

	case guideWikiNextAction:
		if st.GuideAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		st.GuideTab = guideTabWiki
		st.GuideWikiOffset += guideWikiPageSize
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil

	case guideWikiPrevAction:
		if st.GuideAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		st.GuideTab = guideTabWiki
		st.GuideWikiOffset = max(0, st.GuideWikiOffset-guideWikiPageSize)
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil

	case guideNoteSaveAction:
		return a.handleGuideNoteSave(ctx, r, t, gt, scope, st)

	case guideNoteCancelAction:
		if st.GuideAppID == 0 {
			return nil, true, invalid(t.invalidAction)
		}
		st.GuideEditNoteID = ""
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil

	case guidePatchTrackAction:
		return a.handleGuidePatchTrack(ctx, t, gt, scope, st)

	case guideReviewAllAction:
		return a.handleGuideReviewAll(ctx, t, gt, scope, st)
	}

	if chapterID, ok := strings.CutPrefix(r.Action, guideChapterSelectPrefix); ok {
		if st.GuideAppID == 0 || chapterID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		ref, book, err := a.readGuideForEdit(scope, st.GuideAppID)
		if err != nil {
			return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
		}
		queries, err := a.guideStore().Queries(scope, ref)
		if err != nil {
			return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
		}
		if _, err := queries.Chapter(chapterID); err != nil {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.guideNotFound}, true, nil
		}
		reader := book.ReaderState
		reader.LastChapterID = chapterID
		reader.LastReadAt = a.clock().UTC()
		_ = a.commitGuidePlayerEdit(scope, ref, guide.PlayerEdit{Reader: &reader})
		st.GuideTab = guideTabGuide
		st.GuideChapterID = chapterID
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	}
	if kind, ok := strings.CutPrefix(r.Action, guideWikiKindPrefix); ok {
		if st.GuideAppID == 0 || (kind != "all" && !validGuideWikiKind(kind)) {
			return nil, true, invalid(t.invalidAction)
		}
		if kind == "all" {
			kind = ""
		}
		st.GuideTab = guideTabWiki
		st.GuideWikiKind = kind
		st.GuideWikiOffset = 0
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	}
	if entryID, ok := strings.CutPrefix(r.Action, guideEntryOpenPrefix); ok {
		if st.GuideAppID == 0 || !workspace.ObjectID(entryID).Valid() {
			return nil, true, invalid(t.invalidAction)
		}
		ref, err := guideRef(scope, st.GuideAppID)
		if err != nil {
			return nil, true, invalid(t.invalidAction)
		}
		queries, err := a.guideStore().Queries(scope, ref)
		if err != nil {
			return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
		}
		if _, err := queries.Entry(entryID); err != nil {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.guideNotFound}, true, nil
		}
		return pushPage(pageState{GuideAppID: st.GuideAppID, GuideEntryID: entryID}), true, nil
	}
	if buildID, ok := strings.CutPrefix(r.Action, guideBuildOpenPrefix); ok {
		if st.GuideAppID == 0 || !workspace.ObjectID(buildID).Valid() {
			return nil, true, invalid(t.invalidAction)
		}
		ref, err := guideRef(scope, st.GuideAppID)
		if err != nil {
			return nil, true, invalid(t.invalidAction)
		}
		queries, err := a.guideStore().Queries(scope, ref)
		if err != nil {
			return nil, true, &ext.Error{Code: "internal", Message: gt.storeUnavailable}
		}
		if _, err := queries.Build(buildID); err != nil {
			return &wire.ActionResult{View: a.page(ctx, t, *st, false), Toast: gt.guideNotFound}, true, nil
		}
		return pushPage(pageState{GuideAppID: st.GuideAppID, GuideBuildID: buildID}), true, nil
	}
	if entryID, ok := strings.CutPrefix(r.Action, guideFavTogglePrefix); ok {
		return a.handleGuideFavoriteToggle(ctx, r, t, gt, scope, st, entryID)
	}
	if noteID, ok := strings.CutPrefix(r.Action, guideNoteEditPrefix); ok {
		if st.GuideAppID == 0 || noteID == "" {
			return nil, true, invalid(t.invalidAction)
		}
		st.GuideEditNoteID = noteID
		if st.GuideEntryID == "" {
			st.GuideTab = guideTabMine
		}
		return &wire.ActionResult{View: a.page(ctx, t, *st, false)}, true, nil
	}
	if stageID, ok := strings.CutPrefix(r.Action, guideStageSelectPrefix); ok {
		return a.handleGuideStageSelect(ctx, r, t, gt, scope, st, stageID)
	}
	if entryID, ok := strings.CutPrefix(r.Action, guideReviewEntryPrefix); ok {
		return a.handleGuideReviewEntry(ctx, r, t, gt, scope, st, entryID)
	}
	return nil, false, nil
}
