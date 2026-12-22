package main

import "strings"

type texts struct {
	title, activeRecent, activeEarlier, archived, other, noAgents, missingKey, more, refresh, back string
	stop, stopConfirm, delete, deleteConfirm, openPR, sourcePR, openCursor, result, conversation   string
	noMessage, agent, status, env, repository, branch, created, updated, started, duration         string
	workOnCurrent, autoPR, yes, no, notSet, latestRun, noRun, runError, streamLive, streamPartial  string
	activeStat, runningStat, archivedStat, conversationError, stopped, deleted, unnamed, latest    string
	setupTitle, setupDetail, setupSteps, openDashboard, openDocs                                   string
	setupStep                                                                                      []string
}

var locales = map[string]*texts{
	"en": {
		title: "Cursor cloud agents", activeRecent: "Active · updated in the last 24 hours", activeEarlier: "Active · earlier", archived: "Archived", other: "Other",
		noAgents: "No cloud agents yet. Ask the assistant to launch one on a repository.", missingKey: "Add your Cursor API key in Settings › Extensions › Cursor Cloud Agents first.",
		more: "Load more", refresh: "Refresh", back: "Back", stop: "Stop run", stopConfirm: "Cancel this agent's running run? The agent stays; a follow-up starts a new run.",
		delete: "Delete", deleteConfirm: "Permanently delete this cloud agent with its runs and conversation?", openPR: "Open pull request", sourcePR: "Source pull request", openCursor: "Open in Cursor",
		result: "Final reply", conversation: "Latest run · conversation", noMessage: "No messages yet.", agent: "Agent",
		status: "Agent status", env: "Environment", repository: "Repository", branch: "Branch", created: "Created", updated: "updated", started: "started", duration: "Duration",
		workOnCurrent: "Work on current branch", autoPR: "Auto-create PR", yes: "yes", no: "no", notSet: "not set",
		latestRun: "Latest run", noRun: "No run yet.", runError: "The latest run could not be read.",
		streamLive: "The run is still going: this shows the messages so far. Refresh for more.", streamPartial: "The conversation was cut short (time, size or a closed stream); refresh to read it again.",
		activeStat: "Active", runningStat: "Running (newest 3)", archivedStat: "Archived",
		conversationError: "The conversation could not be read.", stopped: "Cancelled the run.", deleted: "Deleted the agent.", unnamed: "Untitled agent",
		latest:     "Of the latest %d agents",
		setupTitle: "Connect your Cursor account", setupDetail: "Cursor Cloud Agents needs a Cursor API key for the Cloud Agents API v1. It is saved encrypted on the hub and sent only to https://api.cursor.com.",
		setupSteps: "Set up in four steps", openDashboard: "Open the Cursor dashboard", openDocs: "Read the Cloud Agents API docs",
		setupStep: []string{
			"1. In the Cursor dashboard, create a user API key under API Keys (a fine-grained key needs the Cloud Agents API permission and the repositories to work on), or use a team service account key. It is shown only once: copy it right away.",
			"2. In the same dashboard, connect GitHub and grant access to the repositories or organizations the agents should work on.",
			"3. Paste the key into Settings › Extensions › Cursor Cloud Agents › Connection › Cursor API Key and save. Saving first checks it with GET /v1/me. Never paste the key into chat.",
			"4. Optional: set the default model, base branch, auto pull request or a proxy (under Advanced) in the same settings.",
		},
	},
	"zh-Hans": {
		title: "Cursor 云端代理", activeRecent: "活跃 · 24 小时内有更新", activeEarlier: "活跃 · 更早", archived: "已归档", other: "其他",
		noAgents: "还没有云端代理。可以让助手在某个仓库上发起一个。", missingKey: "先在「设置 › 扩展 › Cursor Cloud Agents」里填写 Cursor API Key。",
		more: "加载更多", refresh: "刷新", back: "返回", stop: "停止运行", stopConfirm: "取消这个代理正在进行的运行？代理会保留，之后追加指令会开始新的运行。",
		delete: "删除", deleteConfirm: "永久删除这个云端代理和它的全部运行与对话？", openPR: "打开 Pull Request", sourcePR: "来源 Pull Request", openCursor: "在 Cursor 中打开",
		result: "最终回复", conversation: "最近一次运行 · 对话", noMessage: "还没有消息。", agent: "代理",
		status: "代理状态", env: "运行环境", repository: "仓库", branch: "分支", created: "创建于", updated: "更新于", started: "开始于", duration: "用时",
		workOnCurrent: "直接在原分支上工作", autoPR: "自动开 PR", yes: "是", no: "否", notSet: "未设置",
		latestRun: "最近一次运行", noRun: "还没有运行。", runError: "读不到最近一次运行。",
		streamLive: "这次运行还在进行，下面是目前为止的消息，刷新可看更多。", streamPartial: "对话没读完整（超时、超出大小或连接提前关闭），刷新可重新读取。",
		activeStat: "活跃", runningStat: "运行中（最新 3 个）", archivedStat: "已归档",
		conversationError: "读不到对话。", stopped: "已取消运行。", deleted: "已删除。", unnamed: "未命名代理",
		latest:     "最近 %d 个代理",
		setupTitle: "连接你的 Cursor 账号", setupDetail: "Cursor 云端代理需要一把可调用 Cloud Agents API v1 的 Cursor API Key。Key 加密保存在 hub，只发往 https://api.cursor.com。",
		setupSteps: "四步完成配置", openDashboard: "打开 Cursor 控制台", openDocs: "查看 Cloud Agents API 文档",
		setupStep: []string{
			"1. 在 Cursor 控制台的 API Keys 创建一把用户 API Key（Fine-grained Key 要勾选 Cloud Agents API 权限并覆盖要操作的仓库），或使用团队的 Service Account Key。Key 只显示一次，请立即复制。",
			"2. 在同一控制台连接 GitHub，并授权代理要操作的仓库或组织。",
			"3. 到「设置 › 扩展 › Cursor Cloud Agents」的「连接 › Cursor API Key」粘贴并保存。保存前会自动调用 GET /v1/me 验证。不要把 Key 发在聊天里。",
			"4. 可选：在同一设置里调整默认模型、基准分支、自动开 PR，或在「高级」里填代理。",
		},
	},
}

func textsFor(locale string) *texts {
	if t := locales[locale]; t != nil {
		return t
	}
	if strings.HasPrefix(locale, "zh") {
		return locales["zh-Hans"]
	}
	return locales["en"]
}
