package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	connectorID    = "macroradar"
	routineFactsID = "macro-brief"
)

func (a *app) connectorHandler() ext.Handler {
	return ext.Methods{
		"status":        ext.Method(a.connStatus),
		"tools.list":    ext.Method(a.connToolsList),
		"tools.call":    ext.Method(a.connToolsCall),
		"inbox.collect": ext.Method(a.connInboxCollect),
		"inbox.settle":  ext.Method(a.connInboxSettle),
	}.For(connectorID)
}

// connStatus answers connector.status purely from memory (no network; hub polls every 30s).
func (a *app) connStatus(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorStatus, error) {
	st := a.getStore()
	if st == nil {
		return wire.ConnectorStatus{
			State: wire.ConnectorStateStarting,
			Error: "宏观经济日历扩展正在初始化。",
		}, nil
	}
	d := st.Snapshot()
	cfg := a.getConfig()
	status := wire.ConnectorStatus{
		State:   wire.ConnectorStateOk,
		Account: fmt.Sprintf("关注 %s · %d 个持仓主题", strings.Join(cfg.Regions, "/"), len(cfg.WatchThemes)),
		Via:     "公开宏观日历 + 自定义催化",
	}
	if d.LastSyncAt != "" {
		if t, err := time.Parse(time.RFC3339, d.LastSyncAt); err == nil {
			status.LastSync = t
		}
	}
	return status, nil
}

func (a *app) connToolsList(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorTools, error) {
	return wire.ConnectorTools{
		Tools: []wire.ConnectorTool{
			{
				Name:        connectorID + "_upcoming",
				Description: "查询未来 N 天内订阅的宏观经济数据、央行议息、政策窗口与持仓催化事件（支持按地区、持仓主题、最低星级筛选）。",
				InputSchema: json.RawMessage(`{
					"type": "object",
					"properties": {
						"days": {"type": "integer", "description": "未来天数（1–180，默认 14）", "minimum": 1, "maximum": 180},
						"region": {"type": "string", "description": "可选地区筛选：US/CN/EU/HK/JP/UK"},
						"theme": {"type": "string", "description": "可选关注主题筛选，如 美债与利率、美股与科技、黄金与贵金属、港股与中概、A股与内需"},
						"min_importance": {"type": "integer", "description": "最低重要度 1–4", "minimum": 1, "maximum": 4},
						"watch_only": {"type": "boolean", "description": "是否仅返回命中持仓关注主题或置顶的事件"},
						"custom_only": {"type": "boolean", "description": "是否仅返回自定义与周期催化订阅"}
					}
				}`),
			},
			{
				Name:        connectorID + "_recent",
				Description: "查询最近 N 天内已公布实际值的宏观经济数据（含实际值 vs 预期值 vs 前值）与美联储官方货币政策新闻稿。",
				InputSchema: json.RawMessage(`{
					"type": "object",
					"properties": {
						"days": {"type": "integer", "description": "回看天数（1–30，默认 7）", "minimum": 1, "maximum": 30},
						"region": {"type": "string", "description": "可选地区筛选：US/CN/EU/HK"},
						"theme": {"type": "string", "description": "可选持仓主题筛选"}
					}
				}`),
			},
			{
				Name:        connectorID + "_detail",
				Description: "按事件 ID 读取单条宏观经济事件或催化订阅的完整详情、数值对比与投资备注。",
				InputSchema: json.RawMessage(`{
					"type": "object",
					"required": ["id"],
					"properties": {
						"id": {"type": "string", "description": "事件 ID"}
					}
				}`),
			},
			{
				Name:        connectorID + "_status",
				Description: "查看宏观经济日历的数据源同步健康状态、关注地区、持仓主题列表与近期统计概览。",
				InputSchema: json.RawMessage(`{"type": "object", "properties": {}}`),
			},
			{
				Name:        connectorID + "_impact_trend",
				Description: "汇总宏观与政策事件对美股、美债（10Y收益率与TLT）、金价（COMEX黄金）、港股与A股的逐日利好/利空趋势、实盘基准收盘与核心驱动事件拆解。",
				InputSchema: json.RawMessage(`{
					"type": "object",
					"properties": {
						"month": {"type": "string", "description": "可选月份 YYYY-MM（留空为当月）"},
						"region": {"type": "string", "description": "可选地区筛选：US/CN/EU/HK"}
					}
				}`),
			},
		},
	}, nil
}

func (a *app) connToolsCall(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorCallResult, error) {
	st := a.getStore()
	if st == nil {
		return wire.ConnectorCallResult{Text: "宏观经济日历尚未初始化。"}, nil
	}
	d := st.Snapshot()
	cfg := a.getConfig()
	now := a.now()
	loc := a.getLoc()

	switch p.Name {
	case connectorID + "_upcoming":
		var args struct {
			Days          int    `json:"days"`
			Region        string `json:"region"`
			Theme         string `json:"theme"`
			MinImportance int    `json:"min_importance"`
			WatchOnly     bool   `json:"watch_only"`
			CustomOnly    bool   `json:"custom_only"`
		}
		if len(p.Args) > 0 {
			_ = json.Unmarshal(p.Args, &args)
		}
		if args.Days <= 0 || args.Days > 180 {
			args.Days = 14
		}
		items := queryEvents(d, cfg, now, loc, EventFilter{
			Days:          args.Days,
			Region:        args.Region,
			Theme:         args.Theme,
			MinImportance: args.MinImportance,
			WatchOnly:     args.WatchOnly,
			CustomOnly:    args.CustomOnly,
		})
		return wire.ConnectorCallResult{Text: formatEventsPlain(items, now, loc, fmt.Sprintf("未来 %d 天宏观与催化事件（共 %d 条）", args.Days, len(items)), 30)}, nil

	case connectorID + "_recent":
		var args struct {
			Days   int    `json:"days"`
			Region string `json:"region"`
			Theme  string `json:"theme"`
		}
		if len(p.Args) > 0 {
			_ = json.Unmarshal(p.Args, &args)
		}
		if args.Days <= 0 || args.Days > 30 {
			args.Days = 7
		}
		items := queryEvents(d, cfg, now, loc, EventFilter{
			ReleasesOnly: true,
			PastDays:     args.Days,
			Region:       args.Region,
			Theme:        args.Theme,
		})
		return wire.ConnectorCallResult{Text: formatEventsPlain(items, now, loc, fmt.Sprintf("近 %d 天已落地宏观数据与政策（共 %d 条）", args.Days, len(items)), 25)}, nil

	case connectorID + "_detail":
		var args struct {
			ID string `json:"id"`
		}
		if len(p.Args) > 0 {
			_ = json.Unmarshal(p.Args, &args)
		}
		ev, ok := st.GetEvent(strings.TrimSpace(args.ID))
		if !ok {
			return wire.ConnectorCallResult{Text: "未找到 ID 为 " + args.ID + " 的事件。"}, nil
		}
		return wire.ConnectorCallResult{Text: formatSingleEventPlain(ev, loc)}, nil

	case connectorID + "_status":
		sum := summarizeData(d, cfg, now, loc)
		var b strings.Builder
		fmt.Fprintf(&b, "宏观经济日历状态：活跃订阅 %d 条，未来 7 天 %d 条（高影响 %d 条），关联持仓主题 %d 条，近 3 天已落地 %d 条。\n",
			sum.TotalActive, sum.Upcoming7dCount, sum.Upcoming7dHighCount, sum.PortfolioMatchCount, sum.RecentReleaseCount)
		fmt.Fprintf(&b, "关注地区：%s；最低重要度：%d 星；提前提醒：%d 天。\n", strings.Join(cfg.Regions, ", "), cfg.MinImportance, cfg.RemindDays)
		fmt.Fprintf(&b, "持仓关注主题：%s。\n", strings.Join(cfg.WatchThemes, "、"))
		if sum.NextFocusTitle != "" {
			fmt.Fprintf(&b, "下一个焦点：%s（%s，%s）。\n", sum.NextFocusTitle, sum.NextFocusDate, countdownLabel(sum.NextFocusDays))
		}
		if sum.LastSyncAt != "" {
			fmt.Fprintf(&b, "最近成功同步：%s。\n", sum.LastSyncAt)
		}
		for name, stat := range sum.Sources {
			if stat.LastError != "" {
				fmt.Fprintf(&b, "- 数据源 %s：最近失败（%s），上次成功 %s\n", name, stat.LastError, emptyFallback(stat.LastSuccess, "尚无"))
			} else {
				fmt.Fprintf(&b, "- 数据源 %s：正常（%d 条，同步于 %s）\n", name, stat.ItemCount, emptyFallback(stat.LastSuccess, "尚无"))
			}
		}
		return wire.ConnectorCallResult{Text: strings.TrimSpace(b.String())}, nil

	case connectorID + "_impact_trend":
		var args struct {
			Month  string `json:"month"`
			Region string `json:"region"`
		}
		if len(p.Args) > 0 {
			_ = json.Unmarshal(p.Args, &args)
		}
		monthStart := pageState{Month: strings.TrimSpace(args.Month)}.activeMonth(now, loc)
		evs := eventsInMonth(d, cfg, loc, monthStart, normalizeRegionCode(args.Region), "", false)
		trend := buildImpactTrend(evs, loc)
		var b strings.Builder
		fmt.Fprintf(&b, "%d年%d月 五市场多空影响趋势（计入 %d 条有效事件）：\n",
			monthStart.Year(), int(monthStart.Month()), trend.ScoredCount)
		fmt.Fprintf(&b, "- 美股累计：%s（%s）\n- 美债累计：%s（%s，正值=美债涨/收益率下）\n- 金价累计：%s（%s）\n- 港股累计：%s（%s）\n- A股累计：%s（%s）\n",
			signedScore(trend.TotalUSEquity), trend.EquityStance,
			signedScore(trend.TotalUSBond), trend.BondStance,
			signedScore(trend.TotalGold), trend.GoldStance,
			signedScore(trend.TotalHKEquity), trend.HKStance,
			signedScore(trend.TotalAShare), trend.AShareStance)
		if len(d.Markets) > 0 {
			b.WriteString("\n最新实盘基准收盘：\n")
			for _, key := range []string{marketUSEquity, marketUS10Y, marketUSBond, marketGold, marketHKEquity, marketAShare} {
				if ms, ok := d.Markets[key]; ok {
					fmt.Fprintf(&b, "- %s (%s)：%.2f%s（日变动 %s）\n", ms.Name, ms.Symbol, ms.Latest, ms.Unit, signedPct(ms.ChangePct))
				}
			}
		}
		if len(trend.Points) > 0 {
			b.WriteString("\n逐日五市场累计走势：\n")
			for _, pt := range trend.Points {
				fmt.Fprintf(&b, "- %s：美股 %s · 美债 %s · 金价 %s · 港股 %s · A股 %s｜主驱动：%s\n",
					pt.Date, signedScore(pt.CumUSEquity), signedScore(pt.CumUSBond), signedScore(pt.CumGold),
					signedScore(pt.CumHKEquity), signedScore(pt.CumAShare), pt.TopEventTitle)
			}
		}
		if len(trend.Drivers) > 0 {
			b.WriteString("\n前 8 大核心驱动事件：\n")
			for i, dr := range trend.Drivers {
				if i >= 8 {
					break
				}
				fmt.Fprintf(&b, "- %s %s：美股 %s / 美债 %s / 金价 %s / 港股 %s / A股 %s（%s）\n",
					dr.Event.Date, dr.Event.Title,
					signedScore(dr.Assessment.USEquity), signedScore(dr.Assessment.USBond), signedScore(dr.Assessment.Gold),
					signedScore(dr.Assessment.HKEquity), signedScore(dr.Assessment.AShare), dr.Assessment.Reason)
			}
		}
		return wire.ConnectorCallResult{Text: strings.TrimSpace(b.String())}, nil

	default:
		return wire.ConnectorCallResult{}, ext.UnknownMethod("tools.call:" + p.Name)
	}
}

// connInboxCollect produces pre-event warnings (macro_reminder) and post-release updates (macro_release).
func (a *app) connInboxCollect(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorCollectResult, error) {
	st := a.getStore()
	if st == nil {
		return wire.ConnectorCollectResult{}, nil
	}
	d := st.Snapshot()
	cfg := a.getConfig()
	now := a.now().In(a.getLoc())
	loc := a.getLoc()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)

	things := make([]wire.ConnectorInboxThing, 0, 16)

	// 1. Pre-event warnings within remind_days for high-impact or pinned events.
	if cfg.RemindDays >= 0 {
		upcoming := queryEvents(d, cfg, now, loc, EventFilter{Days: cfg.RemindDays})
		for _, ev := range upcoming {
			if ev.Muted || ev.Archived {
				continue
			}
			// Skip already-released items from pre-event reminder.
			if ev.hasActual() || ev.Source == sourceFedRSS {
				continue
			}
			if !ev.Pinned && ev.Importance < 3 {
				continue
			}
			stTime := ev.scheduledTime(loc)
			if stTime.Before(now.Add(-2 * time.Hour)) {
				continue
			}
			days := daysBetween(todayStart, stTime, loc)
			if days < 0 || days > cfg.RemindDays {
				continue
			}
			// For non-pinned 3-star routine data that doesn't match watch themes, only remind on T-0/T-1 to avoid spam.
			matchedWatch := cfg.matchesWatchTheme(ev.Themes)
			if !ev.Pinned && !matchedWatch && days > 1 {
				continue
			}

			tier := wire.ConnectorTierFyi
			why := "已订阅的宏观经济日程临近"
			if ev.Pinned || (ev.Importance >= 3 && matchedWatch) {
				tier = wire.ConnectorTierAction
				if len(ev.Themes) > 0 {
					why = "高影响且命中持仓关注主题：" + strings.Join(ev.Themes, " / ")
				} else {
					why = "置顶高影响宏观催化事件临近"
				}
			}
			if strings.TrimSpace(cfg.TriageRules) != "" {
				tier = "" // Let hub triage apply user's custom triage_rules.
			}

			timeLabel := ev.Date
			if !ev.AllDay {
				timeLabel = stTime.Format("01-02 15:04")
			}
			previewParts := []string{
				fmt.Sprintf("[%s %s %s]", regionLabel(ev.Region), starsText(ev.Importance), countdownLabel(days)),
				timeLabel,
			}
			if nums := formatNumbers(ev); nums != "" {
				previewParts = append(previewParts, nums)
			}
			if len(ev.Themes) > 0 {
				previewParts = append(previewParts, "关联："+strings.Join(ev.Themes, "、"))
			}

			things = append(things, wire.ConnectorInboxThing{
				Thread:  "macro_pre_" + sanitizeSnakeID(ev.ID),
				Kind:    "macro_reminder",
				Label:   regionLabel(ev.Region) + " · " + kindLabel(ev.Kind),
				Title:   fmt.Sprintf("%s｜%s", countdownLabel(days), ev.Title),
				Sender:  "宏观经济日历",
				Preview: strings.Join(previewParts, " · "),
				Context: formatSingleEventPlain(ev, loc),
				At:      now.UTC(),
				Last:    fmt.Sprintf("T-%d:%s", days, ev.Date),
				URL:     ev.URL,
				Tier:    tier,
				Why:     why,
				Rules:   strings.TrimSpace(cfg.TriageRules),
			})
			if len(things) >= 15 {
				break
			}
		}
	}

	// 2. Post-release data / Fed official press releases in the last 48h.
	releases := queryEvents(d, cfg, now, loc, EventFilter{ReleasesOnly: true, PastDays: 2})
	for _, ev := range releases {
		if ev.Muted || ev.Archived {
			continue
		}
		if !ev.Pinned && ev.Importance < 3 && !cfg.matchesWatchTheme(ev.Themes) {
			continue
		}
		stTime := ev.scheduledTime(loc)
		if now.Sub(stTime) > 48*time.Hour {
			continue
		}
		matchedWatch := cfg.matchesWatchTheme(ev.Themes)
		tier := wire.ConnectorTierFyi
		why := "宏观数据已公布"
		if ev.Pinned || ev.Source == sourceFedRSS || (ev.Importance >= 3 && matchedWatch) {
			tier = wire.ConnectorTierAction
			if len(ev.Themes) > 0 {
				why = "数据已落地，关联持仓主题：" + strings.Join(ev.Themes, " / ")
			} else {
				why = "重磅宏观数据/政策声明已落地"
			}
		}
		if strings.TrimSpace(cfg.TriageRules) != "" {
			tier = ""
		}

		nums := formatNumbers(ev)
		preview := fmt.Sprintf("[%s %s] %s", regionLabel(ev.Region), starsText(ev.Importance), emptyFallback(nums, "已发布"))
		if len(ev.Themes) > 0 {
			preview += " · 关联：" + strings.Join(ev.Themes, "、")
		}

		things = append(things, wire.ConnectorInboxThing{
			Thread:  "macro_rel_" + sanitizeSnakeID(ev.ID),
			Kind:    "macro_release",
			Label:   regionLabel(ev.Region) + " · 已落地",
			Title:   fmt.Sprintf("已公布｜%s", ev.Title),
			Sender:  "宏观经济日历",
			Preview: preview,
			Context: formatSingleEventPlain(ev, loc),
			At:      stTime.UTC(),
			Last:    "actual:" + ev.Actual,
			URL:     ev.URL,
			Tier:    tier,
			Why:     why,
			Rules:   strings.TrimSpace(cfg.TriageRules),
		})
		if len(things) >= 25 {
			break
		}
	}

	return wire.ConnectorCollectResult{Things: things}, nil
}

// connInboxSettle marks passed or muted reminder threads as settled.
func (a *app) connInboxSettle(ctx context.Context, p wire.ConnectorSettleParams) (wire.ConnectorSettled, error) {
	st := a.getStore()
	if st == nil || len(p.Threads) == 0 {
		return wire.ConnectorSettled{}, nil
	}
	now := a.now().In(a.getLoc())
	loc := a.getLoc()
	settled := map[string]string{}
	for _, thread := range p.Threads {
		if strings.HasPrefix(thread, "macro_pre_") {
			id := strings.TrimPrefix(thread, "macro_pre_")
			ev, ok := st.GetEvent(id)
			if !ok {
				settled[thread] = "事件已移除"
				continue
			}
			if ev.Archived || ev.Muted {
				settled[thread] = "用户已归档或静音"
				continue
			}
			if ev.hasActual() {
				settled[thread] = "数据已公布"
				continue
			}
			if stTime := ev.scheduledTime(loc); !stTime.IsZero() && now.Sub(stTime) > 12*time.Hour {
				settled[thread] = "事件时间已过"
			}
		} else if strings.HasPrefix(thread, "macro_rel_") {
			id := strings.TrimPrefix(thread, "macro_rel_")
			ev, ok := st.GetEvent(id)
			if !ok {
				settled[thread] = "事件已移除"
				continue
			}
			if ev.Archived || ev.Muted {
				settled[thread] = "用户已归档或静音"
				continue
			}
			if stTime := ev.scheduledTime(loc); !stTime.IsZero() && now.Sub(stTime) > 72*time.Hour {
				settled[thread] = "公布已超过 3 天"
			}
		}
	}
	if len(settled) == 0 {
		return wire.ConnectorSettled{}, nil
	}
	return wire.ConnectorSettled{Settled: settled}, nil
}

// collectRoutineFacts feeds daily routine briefings (facts <= 4 items x 280 chars; sections <= 2 items x 1600 chars).
func (a *app) collectRoutineFacts(ctx context.Context, p wire.RoutineFactsParams) (wire.RoutineFactsResult, error) {
	st := a.getStore()
	if st == nil {
		return wire.RoutineFactsResult{}, nil
	}
	loc := a.getLoc()
	refDate := a.now().In(loc)
	if parsed, err := time.ParseInLocation("2006-01-02", p.Date, loc); err == nil {
		refDate = time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 8, 0, 0, 0, loc)
	}
	todayStart := time.Date(refDate.Year(), refDate.Month(), refDate.Day(), 0, 0, 0, 0, loc)
	d := st.Snapshot()
	cfg := a.getConfig()

	up7 := queryEvents(d, cfg, refDate, loc, EventFilter{Days: 7})
	rel2 := queryEvents(d, cfg, refDate, loc, EventFilter{ReleasesOnly: true, PastDays: 2})

	facts := make([]string, 0, 4)
	for _, ev := range up7 {
		if ev.Muted || (!ev.Pinned && ev.Importance < 3 && !cfg.matchesWatchTheme(ev.Themes)) {
			continue
		}
		stTime := ev.scheduledTime(loc)
		days := daysBetween(todayStart, stTime, loc)
		line := fmt.Sprintf("[%s·%s] %s（%s）", countdownLabel(days), regionLabel(ev.Region), ev.Title, ev.Date)
		if len(ev.Themes) > 0 {
			line += " → 关联：" + strings.Join(ev.Themes, "/")
		}
		facts = append(facts, truncateRunes(line, 260))
		if len(facts) >= 4 {
			break
		}
	}
	if len(facts) < 4 {
		for _, ev := range rel2 {
			if ev.Muted || (!ev.Pinned && ev.Importance < 3) {
				continue
			}
			line := fmt.Sprintf("[已落地·%s] %s：%s", regionLabel(ev.Region), ev.Title, emptyFallback(formatNumbers(ev), "已发布"))
			facts = append(facts, truncateRunes(line, 260))
			if len(facts) >= 4 {
				break
			}
		}
	}

	sections := make([]wire.RoutineReportSection, 0, 2)
	if len(up7) > 0 {
		var b strings.Builder
		shown := 0
		for _, ev := range up7 {
			if ev.Muted {
				continue
			}
			if !ev.Pinned && ev.Importance < 3 && !cfg.matchesWatchTheme(ev.Themes) {
				continue
			}
			stTime := ev.scheduledTime(loc)
			days := daysBetween(todayStart, stTime, loc)
			when := ev.Date
			if !ev.AllDay {
				when = stTime.Format("01-02 15:04")
			}
			fmt.Fprintf(&b, "- %s (%s) [%s %s] %s", when, countdownLabel(days), regionLabel(ev.Region), starsText(ev.Importance), ev.Title)
			if nums := formatNumbers(ev); nums != "" {
				fmt.Fprintf(&b, "｜%s", nums)
			}
			if len(ev.Themes) > 0 {
				fmt.Fprintf(&b, "｜主题：%s", strings.Join(ev.Themes, "、"))
			}
			b.WriteByte('\n')
			shown++
			if shown >= 10 || len([]rune(b.String())) >= 1400 {
				break
			}
		}
		if body := strings.TrimSpace(b.String()); body != "" {
			sections = append(sections, wire.RoutineReportSection{
				Title: "未来 7 天关键宏观与持仓催化",
				Body:  truncateRunes(body, 1580),
			})
		}
	}
	if len(rel2) > 0 {
		var b strings.Builder
		shown := 0
		for _, ev := range rel2 {
			if ev.Muted {
				continue
			}
			fmt.Fprintf(&b, "- %s [%s %s] %s：%s", ev.Date, regionLabel(ev.Region), starsText(ev.Importance), ev.Title, emptyFallback(formatNumbers(ev), "已发布"))
			if len(ev.Themes) > 0 {
				fmt.Fprintf(&b, "（%s）", strings.Join(ev.Themes, "、"))
			}
			b.WriteByte('\n')
			shown++
			if shown >= 8 || len([]rune(b.String())) >= 1400 {
				break
			}
		}
		if body := strings.TrimSpace(b.String()); body != "" {
			sections = append(sections, wire.RoutineReportSection{
				Title: "近 48 小时已落地宏观数据",
				Body:  truncateRunes(body, 1580),
			})
		}
	}

	return wire.RoutineFactsResult{Facts: facts, Sections: sections}, nil
}

func formatEventsPlain(items []Event, now time.Time, loc *time.Location, heading string, limit int) string {
	if len(items) == 0 {
		return heading + "\n暂无符合条件的事件。"
	}
	localNow := now.In(loc)
	todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	var b strings.Builder
	b.WriteString(heading)
	b.WriteByte('\n')
	for i, ev := range items {
		if limit > 0 && i >= limit {
			fmt.Fprintf(&b, "……其余 %d 条已省略。\n", len(items)-limit)
			break
		}
		stTime := ev.scheduledTime(loc)
		when := ev.Date
		if !ev.AllDay {
			when = stTime.Format("2006-01-02 15:04")
		}
		days := daysBetween(todayStart, stTime, loc)
		pinMark := ""
		if ev.Pinned {
			pinMark = "📌"
		}
		fmt.Fprintf(&b, "- %s%s (%s) [%s %s] %s (id=%s)", pinMark, when, countdownLabel(days), regionLabel(ev.Region), starsText(ev.Importance), ev.Title, ev.ID)
		if nums := formatNumbers(ev); nums != "" {
			fmt.Fprintf(&b, " | %s", nums)
		}
		if len(ev.Themes) > 0 {
			fmt.Fprintf(&b, " | 主题: %s", strings.Join(ev.Themes, "、"))
		}
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func formatSingleEventPlain(ev Event, loc *time.Location) string {
	stTime := ev.scheduledTime(loc)
	when := ev.Date
	if !ev.AllDay && !stTime.IsZero() {
		when = stTime.Format("2006-01-02 15:04 MST")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "事件：%s\n", ev.Title)
	fmt.Fprintf(&b, "ID：%s\n", ev.ID)
	fmt.Fprintf(&b, "时间：%s\n", when)
	fmt.Fprintf(&b, "地区与重要度：%s · %s · %s\n", regionLabel(ev.Region), kindLabel(ev.Kind), starsText(ev.Importance))
	fmt.Fprintf(&b, "来源：%s\n", sourceLabel(ev.Source))
	if nums := formatNumbers(ev); nums != "" {
		fmt.Fprintf(&b, "数值：%s\n", nums)
	}
	if len(ev.Themes) > 0 {
		fmt.Fprintf(&b, "关联持仓主题：%s\n", strings.Join(ev.Themes, "、"))
	}
	if strings.TrimSpace(ev.Note) != "" {
		fmt.Fprintf(&b, "影响与备注：%s\n", ev.Note)
	}
	if ev.URL != "" {
		fmt.Fprintf(&b, "参考链接：%s\n", ev.URL)
	}
	flags := []string{}
	if ev.Pinned {
		flags = append(flags, "已置顶")
	}
	if ev.Muted {
		flags = append(flags, "已静音提醒")
	}
	if ev.Archived {
		flags = append(flags, "已归档")
	}
	if len(flags) > 0 {
		fmt.Fprintf(&b, "状态：%s\n", strings.Join(flags, " · "))
	}
	return strings.TrimSpace(b.String())
}

func countdownLabel(days int) string {
	switch {
	case days < -1:
		return fmt.Sprintf("%d 天前", -days)
	case days == -1:
		return "昨天"
	case days == 0:
		return "今天"
	case days == 1:
		return "明天"
	default:
		return fmt.Sprintf("T-%d", days)
	}
}

func sourceLabel(src string) string {
	switch src {
	case sourceWSCN:
		return "华尔街见闻宏观日历"
	case sourceFaireconomy:
		return "ForexFactory 海外日历"
	case sourceFedRSS:
		return "美联储官方 RSS"
	case sourceCustom:
		return "自定义催化订阅"
	case sourceRecurring:
		return "周期规则订阅"
	default:
		return src
	}
}

func emptyFallback(v, fb string) string {
	if strings.TrimSpace(v) == "" {
		return fb
	}
	return v
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-1]) + "…"
}
