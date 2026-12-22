// Package ui draws the Token 用量 page and the overview card. The page has three tabs: the overview (totals, the
// change, the daily trend and the top models, machines and launchers), the detail (a filterable table whose rows can be
// shown as CSV text to copy) and the budgets. Everything comes from the local store; the hub is asked only for the gateway account list,
// which is hidden when it cannot be read.
package ui

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

const (
	PageUI = "token-usage"
	CardUI = "token-usage-card"

	tabOverview = "overview"
	tabDetail   = "detail"
	tabBudget   = "budget"

	topN = 8

	// csvMost is how many bytes of CSV the page shows at once. A code component's text holds at most 200,000
	// characters (view.schema.json CodeComponent) and a view at most wire.CodeMost bytes of code; bytes are never fewer
	// than characters, so this stays within both.
	csvMost = 190_000

	filterFieldMost = 256
	choicesMost     = 50
	budgetsMost     = 100
	tableRowsMost   = 100
)

func clipRunes(s string, most int) string {
	if most <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= most {
		return s
	}
	r := []rune(s)
	if most == 1 {
		return "…"
	}
	return string(r[:most-1]) + "…"
}

func clampRatio(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// pageState is what a page remembers between draws.
type pageState struct {
	Tab        string `json:"tab,omitempty"`
	Days       int    `json:"days,omitempty"`
	Machine    string `json:"machine,omitempty"`
	Model      string `json:"model,omitempty"`
	Launcher   string `json:"launcher,omitempty"`
	BudgetSpan string `json:"budget_span,omitempty"`
	CSV        bool   `json:"csv,omitempty"` // the detail shows its rows as CSV text
}

func (p pageState) tab() string {
	switch p.Tab {
	case tabDetail, tabBudget:
		return p.Tab
	default:
		return tabOverview
	}
}

func (p pageState) days() int {
	if p.Days == 7 || p.Days == 30 || p.Days == 90 {
		return p.Days
	}
	return 30
}

func (p pageState) budgetSpan() string {
	if p.BudgetSpan == budget.Weekly {
		return budget.Weekly
	}
	return budget.Daily
}

func (p *pageState) clean() {
	p.Tab = p.tab()
	if p.Days != 0 {
		p.Days = p.days()
	}
	if p.BudgetSpan != "" {
		p.BudgetSpan = p.budgetSpan()
	}
	p.Machine = clipRunes(p.Machine, filterFieldMost)
	p.Model = clipRunes(p.Model, filterFieldMost)
	p.Launcher = clipRunes(p.Launcher, filterFieldMost)
}

// App draws both contributions from one store.
type App struct {
	st  *store.Store
	bf  *budget.File
	hub *hub.Client
	now func() time.Time
	loc func() *time.Location
}

// New returns an app. now and loc are functions so a test can pin them.
func New(st *store.Store, bf *budget.File, h *hub.Client, now func() time.Time, loc func() *time.Location) *App {
	return &App{st: st, bf: bf, hub: h, now: now, loc: loc}
}

// Page draws the navigation page.
func (a *App) Page(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	var ps pageState
	if err := r.DecodeState(&ps); err != nil {
		ps = pageState{}
	}
	return a.renderState(ctx, ps, textsFor(localeOf(r)))
}

func (a *App) renderState(ctx context.Context, ps pageState, tr *texts) (*wire.View, error) {
	ps.clean()
	var view *wire.View
	err := a.st.View(func(st *store.State) error {
		var err error
		view, err = a.page(ctx, st, ps, tr)
		return err
	})
	return view, err
}

// Act answers a button.
func (a *App) Act(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	tr := textsFor(localeOf(r))
	var ps pageState
	if err := r.DecodeState(&ps); err != nil {
		ps = pageState{}
	}
	switch r.Action {
	case "tab":
		ps.Tab = r.Values["tab"]
		v, err := a.renderState(ctx, ps, tr)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	case "range":
		ps.Days, _ = strconv.Atoi(r.Values["days"])
		v, err := a.renderState(ctx, ps, tr)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	case "filter":
		ps.Tab = tabDetail
		if v, ok := r.Values["machine"]; ok {
			ps.Machine = v
		}
		if v, ok := r.Values["model"]; ok {
			ps.Model = v
		}
		if v, ok := r.Values["launcher"]; ok {
			ps.Launcher = v
		}
		v, err := a.renderState(ctx, ps, tr)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	case "budget-span":
		ps.Tab = tabBudget
		ps.BudgetSpan = r.Values["span"]
		v, err := a.renderState(ctx, ps, tr)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	case "budget-set":
		if err := a.setBudget(r.Values, ps.budgetSpan(), tr); err != nil {
			return &wire.ActionResult{Toast: tr.budgetSetError(err)}, nil
		}
		ps.Tab = tabBudget
		v, err := a.renderState(ctx, ps, tr)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v, Toast: tr.toastSaved}, nil
	case "budget-delete":
		if err := a.bf.Delete(r.Values["span"], r.Values["model"]); err != nil {
			return &wire.ActionResult{Toast: err.Error()}, nil
		}
		ps.Tab = tabBudget
		v, err := a.renderState(ctx, ps, tr)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v, Toast: tr.toastDeleted}, nil
	case "export", "export-close":
		ps.Tab = tabDetail
		ps.CSV = r.Action == "export"
		v, err := a.renderState(ctx, ps, tr)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	return &wire.ActionResult{}, nil
}

func (a *App) page(ctx context.Context, st *store.State, ps pageState, tr *texts) (*wire.View, error) {
	now, loc := a.now(), a.loc()
	v := &wire.View{
		Title: tr.pageTitle,
		Tabs: &wire.Tabs{
			Name:  "tab",
			Value: ps.Tab,
			Items: []wire.Tab{
				{Value: tabOverview, Title: tr.tabOverview},
				{Value: tabDetail, Title: tr.tabDetail},
				{Value: tabBudget, Title: tr.tabBudget},
			},
			Action: wire.Action{ID: "tab"},
		},
		RefreshAfter: 60,
	}
	switch ps.Tab {
	case tabDetail:
		v.Sections = a.detail(st, ps, now, loc, tr)
	case tabBudget:
		v.Sections = a.budgets(st, ps, now, loc, tr)
	default:
		v.Sections = a.overview(ctx, st, ps, now, loc, tr)
	}
	if ps.Tab != tabBudget {
		v.Sections = append(a.pullNotice(st, tr), v.Sections...)
	}
	v.State = ext.EncodeState(ps)
	return v, nil
}

// overview is the first tab: today's totals against the previous period, the daily trend and the rankings.
func (a *App) overview(ctx context.Context, st *store.State, ps pageState, now time.Time, loc *time.Location, tr *texts) []wire.Section {
	days := ps.days()
	r := usage.Summarize(st, now, days, loc, usage.Filter{})
	today := usage.Summarize(st, now, 1, loc, usage.Filter{})
	week := usage.Summarize(st, now, 7, loc, usage.Filter{})
	month := usage.Summarize(st, now, 30, loc, usage.Filter{})

	change := func(label string, s usage.Range) wire.Stat {
		text, tone := formatChangeFor(s.Total.Total(), s.Before.Total(), tr)
		return wire.Stat{Label: label, Value: formatTokens(s.Total.Total()), Detail: tr.vsPrior + text, Tone: tone}
	}
	sections := []wire.Section{{
		Items: []wire.Component{{
			Type: wire.ComponentStatGrid,
			Stats: []wire.Stat{
				change(tr.today, today),
				change(tr.days7, week),
				change(tr.days30, month),
			},
		}},
	}}

	sections = append(sections, wire.Section{
		Title: tr.byDay,
		Items: []wire.Component{
			segmented("range", "days", strconv.Itoa(days), []wire.Choice{
				{Value: "7", Title: tr.days7}, {Value: "30", Title: tr.days30}, {Value: "90", Title: tr.days90},
			}),
			trendChart(r, tr),
		},
	})
	sections = append(sections, ranking(tr.byModel, "model", named(r.Models, func(s string) string { return modelNameFor(s, tr) }), tr))
	sections = append(sections, ranking(tr.byMachine, "machine", named(r.Machines, func(s string) string { return machineNameFor(s, tr) }), tr))
	launchers := ranking(tr.byLauncher, "launcher", named(r.Launchers, func(s string) string { return launcherNameFor(s, tr) }), tr)
	if launchers.Footer != "" {
		launchers.Footer += tr.sentenceSep
	}
	launchers.Footer += tr.launcherHint
	sections = append(sections, launchers)

	if ga, ok := a.hub.GatewayAccounts(ctx); ok {
		sections = append(sections, gateways(ga, tr))
	}
	return sections
}

// named rewrites each share's name.
func named(in []usage.Share, name func(string) string) []usage.Share {
	out := make([]usage.Share, len(in))
	for i, s := range in {
		out[i] = s
		out[i].Name = name(s.Name)
	}
	return out
}

func machineName(name string) string {
	return machineNameFor(name, zhTexts)
}

func machineNameFor(name string, tr *texts) string {
	if name == "" {
		return tr.unknownMachine
	}
	return name
}

// launcherHint says what a launcher is.
const launcherHint = "启动方式是在电脑上开启这次对话的程序；在终端里直接开的对话算作“终端直接打开”。"

// msgUnexpected is the cause told for an error that does not carry the user's words (not a *hub.Error).
const msgUnexpected = "读取用量时出了意外的问题。这里每 10 分钟会自动再试；一直这样的话，请重启 Persona。"

// userMessage is err in the user's words: a *hub.Error's message, else msgUnexpected, never Go's English text.
func userMessage(err error) string {
	var he *hub.Error
	if errors.As(err, &he) && he.Message != "" {
		return he.Message
	}
	return msgUnexpected
}

// namesMost is how many failed computers the notice names before it folds the rest into a count.
const namesMost = 5

// pullNotice is what the page says about reading the usage: why nothing can be read, or which computers the last round
// could not read; and, while there is no data yet, when the first data will come. Nothing when the data is there and
// the last round read every computer.
func (a *App) pullNotice(st *store.State, tr *texts) []wire.Section {
	r := a.hub.LastPull()
	when := tr.lastAttempt(r.At, a.loc())
	before := ""
	if len(st.Days) > 0 {
		before = tr.prevDataBelow
	}
	notice := func(title, detail string) []wire.Section {
		return []wire.Section{{Items: []wire.Component{{
			Type: wire.ComponentEmpty, Icon: "warning", Title: clipRunes(title, 200), Detail: clipRunes(detail, 1800),
		}}}}
	}
	if r.Err != nil {
		return notice(tr.cannotReadTitle, tr.userMessage(r.Err)+when+before)
	}
	if n := len(r.Failed); n > 0 {
		names := make([]string, 0, namesMost)
		gone, other := 0, error(nil)
		for i, f := range r.Failed {
			if i < namesMost {
				names = append(names, clipRunes(f.Name, 80))
			}
			if hub.NotFound(f.Err) {
				gone++
			} else if other == nil {
				other = f.Err
			}
		}
		list := strings.Join(names, tr.failedListJoin)
		if n > namesMost {
			list += fmt.Sprintf(tr.failedListMore, n)
		}
		var title, detail string
		if n == r.Total {
			title = tr.allFailedTitle
			detail = tr.failedListPrefix + list + tr.sentenceSep
		} else {
			if n == 1 {
				title = fmt.Sprintf(tr.someFailedTitleOne, n)
			} else {
				title = fmt.Sprintf(tr.someFailedTitle, n)
			}
			detail = fmt.Sprintf(tr.failedListTotal, list, r.Total)
		}
		switch {
		case gone == n:
			if n == 1 {
				detail += tr.goneOne
			} else {
				detail += tr.goneMany
			}
		case n == r.Total:
			detail += tr.userMessage(other)
		default:
			detail += tr.partialRetry
			if gone > 0 {
				detail += tr.partialGone
			}
		}
		return notice(title, detail+when)
	}
	if len(st.Days) > 0 {
		return nil
	}
	detail := tr.noUsageInitial
	if !r.At.IsZero() {
		detail = tr.noUsageAfterPull
	}
	return []wire.Section{{Items: []wire.Component{{
		Type: wire.ComponentEmpty, Icon: "chart", Title: tr.noUsageYet, Detail: detail,
	}}}}
}

// trendChart is the daily bar chart. A range longer than the chart allows is folded into weeks.
func trendChart(r usage.Range, tr *texts) wire.Component {
	points := make([]wire.ChartPoint, 0, len(r.Trend))
	if len(r.Trend) > 60 {
		var sum int64
		var from string
		flush := func(to string) {
			if from == "" {
				return
			}
			points = append(points, wire.ChartPoint{Label: from[5:] + "~", Value: float64(sum), Display: formatTokens(sum)})
			_ = to
			sum, from = 0, ""
		}
		for i, d := range r.Trend {
			if from == "" {
				from = d.Date
			}
			sum += d.Total()
			if (i+1)%7 == 0 {
				flush(d.Date)
			}
		}
		flush("")
	} else {
		for _, d := range r.Trend {
			points = append(points, wire.ChartPoint{Label: d.Date[5:], Value: float64(d.Total()), Display: formatTokens(d.Total())})
		}
	}
	if len(points) == 0 {
		points = []wire.ChartPoint{{Label: "-", Value: 0, Display: "0"}}
	}
	return wire.Component{Type: wire.ComponentChart, Kind: "bar", Series: []wire.ChartSeries{{Name: tr.chartUnit, Points: points}}}
}

// ranking is the top entries of one dimension, the rest folded into 其他/Other.
func ranking(title, dim string, shares []usage.Share, tr *texts) wire.Section {
	if len(shares) == 0 {
		return wire.Section{Title: title, Items: []wire.Component{{Type: wire.ComponentText, Style: "secondary",
			Text: tr.noUsageInRange}}}
	}
	var total int64
	for _, s := range shares {
		total += s.Total()
	}
	shown := shares
	var rest int64
	if len(shares) > topN {
		shown = shares[:topN]
		for _, s := range shares[topN:] {
			rest += s.Total()
		}
	}
	rows := make([]wire.Component, 0, len(shown)+1)
	for _, s := range shown {
		ratio := 0.0
		if total > 0 {
			ratio = clampRatio(float64(s.Total()) / float64(total))
		}
		rows = append(rows, wire.Component{
			Type: wire.ComponentProgress, Label: clipRunes(s.Name, 200), Detail: formatTokens(s.Total()), Ratio: &ratio,
		})
	}
	if rest > 0 && total > 0 {
		ratio := clampRatio(float64(rest) / float64(total))
		rows = append(rows, wire.Component{Type: wire.ComponentProgress, Label: tr.other, Detail: formatTokens(rest), Ratio: &ratio})
	}
	return wire.Section{Title: title, Footer: tr.rankingFooter(len(shares), dim), Items: rows}
}

// detail is the filterable table.
func (a *App) detail(st *store.State, ps pageState, now time.Time, loc *time.Location, tr *texts) []wire.Section {
	models, machines, launchers := usage.Names(st)
	f := usage.Filter{Machine: ps.Machine, Model: ps.Model, Launcher: ps.Launcher}
	r := usage.Summarize(st, now, ps.days(), loc, f)
	rows := make([][]string, 0, len(r.Trend))
	for i := len(r.Trend) - 1; i >= 0; i-- {
		d := r.Trend[i]
		if d.Total() == 0 {
			continue
		}
		rows = append(rows, []string{d.Date, formatTokens(d.Total()), formatTokens(d.Input), formatTokens(d.Output), formatTokens(d.CacheRead), strconv.Itoa(d.Requests)})
	}
	items := []wire.Component{
		segmented("range", "days", strconv.Itoa(ps.days()), []wire.Choice{
			{Value: "7", Title: tr.days7}, {Value: "30", Title: tr.days30}, {Value: "90", Title: tr.days90},
		}),
		choice("machine", tr.filterMachine, tr.allMachines, ps.Machine, machines),
		choice("model", tr.filterModel, tr.allModels, ps.Model, models),
		choice("launcher", tr.filterLauncher, tr.allLaunchers, ps.Launcher, append([]string{""}, launchers...)),
		{Type: wire.ComponentButton, Title: tr.applyFilters, Action: &wire.Action{ID: "filter", Submit: true}},
	}
	switch {
	case len(rows) > 0:
		items = append(items, wire.Component{
			Type: wire.ComponentTable,
			Columns: []wire.TableColumn{
				{Title: tr.colDate}, {Title: tr.colTotal, Align: "end"}, {Title: tr.colInput, Align: "end"},
				{Title: tr.colOutput, Align: "end"}, {Title: tr.colCacheRead, Align: "end"}, {Title: tr.colRequests, Align: "end"},
			},
			Rows: rows,
		})
	case f != usage.Filter{}:
		items = append(items, wire.Component{Type: wire.ComponentEmpty, Icon: "search", Title: tr.emptyFiltered,
			Detail: fmt.Sprintf(tr.emptyFilteredDesc, ps.days())})
	default:
		items = append(items, wire.Component{Type: wire.ComponentEmpty, Icon: "chart", Title: tr.emptyPeriod,
			Detail: fmt.Sprintf(tr.emptyPeriodDesc, ps.days())})
	}
	sections := []wire.Section{{Items: items}}
	if !ps.CSV {
		sections[0].Items = append(sections[0].Items, wire.Component{Type: wire.ComponentButton, Title: tr.showCSV, Action: &wire.Action{ID: "export"}})
		return sections
	}
	return append(sections, a.csvSection(st, ps, now, loc, tr))
}

// choice is a drop-down that filters one dimension. The empty value keeps all of them.
func choice(name, title, allTitle, value string, options []string) wire.Component {
	choices := []wire.Choice{{Value: "", Title: allTitle}}
	seen := map[string]bool{"": true}
	for _, o := range options {
		if o == "" || seen[o] || utf8.RuneCountInString(o) > wire.StringMost {
			continue
		}
		if len(choices) >= choicesMost {
			break
		}
		seen[o] = true
		choices = append(choices, wire.Choice{Value: o, Title: clipRunes(o, 120)})
	}
	return wire.Component{
		Type: wire.ComponentField, Kind: "choice", Name: name, Label: title, Value: clipRunes(value, filterFieldMost), Choices: choices,
	}
}

func segmented(action, name, value string, choices []wire.Choice) wire.Component {
	return wire.Component{Type: wire.ComponentSegmented, Name: name, Value: value, Choices: choices, Action: &wire.Action{ID: action}}
}

// csvHeader is the CSV's first line.
var csvHeader = []string{"日期", "电脑", "模型", "启动方式", "输入", "缓存写入", "缓存读取", "输出", "请求次数"}

// csvRows is the detail's range and filters as CSV records, one per day, machine, model and launcher, oldest first.
func csvRows(st *store.State, ps pageState, now time.Time, loc *time.Location, tr *texts) [][]string {
	from := now.In(loc).AddDate(0, 0, -(ps.days() - 1)).Format("2006-01-02")
	to := now.In(loc).Format("2006-01-02")
	f := usage.Filter{Machine: ps.Machine, Model: ps.Model, Launcher: ps.Launcher}
	type key struct{ date, machine, model, launcher string }
	sums := map[key]*store.Bucket{}
	for _, d := range st.Days {
		if d.Date < from || d.Date > to {
			continue
		}
		for _, b := range d.Buckets {
			if !f.Keeps(d.Machine, b) {
				continue
			}
			k := key{d.Date, d.Machine, b.Model, b.Launcher}
			s := sums[k]
			if s == nil {
				s = &store.Bucket{}
				sums[k] = s
			}
			s.Input += b.Input
			s.CacheWrite += b.CacheWrite
			s.CacheRead += b.CacheRead
			s.Output += b.Output
			s.Requests += b.Requests
		}
	}
	keys := make([]key, 0, len(sums))
	for k := range sums {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.date != b.date {
			return a.date < b.date
		}
		if a.machine != b.machine {
			return a.machine < b.machine
		}
		if a.model != b.model {
			return a.model < b.model
		}
		return a.launcher < b.launcher
	})
	out := make([][]string, 0, len(keys))
	for _, k := range keys {
		s := sums[k]
		out = append(out, []string{k.date, machineNameFor(k.machine, tr), modelNameFor(k.model, tr), launcherNameFor(k.launcher, tr),
			strconv.FormatInt(s.Input, 10), strconv.FormatInt(s.CacheWrite, 10),
			strconv.FormatInt(s.CacheRead, 10), strconv.FormatInt(s.Output, 10), strconv.Itoa(s.Requests)})
	}
	return out
}

// csvText writes the header and as many records as fit in csvMost bytes; shown is how many records it holds.
func csvText(records [][]string, header []string) (text string, shown int) {
	var buf strings.Builder
	line := func(rec []string) string {
		var b strings.Builder
		w := csv.NewWriter(&b)
		_ = w.Write(rec)
		w.Flush()
		return b.String()
	}
	buf.WriteString(line(header))
	for _, rec := range records {
		l := line(rec)
		if buf.Len()+len(l) > csvMost {
			break
		}
		buf.WriteString(l)
		shown++
	}
	return strings.TrimSuffix(buf.String(), "\n"), shown
}

// csvSection shows the detail's records as CSV text in a code block. The apps cannot be handed a file: an action
// answers with a view, a toast, a link, a page or lines (wire.ActionResult), so the text is on the page to copy.
func (a *App) csvSection(st *store.State, ps pageState, now time.Time, loc *time.Location, tr *texts) wire.Section {
	records := csvRows(st, ps, now, loc, tr)
	from := now.In(loc).AddDate(0, 0, -(ps.days() - 1)).Format("2006-01-02")
	to := now.In(loc).Format("2006-01-02")
	text, shown := csvText(records, tr.csvHeader)
	intro := fmt.Sprintf(tr.csvIntro, ps.days(), len(records))
	if len(records) == 0 {
		intro = fmt.Sprintf(tr.csvEmptyIntro, ps.days())
	}
	code := wire.Component{Type: wire.ComponentCode, Key: "csv", Path: "token-usage-" + from + "-" + to + ".csv",
		Language: "csv", Text: text, StartLine: 1}
	items := []wire.Component{{Type: wire.ComponentText, Text: intro}}
	if shown < len(records) {
		code.Truncated = true
		items = append(items, wire.Component{Type: wire.ComponentText, Style: "secondary",
			Text: fmt.Sprintf(tr.csvTruncated, shown, len(records))})
	}
	items = append(items, code,
		wire.Component{Type: wire.ComponentButton, Title: tr.hideCSV, Action: &wire.Action{ID: "export-close"}})
	return wire.Section{Title: tr.csvSectionTitle, Items: items}
}

// budgets is the third tab: the budgets and their progress, and the form for a new one.
func (a *App) budgets(st *store.State, ps pageState, now time.Time, loc *time.Location, tr *texts) []wire.Section {
	statuses, err := a.bf.Statuses(st, now, loc)
	items := []wire.Component{}
	if err != nil {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: tr.budgetsReadErr + err.Error()})
	}
	if len(statuses) == 0 {
		items = append(items, wire.Component{Type: wire.ComponentEmpty, Icon: "money", Title: tr.noBudgetsTitle,
			Detail: tr.noBudgetsDetail})
	}
	shownStatuses := statuses
	if len(shownStatuses) > budgetsMost {
		shownStatuses = statuses[:budgetsMost]
	}
	for _, s := range shownStatuses {
		who := tr.allModels
		if s.Budget.Model != "" {
			who = clipRunes(modelNameFor(s.Budget.Model, tr), 200)
		}
		span := tr.daily
		if s.Budget.Span == budget.Weekly {
			span = tr.weekly
		}
		text, tone := formatRatio(s.Used, s.Budget.Limit)
		ratio := clampRatio(s.Ratio)
		items = append(items, wire.Component{
			Type: wire.ComponentProgress, Label: span + " · " + who, Tone: tone,
			Detail: tr.budgetProgressDetail(s.Used, s.Budget.Limit, text), Ratio: &ratio,
		})
		items = append(items, wire.Component{
			Type: wire.ComponentButton, Title: tr.deletePrefix + who, Role: "destructive",
			Action: &wire.Action{ID: "budget-delete", Confirm: tr.deleteConfirm,
				Values: map[string]string{"span": s.Budget.Span, "model": s.Budget.Model}},
		})
	}
	if len(statuses) > budgetsMost {
		items = append(items, wire.Component{
			Type:  wire.ComponentText,
			Style: "secondary",
			Text:  fmt.Sprintf(tr.budgetsMore, budgetsMost, len(statuses)),
		})
	}
	models, _, _ := usage.Names(st)
	modelChoices := []wire.Choice{{Value: "", Title: tr.allModels}}
	for _, m := range models {
		if m != "" && utf8.RuneCountInString(m) <= wire.StringMost {
			if len(modelChoices) >= choicesMost {
				break
			}
			modelChoices = append(modelChoices, wire.Choice{Value: m, Title: clipRunes(m, 120)})
		}
	}
	form := []wire.Component{
		{Type: wire.ComponentField, Kind: "choice", Name: "model", Label: tr.scopeLabel, Choices: modelChoices},
		{Type: wire.ComponentSegmented, Name: "span", Value: ps.budgetSpan(), Choices: []wire.Choice{
			{Value: budget.Daily, Title: tr.daily}, {Value: budget.Weekly, Title: tr.weekly},
		}, Action: &wire.Action{ID: "budget-span"}},
		{Type: wire.ComponentField, Kind: "number", Name: "limit", Label: tr.limitLabel, Placeholder: "1000000"},
		{Type: wire.ComponentButton, Title: tr.saveBudget, Action: &wire.Action{ID: "budget-set", Submit: true}},
	}
	return []wire.Section{{Title: tr.currentBudgets, Items: items}, {Title: tr.addOrEdit, Items: form}}
}

// setBudget reads the form and stores the budget.
func (a *App) setBudget(values map[string]string, fallbackSpan string, tr *texts) error {
	limit, err := strconv.ParseInt(strings.TrimSpace(values["limit"]), 10, 64)
	if err != nil {
		return errors.New(tr.errLimitInt)
	}
	span := values["span"]
	if span == "" {
		span = fallbackSpan
	}
	if span == "" {
		span = budget.Daily
	}
	return a.bf.Set(budget.Budget{Model: values["model"], Span: span, Limit: limit})
}

// gateways is the account list, shown only when the hub could provide it.
func gateways(ga hub.GatewayAccounts, tr *texts) wire.Section {
	if len(ga.Accounts) == 0 {
		return wire.Section{
			Title: tr.gatewaysTitle,
			Items: []wire.Component{{Type: wire.ComponentText, Style: "secondary", Text: tr.gatewaysEmpty}},
		}
	}
	shown := ga.Accounts
	if len(shown) > tableRowsMost {
		shown = ga.Accounts[:tableRowsMost]
	}
	rows := make([][]string, 0, len(shown))
	for _, ac := range shown {
		window := "—"
		if len(ac.Windows) > 0 && ac.Windows[0].UsedRatio != nil {
			if r := *ac.Windows[0].UsedRatio; !math.IsNaN(r) && !math.IsInf(r, 0) {
				window = fmt.Sprintf("%.0f%%", r*100)
			}
		}
		rows = append(rows, []string{clipRunes(ac.Provider, 120), clipRunes(ac.Name, 120), clipRunes(ac.Status, 120), window})
	}
	footer := ""
	if len(ga.Accounts) > tableRowsMost {
		footer = fmt.Sprintf(tr.gatewaysMore, tableRowsMost, len(ga.Accounts))
	}
	return wire.Section{Title: tr.gatewaysTitle, Footer: footer, Items: []wire.Component{{
		Type: wire.ComponentTable,
		Columns: []wire.TableColumn{
			{Title: tr.colProvider}, {Title: tr.colAccount}, {Title: tr.colStatus}, {Title: tr.colUsed, Align: "end"},
		},
		Rows: rows,
	}}}
}
