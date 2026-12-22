package ui

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/hub"
)

type texts struct {
	en bool

	pageTitle string
	cardTitle string

	tabOverview string
	tabDetail   string
	tabBudget   string

	today      string
	days7      string
	days30     string
	days90     string
	vsPrior    string
	noPrior    string
	flat       string
	byDay      string
	chartUnit  string
	byModel    string
	byMachine  string
	byLauncher string

	other          string
	noUsageInRange string
	launcherHint   string
	launcherDirect string
	unknownMachine string
	unnamedModel   string
	sentenceSep    string

	// Card
	noUsageYet  string
	sevenDayAvg string
	topLabel    string

	// Detail
	filterMachine     string
	filterModel       string
	filterLauncher    string
	allPrefix         string
	allMachines       string
	allModels         string
	allLaunchers      string
	applyFilters      string
	colDate           string
	colTotal          string
	colInput          string
	colOutput         string
	colCacheRead      string
	colRequests       string
	emptyFiltered     string
	emptyFilteredDesc string
	emptyPeriod       string
	emptyPeriodDesc   string
	showCSV           string
	hideCSV           string
	csvSectionTitle   string
	csvHeader         []string
	csvIntro          string
	csvEmptyIntro     string
	csvTruncated      string

	// Budgets
	budgetsReadErr  string
	noBudgetsTitle  string
	noBudgetsDetail string
	daily           string
	weekly          string
	deletePrefix    string
	deleteConfirm   string
	budgetsMore     string
	scopeLabel      string
	limitLabel      string
	saveBudget      string
	currentBudgets  string
	addOrEdit       string
	toastSaved      string
	toastDeleted    string
	errLimitInt     string
	errInvalidSpan  string
	errInvalidLimit string

	// Gateways
	gatewaysTitle string
	gatewaysEmpty string
	gatewaysMore  string
	colProvider   string
	colAccount    string
	colStatus     string
	colUsed       string

	// Pull notices
	msgUnexpected      string
	cannotReadTitle    string
	allFailedTitle     string
	someFailedTitle    string
	someFailedTitleOne string
	failedListPrefix   string
	failedListJoin     string
	failedListMore     string
	failedListTotal    string
	goneOne            string
	goneMany           string
	partialRetry       string
	partialGone        string
	noUsageInitial     string
	noUsageAfterPull   string
	lastAttemptFmt     string
	lastAttemptTimeFmt string
	prevDataBelow      string
}

var zhTexts = &texts{
	en: false,

	pageTitle: PageTitle,
	cardTitle: CardTitle,

	tabOverview: "总览",
	tabDetail:   "明细",
	tabBudget:   "预算",

	today:      "今天",
	days7:      "7 天",
	days30:     "30 天",
	days90:     "90 天",
	vsPrior:    "较上期 ",
	noPrior:    "之前无用量",
	flat:       "持平",
	byDay:      "按天",
	chartUnit:  "token",
	byModel:    "按模型",
	byMachine:  "按电脑",
	byLauncher: "按启动方式",

	other:          "其他",
	noUsageInRange: "选的这段时间里没有用量。",
	launcherHint:   launcherHint,
	launcherDirect: "终端直接打开",
	unknownMachine: "（未知电脑）",
	unnamedModel:   "（未命名）",
	sentenceSep:    "。",

	noUsageYet:  "还没有用量",
	sevenDayAvg: "7 日均 ",
	topLabel:    "最高 ",

	filterMachine:     "电脑",
	filterModel:       "模型",
	filterLauncher:    "启动方式",
	allPrefix:         "全部",
	allMachines:       "全部电脑",
	allModels:         "全部模型",
	allLaunchers:      "全部启动方式",
	applyFilters:      "应用筛选",
	colDate:           "日期",
	colTotal:          "总量",
	colInput:          "输入",
	colOutput:         "输出",
	colCacheRead:      "缓存读取",
	colRequests:       "请求次数",
	emptyFiltered:     "没有符合筛选条件的用量",
	emptyFilteredDesc: "最近 %d 天里，按现在选的电脑、模型和启动方式筛选后没有用量。可以把时间范围改长，或把筛选改回“全部”再点“应用筛选”。",
	emptyPeriod:       "这段时间里没有用量",
	emptyPeriodDesc:   "最近 %d 天里还没有用量。电脑上用过 AI 模型后，最多 10 分钟会出现在这里。",
	showCSV:           "显示 CSV 文本（可复制到表格软件）",
	hideCSV:           "收起 CSV 文本",
	csvSectionTitle:   "CSV 文本",
	csvHeader:         csvHeader,
	csvIntro:          "最近 %d 天、按上面的筛选，共 %d 行，每天每台电脑的每个模型和启动方式各一行，数字是 token 数。把下面的文字全部复制，粘贴进表格软件，或存成扩展名为 .csv 的文件再打开。",
	csvEmptyIntro:     "最近 %d 天、按上面的筛选没有用量，下面只有表头。",
	csvTruncated:      "内容太长，这里只显示了前 %d 行（共 %d 行）。把时间范围改短或加上筛选，可以分几次复制完。",

	budgetsReadErr:  "预算读不出来：",
	noBudgetsTitle:  "还没有设预算",
	noBudgetsDetail: "在下面选一个模型（或全部模型）和每日或每周，填上 token 上限，再点“保存预算”。用到八成和用满时，会各提醒你一次。",
	daily:           "每日",
	weekly:          "每周",
	deletePrefix:    "删除",
	deleteConfirm:   "删除这个预算？",
	budgetsMore:     "只显示前 %d 条预算（共 %d 条）。",
	scopeLabel:      "范围",
	limitLabel:      "上限（token）",
	saveBudget:      "保存预算",
	currentBudgets:  "当前预算",
	addOrEdit:       "新增或修改",
	toastSaved:      "已保存预算",
	toastDeleted:    "已删除预算",
	errLimitInt:     "上限要填一个整数",
	errInvalidSpan:  budget.ErrInvalidSpan.Error(),
	errInvalidLimit: budget.ErrInvalidLimit.Error(),

	gatewaysTitle: "网关账号额度",
	gatewaysEmpty: "暂无网关账号额度信息。",
	gatewaysMore:  "只显示前 %d 个账号（共 %d 个）。",
	colProvider:   "来源",
	colAccount:    "账号",
	colStatus:     "状态",
	colUsed:       "已用",

	msgUnexpected:      msgUnexpected,
	cannotReadTitle:    "现在读不到用量",
	allFailedTitle:     "这次一台电脑的用量都没读到",
	someFailedTitle:    "有 %d 台电脑的用量没读到",
	someFailedTitleOne: "有 %d 台电脑的用量没读到",
	failedListPrefix:   "没读到：",
	failedListJoin:     "、",
	failedListMore:     " 等 %d 台",
	failedListTotal:    "没读到：%s（共 %d 台电脑，其余的已照常更新）。",
	goneOne:            "Persona 里已经找不到这台电脑，可能它被移除了；以前读到的用量还留在这里。",
	goneMany:           "Persona 里已经找不到这些电脑，可能它们被移除了；以前读到的用量还留在这里。",
	partialRetry:       "没读到的电脑 10 分钟后会自动再试，不用做别的。",
	partialGone:        "其中有的电脑在 Persona 里已经找不到，可能被移除了。",
	noUsageInitial:     "这里会显示连着 Persona 的每台电脑用 AI 模型花掉的 token。扩展开着时每 10 分钟读一次，第一次会补上最近 7 天，刚装好请等一两分钟再来看。",
	noUsageAfterPull:   "已经读过一次，但最近 7 天里这些电脑还没有用过 AI 模型。用过之后，最多 10 分钟就会出现在这里。",
	lastAttemptFmt:     "最近一次尝试在 %s。",
	lastAttemptTimeFmt: "1月2日 15:04",
	prevDataBelow:      "下面是之前已经读到的数据。",
}

var enTexts = &texts{
	en: true,

	pageTitle: "Token Usage",
	cardTitle: "Token Usage · Overview",

	tabOverview: "Overview",
	tabDetail:   "Details",
	tabBudget:   "Budgets",

	today:      "Today",
	days7:      "7 Days",
	days30:     "30 Days",
	days90:     "90 Days",
	vsPrior:    "vs prior ",
	noPrior:    "no prior usage",
	flat:       "flat",
	byDay:      "Daily",
	chartUnit:  "tokens",
	byModel:    "By Model",
	byMachine:  "By Computer",
	byLauncher: "By Launcher",

	other:          "Other",
	noUsageInRange: "No usage in the selected range.",
	launcherHint:   `A launcher is the program on your computer that started the conversation; conversations opened directly in a terminal appear as "Direct terminal".`,
	launcherDirect: "Direct terminal",
	unknownMachine: "(unknown computer)",
	unnamedModel:   "(unnamed)",
	sentenceSep:    ". ",

	noUsageYet:  "No usage yet",
	sevenDayAvg: "7-day avg ",
	topLabel:    "Top: ",

	filterMachine:     "Computer",
	filterModel:       "Model",
	filterLauncher:    "Launcher",
	allPrefix:         "All ",
	allMachines:       "All computers",
	allModels:         "All models",
	allLaunchers:      "All launchers",
	applyFilters:      "Apply filters",
	colDate:           "Date",
	colTotal:          "Total",
	colInput:          "Input",
	colOutput:         "Output",
	colCacheRead:      "Cache Read",
	colRequests:       "Requests",
	emptyFiltered:     "No usage matches these filters",
	emptyFilteredDesc: `No usage in the last %d days for the selected computer, model, and launcher. Try a longer range or reset filters to "All" and click "Apply filters".`,
	emptyPeriod:       "No usage in this period",
	emptyPeriodDesc:   "No usage in the last %d days. Usage appears here within 10 minutes after using an AI model on a computer.",
	showCSV:           "Show CSV text (copy to spreadsheet)",
	hideCSV:           "Hide CSV text",
	csvSectionTitle:   "CSV Text",
	csvHeader:         []string{"Date", "Computer", "Model", "Launcher", "Input", "Cache Write", "Cache Read", "Output", "Requests"},
	csvIntro:          "Last %d days with the filters above: %d rows, one per day, computer, model, and launcher, with token counts. Copy all text below and paste into a spreadsheet, or save as a .csv file.",
	csvEmptyIntro:     "No usage in the last %d days with the filters above; only the header is shown below.",
	csvTruncated:      "Output is too long; showing the first %d of %d rows. Narrow the date range or add filters to copy in batches.",

	budgetsReadErr:  "Could not read budgets: ",
	noBudgetsTitle:  "No budgets set",
	noBudgetsDetail: `Choose a model (or All models) and Daily or Weekly below, enter a token limit, and click "Save budget". You will be notified once at 80% and once at 100%.`,
	daily:           "Daily",
	weekly:          "Weekly",
	deletePrefix:    "Delete ",
	deleteConfirm:   "Delete this budget?",
	budgetsMore:     "Showing the first %d of %d budgets.",
	scopeLabel:      "Scope",
	limitLabel:      "Limit (tokens)",
	saveBudget:      "Save budget",
	currentBudgets:  "Current Budgets",
	addOrEdit:       "Add or Update",
	toastSaved:      "Budget saved",
	toastDeleted:    "Budget deleted",
	errLimitInt:     "Limit must be a whole number",
	errInvalidSpan:  "Budget period must be day or week",
	errInvalidLimit: "Budget limit must be greater than 0",

	gatewaysTitle: "Gateway Account Quotas",
	gatewaysEmpty: "No gateway account quota data.",
	gatewaysMore:  "Showing the first %d of %d accounts.",
	colProvider:   "Provider",
	colAccount:    "Account",
	colStatus:     "Status",
	colUsed:       "Used",

	msgUnexpected:      "An unexpected error occurred while reading usage. Retries automatically every 10 minutes; if this persists, restart Persona.",
	cannotReadTitle:    "Unable to read usage right now",
	allFailedTitle:     "Could not read usage from any computer",
	someFailedTitle:    "Could not read usage from %d computers",
	someFailedTitleOne: "Could not read usage from %d computer",
	failedListPrefix:   "Failed: ",
	failedListJoin:     ", ",
	failedListMore:     " and %d total",
	failedListTotal:    "Failed: %s (%d computers total; others updated normally). ",
	goneOne:            "This computer is no longer found in Persona and may have been removed; previously collected usage is kept here.",
	goneMany:           "These computers are no longer found in Persona and may have been removed; previously collected usage is kept here.",
	partialRetry:       "Failed computers will be retried automatically in 10 minutes; no action needed.",
	partialGone:        " Some of these computers are no longer found in Persona and may have been removed.",
	noUsageInitial:     "Shows tokens used by AI models on each computer connected to Persona. Syncs every 10 minutes while enabled and backfills the last 7 days on first run; please wait a minute or two after installing.",
	noUsageAfterPull:   "Synced once, but no AI model usage was found in the last 7 days. Usage will appear here within 10 minutes after you use a model.",
	lastAttemptFmt:     " Last attempt: %s.",
	lastAttemptTimeFmt: "Jan 2 15:04",
	prevDataBelow:      " Showing previously collected data below.",
}

func isEnglish(locale string) bool {
	l := strings.ToLower(strings.TrimSpace(locale))
	return l == "en" || strings.HasPrefix(l, "en-") || strings.HasPrefix(l, "en_")
}

func textsFor(locale string) *texts {
	if isEnglish(locale) {
		return enTexts
	}
	return zhTexts
}

func localeOf(r *ext.UIRequest) string {
	if r == nil {
		return ""
	}
	return r.Locale
}

func (t *texts) rankingFooter(count int, dim string) string {
	if !t.en {
		switch dim {
		case "model":
			return fmt.Sprintf("共 %d 个模型", count)
		case "machine":
			return fmt.Sprintf("共 %d 台电脑", count)
		default:
			return fmt.Sprintf("共 %d 种启动方式", count)
		}
	}
	switch dim {
	case "model":
		if count == 1 {
			return "1 model total"
		}
		return fmt.Sprintf("%d models total", count)
	case "machine":
		if count == 1 {
			return "1 computer total"
		}
		return fmt.Sprintf("%d computers total", count)
	default:
		if count == 1 {
			return "1 launcher total"
		}
		return fmt.Sprintf("%d launchers total", count)
	}
}

func (t *texts) budgetProgressDetail(used, limit int64, ratioText string) string {
	if t.en {
		return formatTokens(used) + " / " + formatTokens(limit) + " (" + ratioText + ")"
	}
	return formatTokens(used) + " / " + formatTokens(limit) + "（" + ratioText + "）"
}

func (t *texts) lastAttempt(at time.Time, loc *time.Location) string {
	if at.IsZero() {
		return ""
	}
	return fmt.Sprintf(t.lastAttemptFmt, at.In(loc).Format(t.lastAttemptTimeFmt))
}

func (t *texts) userMessage(err error) string {
	var he *hub.Error
	if errors.As(err, &he) {
		if !t.en {
			if he.Message != "" {
				return he.Message
			}
			return t.msgUnexpected
		}
		switch he.Kind {
		case hub.ErrKindNoAccess:
			return "The computer running Persona did not grant this extension permission to read usage. Open Settings › Extensions › Token Usage, toggle it off and on, or restart Persona."
		case hub.ErrKindUnreachable:
			return "This extension cannot reach Persona right now; Persona may be restarting or updating. Retries automatically every 10 minutes; if this persists, restart Persona."
		case hub.ErrKindBadAddress:
			return "The Persona address given to this extension is invalid. Open Settings › Extensions › Token Usage, toggle it off and on, or restart Persona."
		case hub.ErrKindCutOff:
			return "The connection dropped while reading usage. Retries automatically every 10 minutes; no action needed."
		case hub.ErrKindBadAnswer:
			return "This extension could not understand the response from Persona; Persona may be updating or out of sync with this extension. Retries automatically every 10 minutes; if this persists, update both Persona and this extension."
		case hub.ErrKindRefused:
			return "Persona refused the usage request (missing or expired permission). Open Settings › Extensions › Token Usage and toggle it off and on."
		case hub.ErrKindTooOld:
			return "Persona did not recognize the usage request, likely because Persona is outdated. Please update Persona to the latest version."
		case hub.ErrKindBusy:
			return fmt.Sprintf("Persona ran into a temporary error (HTTP %d). No action needed; retries automatically every 10 minutes.", he.Status)
		case hub.ErrKindOther:
			return fmt.Sprintf("Persona rejected the usage request (HTTP %d). Retries automatically every 10 minutes; if this persists, update Persona.", he.Status)
		default:
			if he.Message != "" {
				return he.Message
			}
		}
	}
	return t.msgUnexpected
}

func (t *texts) budgetSetError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, budget.ErrInvalidSpan) {
		return t.errInvalidSpan
	}
	if errors.Is(err, budget.ErrInvalidLimit) {
		return t.errInvalidLimit
	}
	return err.Error()
}
