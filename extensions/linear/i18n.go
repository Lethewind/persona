package main

import (
	"fmt"
	"strings"
)

// texts are a locale's UI words; a key missing in a locale falls back to English.
type texts struct {
	words map[string]string
}

func (t *texts) s(key string) string {
	if w, ok := t.words[key]; ok {
		return w
	}
	if w, ok := locales["en"].words[key]; ok {
		return w
	}
	return key
}

func (t *texts) f(key string, args ...any) string { return fmt.Sprintf(t.s(key), args...) }

var locales = map[string]*texts{
	"en": {words: map[string]string{
		"title": "Linear", "tab.my": "My issues", "tab.board": "Board", "tab.list": "List", "tab.roadmap": "Roadmap",
		"search": "Search issues", "search.projects": "Search projects", "results": "%d issues", "active": "%d active issues",
		"create": "New issue", "create.project": "New project", "review": "Review and create", "confirm": "Confirm create", "back": "Back", "open": "Open in Linear",
		"state": "Status", "team": "Team", "assignee": "Assignee", "priority": "Priority", "due": "Due", "description": "Description", "comments": "Comments",
		"project": "Project", "cycle": "Cycle", "labels": "Labels", "milestone": "Milestone", "initiative": "Initiative", "estimate": "Estimate", "parent": "Parent",
		"lead": "Lead", "start": "Start", "target": "Target", "progress": "Progress", "health": "Health", "teams": "Teams", "status": "Status",
		"noIssues": "No issues match.", "noAssigned": "No active assigned issues.", "noProjects": "No projects match.",
		"missingToken": "Add your Linear personal API key in Settings › Extensions first.",
		"group":        "Group", "order": "Sort", "g.state": "Status", "g.priority": "Priority", "g.assignee": "Assignee", "g.project": "Project", "g.none": "None",
		"o.updated": "Updated", "o.priority": "Priority", "o.due": "Due", "o.created": "Created",
		"filters": "Filters", "filters.n": "Filters (%d)", "clear": "Clear filters", "apply": "Apply", "any": "Any", "none": "None", "me": "Me", "allTeams": "All teams", "allInitiatives": "All initiatives",
		"s.open": "Open", "s.all": "All", "s.triage": "Triage", "s.backlog": "Backlog", "s.unstarted": "Todo", "s.started": "In progress", "s.completed": "Done", "s.canceled": "Canceled",
		"p.0": "No priority", "p.1": "Urgent", "p.2": "High", "p.3": "Medium", "p.4": "Low",
		"ps.active": "Active", "ps.all": "All", "ps.backlog": "Backlog", "ps.planned": "Planned", "ps.started": "In progress", "ps.paused": "Paused", "ps.completed": "Completed", "ps.canceled": "Canceled",
		"more": "Load more", "unassigned": "Unassigned", "noProject": "No project", "overdue": "Overdue", "dueSoon": "Due this week", "urgent": "Urgent", "inProgress": "In progress",
		"stat.projects": "Projects", "stat.atRisk": "At risk", "stat.avg": "Avg. progress", "stat.dueQuarter": "Due in 90 days",
		"timeline": "Timeline", "projects": "Projects", "issues": "Issues", "subIssues": "Sub-issues", "links": "Links & pull requests", "milestones": "Milestones",
		"properties": "Properties", "save": "Save changes", "saved": "Saved", "moveTo": "Move to %s", "start.work": "Start", "complete": "Mark done", "assignMe": "Assign to me",
		"comment": "Comment", "comment.placeholder": "Leave a comment…", "commented": "Comment added",
		"ask": "Ask assistant", "ask.done": "Handed to the assistant", "copy": "Copy context", "copied": "Copied", "copyID": "Copy identifier", "copyBranch": "Copy branch name",
		"edit.project": "Edit project", "setStatus": "Status: %s", "name": "Name", "summary": "Summary", "created": "Created", "updated": "Updated",
		"projectIssues": "Issues in this project", "noChange": "Nothing changed", "confirmSave": "Save these changes to %s in Linear?", "confirmProject": "Create project %s in Linear?",
		"confirmStatus": "Set %s to %s?", "confirmMove": "Move %s to %s?", "unknown": "Unknown", "health.onTrack": "On track", "health.atRisk": "At risk", "health.offTrack": "Off track",
		"untitled": "Untitled", "page": "Linear work items", "view": "View", "milestone.add": "Add milestone", "milestone.name": "Milestone name", "confirmMilestone": "Add milestone %s?",
	}},
	"zh-Hans": {words: map[string]string{
		"title": "Linear", "tab.my": "我的工作项", "tab.board": "看板", "tab.list": "列表", "tab.roadmap": "路线图",
		"search": "搜索工作项", "search.projects": "搜索项目", "results": "%d 个工作项", "active": "%d 个进行中工作项",
		"create": "新建工作项", "create.project": "新建项目", "review": "复核并创建", "confirm": "确认创建", "back": "返回", "open": "在 Linear 中打开",
		"state": "状态", "team": "团队", "assignee": "负责人", "priority": "优先级", "due": "截止", "description": "描述", "comments": "讨论",
		"project": "项目", "cycle": "周期", "labels": "标签", "milestone": "里程碑", "initiative": "计划", "estimate": "估点", "parent": "父工作项",
		"lead": "负责人", "start": "开始", "target": "目标", "progress": "进度", "health": "健康度", "teams": "团队", "status": "状态",
		"noIssues": "没有符合条件的工作项。", "noAssigned": "没有分配给你的进行中工作项。", "noProjects": "没有符合条件的项目。",
		"missingToken": "先在「设置 › 扩展」中填写 Linear 个人 API Key。",
		"group":        "分组", "order": "排序", "g.state": "状态", "g.priority": "优先级", "g.assignee": "负责人", "g.project": "项目", "g.none": "不分组",
		"o.updated": "最近更新", "o.priority": "优先级", "o.due": "截止日期", "o.created": "创建时间",
		"filters": "筛选", "filters.n": "筛选（%d）", "clear": "清除筛选", "apply": "应用", "any": "不限", "none": "无", "me": "我", "allTeams": "全部团队", "allInitiatives": "全部计划",
		"s.open": "未完成", "s.all": "全部", "s.triage": "待分诊", "s.backlog": "待办池", "s.unstarted": "待开始", "s.started": "进行中", "s.completed": "已完成", "s.canceled": "已取消",
		"p.0": "无优先级", "p.1": "紧急", "p.2": "高", "p.3": "中", "p.4": "低",
		"ps.active": "活跃", "ps.all": "全部", "ps.backlog": "待办", "ps.planned": "已规划", "ps.started": "进行中", "ps.paused": "已暂停", "ps.completed": "已完成", "ps.canceled": "已取消",
		"more": "加载更多", "unassigned": "未指派", "noProject": "无项目", "overdue": "已逾期", "dueSoon": "本周到期", "urgent": "紧急", "inProgress": "进行中",
		"stat.projects": "项目", "stat.atRisk": "有风险", "stat.avg": "平均进度", "stat.dueQuarter": "90 天内到期",
		"timeline": "时间轴", "projects": "项目", "issues": "工作项", "subIssues": "子工作项", "links": "链接与 PR", "milestones": "里程碑",
		"properties": "属性", "save": "保存修改", "saved": "已保存", "moveTo": "移到「%s」", "start.work": "开始处理", "complete": "标记完成", "assignMe": "指派给我",
		"comment": "发表评论", "comment.placeholder": "写下评论…", "commented": "已发表评论",
		"ask": "交给助手处理", "ask.done": "已交给助手", "copy": "复制上下文", "copied": "已复制", "copyID": "复制编号", "copyBranch": "复制分支名",
		"edit.project": "编辑项目", "setStatus": "状态：%s", "name": "名称", "summary": "简介", "created": "创建于", "updated": "更新于",
		"projectIssues": "项目内工作项", "noChange": "没有修改", "confirmSave": "把这些修改保存到 Linear 的 %s？", "confirmProject": "在 Linear 中创建项目「%s」？",
		"confirmStatus": "把 %s 的状态改为「%s」？", "confirmMove": "把 %s 移到「%s」？", "unknown": "未知", "health.onTrack": "正常", "health.atRisk": "有风险", "health.offTrack": "偏离",
		"untitled": "未命名", "page": "Linear 工作项", "view": "视图", "milestone.add": "添加里程碑", "milestone.name": "里程碑名称", "confirmMilestone": "添加里程碑「%s」？",
	}},
	"ja": {words: map[string]string{
		"title": "Linear", "tab.my": "自分の課題", "tab.board": "ボード", "tab.list": "リスト", "tab.roadmap": "ロードマップ",
		"search": "課題を検索", "search.projects": "プロジェクトを検索", "results": "%d 件の課題", "active": "%d 件の進行中の課題",
		"create": "新しい課題", "create.project": "新しいプロジェクト", "review": "確認して作成", "confirm": "作成を確認", "back": "戻る", "open": "Linear で開く",
		"state": "ステータス", "team": "チーム", "assignee": "担当者", "priority": "優先度", "due": "期限", "description": "説明", "comments": "コメント",
		"project": "プロジェクト", "cycle": "サイクル", "labels": "ラベル", "milestone": "マイルストーン", "initiative": "イニシアチブ", "estimate": "見積もり", "parent": "親課題",
		"lead": "リード", "start": "開始", "target": "目標", "progress": "進捗", "health": "健全性", "teams": "チーム", "status": "ステータス",
		"noIssues": "該当する課題はありません。", "noAssigned": "進行中の担当課題はありません。", "noProjects": "該当するプロジェクトはありません。",
		"missingToken": "設定 › 拡張機能で Linear 個人 API キーを追加してください。",
		"group":        "グループ", "order": "並び順", "g.state": "ステータス", "g.priority": "優先度", "g.assignee": "担当者", "g.project": "プロジェクト", "g.none": "なし",
		"o.updated": "更新日", "o.priority": "優先度", "o.due": "期限", "o.created": "作成日",
		"filters": "フィルター", "filters.n": "フィルター（%d）", "clear": "フィルターを解除", "apply": "適用", "any": "指定なし", "none": "なし", "me": "自分", "allTeams": "すべてのチーム", "allInitiatives": "すべてのイニシアチブ",
		"s.open": "未完了", "s.all": "すべて", "s.triage": "トリアージ", "s.backlog": "バックログ", "s.unstarted": "未着手", "s.started": "進行中", "s.completed": "完了", "s.canceled": "キャンセル",
		"p.0": "優先度なし", "p.1": "緊急", "p.2": "高", "p.3": "中", "p.4": "低",
		"ps.active": "アクティブ", "ps.all": "すべて", "ps.backlog": "バックログ", "ps.planned": "計画済み", "ps.started": "進行中", "ps.paused": "一時停止", "ps.completed": "完了", "ps.canceled": "キャンセル",
		"more": "さらに読み込む", "unassigned": "未割り当て", "noProject": "プロジェクトなし", "overdue": "期限切れ", "dueSoon": "今週期限", "urgent": "緊急", "inProgress": "進行中",
		"stat.projects": "プロジェクト", "stat.atRisk": "リスクあり", "stat.avg": "平均進捗", "stat.dueQuarter": "90 日以内に期限",
		"timeline": "タイムライン", "projects": "プロジェクト", "issues": "課題", "subIssues": "サブ課題", "links": "リンクと PR", "milestones": "マイルストーン",
		"properties": "プロパティ", "save": "変更を保存", "saved": "保存しました", "moveTo": "「%s」へ移動", "start.work": "開始", "complete": "完了にする", "assignMe": "自分に割り当て",
		"comment": "コメント", "comment.placeholder": "コメントを書く…", "commented": "コメントしました",
		"ask": "アシスタントに任せる", "ask.done": "アシスタントに渡しました", "copy": "コンテキストをコピー", "copied": "コピーしました", "copyID": "ID をコピー", "copyBranch": "ブランチ名をコピー",
		"edit.project": "プロジェクトを編集", "setStatus": "ステータス：%s", "name": "名前", "summary": "概要", "created": "作成", "updated": "更新",
		"projectIssues": "このプロジェクトの課題", "noChange": "変更はありません", "confirmSave": "%s の変更を Linear に保存しますか？", "confirmProject": "Linear にプロジェクト「%s」を作成しますか？",
		"confirmStatus": "%s のステータスを「%s」にしますか？", "confirmMove": "%s を「%s」に移動しますか？", "unknown": "不明", "health.onTrack": "順調", "health.atRisk": "リスクあり", "health.offTrack": "遅れ",
		"untitled": "無題", "page": "Linear 課題", "view": "表示", "milestone.add": "マイルストーンを追加", "milestone.name": "マイルストーン名", "confirmMilestone": "マイルストーン「%s」を追加しますか？",
	}},
}

func textsFor(locale string) *texts {
	if t := locales[locale]; t != nil {
		return t
	}
	if strings.HasPrefix(locale, "zh") {
		return locales["zh-Hans"]
	}
	if i := strings.IndexAny(locale, "-_"); i > 0 {
		if t := locales[locale[:i]]; t != nil {
			return t
		}
	}
	return locales["en"]
}
