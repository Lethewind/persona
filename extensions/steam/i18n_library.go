package main

type libraryFilterText struct {
	backlogLabel                                                string
	backlogAll, backlogPlaying, backlogCompleted, backlogPaused string
	backlogWant, backlogUnmarked                                string
	ratingAll, ratingRated, rating4Plus                         string
	tagLabel, tagAll                                            string
	applyFilters, clearFilters                                  string
}

func englishLibraryFilter() libraryFilterText {
	return libraryFilterText{
		backlogLabel:     "Progress status",
		backlogAll:       "All",
		backlogPlaying:   "Playing",
		backlogCompleted: "Completed",
		backlogPaused:    "Paused",
		backlogWant:      "Want",
		backlogUnmarked:  "Unmarked",
		ratingAll:        "All ratings",
		ratingRated:      "Rated",
		rating4Plus:      "4★+",
		tagLabel:         "Local tag",
		tagAll:           "All tags",
		applyFilters:     "Apply filters",
		clearFilters:     "Reset filters",
	}
}

func chineseLibraryFilter() libraryFilterText {
	return libraryFilterText{
		backlogLabel:     "进度状态",
		backlogAll:       "全部",
		backlogPlaying:   "在玩",
		backlogCompleted: "通关",
		backlogPaused:    "搁置",
		backlogWant:      "想玩",
		backlogUnmarked:  "未标注",
		ratingAll:        "全部评分",
		ratingRated:      "已评",
		rating4Plus:      "4★+",
		tagLabel:         "自定义标签",
		tagAll:           "全部标签",
		applyFilters:     "应用筛选",
		clearFilters:     "重置筛选",
	}
}

type tonightText struct {
	title, subtitle                                            string
	budgetLabel, budget30m, budget2h, budget3h                 string
	moodLabel, moodContinue, moodBacklog, moodShort, moodFresh string
	picksSection, noPicks, recommend                           string
	shuffleBtn, actionsSection, batchFooterFmt                 string
}

func englishTonight() tonightText {
	return tonightText{
		title:          "Tonight's Pick",
		subtitle:       "Instant picks from your library based on your playtime and progress.",
		recommend:      "Ask AI to pick from your library",
		budgetLabel:    "Time budget",
		budget30m:      "30m",
		budget2h:       "90m",
		budget3h:       "3h",
		moodLabel:      "Mood",
		moodContinue:   "Continue",
		moodBacklog:    "Backlog",
		moodShort:      "Quick",
		moodFresh:      "Fresh",
		picksSection:   "Top picks for tonight",
		noPicks:        "No matching games in your visible library for this mood.",
		shuffleBtn:     "Another set",
		actionsSection: "More options",
		batchFooterFmt: "Set %d of %d",
	}
}

func chineseTonight() tonightText {
	return tonightText{
		title:          "今晚玩什么",
		subtitle:       "按你的可用时间和心情，从游戏库即时挑选今晚适合开玩的游戏。",
		recommend:      "让 AI 从我的游戏库里挑",
		budgetLabel:    "可用时间",
		budget30m:      "30 分钟",
		budget2h:       "90 分钟",
		budget3h:       "3 小时",
		moodLabel:      "今天想",
		moodContinue:   "继续玩",
		moodBacklog:    "清吃灰",
		moodShort:      "轻松一局",
		moodFresh:      "换换口味",
		picksSection:   "今晚推荐",
		noPicks:        "当前可见游戏库中没有符合此偏好的推荐游戏。",
		shuffleBtn:     "换一组",
		actionsSection: "更多选择",
		batchFooterFmt: "第 %d / %d 组候选",
	}
}

type achievementDetailText struct {
	pin, unpin, pinned            string
	pinLimit, sprintTargets       string
	easiestLocked, recentUnlocked string
	hiddenTitle, hiddenDetail     string
	unlockedOn                    string
	nextSprint, perfected         string
	remainingFmt                  string
}

func englishAchievementDetail() achievementDetailText {
	return achievementDetailText{
		easiestLocked:  "Easiest locked achievements",
		pin:            "Pin for sprint",
		unpin:          "Unpin",
		pinned:         "Pinned",
		pinLimit:       "Unpin a target first. Each game can have up to %d pinned achievements.",
		sprintTargets:  "Sprint targets and other locked achievements",
		recentUnlocked: "Recently unlocked",
		hiddenTitle:    "Hidden achievement",
		hiddenDetail:   "Unlock to reveal details",
		unlockedOn:     "Unlocked %s",
		nextSprint:     "Next easiest",
		perfected:      "100% Perfected",
		remainingFmt:   "%d left",
	}
}

func chineseAchievementDetail() achievementDetailText {
	return achievementDetailText{
		easiestLocked:  "最容易冲的未解锁成就",
		pin:            "钉住冲刺",
		unpin:          "取消钉住",
		pinned:         "已钉住",
		pinLimit:       "每款游戏最多钉住 %d 项成就，请先取消一个目标。",
		sprintTargets:  "冲刺目标与其他未解锁成就",
		recentUnlocked: "近期解锁",
		hiddenTitle:    "隐藏成就",
		hiddenDetail:   "解锁后查看详情",
		unlockedOn:     "解锁于 %s",
		nextSprint:     "最易冲刺",
		perfected:      "全成就达成",
		remainingFmt:   "还差 %d 项",
	}
}

type backlogText struct {
	title, annotation, status, statusUnset, rating, unrated          string
	note, tags, unmarked, overlap                                    string
	updatedAt, updatedAtUnknown                                      string
	notePlaceholder, noteDetail, tagsPlaceholder, tagsDetail         string
	invalidNote, invalidTags, invalidRating                          string
	editBtn, addBtn, cancelEdit                                      string
	save, clear, confirmClear, saved, cleared, accountChanged        string
	activity                                                         map[string]string
	statuses                                                         map[BacklogStatus]string
	pickFamiliar, pickRecent, pickTime, pickPlaying, pickQueued      string
	pickPaused, pickUnplayed, pickTried, pickLongTerm, pickCompleted string
	pickRating, pickTags                                             string
}

func (t *backlogText) bucketTitle(bucket string) string {
	if title := t.activity[bucket]; title != "" {
		return title
	}
	return t.statuses[BacklogStatus(bucket)]
}

func englishBacklog() backlogText {
	return backlogText{
		title: "Backlog & local progress", annotation: "Local backlog annotation", status: "Status", statusUnset: "Not set",
		rating: "Personal rating", unrated: "Unrated",
		note: "Next session", tags: "Tags", unmarked: "No local annotation", overlap: "A game can count in more than one category.",
		updatedAt:        "Annotation updated · %s (local)",
		updatedAtUnknown: "Annotation updated · Not recorded (local)",
		notePlaceholder:  "Where did you stop? What’s next? (up to 240 characters)",
		noteDetail:       "Saved locally on this device (up to 240 characters).",
		tagsPlaceholder:  "e.g. solo, co-op, weekend",
		tagsDetail:       "Separate multiple tags with commas or spaces (up to 8 tags, 32 characters each).",
		invalidNote:      "Notes must be valid text of at most 240 characters.",
		invalidTags:      "Use at most 8 tags, each up to 32 characters, separated by commas or spaces.",
		invalidRating:    "Choose a personal rating from 1 to 5 stars, or Unrated.",
		editBtn:          "Edit note & status",
		addBtn:           "Add note & status",
		cancelEdit:       "Cancel",
		save:             "Save annotation", clear: "Clear annotation", confirmClear: "Clear this game's local status, rating, note and tags?",
		saved: "Local Steam annotation saved.", cleared: "Local Steam annotation cleared.",
		accountChanged: "Your Steam account changed. Reopen this game to edit its annotation.",
		activity: map[string]string{
			neverPlayed: "Never played", triedUnder2h: "Tried under 2 hours",
			string(BacklogPlaying): "Playing or recently active", longTerm: "Played 20 hours or more",
		},
		statuses: map[BacklogStatus]string{
			BacklogUnplayed: "Unplayed", BacklogPlaying: "Playing", BacklogQueued: "Queued",
			BacklogPaused: "Paused", BacklogCompleted: "Completed", BacklogDropped: "Dropped",
		},
		pickFamiliar: "You have played it before.", pickRecent: "You played it in the last two weeks.",
		pickTime: "Its recorded playtime fits your time budget.", pickPlaying: "You marked it as playing.",
		pickQueued: "You queued it to play next.", pickPaused: "You marked it as paused.",
		pickUnplayed: "An unopened game from your library.", pickTried: "You have spent under two hours on it.",
		pickLongTerm: "You have spent at least 20 hours on it.", pickCompleted: "You previously marked it as completed.",
		pickRating: "You rated it %d★.", pickTags: "It matches your preferred tags.",
	}
}

func chineseBacklog() backlogText {
	return backlogText{
		title: "吃灰盘点与标注", annotation: "本机游戏标注", status: "游玩状态", statusUnset: "未设置",
		rating: "个人评分", unrated: "未评分",
		note: "下次游玩备注", tags: "自定义标签", unmarked: "暂无本机标注", overlap: "同一款游戏可能计入多个分类。",
		updatedAt:        "标注更新时间 · %s（本机）",
		updatedAtUnknown: "标注更新时间 · 暂无记录（本机）",
		notePlaceholder:  "记录游玩进度、攻略心得或下次打开提醒（最多 240 字）",
		noteDetail:       "仅保存在本机，最多 240 字。",
		tagsPlaceholder:  "例如：RPG, 联机, 周末短局",
		tagsDetail:       "支持中英文逗号或空格分隔多个标签，最多 8 个、每个最多 32 字，保存时自动去重。",
		invalidNote:      "个人备注需为有效文本且不超过 240 字。",
		invalidTags:      "最多填写 8 个标签，每个不超过 32 字（用逗号或空格分隔）。",
		invalidRating:    "个人评分请选择 1–5 星或未评分。",
		editBtn:          "编辑记录",
		addBtn:           "记录进度与短评",
		cancelEdit:       "收起编辑",
		save:             "保存标注", clear: "清除标注", confirmClear: "清除这款游戏的本机状态、评分、备注和标签？",
		saved: "已保存本机 Steam 游戏标注。", cleared: "已清除本机 Steam 游戏标注。",
		accountChanged: "Steam 账号已切换，请重新打开游戏详情再编辑标注。",
		activity: map[string]string{
			neverPlayed: "从未打开", triedUnder2h: "试水不足 2 小时",
			string(BacklogPlaying): "正在推进或近两周活跃", longTerm: "游玩至少 20 小时",
		},
		statuses: map[BacklogStatus]string{
			BacklogUnplayed: "未玩", BacklogPlaying: "正在推进", BacklogQueued: "待玩",
			BacklogPaused: "暂停", BacklogCompleted: "已通关", BacklogDropped: "已搁置",
		},
		pickFamiliar: "你之前玩过这款游戏。", pickRecent: "你在近两周玩过这款游戏。",
		pickTime: "已有游玩时长在你今晚的时间预算内。", pickPlaying: "你把这款游戏标记为正在推进。",
		pickQueued: "你已把这款游戏排入待玩清单。", pickPaused: "你把这款游戏标记为暂停。",
		pickUnplayed: "游戏库里还没打开过的一款游戏。", pickTried: "你在这款游戏上试水不足两小时。",
		pickLongTerm: "你已在这款游戏上投入至少 20 小时。", pickCompleted: "你之前把这款游戏标记为已通关。",
		pickRating: "你给了它 %d★。", pickTags: "匹配你的偏好标签。",
	}
}
