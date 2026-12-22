package main

// Managed rulebook views and interactive actions:
//   - Entry cards on the Start tab (rulebooksHeroSection) and Rule & Guardrail Ledger page
//     (rulebooksLedgerEntrySection), strictly preserving the 5-tab barTabs invariant.
//   - Deep-linkable standalone routes inside enkeep-memory:
//       Open: "rulebooks" (or Tab: "rulebooks") -> overview & multi-rulebook switcher
//       Open: "rb:<slug>"                       -> active rules grouped by section + line/byte budget progress
//       Open: "rb:<slug>:new"                   -> create rule form with inline conflict/budget/secret feedback
//       Open: "rb:<slug>:preview"               -> read-only deterministic Markdown preview
//       Open: "rb:<slug>:history"               -> read-only archived history (superseded/expired/wrong)
//       Open: "rbe:<slug>/<id>" or "rbe:<id>"   -> single rule edit/retire/restore + bidirectional supersede chain
//   - All writes go through rulebook.Service.Upsert / Retire forwarding Hub owner_ui_token so Hub records
//     audit provenance as by="user", source.ui="enkeep-memory", with zero local SSOT files.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	tabRulebooks         = "rulebooks"
	rulebookRowsPerPage  = 60
	rulebookChainMaxShow = 30
	rulebookFeedbackCap  = 32
	rulebookReadTimeout  = 2 * time.Second
)

type ownerUITokenCtxKey struct{}

// withOwnerUIToken attaches a Hub-issued short-lived owner_ui_token from ui.action RPC params to ctx.
func withOwnerUIToken(ctx context.Context, token string) context.Context {
	token = strings.TrimSpace(token)
	if token == "" {
		return ctx
	}
	return context.WithValue(ctx, ownerUITokenCtxKey{}, token)
}

// ownerUITokenFrom extracts the Hub owner_ui_token from ctx first, falling back to values["owner_ui_token"].
// The token is never logged, stored in view state, or echoed back in UI components.
func ownerUITokenFrom(ctx context.Context, values map[string]string) string {
	if ctx != nil {
		if tok, ok := ctx.Value(ownerUITokenCtxKey{}).(string); ok && strings.TrimSpace(tok) != "" {
			return strings.TrimSpace(tok)
		}
	}
	if values != nil {
		if tok := strings.TrimSpace(values["owner_ui_token"]); tok != "" {
			return tok
		}
	}
	return ""
}

// rbFeedback holds transient in-memory structured feedback rendered inside the rulebook page
// after a create/edit/retire/restore action (secret block, conflicts, budget overflow, 409, or degradation).
type rbFeedback struct {
	Kind          string // ok | noop | secret | conflict | budget | conflict_409 | waiting_hub | no_scope | error
	Tone          string
	Slug          string
	EntryID       string
	TitleZH       string
	TitleEN       string
	DetailZH      string
	DetailEN      string
	Conflicts     []rulebook.ConflictCandidate
	Budget        *rulebook.BudgetReport
	CurrentHeadID string
	Draft         map[string]string
}

func sanitizeRBDraft(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		if k == "owner_ui_token" {
			continue
		}
		out[k] = v
	}
	return out
}

func (a *app) putRBFeedback(fb *rbFeedback) string {
	if a == nil || fb == nil {
		return ""
	}
	a.rbFBMu.Lock()
	defer a.rbFBMu.Unlock()
	if a.rbFB == nil {
		a.rbFB = make(map[string]*rbFeedback, 8)
	}
	a.rbFBSeq++
	id := fmt.Sprintf("rbfb-%d", a.rbFBSeq)
	a.rbFB[id] = fb
	a.rbFBOrder = append(a.rbFBOrder, id)
	for len(a.rbFBOrder) > rulebookFeedbackCap {
		oldest := a.rbFBOrder[0]
		a.rbFBOrder = a.rbFBOrder[1:]
		delete(a.rbFB, oldest)
	}
	return id
}

func (a *app) getRBFeedback(id string) *rbFeedback {
	if a == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	a.rbFBMu.Lock()
	defer a.rbFBMu.Unlock()
	return a.rbFB[id]
}

// isRulebookOpen reports whether s.Open addresses one of the managed rulebook views.
func isRulebookOpen(open string) bool {
	return open == tabRulebooks || strings.HasPrefix(open, "rb:") || strings.HasPrefix(open, "rbe:")
}

// isRulebookAction reports whether an action ID belongs to managed rulebook UI operations.
func isRulebookAction(act string) bool {
	return strings.HasPrefix(act, "rb:")
}

// parseRulebookOpen parses rulebook Open routes safely even when rulebook slugs contain colons (e.g. "project:alpha").
func parseRulebookOpen(open string) (kind, slug, entryID string) {
	switch {
	case open == tabRulebooks:
		return "list", "", ""
	case strings.HasPrefix(open, "rb:"):
		rest := strings.TrimPrefix(open, "rb:")
		switch {
		case strings.HasSuffix(rest, ":new"):
			return "new", strings.TrimSuffix(rest, ":new"), ""
		case strings.HasSuffix(rest, ":preview"):
			return "preview", strings.TrimSuffix(rest, ":preview"), ""
		case strings.HasSuffix(rest, ":history"):
			return "history", strings.TrimSuffix(rest, ":history"), ""
		default:
			return "view", rest, ""
		}
	case strings.HasPrefix(open, "rbe:"):
		rest := strings.TrimPrefix(open, "rbe:")
		if sl, id, ok := strings.Cut(rest, "/"); ok {
			return "entry", sl, id
		}
		return "entry", "", rest
	}
	return "", "", ""
}

func rbSlugActionID(prefix, slug string) string {
	id := prefix + ":" + slug
	if len(id) <= 128 {
		return id
	}
	return prefix + ":" + hashKey(slug)
}

func rbEntryActionID(prefix, slug, entryID string) string {
	id := prefix + ":" + slug + "/" + entryID
	if len(id) <= 128 {
		return id
	}
	return prefix + ":" + hashKey(slug, entryID)
}

// rbDegraded classifies Hub degradation errors without ever exposing raw transport panics.
func rbDegraded(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, hubapi.ErrWaitingHub):
		return "waiting_hub"
	case errors.Is(err, hubapi.ErrNoScope):
		return "no_scope"
	case errors.Is(err, rulebook.ErrClientUnavailable):
		return "unavailable"
	default:
		return "error"
	}
}

type rulebookOverviewItem struct {
	Config rulebook.Config
	Result rulebook.ListResult
	Err    error
}

type rulebookCatalog struct {
	Items            []rulebookOverviewItem
	FallbackEntries  map[string][]hubapi.LedgerEntry
	Degraded         string // "" | waiting_hub | no_scope | unavailable | error
	ReadOnlyFallback bool
	Err              error
}

// loadRulebookCatalog fetches configured rulebooks and per-rulebook summary snapshots via ListRulebooks + GetRulebook.
// If assistant.rulebooks.list returns ErrWaitingHub, it falls back to LedgerRaw read-only discovery so read views stay usable.
func (a *app) loadRulebookCatalog(ctx context.Context) rulebookCatalog {
	svc := a.rulebookService()
	if svc == nil || svc.Client == nil {
		return rulebookCatalog{Degraded: "unavailable", Err: rulebook.ErrClientUnavailable}
	}
	rbs, err := svc.ListRulebooks(ctx)
	if err != nil {
		deg := rbDegraded(err)
		if deg == "waiting_hub" {
			if fbConfigs, bySlug, fbErr := svc.DiscoverFromLedger(ctx); fbErr == nil && len(fbConfigs) > 0 {
				now := time.Now()
				if svc.Now != nil {
					now = svc.Now()
				}
				items := make([]rulebookOverviewItem, 0, len(fbConfigs))
				for _, cfg := range fbConfigs {
					budget := rulebook.EffectiveBudget(cfg, svc.SectionMaxLines, svc.SectionMaxBytes)
					res := rulebook.ListFromEntries(cfg, bySlug[cfg.Slug], rulebook.ListOptions{Rulebook: cfg.Slug, Status: "active"}, budget, now)
					items = append(items, rulebookOverviewItem{Config: cfg, Result: res})
				}
				return rulebookCatalog{
					Items:            items,
					FallbackEntries:  bySlug,
					Degraded:         "waiting_hub",
					ReadOnlyFallback: true,
					Err:              err,
				}
			}
		}
		return rulebookCatalog{Degraded: deg, Err: err}
	}
	items := make([]rulebookOverviewItem, 0, len(rbs))
	for _, cfg := range rbs {
		res, gerr := svc.GetRulebook(ctx, cfg.Slug)
		if gerr != nil {
			items = append(items, rulebookOverviewItem{Config: cfg, Err: gerr})
			continue
		}
		items = append(items, rulebookOverviewItem{Config: cfg, Result: res})
	}
	return rulebookCatalog{Items: items}
}

func (a *app) loadRulebookList(ctx context.Context, opts rulebook.ListOptions) (res rulebook.ListResult, allConfigs []rulebook.Config, degraded string, readOnlyFallback bool, err error) {
	svc := a.rulebookService()
	if svc == nil || svc.Client == nil {
		return rulebook.ListResult{}, nil, "unavailable", false, rulebook.ErrClientUnavailable
	}
	rbs, lerr := svc.ListRulebooks(ctx)
	if lerr == nil {
		allConfigs = rbs
		res, err = svc.List(ctx, opts)
		if err != nil {
			degraded = rbDegraded(err)
		}
		return res, allConfigs, degraded, false, err
	}
	degraded = rbDegraded(lerr)
	if degraded == "waiting_hub" {
		if fbConfigs, bySlug, fbErr := svc.DiscoverFromLedger(ctx); fbErr == nil {
			allConfigs = fbConfigs
			for _, cfg := range fbConfigs {
				if cfg.Slug == opts.Rulebook {
					now := time.Now()
					if svc.Now != nil {
						now = svc.Now()
					}
					budget := rulebook.EffectiveBudget(cfg, svc.SectionMaxLines, svc.SectionMaxBytes)
					res = rulebook.ListFromEntries(cfg, bySlug[cfg.Slug], opts, budget, now)
					return res, allConfigs, "waiting_hub", true, nil
				}
			}
		}
	}
	return rulebook.ListResult{}, nil, degraded, false, lerr
}

// ---- Entry cards on Start tab & Rule/Guardrail Ledger page --------------------------------------------------------

// rulebooksHeroSection renders the Managed Rulebooks hero entry card on the Start tab.
// It uses a bounded timeout so it never slows down or breaks the existing 5 tabs.
func (a *app) rulebooksHeroSection(ctx context.Context, t tr) wire.Section {
	tctx, cancel := context.WithTimeout(ctx, rulebookReadTimeout)
	defer cancel()
	cat := a.loadRulebookCatalog(tctx)
	return a.buildRulebooksEntrySection(t, cat,
		t.s("托管规矩集", "Managed rulebooks"),
		t.s("由 Hub 统一维护的通用规则集：有更新替代关系、行数和篇幅限制，只读取展示，与你的个人记忆分开保存。",
			"Generic rule sets maintained by the Hub, with update chains, line and length limits, and read-only views; kept separate from your personal memory."),
		false,
	)
}

// rulebooksLedgerEntrySection renders a prominent Managed Rulebooks entry card at the top of the
// Rule & Guardrail Ledger page (Open: "ledger"), pushing into page_rulebook.go without adding a 6th tab.
func (a *app) rulebooksLedgerEntrySection(ctx context.Context, t tr) wire.Section {
	tctx, cancel := context.WithTimeout(ctx, rulebookReadTimeout)
	defer cancel()
	cat := a.loadRulebookCatalog(tctx)
	return a.buildRulebooksEntrySection(t, cat,
		t.s("托管规矩集（Hub 权威账本）", "Managed rulebooks (Hub ledger)"),
		t.s("托管规矩集直接读写 Hub 权威账本，独立于下方本地自动归纳的规则账本，不会混入个人常驻记忆块。",
			"Managed rulebooks read and write the Hub ledger directly, kept strictly separate from the local extracted rule ledger below and never mixed into personal standing memory."),
		true,
	)
}

func (a *app) buildRulebooksEntrySection(t tr, cat rulebookCatalog, title, footer string, showQuickJumps bool) wire.Section {
	openList := ext.Open("open:rulebooks", "", page{Tab: tabStart, Open: tabRulebooks}, t.s("托管规矩集", "Managed rulebooks"))
	if cat.Degraded != "" && !cat.ReadOnlyFallback {
		var sub string
		var badge *wire.Badge
		switch cat.Degraded {
		case "waiting_hub":
			sub = t.s("等待 Hub 升级提供规矩集接口；点开查看兼容性说明", "Waiting for Hub rulebook RPC support; tap for compatibility details")
			badge = &wire.Badge{Text: t.s("等 Hub 升级", "Waiting for Hub"), Tone: wire.ToneCaution}
		case "no_scope":
			sub = t.s("尚未授予账本访问权限；点开查看授权说明", "Ledger permission not granted yet; tap for details")
			badge = &wire.Badge{Text: t.s("待授权", "Needs grant"), Tone: wire.ToneCaution}
		case "unavailable":
			sub = t.s("当前未连接 Hub 账本；连上 Hub 后可在此管理规矩集", "Hub ledger not connected; connect to Hub to manage rulebooks here")
			badge = &wire.Badge{Text: t.s("未连接", "Offline"), Tone: wire.ToneNeutral}
		default:
			sub = t.s("读取托管规矩集失败；点开查看详情或重试", "Could not load managed rulebooks; tap for details or retry")
			badge = &wire.Badge{Text: t.s("读取异常", "Read error"), Tone: wire.ToneCaution}
		}
		return wire.Section{
			Title:  title,
			Footer: footer,
			Items:  []wire.Component{row(t.s("托管规矩集", "Managed rulebooks"), sub, badge, openList)},
		}
	}
	if len(cat.Items) == 0 {
		return wire.Section{
			Title:  title,
			Footer: footer,
			Items: []wire.Component{
				row(
					t.s("托管规矩集", "Managed rulebooks"),
					t.s("Hub 尚未配置托管规矩集；在 Hub 设置中按需启用后即可在此查看与维护", "No managed rulebooks configured on the Hub yet; enable in Hub settings to browse and edit here"),
					&wire.Badge{Text: t.s("0 个", "0 sets"), Tone: wire.ToneNeutral},
					openList,
				),
			},
		}
	}

	totalActive, totalHistory, totalDue, totalExpiring := 0, 0, 0, 0
	peakRatio := 0.0
	peakLines, peakMax := 0, 0
	anyOver := false
	for _, it := range cat.Items {
		if it.Err != nil {
			continue
		}
		totalActive += it.Result.ActiveCount
		totalHistory += it.Result.HistoryCount
		totalDue += it.Result.ReviewDueCount
		totalExpiring += it.Result.ExpiringSoonCount
		b := it.Result.Budget
		if !b.WithinBudget {
			anyOver = true
		}
		if b.MaxLines > 0 {
			r := float64(b.Lines) / float64(b.MaxLines)
			if r >= peakRatio {
				peakRatio = r
				peakLines = b.Lines
				peakMax = b.MaxLines
			}
		}
	}

	subParts := []string{
		t.f("%d 个规矩集", "%d rulebook(s)", len(cat.Items)),
		t.f("现行 %d 条", "%d active", totalActive),
		t.f("历史 %d 条", "%d archived", totalHistory),
	}
	if peakMax > 0 {
		subParts = append(subParts, t.f("最高水位 %d/%d 行", "peak %d/%d lines", peakLines, peakMax))
	}
	if cat.ReadOnlyFallback {
		subParts = append(subParts, t.s("只读兼容模式", "read-only fallback"))
	}

	badge := &wire.Badge{Text: t.f("%d 条生效", "%d active", totalActive), Tone: wire.TonePositive}
	switch {
	case anyOver:
		badge = &wire.Badge{Text: t.s("超预算", "Over budget"), Tone: wire.ToneDanger}
	case totalDue > 0:
		badge = &wire.Badge{Text: t.f("待复核 %d", "%d review due", totalDue), Tone: wire.ToneDanger}
	case totalExpiring > 0:
		badge = &wire.Badge{Text: t.f("临期 %d", "%d expiring", totalExpiring), Tone: wire.ToneCaution}
	case peakRatio >= 0.80:
		badge = &wire.Badge{Text: t.f("水位 %d%%", "%d%% full", int(peakRatio*100)), Tone: wire.ToneCaution}
	case cat.ReadOnlyFallback:
		badge = &wire.Badge{Text: t.s("只读降级", "Read-only"), Tone: wire.ToneCaution}
	}

	items := []wire.Component{
		row(
			t.s("托管规矩集总览", "Managed rulebooks overview"),
			short(strings.Join(subParts, " · "), 300),
			badge,
			openList,
		),
	}

	// Direct jump row when only 1 rulebook is configured (saves one tap),
	// or up to 3 quick-jump rows when rendered at the top of the Ledger page.
	quickLimit := 0
	if len(cat.Items) == 1 {
		quickLimit = 1
	} else if showQuickJumps {
		quickLimit = min(len(cat.Items), 3)
	}
	for i := 0; i < quickLimit; i++ {
		items = append(items, rulebookSummaryRow(t, cat.Items[i], "open:rb:quick:"))
	}

	return wire.Section{
		Title:  title,
		Footer: footer,
		Items:  items,
	}
}

func rulebookSummaryRow(t tr, it rulebookOverviewItem, actionPrefix string) wire.Component {
	cfg := it.Config
	title := strings.TrimSpace(cfg.Title)
	if title == "" {
		title = cfg.Slug
	}
	act := ext.Open(actionPrefix+hashKey(cfg.Slug), "", page{Tab: tabStart, Open: "rb:" + cfg.Slug}, short(title, 28))
	if it.Err != nil {
		return row(
			short(title, 90),
			short(cfg.Slug+" · "+rbErrSummary(t, it.Err), 300),
			&wire.Badge{Text: t.s("待检查", "Check"), Tone: wire.ToneCaution},
			act,
		)
	}
	res := it.Result
	b := res.Budget
	subParts := []string{}
	if desc := strings.TrimSpace(cfg.Description); desc != "" {
		subParts = append(subParts, short(desc, 80))
	}
	subParts = append(subParts,
		t.f("现行 %d · 历史 %d", "%d active · %d archived", res.ActiveCount, res.HistoryCount),
		t.f("%d/%d 行 · %d/%d B", "%d/%d lines · %d/%d B", b.Lines, b.MaxLines, b.Bytes, b.MaxBytes),
	)
	badge := rulebookHealthBadge(t, res)
	return row(short(title, 90), short(strings.Join(subParts, " · "), 300), badge, act)
}

func rulebookHealthBadge(t tr, res rulebook.ListResult) *wire.Badge {
	b := res.Budget
	linePct := budgetPercent(b.Lines, b.MaxLines)
	bytePct := budgetPercent(b.Bytes, b.MaxBytes)
	maxPct := max(linePct, bytePct)
	switch {
	case !b.WithinBudget:
		return &wire.Badge{Text: t.s("超预算", "Over budget"), Tone: wire.ToneDanger}
	case res.ReviewDueCount > 0:
		return &wire.Badge{Text: t.f("待复核 %d", "%d review due", res.ReviewDueCount), Tone: wire.ToneDanger}
	case maxPct >= 95:
		return &wire.Badge{Text: t.f("%d%% 贴顶", "%d%% critical", maxPct), Tone: wire.ToneDanger}
	case res.ExpiringSoonCount > 0:
		return &wire.Badge{Text: t.f("临期 %d", "%d expiring", res.ExpiringSoonCount), Tone: wire.ToneCaution}
	case maxPct >= 80:
		return &wire.Badge{Text: t.f("%d%% 预警", "%d%% high", maxPct), Tone: wire.ToneCaution}
	default:
		return &wire.Badge{Text: t.f("%d 条生效", "%d active", res.ActiveCount), Tone: wire.TonePositive}
	}
}

// ---- Route dispatcher for rulebook Open pages ---------------------------------------------------------------------

func (a *app) rulebookOpenView(ctx context.Context, t tr, s page) *wire.View {
	kind, slug, entryID := parseRulebookOpen(s.Open)
	switch kind {
	case "list":
		return a.rulebooksPage(ctx, t, s)
	case "view":
		return a.rulebookDetailPage(ctx, t, s, slug)
	case "new":
		return a.rulebookNewPage(ctx, t, s, slug)
	case "preview":
		return a.rulebookPreviewPage(ctx, t, s, slug)
	case "history":
		return a.rulebookHistoryPage(ctx, t, s, slug)
	case "entry":
		return a.rulebookEntryPage(ctx, t, s, slug, entryID)
	default:
		return a.rulebooksPage(ctx, t, s)
	}
}

// ---- Page 1: Rulebooks Overview & Switcher (Open: "rulebooks" / Tab: "rulebooks") --------------------------------

func (a *app) rulebooksPage(ctx context.Context, t tr, s page) *wire.View {
	v := &wire.View{
		Title:    t.s("托管规矩集", "Managed rulebooks"),
		Sections: []wire.Section{},
	}
	if sec, ok := a.rbFeedbackSection(t, s.FB, ""); ok {
		v.Sections = append(v.Sections, sec)
	}
	cat := a.loadRulebookCatalog(ctx)
	if cat.Degraded != "" {
		v.Sections = append(v.Sections, rbDegradedSection(t, cat.Degraded, cat.ReadOnlyFallback, cat.Err))
	}
	if len(cat.Items) == 0 {
		if cat.Degraded == "" {
			v.Sections = append(v.Sections, wire.Section{
				Items: []wire.Component{
					{
						Type:   wire.ComponentEmpty,
						Title:  t.s("尚未配置托管规矩集", "No managed rulebooks configured"),
						Detail: t.s("在 Hub 设置（assistant.rulebooks）中注册一个或多个通用规矩集后，即可在这里查看预算水位、按分组浏览、新增或修订规矩，并预览只读渲染稿。", "Register one or more generic rulebooks in Hub settings (assistant.rulebooks) to track line/byte budgets, browse by group, create or revise rules, and preview read-only Markdown views here."),
					},
					button(t.s("刷新列表", "Refresh list"), "rb:refresh", ""),
				},
			})
		} else {
			v.Sections = append(v.Sections, wire.Section{
				Items: []wire.Component{button(t.s("重试连接", "Retry"), "rb:refresh", "")},
			})
		}
		return v
	}

	totalActive, totalHistory, totalDue, totalExpiring := 0, 0, 0, 0
	for _, it := range cat.Items {
		if it.Err != nil {
			continue
		}
		totalActive += it.Result.ActiveCount
		totalHistory += it.Result.HistoryCount
		totalDue += it.Result.ReviewDueCount
		totalExpiring += it.Result.ExpiringSoonCount
	}
	alertTone := wire.ToneNeutral
	if totalDue > 0 {
		alertTone = wire.ToneDanger
	} else if totalExpiring > 0 {
		alertTone = wire.ToneCaution
	}
	v.Sections = append(v.Sections, wire.Section{
		Items: []wire.Component{
			{
				Type: wire.ComponentStatGrid,
				Stats: []wire.Stat{
					{Label: t.s("规矩集", "Rulebooks"), Value: fmt.Sprint(len(cat.Items))},
					{Label: t.s("现行规矩", "Active rules"), Value: fmt.Sprint(totalActive), Tone: wire.TonePositive},
					{Label: t.s("历史归档", "Archived"), Value: fmt.Sprint(totalHistory)},
					{
						Label:  t.s("提醒", "Alerts"),
						Value:  fmt.Sprint(totalDue + totalExpiring),
						Detail: t.f("待复核 %d · 临期 %d", "review %d · expiring %d", totalDue, totalExpiring),
						Tone:   alertTone,
					},
				},
			},
			button(t.s("刷新全部规矩集", "Refresh all rulebooks"), "rb:refresh", ""),
		},
	})

	rows := make([]wire.Component, 0, len(cat.Items))
	for _, it := range cat.Items {
		rows = append(rows, rulebookSummaryRow(t, it, "open:rb:"))
	}
	v.Sections = append(v.Sections, wire.Section{
		Title:  t.f("全部规矩集（%d）", "All rulebooks (%d)", len(cat.Items)),
		Footer: t.s("点开任意规矩集可查看行数/字节预算进度、按分组管理现行规矩、预览渲染 Markdown 与追溯历史替代链。", "Open any rulebook to inspect line/byte budget progress, manage active rules by group, preview rendered Markdown, and trace supersede history."),
		Items:  rows,
	})
	return v
}

// ---- Page 2: Single Rulebook Active View (Open: "rb:<slug>") ------------------------------------------------------

func (a *app) rulebookDetailPage(ctx context.Context, t tr, s page, slug string) *wire.View {
	titleFallback := slug
	if titleFallback == "" {
		titleFallback = t.s("托管规矩集", "Managed rulebook")
	}
	v := &wire.View{Title: titleFallback, Sections: []wire.Section{}}
	if !rulebook.ValidSlug(slug) {
		v.Sections = append(v.Sections, wire.Section{
			Items: []wire.Component{empty(t.s("无效的规矩集标识", "Invalid rulebook slug"))},
		})
		return v
	}

	// Translate page.Show filter into rulebook.ListOptions.
	filterVal := strings.TrimSpace(s.Show)
	if filterVal == "" {
		filterVal = "all"
	}
	opts := rulebook.ListOptions{
		Rulebook: slug,
		Status:   "active",
		Query:    strings.TrimSpace(s.Query),
	}
	switch {
	case strings.HasPrefix(filterVal, "group:"):
		opts.Group = strings.TrimPrefix(filterVal, "group:")
	case filterVal == "expiring":
		opts.ExpiringDays = 7
	case filterVal == "review_due":
		opts.ReviewDueOnly = true
	default:
		filterVal = "all"
	}

	res, allConfigs, degraded, readOnlyFallback, err := a.loadRulebookList(ctx, opts)
	if err != nil {
		if sec, ok := a.rbFeedbackSection(t, s.FB, slug); ok {
			v.Sections = append(v.Sections, sec)
		}
		if errors.Is(err, rulebook.ErrRulebookNotFound) {
			v.Sections = append(v.Sections, wire.Section{
				Items: []wire.Component{
					empty(t.f("找不到规矩集「%s」", "Rulebook %q was not found", slug)),
					row(t.s("返回全部规矩集", "Back to all rulebooks"), "", nil, ext.Open("open:rulebooks", "", page{Tab: tabStart, Open: tabRulebooks}, t.s("托管规矩集", "Managed rulebooks"))),
				},
			})
			return v
		}
		v.Sections = append(v.Sections,
			rbDegradedSection(t, rbDegraded(err), false, err),
			wire.Section{Items: []wire.Component{
				button(t.s("重试", "Retry"), "rb:refresh", ""),
				row(t.s("返回全部规矩集", "Back to all rulebooks"), "", nil, ext.Open("open:rulebooks", "", page{Tab: tabStart, Open: tabRulebooks}, t.s("托管规矩集", "Managed rulebooks"))),
			}},
		)
		return v
	}

	cfg := res.Rulebook
	title := strings.TrimSpace(cfg.Title)
	if title == "" {
		title = cfg.Slug
	}
	v.Title = short(title, 80)

	if sec, ok := a.rbFeedbackSection(t, s.FB, cfg.Slug); ok {
		v.Sections = append(v.Sections, sec)
	}
	if degraded != "" {
		v.Sections = append(v.Sections, rbDegradedSection(t, degraded, readOnlyFallback, nil))
	}

	// Multi-rulebook switcher section when more than one rulebook is configured.
	if len(allConfigs) > 1 {
		var swItems []wire.Component
		for _, other := range allConfigs {
			if other.Slug == cfg.Slug {
				continue
			}
			ot := strings.TrimSpace(other.Title)
			if ot == "" {
				ot = other.Slug
			}
			swItems = append(swItems, row(
				short(ot, 60),
				short(other.Slug, 80),
				&wire.Badge{Text: t.s("切换", "Switch"), Tone: wire.ToneNeutral},
				ext.Open("open:rb:sw:"+hashKey(other.Slug), "", page{Tab: tabStart, Open: "rb:" + other.Slug}, short(ot, 24)),
			))
			if len(swItems) >= 6 {
				break
			}
		}
		swItems = append(swItems, row(
			t.f("查看全部规矩集（%d）", "View all rulebooks (%d)", len(allConfigs)),
			"",
			nil,
			ext.Open("open:rulebooks", "", page{Tab: tabStart, Open: tabRulebooks}, t.s("托管规矩集", "Managed rulebooks")),
		))
		v.Sections = append(v.Sections, wire.Section{
			Title: t.s("切换规矩集", "Switch rulebook"),
			Items: swItems,
		})
	}

	// Overview & hard budget progress section.
	b := res.Budget
	linePct := budgetPercent(b.Lines, b.MaxLines)
	bytePct := budgetPercent(b.Bytes, b.MaxBytes)
	lineRatio := clampedRatio(b.Lines, b.MaxLines)
	byteRatio := clampedRatio(b.Bytes, b.MaxBytes)
	lineTone := budgetTone(b.Lines, b.MaxLines)
	byteTone := budgetTone(b.Bytes, b.MaxBytes)

	overviewItems := []wire.Component{}
	if desc := strings.TrimSpace(cfg.Description); desc != "" {
		overviewItems = append(overviewItems, text(short(desc, 600)))
	}
	shaShort := res.RenderedSHA256
	if len(shaShort) > 12 {
		shaShort = shaShort[:12]
	}
	metaParts := []string{
		"slug: " + cfg.Slug,
		fmt.Sprintf("rev %d", res.Revision),
	}
	if shaShort != "" {
		metaParts = append(metaParts, "sha256: "+shaShort)
	}
	if cfg.Materialize.Enabled && strings.TrimSpace(cfg.Materialize.TargetSlug) != "" {
		metaParts = append(metaParts, t.f("只读物化目标：%s", "read-only view target: %s", cfg.Materialize.TargetSlug))
	}
	overviewItems = append(overviewItems, secondary(short(strings.Join(metaParts, " · "), 300)))

	alertTone := wire.ToneNeutral
	if res.ReviewDueCount > 0 {
		alertTone = wire.ToneDanger
	} else if res.ExpiringSoonCount > 0 {
		alertTone = wire.ToneCaution
	}
	overviewItems = append(overviewItems,
		wire.Component{
			Type: wire.ComponentStatGrid,
			Stats: []wire.Stat{
				{Label: t.s("现行规矩", "Active"), Value: fmt.Sprint(res.ActiveCount), Tone: wire.TonePositive},
				{Label: t.s("行预算", "Lines"), Value: fmt.Sprintf("%d/%d", b.Lines, b.MaxLines), Tone: lineTone},
				{Label: t.s("字节预算", "Bytes"), Value: fmt.Sprintf("%s/%s", kb(b.Bytes), kb(b.MaxBytes)), Detail: fmt.Sprintf("%d/%d B", b.Bytes, b.MaxBytes), Tone: byteTone},
				{Label: t.s("历史", "History"), Value: fmt.Sprint(res.HistoryCount), Detail: t.f("待复核 %d · 临期 %d", "review %d · exp %d", res.ReviewDueCount, res.ExpiringSoonCount), Tone: alertTone},
			},
		},
		wire.Component{
			Type:   wire.ComponentProgress,
			Label:  t.f("行数预算：%d / %d 行（%d%%）", "Line budget: %d / %d lines (%d%%)", b.Lines, b.MaxLines, linePct),
			Ratio:  &lineRatio,
			Detail: budgetDetail(t, b.Lines, b.MaxLines, t.s("行", "lines")),
			Tone:   lineTone,
		},
		wire.Component{
			Type:   wire.ComponentProgress,
			Label:  t.f("字节预算：%d / %d 字节（%d%%）", "Byte budget: %d / %d bytes (%d%%)", b.Bytes, b.MaxBytes, bytePct),
			Ratio:  &byteRatio,
			Detail: budgetDetail(t, b.Bytes, b.MaxBytes, t.s("字节", "bytes")),
			Tone:   byteTone,
		},
	)
	if !b.WithinBudget {
		overviewItems = append(overviewItems, toned(
			t.f("当前已超出硬预算（行超 %+d · 字节超 %+d），新增规矩前请先精简或退役旧规矩。",
				"Budget currently exceeded (lines %+d, bytes %+d); trim or retire rules before adding more.",
				b.LineExcess, b.ByteExcess),
			wire.ToneDanger,
		))
	}

	addTitle := t.s("+ 新增规矩", "+ Add rule")
	if degraded == "waiting_hub" {
		addTitle = t.s("+ 新增规矩（待 Hub 升级）", "+ Add rule (waiting for Hub)")
	} else if degraded == "no_scope" {
		addTitle = t.s("+ 新增规矩（待授权）", "+ Add rule (needs grant)")
	}
	overviewItems = append(overviewItems,
		wire.Component{
			Type:   wire.ComponentButton,
			Title:  addTitle,
			Action: ext.Open("open:rb:new:"+hashKey(cfg.Slug), "", page{Tab: tabStart, Open: "rb:" + cfg.Slug + ":new"}, t.s("新增规矩", "Add rule")),
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Title:  t.s("预览渲染 Markdown", "Preview Markdown"),
			Action: ext.Open("open:rb:prev:"+hashKey(cfg.Slug), "", page{Tab: tabStart, Open: "rb:" + cfg.Slug + ":preview"}, t.s("渲染预览", "Markdown preview")),
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Title:  t.f("已退役 / 历史（%d）", "Archived history (%d)", res.HistoryCount),
			Action: ext.Open("open:rb:hist:"+hashKey(cfg.Slug), "", page{Tab: tabStart, Open: "rb:" + cfg.Slug + ":history"}, t.s("历史归档", "Archived history")),
		},
		button(t.s("刷新", "Refresh"), "rb:refresh", ""),
	)
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("规矩集总览与预算", "Overview & budget"),
		Items: overviewItems,
	})

	// Build Filter & Search bar (Filter always has >= 2 choices and Value guaranteed in Choices).
	choices := []wire.Choice{{Value: "all", Title: t.s("全部现行", "All active")}}
	seenGroupChoice := map[string]bool{}
	for _, g := range cfg.Groups {
		g = strings.TrimSpace(g)
		if g != "" && !seenGroupChoice[g] {
			seenGroupChoice[g] = true
			choices = append(choices, wire.Choice{Value: "group:" + g, Title: short(g, 40)})
		}
	}
	for _, e := range res.Entries {
		g := strings.TrimSpace(e.Group)
		if g != "" && !seenGroupChoice[g] {
			seenGroupChoice[g] = true
			choices = append(choices, wire.Choice{Value: "group:" + g, Title: short(g, 40)})
		}
	}
	choices = append(choices,
		wire.Choice{Value: "expiring", Title: t.s("临近到期（7天）", "Expiring (7d)")},
		wire.Choice{Value: "review_due", Title: t.s("待复核", "Review due")},
	)
	if !slices.ContainsFunc(choices, func(c wire.Choice) bool { return c.Value == filterVal }) {
		filterVal = "all"
	}
	v.Filter = &wire.Filter{
		Name:    "rb_filter",
		Title:   t.s("筛选", "Filter"),
		Choices: choices,
		Value:   filterVal,
		Action:  wire.Action{ID: "rb:filter"},
	}
	v.Search = &wire.Search{
		Placeholder: t.s("搜规矩正文、key 或来源…", "Search rule text, key, or provenance…"),
		Value:       s.Query,
		Action:      wire.Action{ID: "rb:search"},
	}

	// Active rules grouped by section/group with pagination cap (60 rows/page).
	totalMatched := len(res.Entries)
	if totalMatched == 0 {
		msg := t.s("当前规矩集还没有活跃规矩。", "No active rules in this rulebook yet.")
		if filterVal != "all" || strings.TrimSpace(s.Query) != "" {
			msg = t.s("当前筛选或搜索条件下没有匹配的活跃规矩。", "No active rules match the current filter or search.")
		}
		v.Sections = append(v.Sections, wire.Section{
			Title: t.s("活跃规矩", "Active rules"),
			Items: []wire.Component{empty(msg)},
		})
		return v
	}

	from := parsePageOffset(s.Sub, totalMatched)
	to := min(totalMatched, from+rulebookRowsPerPage)
	sliceEntries := res.Entries[from:to]

	// Group the page slice in deterministic group order.
	byGroup := map[string][]rulebook.EntryView{}
	var groupOrder []string
	for _, e := range sliceEntries {
		g := e.Group
		if g == "" {
			g = rulebook.DefaultGroup
		}
		if _, exists := byGroup[g]; !exists {
			groupOrder = append(groupOrder, g)
		}
		byGroup[g] = append(byGroup[g], e)
	}
	// Preserve configured group order first, then remaining groups alphabetically.
	groupRank := func(g string) int {
		for i, cg := range cfg.Groups {
			if cg == g {
				return i
			}
		}
		return len(cfg.Groups)
	}
	sort.SliceStable(groupOrder, func(i, j int) bool {
		ri, rj := groupRank(groupOrder[i]), groupRank(groupOrder[j])
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(groupOrder[i]) < strings.ToLower(groupOrder[j])
	})

	now := time.Now()
	if svc := a.rulebookService(); svc != nil && svc.Now != nil {
		now = svc.Now()
	}
	for _, g := range groupOrder {
		list := byGroup[g]
		rows := make([]wire.Component, 0, len(list))
		for _, e := range list {
			rows = append(rows, rulebookActiveRow(t, cfg.Slug, e, now, degraded))
		}
		v.Sections = append(v.Sections, wire.Section{
			Title: t.f("%s（%d）", "%s (%d)", g, len(list)),
			Items: rows,
		})
	}

	// Pagination footer when > 60 entries match.
	if from > 0 || to < totalMatched {
		var nav []wire.Component
		nav = append(nav, secondary(t.f("当前显示第 %d–%d 条，共 %d 条活跃规矩", "Showing %d–%d of %d active rules", from+1, to, totalMatched)))
		if from > 0 {
			prev := max(0, from-rulebookRowsPerPage)
			p := s
			p.Sub = fmt.Sprint(prev)
			p.FB = ""
			nav = append(nav, row(t.s("上一页", "Previous page"), "", nil, ext.Open("open:rb:prevpage", "", p, title)))
		}
		if to < totalMatched {
			p := s
			p.Sub = fmt.Sprint(to)
			p.FB = ""
			nav = append(nav, row(t.f("下一页（剩余 %d 条）", "Next page (%d more)", totalMatched-to), "", nil, ext.Open("open:rb:nextpage", "", p, title)))
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.s("分页", "Pagination"), Items: nav})
	}
	return v
}

func rulebookActiveRow(t tr, slug string, e rulebook.EntryView, now time.Time, degraded string) wire.Component {
	prioTag := rbPriorityPrefix(t, e.Priority)
	title := short(prioTag+" "+e.EffectiveText, 110)

	subParts := []string{e.Key}
	if e.ProvenanceNote != "" {
		subParts = append(subParts, short(e.ProvenanceNote, 80))
	}
	if e.ExpiresAt != nil && !e.ExpiresAt.IsZero() {
		subParts = append(subParts, t.f("到期 %s", "expires %s", e.ExpiresAt.Format(time.DateOnly)))
	}
	if e.ReviewBy != "" {
		subParts = append(subParts, t.f("复核 %s", "review %s", e.ReviewBy))
	}
	if e.UntilCondition != "" {
		subParts = append(subParts, t.f("直至：%s", "until: %s", short(e.UntilCondition, 50)))
	}
	if e.Version > 1 {
		subParts = append(subParts, fmt.Sprintf("v%d", e.Version))
	}

	badge := rbEntryBadge(t, e, now)
	openDetail := ext.Open("open:rbe:"+hashKey(slug, e.ID), "", page{Tab: tabStart, Open: "rbe:" + slug + "/" + e.ID}, short(e.Key, 24))

	retireTitle := t.s("退役", "Retire")
	retireConfirm := t.f("确认退役规矩「%s」并移入历史归档？", "Retire rule %q and move it to archived history?", short(e.Key, 40))
	if degraded == "waiting_hub" {
		retireConfirm = t.s("当前 Hub 尚未升级写接口，确认尝试提交退役？", "Hub write RPC is not available yet; try submitting retire anyway?")
	} else if degraded == "no_scope" {
		retireConfirm = t.s("尚未授予写权限，确认尝试提交退役？", "Write permission is not granted yet; try submitting retire anyway?")
	}

	rowActions := []wire.RowAction{
		{
			Title:  t.s("编辑", "Edit"),
			Icon:   "edit",
			Action: *ext.Open("open:rbe:ed:"+hashKey(slug, e.ID), "", page{Tab: tabStart, Open: "rbe:" + slug + "/" + e.ID}, t.s("编辑规矩", "Edit rule")),
		},
		{
			Title: retireTitle,
			Icon:  "trash",
			Role:  wire.ButtonRoleDestructive,
			Swipe: true,
			Action: wire.Action{
				ID:      rbEntryActionID("rb:retire", slug, e.ID),
				Confirm: retireConfirm,
				Values:  map[string]string{"rulebook": slug, "entry_id": e.ID},
			},
		},
	}

	return wire.Component{
		Type:     wire.ComponentRow,
		Title:    title,
		Subtitle: short(strings.Join(subParts, " · "), 300),
		Badge:    badge,
		Action:   openDetail,
		Actions:  rowActions,
	}
}

func rbPriorityPrefix(t tr, p int) string {
	switch {
	case p >= rulebook.HardPriorityThreshold:
		return t.f("[硬 P%d]", "[Hard P%d]", p)
	case p >= 70:
		return t.f("[高优 P%d]", "[High P%d]", p)
	default:
		return fmt.Sprintf("[P%d]", p)
	}
}

func rbEntryBadge(t tr, e rulebook.EntryView, now time.Time) *wire.Badge {
	switch e.Status {
	case "superseded":
		return &wire.Badge{Text: t.s("已替代", "Superseded"), Tone: wire.ToneNeutral}
	case "expired":
		return &wire.Badge{Text: t.s("已过期", "Expired"), Tone: wire.ToneCaution}
	case "wrong":
		return &wire.Badge{Text: t.s("已撤回", "Wrong"), Tone: wire.ToneDanger}
	}
	if e.ReviewDue {
		return &wire.Badge{Text: t.s("待复核", "Review due"), Tone: wire.ToneDanger}
	}
	if e.ExpiringSoon && e.ExpiresAt != nil && !e.ExpiresAt.IsZero() {
		days := int(e.ExpiresAt.Sub(now).Hours() / 24)
		if days < 0 {
			days = 0
		}
		return &wire.Badge{Text: t.f("%d天后到期", "Due in %dd", days), Tone: wire.ToneCaution}
	}
	if e.Priority >= rulebook.HardPriorityThreshold {
		return &wire.Badge{Text: t.s("硬红线", "Hard"), Tone: wire.TonePositive}
	}
	return &wire.Badge{Text: t.s("生效", "Active"), Tone: wire.TonePositive}
}

// ---- Page 3: Create Rule Form (Open: "rb:<slug>:new") -------------------------------------------------------------

func (a *app) rulebookNewPage(ctx context.Context, t tr, s page, slug string) *wire.View {
	v := &wire.View{
		Title:    t.s("新增规矩", "Add rule"),
		Sections: []wire.Section{},
	}
	if !rulebook.ValidSlug(slug) {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{empty(t.s("无效的规矩集标识", "Invalid rulebook slug"))}})
		return v
	}

	res, _, degraded, readOnlyFallback, err := a.loadRulebookList(ctx, rulebook.ListOptions{Rulebook: slug, Status: "active"})
	if sec, ok := a.rbFeedbackSection(t, s.FB, slug); ok {
		v.Sections = append(v.Sections, sec)
	}
	if err != nil {
		v.Sections = append(v.Sections, rbDegradedSection(t, rbDegraded(err), false, err))
		return v
	}
	cfg := res.Rulebook
	title := strings.TrimSpace(cfg.Title)
	if title == "" {
		title = cfg.Slug
	}
	v.Title = t.f("新增规矩 · %s", "Add rule · %s", short(title, 30))

	if degraded != "" {
		v.Sections = append(v.Sections, rbDegradedSection(t, degraded, readOnlyFallback, nil))
	}

	b := res.Budget
	v.Sections = append(v.Sections, wire.Section{
		Items: []wire.Component{
			secondary(t.f("当前预算：%d/%d 行 · %d/%d 字节（提交时自动执行凭据拦截、三层去重与硬预算预检）",
				"Current budget: %d/%d lines · %d/%d bytes (validated for secrets, dedup/conflicts, and hard budgets on submit)",
				b.Lines, b.MaxLines, b.Bytes, b.MaxBytes)),
		},
	})

	var draft map[string]string
	if fb := a.getRBFeedback(s.FB); fb != nil && fb.Slug == slug {
		draft = fb.Draft
	}
	formFields := buildRuleFormFields(t, cfg, nil, draft)
	v.Sections = append(v.Sections, wire.Section{
		Title:  t.s("规矩内容", "Rule details"),
		Footer: t.s("保存后将直写 Hub 权威账本（by=user, source.ui=enkeep-memory），并自动失效本地短期缓存。", "Writes directly to the Hub ledger (by=user, source.ui=enkeep-memory) and invalidates the short in-memory cache."),
		Items:  formFields,
	})

	btnTitle := t.s("保存新增规矩", "Save new rule")
	if degraded == "waiting_hub" {
		btnTitle = t.s("保存新增规矩（待 Hub 升级）", "Save new rule (waiting for Hub)")
	} else if degraded == "no_scope" {
		btnTitle = t.s("保存新增规矩（待授权）", "Save new rule (needs grant)")
	}
	v.Sections = append(v.Sections, wire.Section{
		Items: []wire.Component{
			{
				Type:  wire.ComponentButton,
				Title: btnTitle,
				Action: &wire.Action{
					ID:     rbSlugActionID("rb:create", cfg.Slug),
					Submit: true,
					Values: map[string]string{"rulebook": cfg.Slug},
				},
			},
			row(t.s("返回规矩集", "Back to rulebook"), short(title, 60), nil,
				ext.Open("open:rb:back:"+hashKey(cfg.Slug), "", page{Tab: tabStart, Open: "rb:" + cfg.Slug}, short(title, 24))),
		},
	})
	return v
}

// ---- Page 4: Single Rule Detail, Edit, Retire/Restore & Supersede Chain (Open: "rbe:<slug>/<id>" | "rbe:<id>") ----

func (a *app) rulebookEntryPage(ctx context.Context, t tr, s page, slug, entryID string) *wire.View {
	v := &wire.View{
		Title:    t.s("规矩详情", "Rule detail"),
		Sections: []wire.Section{},
	}
	if sec, ok := a.rbFeedbackSection(t, s.FB, slug); ok {
		v.Sections = append(v.Sections, sec)
	}
	svc := a.rulebookService()
	if svc == nil || svc.Client == nil {
		v.Sections = append(v.Sections, rbDegradedSection(t, "unavailable", false, rulebook.ErrClientUnavailable))
		return v
	}

	var (
		cfg              rulebook.Config
		target           rulebook.EntryView
		chain            []rulebook.EntryView
		activeHead       *rulebook.EntryView
		degraded         string
		readOnlyFallback bool
		err              error
	)
	cfg, target, chain, activeHead, err = svc.EntryChain(ctx, slug, entryID)
	if err != nil {
		degraded = rbDegraded(err)
		if degraded == "waiting_hub" {
			if fbConfigs, bySlug, fbErr := svc.DiscoverFromLedger(ctx); fbErr == nil {
				now := time.Now()
				if svc.Now != nil {
					now = svc.Now()
				}
				found := false
				for _, fc := range fbConfigs {
					if slug != "" && fc.Slug != slug {
						continue
					}
					views := rulebook.BuildEntryViews(bySlug[fc.Slug], now)
					if tg, ch, head, ok := rulebook.BuildEntryChain(views, entryID); ok {
						cfg, target, chain, activeHead = fc, tg, ch, head
						readOnlyFallback = true
						found = true
						err = nil
						break
					}
				}
				if !found {
					err = rulebook.ErrTargetNotFound
				}
			}
		}
	}
	if err != nil {
		if errors.Is(err, rulebook.ErrTargetNotFound) || errors.Is(err, rulebook.ErrRulebookNotFound) {
			v.Sections = append(v.Sections, wire.Section{
				Items: []wire.Component{empty(t.f("找不到这条规矩（%s）", "This rule entry was not found (%s)", short(entryID, 60)))},
			})
			return v
		}
		v.Sections = append(v.Sections, rbDegradedSection(t, rbDegraded(err), false, err))
		return v
	}

	v.Title = short(nonEmptyStr(target.Key, target.ID, t.s("规矩详情", "Rule detail")), 60)
	if degraded != "" {
		v.Sections = append(v.Sections, rbDegradedSection(t, degraded, readOnlyFallback, nil))
	}

	// Status & metadata summary section.
	now := time.Now()
	if svc.Now != nil {
		now = svc.Now()
	}
	metaParts := []string{
		"ID: " + target.ID,
		t.s("分组 ", "group ") + target.Group,
		fmt.Sprintf("P%d", target.Priority),
		rbStatusLabel(t, target.Status),
		fmt.Sprintf("v%d", target.Version),
		t.f("%d 行 / %d B", "%d lines / %d B", target.RenderedLines, target.RenderedBytes),
	}
	if target.By != "" {
		byInfo := target.By
		if target.Trust != "" {
			byInfo += "/" + target.Trust
		}
		metaParts = append(metaParts, t.s("来源 ", "by ")+byInfo)
	}
	if !target.At.IsZero() {
		metaParts = append(metaParts, target.At.Format("2006-01-02 15:04"))
	}
	headItems := []wire.Component{secondary(short(strings.Join(metaParts, " · "), 500))}
	if target.Status != "active" {
		banner := t.f("该条规矩当前处于「%s」状态，已退出活跃视图并留存在历史归档中。",
			"This rule is currently %q; it is no longer active and stays in archived history.",
			rbStatusLabel(t, target.Status))
		if target.SupersedeNote != "" {
			banner += t.f(" 原因：%s", " Reason: %s", target.SupersedeNote)
		}
		headItems = append(headItems, toned(short(banner, 500), wire.ToneCaution))
		if target.SupersededBy != "" {
			headItems = append(headItems, row(
				t.s("查看替代它的新版本", "Open superseding revision"),
				target.SupersededBy,
				&wire.Badge{Text: t.s("后继", "Next"), Tone: wire.TonePositive},
				ext.Open("open:rbe:succ:"+hashKey(cfg.Slug, target.SupersededBy), "",
					page{Tab: tabStart, Open: "rbe:" + cfg.Slug + "/" + target.SupersededBy}, short(target.SupersededBy, 24)),
			))
		}
	} else if target.ReviewDue {
		headItems = append(headItems, toned(t.f("已到复核提醒日（%s），请确认该条规矩是否仍需保留或更新。",
			"Review date reached (%s); confirm whether this rule should stay active or be revised.", target.ReviewBy), wire.ToneDanger))
	} else if target.ExpiringSoon && target.ExpiresAt != nil {
		headItems = append(headItems, toned(t.f("将于 %s 自动过期并移入历史归档。",
			"Scheduled to expire automatically on %s and move to archived history.", target.ExpiresAt.Format(time.DateOnly)), wire.ToneCaution))
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("规矩状态", "Rule status"),
		Items: headItems,
	})

	if target.Status == "active" {
		var draft map[string]string
		if fb := a.getRBFeedback(s.FB); fb != nil && fb.Slug == cfg.Slug && fb.EntryID == target.ID {
			draft = fb.Draft
		}
		formFields := buildRuleFormFields(t, cfg, &target, draft)
		v.Sections = append(v.Sections, wire.Section{
			Title:  t.s("编辑并修订", "Edit & revise"),
			Footer: t.s("保存修订将追加指向当前条目的新版本（supersedes 乐观锁），旧版本自动进入历史归档。", "Saving appends a new revision superseding this entry with optimistic locking; the previous revision moves to history."),
			Items:  formFields,
		})

		saveTitle := t.s("保存修订（替代旧版）", "Save revision (supersede)")
		retireTitle := t.s("停用并移入历史", "Retire to history")
		wrongTitle := t.s("标错撤回", "Withdraw as wrong")
		if degraded == "waiting_hub" {
			saveTitle += t.s(" · 待 Hub 升级", " (waiting for Hub)")
			retireTitle += t.s(" · 待 Hub 升级", " (waiting for Hub)")
			wrongTitle += t.s(" · 待 Hub 升级", " (waiting for Hub)")
		} else if degraded == "no_scope" {
			saveTitle += t.s(" · 待授权", " (needs grant)")
			retireTitle += t.s(" · 待授权", " (needs grant)")
			wrongTitle += t.s(" · 待授权", " (needs grant)")
		}
		retireReasonVal := ""
		if draft != nil {
			retireReasonVal = draft["retire_reason"]
		}
		v.Sections = append(v.Sections, wire.Section{
			Title: t.s("操作", "Actions"),
			Items: []wire.Component{
				{
					Type:  wire.ComponentButton,
					Title: saveTitle,
					Action: &wire.Action{
						ID:     rbEntryActionID("rb:save", cfg.Slug, target.ID),
						Submit: true,
						Values: map[string]string{"rulebook": cfg.Slug, "entry_id": target.ID},
					},
				},
				{
					Type:        wire.ComponentField,
					Name:        "retire_reason",
					Label:       t.s("停用 / 撤回原因（可选）", "Retire / withdraw reason (optional)"),
					Kind:        wire.FieldKindText,
					Value:       short(retireReasonVal, 300),
					Placeholder: t.s("例如：已被新流程替代", "e.g. replaced by updated workflow"),
				},
				{
					Type:  wire.ComponentButton,
					Title: retireTitle,
					Role:  wire.ButtonRoleDestructive,
					Action: &wire.Action{
						ID:      rbEntryActionID("rb:retire", cfg.Slug, target.ID),
						Submit:  true,
						Confirm: t.f("停用规矩「%s」并移入历史归档？可随时从历史中恢复。", "Retire rule %q and move to archived history? You can restore it later.", short(target.Key, 40)),
						Values:  map[string]string{"rulebook": cfg.Slug, "entry_id": target.ID},
					},
				},
				{
					Type:  wire.ComponentButton,
					Title: wrongTitle,
					Role:  wire.ButtonRoleDestructive,
					Action: &wire.Action{
						ID:      rbEntryActionID("rb:wrong", cfg.Slug, target.ID),
						Submit:  true,
						Confirm: t.f("将规矩「%s」标错撤回（status=wrong）？", "Withdraw rule %q as wrong (status=wrong)?", short(target.Key, 40)),
						Values:  map[string]string{"rulebook": cfg.Slug, "entry_id": target.ID},
					},
				},
			},
		})
	} else {
		// Archived entry: read-only content + restore button.
		readItems := []wire.Component{text(short(rbDisplayText(t, target), 1900))}
		if target.CompactText != "" && target.CompactText != target.Text {
			readItems = append(readItems, secondary(t.s("精简表述：", "Compact wording: ")+short(target.CompactText, 500)))
		}
		if target.ProvenanceNote != "" {
			readItems = append(readItems, secondary(t.s("来源说明：", "Provenance: ")+short(target.ProvenanceNote, 300)))
		}
		if target.Quote != "" {
			readItems = append(readItems, secondary(t.s("原话依据：", "Quote: ")+"「"+short(target.Quote, 300)+"」"))
		}
		if target.UntilCondition != "" {
			readItems = append(readItems, secondary(t.s("失效条件：", "Until condition: ")+short(target.UntilCondition, 200)))
		}
		if target.ExpiresAt != nil && !target.ExpiresAt.IsZero() {
			readItems = append(readItems, secondary(t.s("原到期时间：", "Original expiry: ")+target.ExpiresAt.Format(time.DateOnly)))
		}
		restoreTitle := t.s("以此版本恢复为现行", "Restore this version as active")
		if degraded == "waiting_hub" {
			restoreTitle += t.s(" · 待 Hub 升级", " (waiting for Hub)")
		} else if degraded == "no_scope" {
			restoreTitle += t.s(" · 待授权", " (needs grant)")
		}
		restoreConfirm := t.s("将此历史版本恢复为现行规矩？", "Restore this archived version as an active rule?")
		if activeHead != nil && activeHead.ID != "" {
			restoreConfirm = t.f("同 key 当前已有现行版本（%s），恢复后将自动替代该版本，确定？",
				"An active revision (%s) currently exists for this key; restoring will supersede it. Continue?", activeHead.ID)
		}
		v.Sections = append(v.Sections,
			wire.Section{Title: t.s("历史正文（只读）", "Archived content (read-only)"), Items: readItems},
			wire.Section{
				Title: t.s("恢复操作", "Restore"),
				Items: []wire.Component{
					{
						Type:  wire.ComponentButton,
						Title: restoreTitle,
						Action: &wire.Action{
							ID:      rbEntryActionID("rb:restore", cfg.Slug, target.ID),
							Confirm: restoreConfirm,
							Values:  map[string]string{"rulebook": cfg.Slug, "entry_id": target.ID},
						},
					},
				},
			},
		)
	}

	// Bidirectional supersede history chain (newest first).
	if len(chain) > 0 {
		chainRows := make([]wire.Component, 0, min(len(chain), rulebookChainMaxShow)+1)
		for i, node := range chain {
			if i >= rulebookChainMaxShow {
				chainRows = append(chainRows, secondary(t.f("链路还有 %d 个更早版本", "%d earlier revisions in chain", len(chain)-i)))
				break
			}
			nodeTitle := fmt.Sprintf("v%d · %s", node.Version, short(rbDisplayText(t, node), 84))
			subParts := []string{rbStatusLabel(t, node.Status), node.ID}
			if !node.At.IsZero() {
				subParts = append(subParts, node.At.Format(time.DateOnly))
			}
			if node.SupersedeNote != "" {
				subParts = append(subParts, t.s("原因：", "note: ")+short(node.SupersedeNote, 60))
			} else if node.ProvenanceNote != "" {
				subParts = append(subParts, short(node.ProvenanceNote, 60))
			}
			badge := rbEntryBadge(t, node, now)
			if node.ID == target.ID {
				badge = &wire.Badge{Text: t.s("当前查看", "Viewing"), Tone: wire.TonePositive}
			}
			var act *wire.Action
			if node.ID != target.ID {
				act = ext.Open("open:rbe:ch:"+hashKey(cfg.Slug, node.ID), "",
					page{Tab: tabStart, Open: "rbe:" + cfg.Slug + "/" + node.ID}, fmt.Sprintf("v%d", node.Version))
			}
			chainRows = append(chainRows, row(nodeTitle, short(strings.Join(subParts, " · "), 300), badge, act))
		}
		v.Sections = append(v.Sections, wire.Section{
			Title:  t.f("替代历史链（%d 个版本）", "Supersede history chain (%d)", len(chain)),
			Footer: t.s("最新在前；点开任意节点可核查当时的正文、依据与日期。", "Newest first; tap any revision to inspect its wording, provenance, and date."),
			Items:  chainRows,
		})
	}

	v.Sections = append(v.Sections, wire.Section{
		Items: []wire.Component{
			row(t.s("返回规矩集", "Back to rulebook"), short(cfg.Title, 60), nil,
				ext.Open("open:rb:fromrbe:"+hashKey(cfg.Slug), "", page{Tab: tabStart, Open: "rb:" + cfg.Slug}, short(cfg.Slug, 24))),
		},
	})
	return v
}

// ---- Page 5: Read-only Rendered Markdown Preview (Open: "rb:<slug>:preview") -------------------------------------

func (a *app) rulebookPreviewPage(ctx context.Context, t tr, s page, slug string) *wire.View {
	v := &wire.View{
		Title:    t.s("渲染预览", "Markdown preview"),
		Sections: []wire.Section{},
	}
	if !rulebook.ValidSlug(slug) {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{empty(t.s("无效的规矩集标识", "Invalid rulebook slug"))}})
		return v
	}
	svc := a.rulebookService()
	if svc == nil || svc.Client == nil {
		v.Sections = append(v.Sections, rbDegradedSection(t, "unavailable", false, rulebook.ErrClientUnavailable))
		return v
	}

	var (
		rendered         rulebook.RenderResult
		degraded         string
		readOnlyFallback bool
		err              error
	)
	rendered, err = svc.Render(ctx, slug, false)
	if err != nil {
		degraded = rbDegraded(err)
		if degraded == "waiting_hub" {
			if fbConfigs, bySlug, fbErr := svc.DiscoverFromLedger(ctx); fbErr == nil {
				now := time.Now()
				if svc.Now != nil {
					now = svc.Now()
				}
				for _, fc := range fbConfigs {
					if fc.Slug == slug {
						rendered = rulebook.RenderActive(fc, bySlug[fc.Slug], rulebook.RenderOptions{
							Revision: len(bySlug[fc.Slug]),
							Now:      now,
						})
						readOnlyFallback = true
						err = nil
						break
					}
				}
			}
		}
	}
	if err != nil {
		v.Sections = append(v.Sections, rbDegradedSection(t, rbDegraded(err), false, err))
		return v
	}

	v.Title = t.f("渲染预览 · %s", "Markdown preview · %s", short(rendered.Title, 30))
	if degraded != "" {
		v.Sections = append(v.Sections, rbDegradedSection(t, degraded, readOnlyFallback, nil))
	}

	budgetStatus := t.s("预算内", "Within budget")
	statusTone := wire.TonePositive
	if !rendered.WithinBudget {
		budgetStatus = t.s("超预算", "Over budget")
		statusTone = wire.ToneDanger
	}
	shaShort := rendered.ActiveSHA256
	if len(shaShort) > 12 {
		shaShort = shaShort[:12]
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("渲染读数（只读）", "Rendered readings (read-only)"),
		Items: []wire.Component{
			{
				Type: wire.ComponentStatGrid,
				Stats: []wire.Stat{
					{Label: t.s("活跃条目", "Active rules"), Value: fmt.Sprint(rendered.ActiveCount)},
					{Label: t.s("行数", "Lines"), Value: fmt.Sprintf("%d/%d", rendered.Lines, rendered.MaxLines), Tone: budgetTone(rendered.Lines, rendered.MaxLines)},
					{Label: t.s("字节", "Bytes"), Value: fmt.Sprintf("%d/%d B", rendered.Bytes, rendered.MaxBytes), Tone: budgetTone(rendered.Bytes, rendered.MaxBytes)},
					{Label: t.s("预算状态", "Budget"), Value: budgetStatus, Tone: statusTone},
				},
			},
			secondary(fmt.Sprintf("rev %d · sha256: %s", rendered.Revision, shaShort)),
		},
	})

	metaLine, bodyMD := splitLeadingHTMLComment(rendered.ActiveMarkdown)
	mdItems := []wire.Component{}
	if metaLine != "" {
		mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Text: short(metaLine, 1900), Style: wire.TextStyleCode})
	}
	mdItems = append(mdItems, rulebookMarkdownChunks(t, bodyMD)...)
	v.Sections = append(v.Sections, wire.Section{
		Title:  t.s("确定性现行版 Markdown（只读）", "Deterministic active Markdown (read-only)"),
		Footer: t.s("与 Hub 渲染器与只读物化文件共享同一确定性排版与 SHA-256 摘要。", "Matches the deterministic layout and SHA-256 digest used by Hub snapshots and read-only materialized views."),
		Items:  mdItems,
	})

	v.Sections = append(v.Sections, wire.Section{
		Items: []wire.Component{
			row(t.s("返回规矩集", "Back to rulebook"), short(rendered.Title, 60), nil,
				ext.Open("open:rb:fromprev:"+hashKey(slug), "", page{Tab: tabStart, Open: "rb:" + slug}, short(rendered.Title, 24))),
			row(t.s("查看已退役 / 历史归档", "View archived history"), "", nil,
				ext.Open("open:rb:histfromprev:"+hashKey(slug), "", page{Tab: tabStart, Open: "rb:" + slug + ":history"}, t.s("历史归档", "Archived history"))),
		},
	})
	return v
}

// ---- Page 6: Read-only Archived History (Open: "rb:<slug>:history") -----------------------------------------------

func (a *app) rulebookHistoryPage(ctx context.Context, t tr, s page, slug string) *wire.View {
	v := &wire.View{
		Title:    t.s("历史归档", "Archived history"),
		Sections: []wire.Section{},
	}
	if !rulebook.ValidSlug(slug) {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{empty(t.s("无效的规矩集标识", "Invalid rulebook slug"))}})
		return v
	}

	histStatus := strings.TrimSpace(s.Show)
	switch histStatus {
	case "superseded", "expired", "wrong", "history":
	default:
		histStatus = "history"
	}

	res, _, degraded, readOnlyFallback, err := a.loadRulebookList(ctx, rulebook.ListOptions{
		Rulebook: slug,
		Status:   histStatus,
		Query:    strings.TrimSpace(s.Query),
	})
	if sec, ok := a.rbFeedbackSection(t, s.FB, slug); ok {
		v.Sections = append(v.Sections, sec)
	}
	if err != nil {
		v.Sections = append(v.Sections, rbDegradedSection(t, rbDegraded(err), false, err))
		return v
	}

	cfg := res.Rulebook
	title := strings.TrimSpace(cfg.Title)
	if title == "" {
		title = cfg.Slug
	}
	v.Title = t.f("历史归档 · %s", "Archived history · %s", short(title, 30))
	if degraded != "" {
		v.Sections = append(v.Sections, rbDegradedSection(t, degraded, readOnlyFallback, nil))
	}

	v.Filter = &wire.Filter{
		Name:  "rb_hist_filter",
		Title: t.s("状态", "Status"),
		Choices: []wire.Choice{
			{Value: "history", Title: t.s("全部历史", "All archived")},
			{Value: "superseded", Title: t.s("已替代", "Superseded")},
			{Value: "expired", Title: t.s("已过期", "Expired")},
			{Value: "wrong", Title: t.s("已撤回", "Wrong")},
		},
		Value:  histStatus,
		Action: wire.Action{ID: "rb:filter"},
	}
	v.Search = &wire.Search{
		Placeholder: t.s("搜历史规矩正文、key 或原因…", "Search archived text, key, or reason…"),
		Value:       s.Query,
		Action:      wire.Action{ID: "rb:search"},
	}

	v.Sections = append(v.Sections, wire.Section{
		Items: []wire.Component{
			secondary(t.f("共 %d 条历史记录（当前筛选命中 %d 条）· 只读追溯，点开任意条目可查看完整替代链或恢复为现行。",
				"%d total archived entries (%d shown for current filter) · read-only history; open any entry to inspect its supersede chain or restore it.",
				res.HistoryCount, len(res.Entries))),
		},
	})

	total := len(res.Entries)
	if total == 0 {
		v.Sections = append(v.Sections, wire.Section{
			Items: []wire.Component{empty(t.s("当前条件下没有已退役、已替代或已过期的历史规矩。", "No archived (superseded, expired, or withdrawn) rules match this view."))},
		})
	} else {
		from := parsePageOffset(s.Sub, total)
		to := min(total, from+rulebookRowsPerPage)
		now := time.Now()
		if svc := a.rulebookService(); svc != nil && svc.Now != nil {
			now = svc.Now()
		}
		rows := make([]wire.Component, 0, to-from)
		for _, e := range res.Entries[from:to] {
			subParts := []string{e.Key, e.Group}
			if !e.At.IsZero() {
				subParts = append(subParts, e.At.Format(time.DateOnly))
			}
			if e.SupersedeNote != "" {
				subParts = append(subParts, t.s("原因：", "reason: ")+short(e.SupersedeNote, 70))
			}
			if e.SupersededBy != "" {
				subParts = append(subParts, t.s("后继：", "replaced by: ")+e.SupersededBy)
			}
			rows = append(rows, row(
				short(rbDisplayText(t, e), 100),
				short(strings.Join(subParts, " · "), 300),
				rbEntryBadge(t, e, now),
				ext.Open("open:rbe:h:"+hashKey(cfg.Slug, e.ID), "",
					page{Tab: tabStart, Open: "rbe:" + cfg.Slug + "/" + e.ID}, short(nonEmptyStr(e.Key, e.ID, "rule"), 24)),
			))
		}
		v.Sections = append(v.Sections, wire.Section{
			Title: t.f("已退役 / 已替代历史（%d）", "Archived rules (%d)", total),
			Items: rows,
		})
		if from > 0 || to < total {
			var nav []wire.Component
			nav = append(nav, secondary(t.f("当前显示第 %d–%d 条，共 %d 条历史", "Showing %d–%d of %d archived rules", from+1, to, total)))
			if from > 0 {
				p := s
				p.Sub = fmt.Sprint(max(0, from-rulebookRowsPerPage))
				p.FB = ""
				nav = append(nav, row(t.s("上一页", "Previous page"), "", nil, ext.Open("open:rb:hprev", "", p, title)))
			}
			if to < total {
				p := s
				p.Sub = fmt.Sprint(to)
				p.FB = ""
				nav = append(nav, row(t.f("下一页（剩余 %d 条）", "Next page (%d more)", total-to), "", nil, ext.Open("open:rb:hnext", "", p, title)))
			}
			v.Sections = append(v.Sections, wire.Section{Title: t.s("分页", "Pagination"), Items: nav})
		}
	}

	v.Sections = append(v.Sections, wire.Section{
		Items: []wire.Component{
			row(t.s("返回规矩集", "Back to rulebook"), short(title, 60), nil,
				ext.Open("open:rb:fromhist:"+hashKey(cfg.Slug), "", page{Tab: tabStart, Open: "rb:" + cfg.Slug}, short(title, 24))),
			row(t.s("查看现行 Markdown 预览", "Preview active Markdown"), "", nil,
				ext.Open("open:rb:prevfromhist:"+hashKey(cfg.Slug), "", page{Tab: tabStart, Open: "rb:" + cfg.Slug + ":preview"}, t.s("渲染预览", "Markdown preview"))),
		},
	})
	return v
}

// ---- Interactive Action Dispatch (ui.action) ----------------------------------------------------------------------

// rulebookAction handles all rb:* UI actions with owner_ui_token passthrough and structured inline feedback.
func (a *app) rulebookAction(ctx context.Context, s *page, act string, values map[string]string, t tr) (toast string, handled bool, err error) {
	if !isRulebookAction(act) {
		return "", false, nil
	}
	token := ownerUITokenFrom(ctx, values)
	svc := a.rulebookService()

	switch {
	case act == "rb:refresh":
		_, slug, _ := parseRulebookOpen(s.Open)
		a.invalidateRulebookCache(slug)
		s.FB = ""
		return t.s("已刷新规矩集", "Rulebook refreshed"), true, nil

	case act == "rb:dismiss_fb":
		s.FB = ""
		return "", true, nil

	case act == "rb:filter":
		if v := strings.TrimSpace(values["rb_filter"]); v != "" {
			s.Show = v
		} else if v := strings.TrimSpace(values["rb_hist_filter"]); v != "" {
			s.Show = v
		}
		if q, ok := values["q"]; ok {
			s.Query = strings.TrimSpace(q)
		}
		s.Sub = ""
		s.FB = ""
		return "", true, nil

	case act == "rb:search":
		s.Query = strings.TrimSpace(values["q"])
		s.Sub = ""
		s.FB = ""
		return "", true, nil

	case act == "rb:switch":
		slug := strings.TrimSpace(values["rulebook"])
		if slug == "" {
			slug = strings.TrimSpace(values["slug"])
		}
		if slug != "" {
			s.Open = "rb:" + slug
			s.Show, s.Sub, s.Query, s.FB = "", "", "", ""
		}
		return "", true, nil

	case strings.HasPrefix(act, "rb:create:"):
		slug := strings.TrimSpace(values["rulebook"])
		if slug == "" {
			slug = strings.TrimPrefix(act, "rb:create:")
		}
		req, verr := parseRuleFormValues(slug, "", nil, values, token)
		if verr != nil {
			fb := rbFeedbackFromErr(slug, "", verr, sanitizeRBDraft(values))
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		res, uerr := svc.Upsert(ctx, req)
		if uerr != nil {
			fb := rbFeedbackFromErr(slug, "", uerr, sanitizeRBDraft(values))
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		a.invalidateRulebookCache(slug)
		fb := rbSuccessFeedback(slug, res)
		s.FB = a.putRBFeedback(fb)
		s.Open = "rb:" + slug
		s.Show, s.Sub = "", ""
		return t.s(fb.TitleZH, fb.TitleEN), true, nil

	case strings.HasPrefix(act, "rb:resolve_one:"):
		slug, targetID := resolveSlugAndEntry(strings.TrimPrefix(act, "rb:resolve_one:"), values)
		prev := a.getRBFeedback(s.FB)
		draft := values
		if prev != nil && len(prev.Draft) > 0 {
			draft = prev.Draft
		}
		req, verr := parseRuleFormValues(slug, targetID, nil, draft, token)
		if verr != nil {
			fb := rbFeedbackFromErr(slug, "", verr, sanitizeRBDraft(draft))
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		res, uerr := svc.Upsert(ctx, req)
		if uerr != nil {
			fb := rbFeedbackFromErr(slug, "", uerr, sanitizeRBDraft(draft))
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		a.invalidateRulebookCache(slug)
		fb := rbSuccessFeedback(slug, res)
		s.FB = a.putRBFeedback(fb)
		s.Open = "rb:" + slug
		return t.s(fb.TitleZH, fb.TitleEN), true, nil

	case strings.HasPrefix(act, "rb:resolve_all:"):
		slug := strings.TrimSpace(values["rulebook"])
		if slug == "" {
			slug = strings.TrimPrefix(act, "rb:resolve_all:")
		}
		prev := a.getRBFeedback(s.FB)
		draft := values
		var replaceIDs []string
		if prev != nil {
			if len(prev.Draft) > 0 {
				draft = prev.Draft
			}
			for _, c := range prev.Conflicts {
				if c.EntryID != "" {
					replaceIDs = append(replaceIDs, c.EntryID)
				}
			}
		}
		if len(replaceIDs) == 0 && values["replace_ids"] != "" {
			replaceIDs = splitMulti(values["replace_ids"])
		}
		req, verr := parseRuleFormValues(slug, "", replaceIDs, draft, token)
		if verr != nil {
			fb := rbFeedbackFromErr(slug, "", verr, sanitizeRBDraft(draft))
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		res, uerr := svc.Upsert(ctx, req)
		if uerr != nil {
			fb := rbFeedbackFromErr(slug, "", uerr, sanitizeRBDraft(draft))
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		a.invalidateRulebookCache(slug)
		fb := rbSuccessFeedback(slug, res)
		s.FB = a.putRBFeedback(fb)
		s.Open = "rb:" + slug
		return t.s(fb.TitleZH, fb.TitleEN), true, nil

	case strings.HasPrefix(act, "rb:save:"):
		slug, entryID := resolveSlugAndEntry(strings.TrimPrefix(act, "rb:save:"), values)
		req, verr := parseRuleFormValues(slug, entryID, nil, values, token)
		if verr != nil {
			fb := rbFeedbackFromErr(slug, entryID, verr, sanitizeRBDraft(values))
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		res, uerr := svc.Upsert(ctx, req)
		if uerr != nil {
			fb := rbFeedbackFromErr(slug, entryID, uerr, sanitizeRBDraft(values))
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		a.invalidateRulebookCache(slug)
		fb := rbSuccessFeedback(slug, res)
		s.FB = a.putRBFeedback(fb)
		if res.Entry != nil && res.Entry.ID != "" {
			s.Open = "rbe:" + slug + "/" + res.Entry.ID
		}
		return t.s(fb.TitleZH, fb.TitleEN), true, nil

	case strings.HasPrefix(act, "rb:retire:") || strings.HasPrefix(act, "rb:wrong:"):
		markWrong := strings.HasPrefix(act, "rb:wrong:")
		prefix := "rb:retire:"
		if markWrong {
			prefix = "rb:wrong:"
		}
		slug, entryID := resolveSlugAndEntry(strings.TrimPrefix(act, prefix), values)
		reason := strings.TrimSpace(values["retire_reason"])
		if reason == "" {
			reason = strings.TrimSpace(values["reason"])
		}
		if reason == "" {
			if markWrong {
				reason = "withdrawn as wrong via app UI"
			} else {
				reason = "retired via app UI"
			}
		}
		res, rerr := svc.Retire(ctx, rulebook.RetireRequest{
			Rulebook:     slug,
			IDs:          []string{entryID},
			Reason:       reason,
			MarkWrong:    markWrong,
			OwnerUIToken: token,
		})
		if rerr != nil {
			fb := rbFeedbackFromErr(slug, entryID, rerr, sanitizeRBDraft(values))
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		a.invalidateRulebookCache(slug)
		fb := &rbFeedback{
			Kind:    "ok",
			Tone:    wire.TonePositive,
			Slug:    slug,
			EntryID: entryID,
			TitleZH: fmt.Sprintf("已退役规矩（%d 条）并移入历史归档", len(res.Retired)),
			TitleEN: fmt.Sprintf("Retired %d rule(s) to archived history", len(res.Retired)),
			DetailZH: fmt.Sprintf("原因：%s；已清空本地缓存并刷新视图。",
				short(reason, 120)),
			DetailEN: fmt.Sprintf("Reason: %s; local cache invalidated and view refreshed.",
				short(reason, 120)),
		}
		if markWrong {
			fb.TitleZH = fmt.Sprintf("已标错撤回（%d 条）", len(res.Retired))
			fb.TitleEN = fmt.Sprintf("Withdrew %d rule(s) as wrong", len(res.Retired))
		}
		s.FB = a.putRBFeedback(fb)
		if strings.HasPrefix(s.Open, "rbe:") {
			s.Open = "rb:" + slug
		}
		return t.s(fb.TitleZH, fb.TitleEN), true, nil

	case strings.HasPrefix(act, "rb:restore:"):
		slug, entryID := resolveSlugAndEntry(strings.TrimPrefix(act, "rb:restore:"), values)
		cfg, target, _, activeHead, cerr := svc.EntryChain(ctx, slug, entryID)
		if cerr != nil {
			fb := rbFeedbackFromErr(slug, entryID, cerr, nil)
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		now := time.Now()
		if svc.Now != nil {
			now = svc.Now()
		}
		expiresAt := ""
		if target.ExpiresAt != nil && !target.ExpiresAt.IsZero() && target.ExpiresAt.After(now) {
			expiresAt = target.ExpiresAt.Format(time.RFC3339)
		}
		supersedes := ""
		if activeHead != nil && activeHead.ID != "" {
			supersedes = activeHead.ID
		}
		res, uerr := svc.Upsert(ctx, rulebook.UpsertRequest{
			Rulebook:       cfg.Slug,
			Key:            target.Key,
			Group:          target.Group,
			Text:           target.Text,
			CompactText:    target.CompactText,
			Priority:       target.Priority,
			Quote:          target.Quote,
			ProvenanceNote: target.ProvenanceNote,
			ExpiresAt:      expiresAt,
			ReviewBy:       target.ReviewBy,
			UntilCondition: target.UntilCondition,
			Supersedes:     supersedes,
			SupersedeNote:  "restored from " + target.ID,
			OwnerUIToken:   token,
		})
		if uerr != nil {
			fb := rbFeedbackFromErr(cfg.Slug, entryID, uerr, nil)
			s.FB = a.putRBFeedback(fb)
			return t.s(fb.TitleZH, fb.TitleEN), true, nil
		}
		a.invalidateRulebookCache(cfg.Slug)
		fb := &rbFeedback{
			Kind:     "ok",
			Tone:     wire.TonePositive,
			Slug:     cfg.Slug,
			TitleZH:  "已从历史版本恢复为现行规矩",
			TitleEN:  "Restored archived version as active rule",
			DetailZH: fmt.Sprintf("基于 %s 创建新版本，已清空缓存并刷新视图。", target.ID),
			DetailEN: fmt.Sprintf("Created active revision from %s; cache cleared and view refreshed.", target.ID),
		}
		if res.Entry != nil && res.Entry.ID != "" {
			fb.EntryID = res.Entry.ID
			s.Open = "rbe:" + cfg.Slug + "/" + res.Entry.ID
		}
		s.FB = a.putRBFeedback(fb)
		return t.s(fb.TitleZH, fb.TitleEN), true, nil
	}
	return "", false, nil
}

func resolveSlugAndEntry(rest string, values map[string]string) (slug, entryID string) {
	if values != nil {
		slug = strings.TrimSpace(values["rulebook"])
		entryID = strings.TrimSpace(values["entry_id"])
	}
	if slug != "" && entryID != "" {
		return slug, entryID
	}
	if sl, id, ok := strings.Cut(rest, "/"); ok {
		if slug == "" {
			slug = strings.TrimSpace(sl)
		}
		if entryID == "" {
			entryID = strings.TrimSpace(id)
		}
	}
	return slug, entryID
}

func parseRuleFormValues(slug, supersedes string, replaceIDs []string, values map[string]string, token string) (rulebook.UpsertRequest, error) {
	textVal := strings.TrimSpace(values["text"])
	if textVal == "" {
		return rulebook.UpsertRequest{}, fmt.Errorf("%w: text is required", rulebook.ErrInvalidInput)
	}
	priority := rulebook.DefaultPriority
	if pRaw := strings.TrimSpace(values["priority"]); pRaw != "" {
		p, err := strconv.Atoi(pRaw)
		if err != nil || p < 1 || p > 100 {
			return rulebook.UpsertRequest{}, fmt.Errorf("%w: priority %q must be 1..100", rulebook.ErrInvalidInput, pRaw)
		}
		priority = p
	}
	return rulebook.UpsertRequest{
		Rulebook:       strings.TrimSpace(slug),
		Key:            strings.TrimSpace(values["key"]),
		Group:          strings.TrimSpace(values["group"]),
		Text:           textVal,
		CompactText:    strings.TrimSpace(values["compact_text"]),
		Priority:       priority,
		ProvenanceNote: strings.TrimSpace(values["provenance_note"]),
		ExpiresAt:      strings.TrimSpace(values["expires_at"]),
		ReviewBy:       strings.TrimSpace(values["review_by"]),
		UntilCondition: strings.TrimSpace(values["until_condition"]),
		Supersedes:     strings.TrimSpace(supersedes),
		ReplaceIDs:     replaceIDs,
		SupersedeNote:  strings.TrimSpace(values["supersede_note"]),
		OwnerUIToken:   strings.TrimSpace(token),
	}, nil
}

// ---- Feedback rendering & form builders ---------------------------------------------------------------------------

func rbSuccessFeedback(slug string, res rulebook.UpsertResult) *rbFeedback {
	id := ""
	key := ""
	if res.Entry != nil {
		id = res.Entry.ID
		key = res.Entry.Key
	}
	fb := &rbFeedback{
		Kind:    "ok",
		Tone:    wire.TonePositive,
		Slug:    slug,
		EntryID: id,
	}
	switch res.Action {
	case rulebook.ActionNoop:
		fb.Kind = "noop"
		fb.Tone = wire.ToneNeutral
		fb.TitleZH = "内容与现行规矩完全一致（幂等未重复写入）"
		fb.TitleEN = "Identical active rule already exists (noop)"
		fb.DetailZH = fmt.Sprintf("命中现行条目 %s（key=%s，层级 %s）。", id, key, res.MatchedTier)
		fb.DetailEN = fmt.Sprintf("Matched active entry %s (key=%s, tier=%s).", id, key, res.MatchedTier)
	case rulebook.ActionConsolidated:
		fb.TitleZH = fmt.Sprintf("已合并替代 %d 条旧规矩", 1+len(res.ReplacedIDs))
		fb.TitleEN = fmt.Sprintf("Consolidated %d previous rule(s)", 1+len(res.ReplacedIDs))
		fb.DetailZH = fmt.Sprintf("新版本 %s（key=%s）已生效；预算 %d/%d 行、%d/%d 字节。",
			id, key, res.Budget.Lines, res.Budget.MaxLines, res.Budget.Bytes, res.Budget.MaxBytes)
		fb.DetailEN = fmt.Sprintf("Revision %s (key=%s) is now active; budget %d/%d lines, %d/%d bytes.",
			id, key, res.Budget.Lines, res.Budget.MaxLines, res.Budget.Bytes, res.Budget.MaxBytes)
	case rulebook.ActionSuperseded:
		fb.TitleZH = "已保存修订并替代旧版本"
		fb.TitleEN = "Saved revision and superseded previous version"
		fb.DetailZH = fmt.Sprintf("新版本 %s（替代 %s）；预算 %d/%d 行、%d/%d 字节。",
			id, res.Supersedes, res.Budget.Lines, res.Budget.MaxLines, res.Budget.Bytes, res.Budget.MaxBytes)
		fb.DetailEN = fmt.Sprintf("Revision %s (supersedes %s); budget %d/%d lines, %d/%d bytes.",
			id, res.Supersedes, res.Budget.Lines, res.Budget.MaxLines, res.Budget.Bytes, res.Budget.MaxBytes)
	default:
		fb.TitleZH = "已新增规矩并同步 Hub 账本"
		fb.TitleEN = "Rule created in Hub ledger"
		fb.DetailZH = fmt.Sprintf("新条目 %s（key=%s）；预算 %d/%d 行、%d/%d 字节。",
			id, key, res.Budget.Lines, res.Budget.MaxLines, res.Budget.Bytes, res.Budget.MaxBytes)
		fb.DetailEN = fmt.Sprintf("Entry %s (key=%s); budget %d/%d lines, %d/%d bytes.",
			id, key, res.Budget.Lines, res.Budget.MaxLines, res.Budget.Bytes, res.Budget.MaxBytes)
	}
	if res.RetriedConflict {
		fb.DetailZH += "（检测到并发修订后已自动重新锚定并重试成功）"
		fb.DetailEN += " (automatically re-anchored and retried after 409 conflict)"
	}
	return fb
}

func rbFeedbackFromErr(slug, entryID string, err error, draft map[string]string) *rbFeedback {
	fb := &rbFeedback{
		Slug:    slug,
		EntryID: entryID,
		Draft:   draft,
	}
	var berr *rulebook.BudgetExceededError
	var cerr *rulebook.ConflictDetectedError
	var conf409 *hubapi.ConflictError
	switch {
	case errors.Is(err, rulebook.ErrSecretDetected):
		fb.Kind = "secret"
		fb.Tone = wire.ToneDanger
		fb.TitleZH = "已拦截：正文疑似包含凭据、密钥或令牌"
		fb.TitleEN = "Blocked: credential, secret, or token detected"
		fb.DetailZH = "托管规矩集禁止保存 API key、Bearer token、密码或私钥。请删除敏感凭据后再重新提交。"
		fb.DetailEN = "Managed rulebooks never store API keys, bearer tokens, passwords, or private keys. Remove the credential and submit again."
	case errors.As(err, &cerr):
		fb.Kind = "conflict"
		fb.Tone = wire.ToneCaution
		fb.Conflicts = slices.Clone(cerr.Conflicts)
		fb.TitleZH = fmt.Sprintf("检出 %d 条相似或冲突的现行规矩，请确认替代关系", len(cerr.Conflicts))
		fb.TitleEN = fmt.Sprintf("Detected %d similar or conflicting active rule(s)", len(cerr.Conflicts))
		fb.DetailZH = "为防止同主题多版规矩并存，请点击下方按钮选择要替代的旧规矩，或合并替代全部候选项。"
		fb.DetailEN = "To prevent conflicting rules from coexisting, choose a rule below to supersede or consolidate all listed candidates."
	case errors.As(err, &berr):
		rep := berr.Report
		fb.Kind = "budget"
		fb.Tone = wire.ToneDanger
		fb.Budget = &rep
		fb.TitleZH = "写入被拒：超出规矩集硬预算上限"
		fb.TitleEN = "Write blocked: rulebook hard budget exceeded"
		var gapsZH, gapsEN []string
		if rep.LineExcess > 0 {
			gapsZH = append(gapsZH, fmt.Sprintf("总行数 %d/%d（超 +%d 行）", rep.Lines, rep.MaxLines, rep.LineExcess))
			gapsEN = append(gapsEN, fmt.Sprintf("total lines %d/%d (+%d over)", rep.Lines, rep.MaxLines, rep.LineExcess))
		}
		if rep.ByteExcess > 0 {
			gapsZH = append(gapsZH, fmt.Sprintf("总字节 %d/%d（超 +%d 字节）", rep.Bytes, rep.MaxBytes, rep.ByteExcess))
			gapsEN = append(gapsEN, fmt.Sprintf("total bytes %d/%d (+%d over)", rep.Bytes, rep.MaxBytes, rep.ByteExcess))
		}
		if rep.SectionLineExcess > 0 {
			gapsZH = append(gapsZH, fmt.Sprintf("分组「%s」行数 %d/%d（超 +%d 行）", rep.Section, rep.SectionLines, rep.SectionMaxLines, rep.SectionLineExcess))
			gapsEN = append(gapsEN, fmt.Sprintf("section %q lines %d/%d (+%d over)", rep.Section, rep.SectionLines, rep.SectionMaxLines, rep.SectionLineExcess))
		}
		if rep.SectionByteExcess > 0 {
			gapsZH = append(gapsZH, fmt.Sprintf("分组「%s」字节 %d/%d（超 +%d 字节）", rep.Section, rep.SectionBytes, rep.SectionMaxBytes, rep.SectionByteExcess))
			gapsEN = append(gapsEN, fmt.Sprintf("section %q bytes %d/%d (+%d over)", rep.Section, rep.SectionBytes, rep.SectionMaxBytes, rep.SectionByteExcess))
		}
		fb.DetailZH = "绝不静默截断红线规矩：" + strings.Join(gapsZH, "，") + "。请精简表述，或先从下方建议中退役/合并旧规矩。"
		fb.DetailEN = "Hard budgets never silently truncate rules: " + strings.Join(gapsEN, ", ") + ". Shorten the wording or retire/merge a suggested rule below."
	case errors.As(err, &conf409):
		head := conf409.CurrentHeadID
		if head == "" {
			head = conf409.ExistingID
		}
		fb.Kind = "conflict_409"
		fb.Tone = wire.ToneCaution
		fb.CurrentHeadID = head
		fb.TitleZH = "写入冲突（409 Conflict）：该规矩已被其他入口更新"
		fb.TitleEN = "Write conflict (409 Conflict): rule was updated concurrently"
		if head != "" {
			fb.DetailZH = fmt.Sprintf("最新生效版本为 %s，未覆盖他人改动。请点下方按钮刷新查看最新版本后再修订。", head)
			fb.DetailEN = fmt.Sprintf("Current active head is %s; concurrent changes were preserved. Open the latest revision below before editing again.", head)
		} else {
			fb.DetailZH = "其他会话刚更新了同一规矩或同主题 key，未发生覆盖；请刷新规矩集后重试。"
			fb.DetailEN = "Another session updated this entry or key concurrently; refresh the rulebook and retry."
		}
	case errors.Is(err, hubapi.ErrWaitingHub):
		fb.Kind = "waiting_hub"
		fb.Tone = wire.ToneCaution
		fb.TitleZH = "等待 Hub 升级：写接口尚未就绪"
		fb.TitleEN = "Waiting for Hub upgrade: write RPC unavailable"
		fb.DetailZH = "当前 Hub 尚未提供 assistant.entries.write / withdraw 接口；读态视图仍可正常浏览，待 Hub 升级后即可直接写入。"
		fb.DetailEN = "This Hub does not expose assistant.entries.write / withdraw yet; read views remain available until Hub is upgraded."
	case errors.Is(err, hubapi.ErrNoScope):
		fb.Kind = "no_scope"
		fb.Tone = wire.ToneCaution
		fb.TitleZH = "等待授权：尚未授予 assistant.entries.write 权限"
		fb.TitleEN = "Waiting for permission: assistant.entries.write not granted"
		fb.DetailZH = "扩展当前未获得 assistant.entries.write 写权限；读态视图仍可正常浏览，待 Hub 授予该权限并更新清单后即可提交修改。"
		fb.DetailEN = "The assistant.entries.write scope is not granted yet; read views remain available until the scope is granted."
	case errors.Is(err, rulebook.ErrClientUnavailable):
		fb.Kind = "waiting_hub"
		fb.Tone = wire.ToneCaution
		fb.TitleZH = "未连接 Hub 权威账本，暂无法写入"
		fb.TitleEN = "Hub ledger client is not connected"
		fb.DetailZH = "托管规矩集不写本地副本；请连上 Hub 后重试。"
		fb.DetailEN = "Managed rulebooks never write local copies; connect to the Hub and retry."
	default:
		fb.Kind = "error"
		fb.Tone = wire.ToneDanger
		fb.TitleZH = "操作未完成"
		fb.TitleEN = "Action could not be completed"
		fb.DetailZH = short(err.Error(), 400)
		fb.DetailEN = short(err.Error(), 400)
	}
	return fb
}

func (a *app) rbFeedbackSection(t tr, fbID, slug string) (wire.Section, bool) {
	fb := a.getRBFeedback(fbID)
	if fb == nil {
		return wire.Section{}, false
	}
	if slug != "" && fb.Slug != "" && fb.Slug != slug {
		return wire.Section{}, false
	}
	items := []wire.Component{
		toned(short(t.s(fb.TitleZH, fb.TitleEN), 400), fb.Tone),
	}
	if detail := strings.TrimSpace(t.s(fb.DetailZH, fb.DetailEN)); detail != "" {
		items = append(items, secondary(short(detail, 1000)))
	}

	// Render conflict candidates with direct Supersede / Consolidate resolution actions.
	if fb.Kind == "conflict" && len(fb.Conflicts) > 0 {
		for i, c := range fb.Conflicts {
			if i >= 6 {
				break
			}
			items = append(items,
				row(
					short(fmt.Sprintf("%s · %s", c.Key, c.Text), 100),
					short(fmt.Sprintf("%s · sim %.0f%% · %s", c.Group, c.Similarity*100, c.Reason), 240),
					&wire.Badge{Text: fmt.Sprintf("%.0f%%", c.Similarity*100), Tone: wire.ToneCaution},
					ext.Open("open:rbe:cf:"+hashKey(fb.Slug, c.EntryID), "",
						page{Tab: tabStart, Open: "rbe:" + fb.Slug + "/" + c.EntryID}, short(c.Key, 24)),
				),
				wire.Component{
					Type:  wire.ComponentButton,
					Title: t.f("替代此条（%s）", "Supersede %s", short(c.Key, 28)),
					Action: &wire.Action{
						ID:     rbEntryActionID("rb:resolve_one", fb.Slug, c.EntryID),
						Values: map[string]string{"rulebook": fb.Slug, "entry_id": c.EntryID},
					},
				},
			)
		}
		if len(fb.Conflicts) > 1 {
			items = append(items, wire.Component{
				Type:  wire.ComponentButton,
				Title: t.f("合并替代以上全部 %d 条", "Consolidate all %d candidates", len(fb.Conflicts)),
				Action: &wire.Action{
					ID:     rbSlugActionID("rb:resolve_all", fb.Slug),
					Values: map[string]string{"rulebook": fb.Slug},
				},
			})
		}
	}

	// Render budget remediation suggestions with direct links to candidate rules.
	if fb.Kind == "budget" && fb.Budget != nil && len(fb.Budget.Suggestions) > 0 {
		for i, sg := range fb.Budget.Suggestions {
			if i >= 5 {
				break
			}
			items = append(items, row(
				short(fmt.Sprintf("[%s] %s (%s)", sg.Action, sg.Key, sg.Group), 100),
				short(t.f("P%d · 占 %d 行 / %d B · %s", "P%d · %d lines / %d B · %s", sg.Priority, sg.Lines, sg.Bytes, sg.Reason), 240),
				&wire.Badge{Text: sg.Action, Tone: wire.ToneCaution},
				ext.Open("open:rbe:sg:"+hashKey(fb.Slug, sg.EntryID), "",
					page{Tab: tabStart, Open: "rbe:" + fb.Slug + "/" + sg.EntryID}, short(sg.Key, 24)),
			))
		}
	}

	// Render jump action to latest head on 409 conflict.
	if fb.Kind == "conflict_409" && fb.CurrentHeadID != "" && fb.Slug != "" {
		items = append(items, row(
			t.s("打开最新版本并重新核对", "Open latest active revision"),
			fb.CurrentHeadID,
			&wire.Badge{Text: t.s("最新", "Latest"), Tone: wire.TonePositive},
			ext.Open("open:rbe:head:"+hashKey(fb.Slug, fb.CurrentHeadID), "",
				page{Tab: tabStart, Open: "rbe:" + fb.Slug + "/" + fb.CurrentHeadID}, short(fb.CurrentHeadID, 24)),
		))
	}

	items = append(items, button(t.s("知道了", "Dismiss"), "rb:dismiss_fb", ""))
	return wire.Section{
		Title: t.s("操作反馈", "Feedback"),
		Items: items,
	}, true
}

func rbDegradedSection(t tr, degraded string, readOnlyFallback bool, err error) wire.Section {
	var title, body string
	switch degraded {
	case "waiting_hub":
		title = t.s("等待 Hub 升级支持托管规矩集", "Waiting for Hub managed-rulebook RPC upgrade")
		if readOnlyFallback {
			body = t.s("当前 Hub 尚未提供 assistant.rulebooks.list / assistant.entries.write 接口，已自动降级为只读账本视图展示现有规矩；待 Hub 升级后可启用新增、编辑与退役。",
				"This Hub does not yet expose assistant.rulebooks.list / assistant.entries.write. Showing discovered rules in read-only fallback mode; write actions require Hub upgrade.")
		} else {
			body = t.s("当前 Hub 尚未提供托管规矩集 RPC（assistant.rulebooks.list / assistant.entries.write）。请升级 Hub 后使用；其余 5 个主页面不受影响。",
				"This Hub does not yet provide managed-rulebook RPCs (assistant.rulebooks.list / assistant.entries.write). Upgrade the Hub to enable this page; the other 5 main tabs are unaffected.")
		}
	case "no_scope":
		title = t.s("尚未授予账本访问或写权限", "Ledger scope not granted yet")
		body = t.s("扩展需要 Hub 授予 assistant.entries.read（读）与 assistant.entries.write（写）权限后方可读写托管规矩集。授权前保持安全降级，不影响现有页面。",
			"Managed rulebooks require Hub grants assistant.entries.read (read) and assistant.entries.write (write). Degrading gracefully until granted; existing pages remain unaffected.")
	case "unavailable":
		title = t.s("未连接到 Hub 权威账本", "Not connected to Hub ledger")
		body = t.s("托管规矩集严格以 Hub 账本为唯一真相源（零本地副本）。当前处于离线或本地回放模式，连上 Hub 后自动恢复。",
			"Managed rulebooks use the Hub ledger as the single source of truth (zero local copies). Currently offline or in local replay mode; reconnect to Hub to browse and edit.")
	default:
		title = t.s("暂时无法读取托管规矩集", "Managed rulebooks temporarily unavailable")
		if err != nil {
			body = short(err.Error(), 400)
		} else {
			body = t.s("请稍后重试。", "Please retry shortly.")
		}
	}
	return wire.Section{
		Title: title,
		Items: []wire.Component{toned(body, wire.ToneCaution)},
	}
}

func buildRuleFormFields(t tr, cfg rulebook.Config, existing *rulebook.EntryView, draft map[string]string) []wire.Component {
	val := func(name, def string) string {
		if draft != nil {
			if v, ok := draft[name]; ok {
				return v
			}
		}
		return def
	}

	defText, defCompact, defGroup, defKey, defExp, defReview, defUntil, defProv, defNote := "", "", rulebook.DefaultGroup, "", "", "", "", "", ""
	defPrio := rulebook.DefaultPriority
	if len(cfg.Groups) > 0 && strings.TrimSpace(cfg.Groups[0]) != "" {
		defGroup = strings.TrimSpace(cfg.Groups[0])
	}
	if existing != nil {
		defText = existing.Text
		defCompact = existing.CompactText
		if existing.Group != "" {
			defGroup = existing.Group
		}
		defKey = existing.Key
		if existing.Priority > 0 {
			defPrio = existing.Priority
		}
		if existing.ExpiresAt != nil && !existing.ExpiresAt.IsZero() {
			defExp = existing.ExpiresAt.Format(time.DateOnly)
		}
		defReview = existing.ReviewBy
		defUntil = existing.UntilCondition
		defProv = existing.ProvenanceNote
	}

	curGroup := strings.TrimSpace(val("group", defGroup))
	if curGroup == "" {
		curGroup = rulebook.DefaultGroup
	}
	groupChoices := []wire.Choice{}
	seenGroup := map[string]bool{}
	addGroup := func(g string) {
		g = strings.TrimSpace(g)
		if g == "" || seenGroup[g] {
			return
		}
		seenGroup[g] = true
		groupChoices = append(groupChoices, wire.Choice{Value: g, Title: short(g, 60)})
	}
	for _, g := range cfg.Groups {
		addGroup(g)
	}
	addGroup(curGroup)
	if len(groupChoices) == 0 {
		addGroup(rulebook.DefaultGroup)
	}

	curPrioStr := strings.TrimSpace(val("priority", strconv.Itoa(defPrio)))
	if curPrioStr == "" {
		curPrioStr = strconv.Itoa(rulebook.DefaultPriority)
	}
	prioChoices := []wire.Choice{
		{Value: "50", Title: t.s("普通 (50)", "Normal (50)")},
		{Value: "75", Title: t.s("高优 (75)", "High (75)")},
		{Value: "95", Title: t.s("红线 (95)", "Hard redline (95)")},
	}
	if !slices.ContainsFunc(prioChoices, func(c wire.Choice) bool { return c.Value == curPrioStr }) {
		prioChoices = append(prioChoices, wire.Choice{Value: curPrioStr, Title: t.f("自定义 (%s)", "Custom (%s)", curPrioStr)})
	}

	return []wire.Component{
		{
			Type:        wire.ComponentField,
			Name:        "text",
			Label:       t.s("规矩正文", "Rule text"),
			Kind:        wire.FieldKindMultiline,
			Value:       short(val("text", defText), 1900),
			Placeholder: t.s("写清约束条件、动作与例外（禁止含密钥或令牌）", "State the rule clearly (no credentials or tokens)"),
		},
		{
			Type:        wire.ComponentField,
			Name:        "compact_text",
			Label:       t.s("精简现行表述（可选，1–3 行）", "Compact rendered text (optional, 1-3 lines)"),
			Kind:        wire.FieldKindMultiline,
			Value:       short(val("compact_text", defCompact), 1900),
			Placeholder: t.s("留空则直接使用上方正文渲染", "Leave empty to render the full rule text"),
		},
		{
			Type:    wire.ComponentField,
			Name:    "group",
			Label:   t.s("分组", "Group / section"),
			Kind:    wire.FieldKindChoice,
			Value:   curGroup,
			Choices: groupChoices,
		},
		{
			Type:        wire.ComponentField,
			Name:        "key",
			Label:       t.s("主题键（可选，如 workflow.review）", "Stable key (optional, e.g. workflow.review)"),
			Kind:        wire.FieldKindText,
			Value:       short(val("key", defKey), 80),
			Placeholder: t.s("留空自动生成稳定 key", "Auto-derived when empty"),
		},
		{
			Type:    wire.ComponentField,
			Name:    "priority",
			Label:   t.s("优先级", "Priority"),
			Kind:    wire.FieldKindChoice,
			Value:   curPrioStr,
			Choices: prioChoices,
		},
		{
			Type:        wire.ComponentField,
			Name:        "provenance_note",
			Label:       t.s("来源与日期说明（可选）", "Provenance note (optional)"),
			Kind:        wire.FieldKindText,
			Value:       short(val("provenance_note", defProv), 200),
			Placeholder: t.s("例如：2026-01-01 规则来源说明", "e.g. 2026-01-01 policy note"),
		},
		{
			Type:        wire.ComponentField,
			Name:        "expires_at",
			Label:       t.s("到期日（可选，YYYY-MM-DD）", "Expires on (optional, YYYY-MM-DD)"),
			Kind:        wire.FieldKindText,
			Value:       short(val("expires_at", defExp), 40),
			Placeholder: t.s("留空表示长期有效", "Leave empty for no expiry"),
		},
		{
			Type:        wire.ComponentField,
			Name:        "review_by",
			Label:       t.s("复核提醒日（可选，YYYY-MM-DD）", "Review reminder date (optional, YYYY-MM-DD)"),
			Kind:        wire.FieldKindText,
			Value:       short(val("review_by", defReview), 40),
			Placeholder: t.s("到期仅标红提醒，不自动下线", "Highlights as review due without auto-expiring"),
		},
		{
			Type:        wire.ComponentField,
			Name:        "until_condition",
			Label:       t.s("失效条件（可选，≤120 字）", "Until condition (optional, <=120 chars)"),
			Kind:        wire.FieldKindText,
			Value:       short(val("until_condition", defUntil), 120),
			Placeholder: t.s("例如：until migration finishes", "e.g. until migration finishes"),
		},
		{
			Type:        wire.ComponentField,
			Name:        "supersede_note",
			Label:       t.s("修订说明（可选，记入历史链）", "Revision note (optional, recorded in history)"),
			Kind:        wire.FieldKindText,
			Value:       short(val("supersede_note", defNote), 240),
			Placeholder: t.s("说明本次调整原因", "Why this rule is being created or revised"),
		},
	}
}

// ---- Small helpers ------------------------------------------------------------------------------------------------

func budgetPercent(used, limit int) int {
	if limit <= 0 {
		return 0
	}
	return (used * 100) / limit
}

func clampedRatio(used, limit int) float64 {
	if limit <= 0 || used <= 0 {
		return 0
	}
	r := float64(used) / float64(limit)
	if r > 1 {
		return 1
	}
	return r
}

func budgetTone(used, limit int) string {
	if limit <= 0 {
		return wire.ToneNeutral
	}
	if used > limit || used*100 >= limit*95 {
		return wire.ToneDanger
	}
	if used*100 >= limit*80 {
		return wire.ToneCaution
	}
	return wire.TonePositive
}

func budgetDetail(t tr, used, limit int, unit string) string {
	if limit <= 0 {
		return ""
	}
	if used > limit {
		return t.f("已超限 +%d %s", "Over limit by +%d %s", used-limit, unit)
	}
	rem := limit - used
	if used*100 >= limit*95 {
		return t.f("接近硬上限，仅余 %d %s", "Critical (>=95%%), only %d %s left", rem, unit)
	}
	if used*100 >= limit*80 {
		return t.f("接近预警线，余 %d %s", "Approaching limit (>=80%%), %d %s left", rem, unit)
	}
	return t.f("剩余 %d %s", "%d %s remaining", rem, unit)
}

func nonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return "—"
}

func rbDisplayText(t tr, e rulebook.EntryView) string {
	if s := strings.TrimSpace(e.EffectiveText); s != "" {
		return s
	}
	if s := strings.TrimSpace(e.Text); s != "" {
		return s
	}
	if e.Supersedes != "" {
		return t.f("终结记录（替代 %s）", "Terminal record (supersedes %s)", e.Supersedes)
	}
	return nonEmptyStr(e.Key, e.ID)
}

func rbStatusLabel(t tr, status string) string {
	switch status {
	case "active":
		return t.s("生效", "Active")
	case "superseded":
		return t.s("已替代", "Superseded")
	case "expired":
		return t.s("已过期", "Expired")
	case "wrong":
		return t.s("已撤回", "Wrong")
	default:
		return status
	}
}

func rbErrSummary(t tr, err error) string {
	switch rbDegraded(err) {
	case "waiting_hub":
		return t.s("等待 Hub 升级", "waiting for Hub")
	case "no_scope":
		return t.s("等待授权", "permission needed")
	case "unavailable":
		return t.s("未连接 Hub", "hub offline")
	default:
		if err == nil {
			return ""
		}
		return short(err.Error(), 120)
	}
}

func parsePageOffset(sub string, total int) int {
	from := 0
	_, _ = fmt.Sscan(sub, &from)
	if from < 0 {
		from = 0
	}
	if total > 0 && from >= total {
		from = max(0, total-rulebookRowsPerPage)
	}
	return from
}

func splitLeadingHTMLComment(md string) (commentLine, body string) {
	trimmed := strings.TrimLeft(md, "\r\n")
	if strings.HasPrefix(trimmed, "<!--") {
		if idx := strings.Index(trimmed, "-->"); idx >= 0 {
			commentLine = strings.TrimSpace(trimmed[:idx+3])
			body = strings.TrimLeft(trimmed[idx+3:], "\r\n")
			return commentLine, body
		}
	}
	return "", md
}

// rulebookMarkdownChunks renders Markdown safely within wire.CheckView's 20,000-char Markdown subset,
// falling back to plain text chunks if any rule text contains disallowed Markdown syntax.
func rulebookMarkdownChunks(t tr, md string) []wire.Component {
	if strings.TrimSpace(md) == "" {
		return []wire.Component{empty(t.s("当前没有可渲染的规矩内容。", "No rule content to render yet."))}
	}
	const (
		chunkRunes = 18000
		maxChunks  = 20
	)
	rs := []rune(md)
	var out []wire.Component
	for len(rs) > 0 && len(out) < maxChunks {
		n := min(chunkRunes, len(rs))
		if n < len(rs) {
			for k := n; k > n/2; k-- {
				if rs[k-1] == '\n' {
					n = k
					break
				}
			}
		}
		part := strings.TrimSpace(string(rs[:n]))
		rs = rs[n:]
		if part == "" {
			continue
		}
		comp := wire.Component{Type: wire.ComponentMarkdown, Text: part}
		if wire.CheckView(&wire.View{Sections: []wire.Section{{Items: []wire.Component{comp}}}}) == nil {
			out = append(out, comp)
			continue
		}
		pr := []rune(part)
		for len(pr) > 0 && len(out) < maxChunks*4 {
			k := min(1900, len(pr))
			if s := strings.TrimSpace(string(pr[:k])); s != "" {
				out = append(out, text(s))
			}
			pr = pr[k:]
		}
	}
	if len(rs) > 0 {
		out = append(out, secondary(t.f("内容较长，后面还有约 %d 字未显示", "Content truncated; about %d more characters not shown", len(rs))))
	}
	if len(out) == 0 {
		return []wire.Component{empty(t.s("当前没有可渲染的规矩内容。", "No rule content to render yet."))}
	}
	return out
}
