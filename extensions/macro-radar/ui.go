package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	uiNavID      = "macro-radar"
	uiOverviewID = "macro-radar-today"
	uiTitle      = "宏观经济日历"
)

type pageState struct {
	Page        string `json:"page,omitempty"`         // "" (home) | "detail" | "edit"
	ID          string `json:"id,omitempty"`           // event ID on detail/edit (empty = new custom event)
	Tab         string `json:"tab,omitempty"`          // ""/"calendar" | "trend" | "watch" | "custom" | "releases"
	Month       string `json:"month,omitempty"`        // YYYY-MM (empty = current month)
	SelectedDay string `json:"selected_day,omitempty"` // YYYY-MM-DD (empty = show all days in month)
	ChartMode   string `json:"chart_mode,omitempty"`   // ""/"cumulative" | "daily"
	Region      string `json:"region,omitempty"`       // "" | "US" | "CN" | "EU" | "HK"
	Q           string `json:"q,omitempty"`
}

func (ps pageState) activeTab() string {
	switch ps.Tab {
	case "trend", "watch", "custom", "releases":
		return ps.Tab
	default:
		return "calendar"
	}
}

func (ps pageState) activeChartMode() string {
	switch ps.ChartMode {
	case marketUS10Y, marketUSEquity, marketGold, marketHKEquity, marketAShare:
		return ps.ChartMode
	default:
		return marketUS10Y
	}
}

const chartStyleRev = "r4"

func chartImageRef(marketKey, monthStr, lastSyncAt, todayStr string) string {
	rev := sanitizeSnakeID(todayStr)
	if len(lastSyncAt) >= 19 {
		rev = sanitizeSnakeID(lastSyncAt[:19])
	}
	mKey := sanitizeSnakeID(monthStr)
	if mKey == "" && len(todayStr) >= 7 {
		mKey = sanitizeSnakeID(todayStr[:7])
	}
	return fmt.Sprintf("chart_%s_m%s_%s_%s", sanitizeSnakeID(marketKey), mKey, chartStyleRev, rev)
}

func parseChartMonthFromRef(ref string) string {
	idx := strings.Index(ref, "_m20")
	if idx < 0 || idx+9 > len(ref) {
		return ""
	}
	seg := ref[idx+2 : idx+9] // e.g. "2026_11"
	if len(seg) == 7 && seg[4] == '_' {
		return seg[:4] + "-" + seg[5:7]
	}
	return ""
}

func (a *app) serveChartImage(ctx context.Context, r *ext.ImageRequest) (*wire.UIImage, error) {
	st := a.getStore()
	if st == nil {
		return nil, fmt.Errorf("扩展尚未初始化")
	}
	ref := strings.TrimSpace(r.Ref)
	marketKey := marketUS10Y
	switch {
	case strings.HasPrefix(ref, "chart_us_equity"):
		marketKey = marketUSEquity
	case strings.HasPrefix(ref, "chart_us_10y"), strings.HasPrefix(ref, "chart_us_bond"):
		marketKey = marketUS10Y
	case strings.HasPrefix(ref, "chart_gold"):
		marketKey = marketGold
	case strings.HasPrefix(ref, "chart_hk_equity"):
		marketKey = marketHKEquity
	case strings.HasPrefix(ref, "chart_a_share"):
		marketKey = marketAShare
	default:
		return nil, fmt.Errorf("未知图表引用: %s", ref)
	}
	monthStr := parseChartMonthFromRef(ref)
	pngBytes, err := renderAnnotatedChartPNG(marketKey, monthStr, st.Snapshot(), a.now(), a.getLoc())
	if err != nil {
		return nil, err
	}
	return ext.Image("image/png", pngBytes, 180), nil
}

func (ps pageState) activeMonth(now time.Time, loc *time.Location) time.Time {
	if ps.Month != "" {
		if t, err := time.ParseInLocation("2006-01", ps.Month, loc); err == nil {
			return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc)
		}
	}
	t := now.In(loc)
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc)
}

var weekdayShortZH = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

func weekdayZH(w time.Weekday) string {
	return weekdayShortZH[int(w)%7]
}

func (a *app) renderHome(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	var ps pageState
	_ = r.DecodeState(&ps)
	st := a.getStore()
	if st == nil {
		return msgView("扩展尚未初始化"), nil
	}
	d := st.Snapshot()
	cfg := a.getConfig()
	now := a.now()
	loc := a.getLoc()

	switch ps.Page {
	case "detail":
		return a.renderDetail(d, cfg, ps, loc, r.UIVersion), nil
	case "edit":
		return a.renderEdit(d, ps, now, loc, r.UIVersion), nil
	default:
		return a.renderDashboard(d, cfg, ps, now, loc, r.UIVersion), nil
	}
}

func (a *app) renderOverviewCard(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st := a.getStore()
	if st == nil {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{
			{Type: wire.ComponentText, Text: "宏观经济日历正在初始化…"},
		}}}}, nil
	}
	d := st.Snapshot()
	cfg := a.getConfig()
	now := a.now()
	loc := a.getLoc()
	todayStart := st.today()
	sum := summarizeData(d, cfg, now, loc)

	nextVal := "暂无"
	nextTone := wire.ToneNeutral
	if sum.NextFocusTitle != "" {
		nextVal = countdownLabel(sum.NextFocusDays)
		if sum.NextFocusDays <= 1 {
			nextTone = wire.ToneDanger
		} else if sum.NextFocusDays <= 3 {
			nextTone = wire.ToneCaution
		}
	}
	highTone := wire.ToneNeutral
	if sum.Upcoming7dHighCount > 0 {
		highTone = wire.ToneCaution
	}

	// Compact overview card: max 2 sections, max 12 components, no fields.
	sections := []wire.Section{{
		Items: []wire.Component{{
			Type: wire.ComponentStatGrid,
			Stats: []wire.Stat{
				{Label: "7日高影响", Value: strconv.Itoa(sum.Upcoming7dHighCount), Tone: highTone},
				{Label: "持仓相关", Value: strconv.Itoa(sum.PortfolioMatchCount)},
				{Label: "下一焦点", Value: nextVal, Tone: nextTone},
				{Label: "近期落地", Value: strconv.Itoa(sum.RecentReleaseCount)},
			},
		}},
	}}

	up := queryEvents(d, cfg, now, loc, EventFilter{Days: 14})
	rows := make([]wire.Component, 0, 4)
	for _, ev := range up {
		if ev.Muted {
			continue
		}
		if !ev.Pinned && ev.Importance < 3 && !cfg.matchesWatchTheme(ev.Themes) {
			continue
		}
		stTime := ev.scheduledTime(loc)
		days := daysBetween(todayStart, stTime, loc)
		sub := fmt.Sprintf("%s %s · %s", stTime.Format("01/02"), weekdayZH(stTime.Weekday()), regionLabel(ev.Region))
		if len(ev.Themes) > 0 {
			sub += " · " + strings.Join(ev.Themes, "/")
		}
		badgeTone := wire.ToneNeutral
		if days <= 1 {
			badgeTone = wire.ToneDanger
		} else if days <= 3 {
			badgeTone = wire.ToneCaution
		}
		rows = append(rows, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "card-" + ev.ID,
			Title:    ev.Title,
			Subtitle: truncateRunes(sub, 120),
			Badge:    &wire.Badge{Text: countdownLabel(days), Tone: badgeTone},
			Icon:     "calendar",
		})
		if len(rows) >= 4 {
			break
		}
	}
	if len(rows) == 0 {
		rows = append(rows, wire.Component{Type: wire.ComponentText, Style: "secondary", Text: "未来 14 天暂无高影响宏观焦点。"})
	}
	sections = append(sections, wire.Section{Title: "近期日历焦点", Items: rows})
	return &wire.View{RefreshAfter: 300, Sections: sections}, nil
}

func (a *app) renderDashboard(d Data, cfg Config, ps pageState, now time.Time, loc *time.Location, uiVersion int) *wire.View {
	localNow := now.In(loc)
	todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	todayStr := todayStart.Format("2006-01-02")
	sum := summarizeData(d, cfg, now, loc)
	tab := ps.activeTab()
	monthStart := ps.activeMonth(now, loc)
	monthStr := monthStart.Format("2006-01")
	monthTitle := fmt.Sprintf("%d年%d月", monthStart.Year(), int(monthStart.Month()))

	regionFilter := ""
	if ps.Region != "" && ps.Region != "ALL" {
		regionFilter = ps.Region
	}

	syncFooter := "尚未完成外部日历同步（点击下方「立即同步日历」拉取最新数据）"
	if sum.LastSyncAt != "" {
		if t, err := time.Parse(time.RFC3339, sum.LastSyncAt); err == nil {
			syncFooter = fmt.Sprintf("最近同步：%s · 关注地区：%s · 提前 %d 天进收件箱",
				t.In(loc).Format("01-02 15:04"), strings.Join(cfg.Regions, "/"), cfg.RemindDays)
		}
	}

	var sections []wire.Section

	// Older UI versions (<4) without native Tabs/Filter get inline fallback controls.
	if uiVersion < 4 {
		fallbackItems := []wire.Component{}
		if uiVersion >= 2 {
			fallbackItems = append(fallbackItems, wire.Component{
				Type: wire.ComponentSegmented,
				Name: "tab",
				Choices: []wire.Choice{
					{Value: "calendar", Title: "月历"},
					{Value: "trend", Title: "股债趋势"},
					{Value: "watch", Title: "持仓聚焦"},
					{Value: "custom", Title: "催化与周期"},
					{Value: "releases", Title: "已落地"},
				},
				Value:  tab,
				Action: &wire.Action{ID: "switch_tab"},
			})
		}
		if uiVersion < 3 {
			fallbackItems = append(fallbackItems,
				uiField(wire.FieldKindText, "q", "搜索", ps.Q, "美联储 / 非农 / 恒指"),
				wire.Component{Type: wire.ComponentButton, Title: "搜索", Action: &wire.Action{ID: "search", Submit: true}},
			)
		}
		if len(fallbackItems) > 0 {
			sections = append(sections, wire.Section{Items: fallbackItems})
		}
	}

	switch tab {
	case "calendar", "watch":
		watchOnly := tab == "watch"
		monthEvents := eventsInMonth(d, cfg, loc, monthStart, regionFilter, ps.Q, watchOnly)
		byDay := groupEventsByDay(monthEvents)

		// Compute month-specific stats for the top bar.
		monthHigh, monthWatch := 0, 0
		for _, ev := range monthEvents {
			if ev.Importance >= 3 || ev.Pinned {
				monthHigh++
			}
			if ev.Pinned || cfg.matchesWatchTheme(ev.Themes) {
				monthWatch++
			}
		}
		nextVal, nextTone := "暂无", wire.ToneNeutral
		if sum.NextFocusTitle != "" {
			nextVal = countdownLabel(sum.NextFocusDays)
			if sum.NextFocusDays <= 1 {
				nextTone = wire.ToneDanger
			} else if sum.NextFocusDays <= 3 {
				nextTone = wire.ToneCaution
			}
		}
		highTone := wire.ToneNeutral
		if monthHigh > 0 {
			highTone = wire.ToneCaution
		}

		// Section 1: Month switcher + compact stats + 7-column calendar table.
		calItems := []wire.Component{{
			Type: wire.ComponentStatGrid,
			Stats: []wire.Stat{
				{Label: monthTitle + "事件", Value: strconv.Itoa(len(monthEvents))},
				{Label: "高影响(≥3★)", Value: strconv.Itoa(monthHigh), Tone: highTone},
				{Label: "持仓相关", Value: strconv.Itoa(monthWatch)},
				{Label: "下一焦点", Value: nextVal, Tone: nextTone},
			},
		}}
		if uiVersion >= 2 {
			calItems = append(calItems, wire.Component{
				Type: wire.ComponentSegmented,
				Key:  "month-nav",
				Name: "month_nav",
				Choices: []wire.Choice{
					{Value: "prev", Title: "◀ 上月"},
					{Value: "cur", Title: monthTitle},
					{Value: "next", Title: "下月 ▶"},
					{Value: "today", Title: "今天"},
				},
				Value:  "cur",
				Action: &wire.Action{ID: "month_nav"},
			})
		} else {
			calItems = append(calItems,
				wire.Component{Type: wire.ComponentButton, Title: "◀ 上个月", Action: &wire.Action{ID: "month_prev"}},
				wire.Component{Type: wire.ComponentButton, Title: "下个月 ▶", Action: &wire.Action{ID: "month_next"}},
			)
		}

		if uiVersion >= 3 {
			calItems = append(calItems, buildMonthCalendarTable(monthStart, byDay, cfg, todayStr, ps.SelectedDay))
		}
		sections = append(sections, wire.Section{
			Title:  monthTitle + " 宏观经济月历",
			Footer: syncFooter,
			Items:  calItems,
		})

		// Section 1.5: Annotated Real-Price/Yield Line Chart with Directional Event Arrows (switchable across 5 markets, synced with selected month).
		if uiVersion >= 2 {
			trend := buildImpactTrend(monthEvents, loc)
			sections = append(sections, buildCalendarAnnotatedSection(monthStr, monthTitle, d, todayStr, trend, ps.activeChartMode(), uiVersion))
		}

		// Section 2: Interactive clickable date tiles for all days with events in this month (UI v6+).
		orderedDays := sortedDaysInMonth(monthStart, byDay)
		if uiVersion >= 6 && len(orderedDays) > 0 {
			tiles := buildDayTiles(orderedDays, byDay, cfg, todayStr, ps.SelectedDay, loc)
			gridItems := []wire.Component{{
				Type:       wire.ComponentGrid,
				Key:        "day-grid-" + monthStr,
				Tiles:      tiles,
				MaxColumns: 6,
			}}
			if ps.SelectedDay != "" {
				gridItems = append(gridItems, wire.Component{
					Type:   wire.ComponentButton,
					Title:  fmt.Sprintf("显示 %s 全部日程（当前已筛选 %s）", monthTitle, ps.SelectedDay[5:]),
					Action: &wire.Action{ID: "clear_day"},
				})
			}
			sections = append(sections, wire.Section{
				Title:  "点选日期查看当日日程",
				Footer: "红色=4★/置顶催化 · 橙色=3★/持仓相关 · 绿色=当日数据已落地 · 再次点击可取消单日筛选",
				Items:  gridItems,
			})
		}

		// Section 3+: Daily agenda sections (selected day or full month grouped by date).
		if ps.SelectedDay != "" && strings.HasPrefix(ps.SelectedDay, monthStr) {
			dayEvents := byDay[ps.SelectedDay]
			heading := formatDayHeading(ps.SelectedDay, todayStart, loc, len(dayEvents))
			sections = append(sections, buildDayAgendaSection(heading, dayEvents, cfg, todayStart, loc, 30))
		} else if len(orderedDays) == 0 {
			emptyTitle := monthTitle + "暂无匹配事件"
			if watchOnly {
				emptyTitle = monthTitle + "暂无持仓相关事件"
			}
			sections = append(sections, wire.Section{
				Title: monthTitle + " 日程明细",
				Items: []wire.Component{{Type: wire.ComponentEmpty, Title: emptyTitle, Icon: "calendar"}},
			})
		} else {
			// Group by date, prioritizing today & upcoming days first, capping total rows to stay snappy (<200 components).
			shownDays := orderDaysFromToday(orderedDays, todayStr)
			budget := 55
			for _, dayStr := range shownDays {
				if budget <= 0 {
					break
				}
				dayEvents := byDay[dayStr]
				take := min(len(dayEvents), min(8, budget))
				heading := formatDayHeading(dayStr, todayStart, loc, len(dayEvents))
				sections = append(sections, buildDayAgendaSection(heading, dayEvents, cfg, todayStart, loc, take))
				budget -= take
			}
		}

		// Quick toolbar at bottom of calendar view.
		sections = append(sections, wire.Section{
			Title: "日历管理",
			Items: []wire.Component{
				{Type: wire.ComponentButton, Title: "立即同步日历", Action: &wire.Action{ID: "sync_now"}},
				{Type: wire.ComponentButton, Title: "新增催化订阅", Action: ext.Open("open_new", "", pageState{Page: "edit", Month: monthStr, SelectedDay: ps.SelectedDay}, "新增催化订阅")},
			},
		})

	case "trend":
		// Dedicated 5-Market Real-Curve + Directional Impact Arrows Gallery (US10Y, SPX, Gold, HSI, SSE).
		monthEvents := eventsInMonth(d, cfg, loc, monthStart, regionFilter, ps.Q, false)
		trend := buildImpactTrend(monthEvents, loc)

		if liveStats := buildLiveMarketStats(d.Markets); len(liveStats) > 0 {
			sections = append(sections, wire.Section{
				Title:  "五市场最新实盘基准",
				Footer: "美债以 10Y 美债真实收益率(%) 为主标线（同步参考 TLT 价格）；点击任意图表可全屏放大查看。",
				Items:  []wire.Component{{Type: wire.ComponentStatGrid, Stats: liveStats}},
			})
		}

		navItems := []wire.Component{{
			Type: wire.ComponentStatGrid,
			Stats: []wire.Stat{
				{Label: "美股消息累计", Value: signedScore(trend.TotalUSEquity) + " " + trend.EquityStance, Tone: scoreTone(trend.TotalUSEquity)},
				{Label: "美债消息累计", Value: signedScore(trend.TotalUSBond) + " " + trend.BondStance, Tone: scoreTone(trend.TotalUSBond)},
				{Label: "金价消息累计", Value: signedScore(trend.TotalGold) + " " + trend.GoldStance, Tone: scoreTone(trend.TotalGold)},
				{Label: "港股消息累计", Value: signedScore(trend.TotalHKEquity) + " " + trend.HKStance, Tone: scoreTone(trend.TotalHKEquity)},
				{Label: "A股消息累计", Value: signedScore(trend.TotalAShare) + " " + trend.AShareStance, Tone: scoreTone(trend.TotalAShare)},
			},
		}}
		if uiVersion >= 2 {
			navItems = append(navItems, wire.Component{
				Type: wire.ComponentSegmented,
				Key:  "trend-month-nav",
				Name: "month_nav",
				Choices: []wire.Choice{
					{Value: "prev", Title: "◀ 上月"},
					{Value: "cur", Title: monthTitle},
					{Value: "next", Title: "下月 ▶"},
					{Value: "today", Title: "今天"},
				},
				Value:  "cur",
				Action: &wire.Action{ID: "month_nav"},
			})
		}
		sections = append(sections, wire.Section{
			Title:  monthTitle + " 五市场宏观多空总览",
			Footer: "图表纵坐标为各市场真实价格/收益率；红▲代表推升纵坐标，绿▼代表压低纵坐标（10Y美债向上=收益率走高/利空美债）。",
			Items:  navItems,
		})

		// Stack all 5 annotated arrow charts (UI v6+ crisp PNG with tap-to-zoom; synced to selected month).
		for _, mk := range []string{marketUS10Y, marketUSEquity, marketGold, marketHKEquity, marketAShare} {
			sections = append(sections, buildAnnotatedMarketSection(mk, monthStr, d, todayStr, trend, uiVersion))
		}

		// 8-column driver breakdown table (Date | Event | SPX | Bond | Gold | HK | A-Share | Logic).
		if uiVersion >= 3 && len(trend.Drivers) > 0 {
			tRows := make([][]string, 0, min(len(trend.Drivers), 16))
			for i, dr := range trend.Drivers {
				if i >= 16 {
					break
				}
				tRows = append(tRows, []string{
					dr.Event.Date[5:],
					truncateRunes(dr.Event.Title, 12),
					signedScore(dr.Assessment.USEquity),
					signedScore(dr.Assessment.USBond),
					signedScore(dr.Assessment.Gold),
					signedScore(dr.Assessment.HKEquity),
					signedScore(dr.Assessment.AShare),
					truncateRunes(dr.Assessment.Reason, 22),
				})
			}
			sections = append(sections, wire.Section{
				Title: "核心事件五市场多空拆解表",
				Items: []wire.Component{{
					Type: wire.ComponentTable,
					Key:  "impact-drivers-table",
					Columns: []wire.TableColumn{
						{Title: "日期"},
						{Title: "事件"},
						{Title: "美股", Align: wire.TableAlignEnd},
						{Title: "美债", Align: wire.TableAlignEnd},
						{Title: "金价", Align: wire.TableAlignEnd},
						{Title: "港股", Align: wire.TableAlignEnd},
						{Title: "A股", Align: wire.TableAlignEnd},
						{Title: "传导逻辑"},
					},
					Rows: tRows,
				}},
			})
		}

		if len(trend.Drivers) > 0 {
			driverRows := make([]wire.Component, 0, min(len(trend.Drivers), 15))
			for i, dr := range trend.Drivers {
				if i >= 15 {
					break
				}
				ev := dr.Event
				badgeText := fmt.Sprintf("美%s 债%s 金%s 港%s",
					signedScore(dr.Assessment.USEquity), signedScore(dr.Assessment.USBond),
					signedScore(dr.Assessment.Gold), signedScore(dr.Assessment.HKEquity))
				net := dr.Assessment.USEquity + dr.Assessment.USBond + dr.Assessment.Gold + dr.Assessment.HKEquity + dr.Assessment.AShare
				sub := fmt.Sprintf("%s · %s · A股%s · %s", ev.Date, regionLabel(ev.Region), signedScore(dr.Assessment.AShare), dr.Assessment.Reason)
				driverRows = append(driverRows, wire.Component{
					Type:     wire.ComponentRow,
					Key:      "drv-" + ev.ID,
					Title:    truncateRunes(ev.Title, 120),
					Subtitle: truncateRunes(sub, 220),
					Badge:    &wire.Badge{Text: truncateRunes(badgeText, 24), Tone: scoreTone(net)},
					Icon:     "chart",
					Action:   ext.Open("open_detail", "", pageState{Page: "detail", ID: ev.ID}, truncateRunes(ev.Title, 40)),
				})
			}
			sections = append(sections, wire.Section{
				Title:  "点选事件查看或手动校准五市场评分",
				Footer: syncFooter,
				Items:  driverRows,
			})
		}

	case "custom":
		// Custom & recurring catalysts + monthly rule toggles.
		fCustom := EventFilter{
			Days:       365,
			Region:     regionFilter,
			Query:      ps.Q,
			CustomOnly: true,
		}
		customEvents := queryEvents(d, cfg, now, loc, fCustom)
		sections = append(sections, wire.Section{
			Footer: syncFooter,
			Items: []wire.Component{
				{Type: wire.ComponentButton, Title: "新增催化订阅", Action: ext.Open("open_new", "", pageState{Page: "edit"}, "新增催化订阅")},
				{Type: wire.ComponentButton, Title: "立即同步外部日历", Action: &wire.Action{ID: "sync_now"}},
			},
		})
		sections = append(sections, buildEventSection("自定义与周期催化时间线（未来 1 年）", customEvents, cfg, todayStart, loc, 30))

		if len(d.RecurringRules) > 0 {
			recItems := make([]wire.Component, 0, len(d.RecurringRules))
			for _, rule := range d.RecurringRules {
				dayDesc := fmt.Sprintf("每月 %d 日", rule.DayOfMonth)
				if rule.DayOfMonth <= 0 {
					dayDesc = "每月最后一日"
				}
				sub := fmt.Sprintf("%s %02d:%02d · %s", dayDesc, rule.Hour, rule.Minute, regionLabel(rule.Region))
				if len(rule.Themes) > 0 {
					sub += " · " + strings.Join(rule.Themes, "/")
				}
				badge := &wire.Badge{Text: "已启用", Tone: wire.TonePositive}
				if !rule.Enabled {
					badge = &wire.Badge{Text: "已暂停", Tone: wire.ToneNeutral}
				}
				recItems = append(recItems, wire.Component{
					Type:     wire.ComponentRow,
					Key:      "rec-" + rule.ID,
					Title:    rule.Title,
					Subtitle: sub,
					Badge:    badge,
					Icon:     "refresh",
					Action:   &wire.Action{ID: "toggle_rec:" + rule.ID},
				})
			}
			sections = append(sections, wire.Section{
				Title:  "月度周期订阅规则（点击切换启停）",
				Footer: "启用后自动滚动生成当月及未来 2 个月的日程实例。",
				Items:  recItems,
			})
		}

	case "releases":
		rf := EventFilter{
			ReleasesOnly: true,
			PastDays:     14,
			Region:       regionFilter,
			Query:        ps.Q,
		}
		rels := queryEvents(d, cfg, now, loc, rf)
		sections = append(sections, wire.Section{
			Footer: syncFooter,
			Items: []wire.Component{
				{Type: wire.ComponentButton, Title: "立即同步最新公布值", Action: &wire.Action{ID: "sync_now"}},
			},
		})
		if uiVersion >= 3 && len(rels) > 0 {
			tblRows := make([][]string, 0, min(len(rels), 25))
			for i, ev := range rels {
				if i >= 25 {
					break
				}
				tblRows = append(tblRows, []string{
					ev.Date[5:],
					regionLabel(ev.Region),
					truncateRunes(ev.Title, 24),
					emptyFallback(ev.Actual+ev.Unit, "已发布"),
					emptyFallback(ev.Forecast+ev.Unit, "—"),
					emptyFallback(ev.Previous+ev.Unit, "—"),
				})
			}
			sections = append(sections, wire.Section{
				Title: "近 14 天已落地速览表",
				Items: []wire.Component{{
					Type: wire.ComponentTable,
					Key:  "releases-table",
					Columns: []wire.TableColumn{
						{Title: "日期"},
						{Title: "地区"},
						{Title: "指标 / 政策"},
						{Title: "实际值", Align: wire.TableAlignEnd},
						{Title: "预期", Align: wire.TableAlignEnd},
						{Title: "前值", Align: wire.TableAlignEnd},
					},
					Rows: tblRows,
				}},
			})
		}
		sections = append(sections, buildEventSection("近 14 天已落地详情（点开可看备注与链接）", rels, cfg, todayStart, loc, 25))
	}

	v := &wire.View{
		Title:        uiTitle,
		State:        ext.EncodeState(ps),
		RefreshAfter: 300,
		Sections:     sections,
	}
	if uiVersion >= 3 {
		v.Search = &wire.Search{
			Placeholder: "搜事件 / 主题 / 地区（如 美联储、非农、恒指）",
			Value:       ps.Q,
			Action:      wire.Action{ID: "search"},
		}
		v.Filter = &wire.Filter{
			Name:  "region",
			Title: "地区",
			Value: emptyFallback(ps.Region, "ALL"),
			Choices: []wire.Choice{
				{Value: "ALL", Title: "全部地区"},
				{Value: "US", Title: "美国 (US)"},
				{Value: "CN", Title: "中国 (CN)"},
				{Value: "HK", Title: "香港 (HK)"},
				{Value: "EU", Title: "欧元区 (EU)"},
			},
			Action: wire.Action{ID: "filter_region"},
		}
	}
	if uiVersion >= 4 {
		watchBadge := ""
		if sum.PortfolioMatchCount > 0 {
			watchBadge = strconv.Itoa(sum.PortfolioMatchCount)
		}
		relBadge := ""
		if sum.RecentReleaseCount > 0 {
			relBadge = strconv.Itoa(sum.RecentReleaseCount)
		}
		v.Tabs = &wire.Tabs{
			Name:  "tab",
			Value: tab,
			Items: []wire.Tab{
				{Value: "calendar", Title: "月历"},
				{Value: "trend", Title: "五市场图表"},
				{Value: "watch", Title: "持仓聚焦", Badge: watchBadge},
				{Value: "custom", Title: "催化与周期"},
				{Value: "releases", Title: "已落地", Badge: relBadge},
			},
			Action: wire.Action{ID: "switch_tab"},
		}
	}
	return v
}

// buildMonthCalendarTable renders a genuine 7-column Mon–Sun monthly calendar grid.
func buildMonthCalendarTable(monthStart time.Time, byDay map[string][]Event, cfg Config, todayStr, selectedDay string) wire.Component {
	daysInMonth := time.Date(monthStart.Year(), monthStart.Month()+1, 0, 0, 0, 0, 0, monthStart.Location()).Day()
	// Monday = 0, Tuesday = 1, ..., Sunday = 6
	firstOffset := (int(monthStart.Weekday()) + 6) % 7

	rows := make([][]string, 0, 6)
	week := make([]string, 7)
	col := firstOffset

	for day := 1; day <= daysInMonth; day++ {
		dateStr := fmt.Sprintf("%04d-%02d-%02d", monthStart.Year(), int(monthStart.Month()), day)
		dayLabel := fmt.Sprintf("%d", day)
		if dateStr == selectedDay {
			dayLabel = fmt.Sprintf("【%d】", day)
		} else if dateStr == todayStr {
			dayLabel = fmt.Sprintf("●%d", day)
		}

		evs := byDay[dateStr]
		cell := dayLabel
		if len(evs) > 0 {
			top := pickTopEvent(evs, cfg)
			marker := eventDayMarker(evs, cfg)
			short := shortCalendarHeadline(top.Title)
			if len(evs) > 1 {
				cell = fmt.Sprintf("%s %s %s +%d", dayLabel, marker, short, len(evs)-1)
			} else {
				cell = fmt.Sprintf("%s %s %s", dayLabel, marker, short)
			}
		}

		week[col] = cell
		col++
		if col == 7 {
			rows = append(rows, week)
			week = make([]string, 7)
			col = 0
		}
	}
	if col > 0 {
		rows = append(rows, week)
	}

	return wire.Component{
		Type: wire.ComponentTable,
		Key:  "month-table-" + monthStart.Format("2006-01"),
		Columns: []wire.TableColumn{
			{Title: "周一"},
			{Title: "周二"},
			{Title: "周三"},
			{Title: "周四"},
			{Title: "周五"},
			{Title: "周六"},
			{Title: "周日"},
		},
		Rows:    rows,
		Caption: "图例：● 今天 · 【】已选中 · 📌 置顶催化 · 🔴 4★极高影响 · 🟠 3★/持仓相关 · ✅ 已公布",
	}
}

func buildDayTiles(days []string, byDay map[string][]Event, cfg Config, todayStr, selectedDay string, loc *time.Location) []wire.Tile {
	tiles := make([]wire.Tile, 0, min(len(days), 31))
	for _, dateStr := range days {
		evs := byDay[dateStr]
		if len(evs) == 0 {
			continue
		}
		t, err := time.ParseInLocation("2006-01-02", dateStr, loc)
		if err != nil {
			continue
		}
		top := pickTopEvent(evs, cfg)
		title := fmt.Sprintf("%02d/%02d %s", int(t.Month()), t.Day(), weekdayZH(t.Weekday()))
		if dateStr == todayStr {
			title = fmt.Sprintf("今天 %02d/%02d", int(t.Month()), t.Day())
		}

		color := "blue"
		badgeText := fmt.Sprintf("%d条", len(evs))
		badgeTone := wire.ToneNeutral
		hasPin, hasFour, hasWatch, allReleased := false, false, false, true
		for _, ev := range evs {
			if ev.Pinned {
				hasPin = true
			}
			if ev.Importance >= 4 {
				hasFour = true
			}
			if cfg.matchesWatchTheme(ev.Themes) {
				hasWatch = true
			}
			if !ev.hasActual() && ev.Source != sourceFedRSS {
				allReleased = false
			}
		}
		switch {
		case hasPin:
			color = "red"
			badgeText = "📌 催化"
			badgeTone = wire.ToneDanger
		case hasFour:
			color = "red"
			badgeText = "4★ 重磅"
			badgeTone = wire.ToneDanger
		case allReleased:
			color = "green"
			badgeText = "已落地"
			badgeTone = wire.TonePositive
		case hasWatch:
			color = "orange"
			badgeText = "持仓相关"
			badgeTone = wire.ToneCaution
		}

		val := fmt.Sprintf("共 %d 条", len(evs))
		if len(evs) == 1 {
			val = regionLabel(top.Region) + " · " + starsText(top.Importance)
		}

		tiles = append(tiles, wire.Tile{
			Key:      "tile-" + dateStr,
			Title:    truncateRunes(title, 38),
			Subtitle: truncateRunes(top.Title, 76),
			Value:    truncateRunes(val, 38),
			Color:    color,
			Badge:    &wire.Badge{Text: badgeText, Tone: badgeTone},
			Active:   dateStr == selectedDay,
			Action:   &wire.Action{ID: "select_day:" + dateStr},
		})
		if len(tiles) >= 31 {
			break
		}
	}
	return tiles
}

func eventsInMonth(d Data, cfg Config, loc *time.Location, monthStart time.Time, regionFilter, query string, watchOnly bool) []Event {
	nextMonth := time.Date(monthStart.Year(), monthStart.Month()+1, 1, 0, 0, 0, 0, loc)
	f := EventFilter{
		IncludePast: true,
		PastDays:    400,
		Days:        400,
		Region:      regionFilter,
		Query:       query,
		WatchOnly:   watchOnly,
	}
	all := queryEvents(d, cfg, monthStart, loc, f)
	out := make([]Event, 0, 48)
	for _, ev := range all {
		st := ev.scheduledTime(loc)
		if !st.Before(monthStart) && st.Before(nextMonth) {
			out = append(out, ev)
		}
	}
	return out
}

func groupEventsByDay(events []Event) map[string][]Event {
	m := map[string][]Event{}
	for _, ev := range events {
		if ev.Date == "" {
			continue
		}
		m[ev.Date] = append(m[ev.Date], ev)
	}
	return m
}

func sortedDaysInMonth(monthStart time.Time, byDay map[string][]Event) []string {
	daysInMonth := time.Date(monthStart.Year(), monthStart.Month()+1, 0, 0, 0, 0, 0, monthStart.Location()).Day()
	out := make([]string, 0, len(byDay))
	for day := 1; day <= daysInMonth; day++ {
		ds := fmt.Sprintf("%04d-%02d-%02d", monthStart.Year(), int(monthStart.Month()), day)
		if len(byDay[ds]) > 0 {
			out = append(out, ds)
		}
	}
	return out
}

// orderDaysFromToday places today and upcoming dates first, followed by earlier dates in the same month (most recent first).
func orderDaysFromToday(days []string, todayStr string) []string {
	var upcoming, past []string
	for _, ds := range days {
		if ds >= todayStr {
			upcoming = append(upcoming, ds)
		} else {
			past = append(past, ds)
		}
	}
	// Show past dates in reverse order (yesterday before 3 days ago) after upcoming dates.
	for i, j := 0, len(past)-1; i < j; i, j = i+1, j-1 {
		past[i], past[j] = past[j], past[i]
	}
	return append(upcoming, past...)
}

func pickTopEvent(evs []Event, cfg Config) Event {
	best := evs[0]
	bestScore := -1
	for _, ev := range evs {
		score := ev.Importance * 10
		if ev.Pinned {
			score += 50
		}
		if cfg.matchesWatchTheme(ev.Themes) {
			score += 15
		}
		if ev.isCustomOrRecurring() {
			score += 8
		}
		if score > bestScore {
			best = ev
			bestScore = score
		}
	}
	return best
}

func eventDayMarker(evs []Event, cfg Config) string {
	hasPin, hasFour, hasWatch, allReleased := false, false, false, true
	for _, ev := range evs {
		if ev.Pinned {
			hasPin = true
		}
		if ev.Importance >= 4 {
			hasFour = true
		}
		if cfg.matchesWatchTheme(ev.Themes) {
			hasWatch = true
		}
		if !ev.hasActual() && ev.Source != sourceFedRSS {
			allReleased = false
		}
	}
	switch {
	case hasPin:
		return "📌"
	case hasFour:
		return "🔴"
	case allReleased:
		return "✅"
	case hasWatch:
		return "🟠"
	default:
		return "•"
	}
}

func shortCalendarHeadline(title string) string {
	s := strings.TrimSpace(title)
	for _, prefix := range []string{"[美联储官方] ", "中国", "美国", "欧元区", "11月", "12月", "1月", "2月", "1至11月"} {
		if strings.HasPrefix(s, prefix) && len([]rune(s)) > len([]rune(prefix))+3 {
			s = strings.TrimPrefix(s, prefix)
			break
		}
	}
	return truncateRunes(s, 7)
}

func formatDayHeading(dateStr string, todayStart time.Time, loc *time.Location, count int) string {
	t, err := time.ParseInLocation("2006-01-02", dateStr, loc)
	if err != nil {
		return fmt.Sprintf("%s（%d 条）", dateStr, count)
	}
	days := daysBetween(todayStart, t, loc)
	prefix := fmt.Sprintf("%02d月%02d日 %s", int(t.Month()), t.Day(), weekdayZH(t.Weekday()))
	if days == 0 {
		prefix = "今天 · " + prefix
	} else {
		prefix = fmt.Sprintf("%s（%s）", prefix, countdownLabel(days))
	}
	return fmt.Sprintf("%s · %d 条", prefix, count)
}

func buildDayAgendaSection(title string, events []Event, cfg Config, todayStart time.Time, loc *time.Location, limit int) wire.Section {
	if len(events) == 0 {
		return wire.Section{
			Title: title,
			Items: []wire.Component{{Type: wire.ComponentEmpty, Title: "当日暂无事件", Icon: "calendar"}},
		}
	}
	items := make([]wire.Component, 0, min(len(events), limit))
	for i, ev := range events {
		if i >= limit {
			break
		}
		stTime := ev.scheduledTime(loc)
		when := "全天"
		if !ev.AllDay && !stTime.IsZero() {
			when = stTime.Format("15:04")
		}
		subParts := []string{
			when,
			regionLabel(ev.Region),
			starsText(ev.Importance),
		}
		if nums := formatNumbers(ev); nums != "" {
			subParts = append(subParts, nums)
		}
		if len(ev.Themes) > 0 {
			subParts = append(subParts, "主题："+strings.Join(ev.Themes, "/"))
		}

		var badge *wire.Badge
		if ev.Muted {
			badge = &wire.Badge{Text: "已静音", Tone: wire.ToneNeutral}
		} else if ev.hasActual() {
			badge = &wire.Badge{Text: "实际 " + truncateRunes(ev.Actual+ev.Unit, 10), Tone: wire.TonePositive}
		} else if ev.Pinned {
			badge = &wire.Badge{Text: "置顶催化", Tone: wire.ToneDanger}
		} else if ev.Importance >= 4 {
			badge = &wire.Badge{Text: "4★ 重磅", Tone: wire.ToneDanger}
		} else if cfg.matchesWatchTheme(ev.Themes) {
			badge = &wire.Badge{Text: "持仓相关", Tone: wire.ToneCaution}
		}

		rowTitle := ev.Title
		if ev.Pinned {
			rowTitle = "📌 " + rowTitle
		}
		icon := "calendar"
		if ev.Kind == kindPolicy {
			icon = "bank"
		} else if ev.Kind == kindCatalyst || ev.Kind == kindEarnings {
			icon = "bell"
		} else if ev.Kind == kindData {
			icon = "chart"
		}

		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "day-" + ev.ID,
			Title:    truncateRunes(rowTitle, 140),
			Subtitle: truncateRunes(strings.Join(subParts, " · "), 220),
			Badge:    badge,
			Icon:     icon,
			Action:   ext.Open("open_detail", "", pageState{Page: "detail", ID: ev.ID}, truncateRunes(ev.Title, 40)),
		})
	}
	footer := ""
	if len(events) > limit {
		footer = fmt.Sprintf("当日共 %d 条，点选上方日期卡片查看全部。", len(events))
	}
	return wire.Section{Title: title, Footer: footer, Items: items}
}

func buildEventSection(title string, events []Event, cfg Config, todayStart time.Time, loc *time.Location, limit int) wire.Section {
	if len(events) == 0 {
		return wire.Section{
			Title: title,
			Items: []wire.Component{{Type: wire.ComponentEmpty, Title: "暂无匹配事件", Icon: "calendar"}},
		}
	}
	items := make([]wire.Component, 0, min(len(events), limit))
	for i, ev := range events {
		if i >= limit {
			break
		}
		stTime := ev.scheduledTime(loc)
		days := daysBetween(todayStart, stTime, loc)

		when := ev.Date
		if !ev.AllDay && !stTime.IsZero() {
			when = stTime.Format("01-02 15:04")
		}
		subParts := []string{
			when,
			regionLabel(ev.Region),
			starsText(ev.Importance),
		}
		if nums := formatNumbers(ev); nums != "" {
			subParts = append(subParts, nums)
		}
		if len(ev.Themes) > 0 {
			subParts = append(subParts, "主题："+strings.Join(ev.Themes, "/"))
		}

		badgeText := countdownLabel(days)
		badgeTone := wire.ToneNeutral
		if ev.Muted {
			badgeText = "已静音"
		} else if ev.hasActual() {
			badgeText = "已公布"
			badgeTone = wire.TonePositive
		} else if days <= 0 {
			badgeTone = wire.ToneDanger
		} else if days <= 3 && (ev.Pinned || ev.Importance >= 3 || cfg.matchesWatchTheme(ev.Themes)) {
			badgeTone = wire.ToneCaution
		}

		rowTitle := ev.Title
		if ev.Pinned {
			rowTitle = "📌 " + rowTitle
		}
		icon := "calendar"
		if ev.Kind == kindPolicy {
			icon = "bank"
		} else if ev.Kind == kindCatalyst || ev.Kind == kindEarnings {
			icon = "bell"
		} else if ev.Kind == kindData {
			icon = "chart"
		}

		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "ev-" + ev.ID,
			Title:    truncateRunes(rowTitle, 140),
			Subtitle: truncateRunes(strings.Join(subParts, " · "), 220),
			Badge:    &wire.Badge{Text: badgeText, Tone: badgeTone},
			Icon:     icon,
			Action:   ext.Open("open_detail", "", pageState{Page: "detail", ID: ev.ID}, truncateRunes(ev.Title, 40)),
		})
	}
	footer := ""
	if len(events) > limit {
		footer = fmt.Sprintf("仅展示前 %d 条，共 %d 条；可用上方搜索或筛选缩小范围。", limit, len(events))
	}
	return wire.Section{Title: title, Footer: footer, Items: items}
}

func (a *app) renderDetail(d Data, cfg Config, ps pageState, loc *time.Location, uiVersion int) *wire.View {
	var ev Event
	found := false
	for _, x := range d.Events {
		if x.ID == ps.ID {
			ev, found = x, true
			break
		}
	}
	if !found {
		return msgView("该事件已不存在或已被移除")
	}
	stTime := ev.scheduledTime(loc)
	when := ev.Date
	if !ev.AllDay && !stTime.IsZero() {
		when = fmt.Sprintf("%s (%s)", stTime.Format("2006-01-02 15:04"), weekdayZH(stTime.Weekday()))
	} else if !stTime.IsZero() {
		when = fmt.Sprintf("%s (%s · 全天)", ev.Date, weekdayZH(stTime.Weekday()))
	}

	stats := []wire.Stat{
		{Label: "地区", Value: regionLabel(ev.Region)},
		{Label: "重要度", Value: starsText(ev.Importance)},
		{Label: "实际值", Value: emptyFallback(ev.Actual+ev.Unit, "待公布")},
		{Label: "预期 / 前值", Value: emptyFallback(strings.TrimSpace(ev.Forecast+" / "+ev.Previous), "—")},
	}
	if ev.Actual == "" {
		stats[2].Value = "待公布"
	}
	if ev.Forecast == "" && ev.Previous == "" {
		stats[3].Value = "—"
	}

	var md strings.Builder
	fmt.Fprintf(&md, "**%s**\n\n", ev.Title)
	fmt.Fprintf(&md, "- **时间**：%s\n", when)
	fmt.Fprintf(&md, "- **类型**：%s · **来源**：%s\n", kindLabel(ev.Kind), sourceLabel(ev.Source))
	if len(ev.Themes) > 0 {
		fmt.Fprintf(&md, "- **关联持仓主题**：%s\n", strings.Join(ev.Themes, "、"))
	}
	imp := assessEventImpact(ev)
	if absf(imp.USEquity)+absf(imp.USBond)+absf(imp.Gold)+absf(imp.HKEquity)+absf(imp.AShare) >= 0.05 {
		manualTag := ""
		if imp.Manual {
			manualTag = "（已手动校准）"
		}
		fmt.Fprintf(&md, "- **五市场影响评估%s**：美股 `%s` · 美债 `%s` · 金价 `%s` · 港股 `%s` · A股 `%s`",
			manualTag, signedScore(imp.USEquity), signedScore(imp.USBond), signedScore(imp.Gold), signedScore(imp.HKEquity), signedScore(imp.AShare))
		if imp.Reason != "" {
			fmt.Fprintf(&md, " — %s", imp.Reason)
		}
		md.WriteByte('\n')
	}
	if strings.TrimSpace(ev.Note) != "" {
		fmt.Fprintf(&md, "\n**影响与备注**\n\n%s\n", ev.Note)
	}

	infoItems := []wire.Component{
		{Type: wire.ComponentStatGrid, Stats: stats},
		{Type: wire.ComponentMarkdown, Text: strings.TrimSpace(md.String())},
	}
	if ev.URL != "" {
		infoItems = append(infoItems, wire.Component{Type: wire.ComponentLink, Title: "查看原始公告 / 来源页面", URL: ev.URL})
	}

	pinTitle := "置顶为重点催化"
	if ev.Pinned {
		pinTitle = "取消置顶"
	}
	muteTitle := "静音收件箱提醒"
	if ev.Muted {
		muteTitle = "恢复收件箱提醒"
	}
	actItems := []wire.Component{
		{Type: wire.ComponentButton, Title: pinTitle, Action: &wire.Action{ID: "toggle_pin"}},
		{Type: wire.ComponentButton, Title: muteTitle, Action: &wire.Action{ID: "toggle_mute"}},
		{Type: wire.ComponentButton, Title: "编辑详情与备注", Action: ext.Open("open_edit", "", pageState{Page: "edit", ID: ev.ID}, "编辑事件")},
		{Type: wire.ComponentButton, Title: "归档此事件", Role: wire.ButtonRoleDestructive,
			Action: &wire.Action{ID: "archive_event", Confirm: "归档后将从日历和提醒中隐藏，确认归档？"}},
	}
	if uiVersion < 3 {
		actItems = append(actItems, wire.Component{Type: wire.ComponentButton, Title: "返回日历", Action: &wire.Action{ID: "back"}})
	}

	return &wire.View{
		Title: truncateRunes(ev.Title, 40),
		State: ext.EncodeState(ps),
		Sections: []wire.Section{
			{Items: infoItems},
			{Title: "操作", Items: actItems},
		},
	}
}

func (a *app) renderEdit(d Data, ps pageState, now time.Time, loc *time.Location, uiVersion int) *wire.View {
	defaultDate := now.In(loc).Format("2006-01-02")
	if ps.SelectedDay != "" {
		defaultDate = ps.SelectedDay
	}
	ev := Event{
		Region:     "CN",
		Kind:       kindCatalyst,
		Importance: 3,
		Date:       defaultDate,
		AllDay:     true,
		Pinned:     true,
	}
	title := "新增催化订阅"
	timeVal := ""
	if ps.ID != "" {
		found := false
		for _, x := range d.Events {
			if x.ID == ps.ID {
				ev, found = x, true
				break
			}
		}
		if !found {
			return msgView("该事件已不存在")
		}
		title = "编辑：" + truncateRunes(ev.Title, 28)
		if !ev.AllDay {
			if st := ev.scheduledTime(loc); !st.IsZero() {
				timeVal = st.Format("15:04")
			}
		}
	}

	dateKind := wire.FieldKindText
	if uiVersion >= 6 {
		dateKind = wire.FieldKindDate
	}
	regionField := uiField(wire.FieldKindChoice, "region", "地区", emptyFallback(ev.Region, "CN"), "")
	regionField.Choices = []wire.Choice{
		{Value: "CN", Title: "中国 (CN)"},
		{Value: "HK", Title: "香港 (HK)"},
		{Value: "US", Title: "美国 (US)"},
		{Value: "EU", Title: "欧元区 (EU)"},
		{Value: "GLOBAL", Title: "全球 (GLOBAL)"},
	}
	kindField := uiField(wire.FieldKindChoice, "kind", "类型", emptyFallback(ev.Kind, kindCatalyst), "")
	kindField.Choices = []wire.Choice{
		{Value: kindCatalyst, Title: "持仓催化"},
		{Value: kindPolicy, Title: "政策会议"},
		{Value: kindData, Title: "宏观数据"},
		{Value: kindEarnings, Title: "财报 / 经营"},
		{Value: kindEvent, Title: "重磅事件"},
	}
	impField := uiField(wire.FieldKindChoice, "importance", "重要度", strconv.Itoa(max(1, min(4, ev.Importance))), "")
	impField.Choices = []wire.Choice{
		{Value: "4", Title: "★★★★ 极高影响"},
		{Value: "3", Title: "★★★ 高影响"},
		{Value: "2", Title: "★★ 中影响"},
		{Value: "1", Title: "★ 一般"},
	}

	eqVal, bdVal, gdVal, hkVal, asVal := "", "", "", "", ""
	if ev.USEquityImpact != nil {
		eqVal = strconv.FormatFloat(*ev.USEquityImpact, 'f', 1, 64)
	}
	if ev.USBondImpact != nil {
		bdVal = strconv.FormatFloat(*ev.USBondImpact, 'f', 1, 64)
	}
	if ev.GoldImpact != nil {
		gdVal = strconv.FormatFloat(*ev.GoldImpact, 'f', 1, 64)
	}
	if ev.HKEquityImpact != nil {
		hkVal = strconv.FormatFloat(*ev.HKEquityImpact, 'f', 1, 64)
	}
	if ev.AShareImpact != nil {
		asVal = strconv.FormatFloat(*ev.AShareImpact, 'f', 1, 64)
	}

	items := []wire.Component{
		uiField(wire.FieldKindText, "title", "事件标题", ev.Title, "如 美联储利率决议 / 中央经济工作会议"),
		uiField(dateKind, "date", "日期", ev.Date, "YYYY-MM-DD"),
		uiField(wire.FieldKindText, "time", "时间（可选）", timeVal, "HH:MM，留空按全天事件"),
		regionField,
		kindField,
		impField,
		uiField(wire.FieldKindText, "themes", "关联关注主题（逗号分隔）", strings.Join(ev.Themes, ", "), "美债与利率, 美股与科技, 黄金与贵金属"),
		uiField(wire.FieldKindText, "forecast", "市场预期（可选）", ev.Forecast, "如 4.00%-4.25%"),
		uiField(wire.FieldKindText, "actual", "已公布结果（可选）", ev.Actual, "落地后可填写"),
		uiField(wire.FieldKindText, "us_equity_impact", "美股影响分覆盖（可选 -3~+3）", eqVal, "正=利好，负=利空；留空自动评估"),
		uiField(wire.FieldKindText, "us_bond_impact", "美债影响分覆盖（可选 -3~+3）", bdVal, "正=美债涨/收益率降，负=美债跌；留空自动评估"),
		uiField(wire.FieldKindText, "gold_impact", "金价影响分覆盖（可选 -3~+3）", gdVal, "正=利好金价，负=利空金价；留空自动评估"),
		uiField(wire.FieldKindText, "hk_equity_impact", "港股影响分覆盖（可选 -3~+3）", hkVal, "正=利好港股，负=利空港股；留空自动评估"),
		uiField(wire.FieldKindText, "a_share_impact", "A股影响分覆盖（可选 -3~+3）", asVal, "正=利好A股，负=利空A股；留空自动评估"),
		uiField(wire.FieldKindText, "impact_note", "五市场传导说明（可选）", ev.ImpactNote, "如：加息超预期压制美债、金价与离岸港股"),
		uiField(wire.FieldKindText, "note", "影响与跟踪要点", ev.Note, "写清楚关注什么、怎么影响你的仓位"),
		uiField(wire.FieldKindText, "url", "参考链接（可选 https://）", ev.URL, "https://..."),
		uiField(wire.FieldKindToggle, "pinned", "置顶并高优先级提醒", strconv.FormatBool(ev.Pinned), ""),
		{Type: wire.ComponentButton, Title: "保存订阅", Action: &wire.Action{ID: "save_event", Submit: true}},
	}
	if uiVersion < 3 {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: "取消返回", Action: &wire.Action{ID: "back"}})
	}
	return &wire.View{
		Title:    title,
		State:    ext.EncodeState(ps),
		Sections: []wire.Section{{Items: items}},
	}
}

func (a *app) homeAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	var ps pageState
	_ = r.DecodeState(&ps)
	st := a.getStore()
	if st == nil {
		return &wire.ActionResult{Toast: "扩展尚未初始化"}, nil
	}
	loc := a.getLoc()
	now := a.now()

	switch {
	case r.Action == "search":
		ps.Q = strings.TrimSpace(r.Values["q"])
		ps.Page, ps.ID = "", ""
		r.State = ext.EncodeState(ps)
		return nil, nil

	case r.Action == "switch_tab":
		t := strings.TrimSpace(r.Values["tab"])
		if t == "calendar" || t == "" {
			ps.Tab = "calendar"
		} else {
			ps.Tab = t
		}
		if q, ok := r.Values["q"]; ok {
			ps.Q = strings.TrimSpace(q)
		}
		ps.Page, ps.ID = "", ""
		r.State = ext.EncodeState(ps)
		return nil, nil

	case r.Action == "filter_region":
		reg := strings.TrimSpace(r.Values["region"])
		if reg == "ALL" {
			reg = ""
		}
		ps.Region = reg
		if q, ok := r.Values["q"]; ok {
			ps.Q = strings.TrimSpace(q)
		}
		ps.Page, ps.ID = "", ""
		r.State = ext.EncodeState(ps)
		return nil, nil

	case r.Action == "month_nav":
		cur := ps.activeMonth(now, loc)
		switch strings.TrimSpace(r.Values["month_nav"]) {
		case "prev":
			ps.Month = cur.AddDate(0, -1, 0).Format("2006-01")
			ps.SelectedDay = ""
		case "next":
			ps.Month = cur.AddDate(0, 1, 0).Format("2006-01")
			ps.SelectedDay = ""
		case "today":
			ps.Month = now.In(loc).Format("2006-01")
			ps.SelectedDay = ""
		}
		r.State = ext.EncodeState(ps)
		return nil, nil

	case r.Action == "month_prev":
		ps.Month = ps.activeMonth(now, loc).AddDate(0, -1, 0).Format("2006-01")
		ps.SelectedDay = ""
		r.State = ext.EncodeState(ps)
		return nil, nil

	case r.Action == "month_next":
		ps.Month = ps.activeMonth(now, loc).AddDate(0, 1, 0).Format("2006-01")
		ps.SelectedDay = ""
		r.State = ext.EncodeState(ps)
		return nil, nil

	case strings.HasPrefix(r.Action, "select_day:"):
		day := strings.TrimPrefix(r.Action, "select_day:")
		if ps.SelectedDay == day {
			ps.SelectedDay = ""
		} else {
			ps.SelectedDay = day
		}
		r.State = ext.EncodeState(ps)
		return nil, nil

	case r.Action == "clear_day":
		ps.SelectedDay = ""
		r.State = ext.EncodeState(ps)
		return nil, nil

	case r.Action == "switch_chart_mode":
		mode := strings.TrimSpace(r.Values["chart_mode"])
		switch mode {
		case marketUS10Y, marketUSEquity, marketGold, marketHKEquity, marketAShare:
			ps.ChartMode = mode
		default:
			ps.ChartMode = marketUS10Y
		}
		r.State = ext.EncodeState(ps)
		return nil, nil

	case r.Action == "sync_now":
		added, updated, _ := a.syncNow(ctx)
		return &wire.ActionResult{Toast: fmt.Sprintf("同步完成：新增 %d 条，更新 %d 条", added, updated)}, nil

	case strings.HasPrefix(r.Action, "toggle_rec:"):
		id := strings.TrimPrefix(r.Action, "toggle_rec:")
		rule, err := st.ToggleRecurring(id)
		if err != nil {
			return &wire.ActionResult{Toast: err.Error()}, nil
		}
		a.notifyUpdated()
		stateText := "已暂停"
		if rule.Enabled {
			stateText = "已启用"
		}
		return &wire.ActionResult{Toast: rule.Title + "：" + stateText}, nil

	case r.Action == "toggle_pin":
		ev, err := st.MutateEvent(ps.ID, func(e *Event) { e.Pinned = !e.Pinned })
		if err != nil {
			return &wire.ActionResult{Toast: err.Error()}, nil
		}
		a.notifyUpdated()
		if ev.Pinned {
			return &wire.ActionResult{Toast: "已置顶，将按高优先级提醒"}, nil
		}
		return &wire.ActionResult{Toast: "已取消置顶"}, nil

	case r.Action == "toggle_mute":
		ev, err := st.MutateEvent(ps.ID, func(e *Event) { e.Muted = !e.Muted })
		if err != nil {
			return &wire.ActionResult{Toast: err.Error()}, nil
		}
		a.notifyUpdated()
		if ev.Muted {
			return &wire.ActionResult{Toast: "已静音该事件的收件箱提醒"}, nil
		}
		return &wire.ActionResult{Toast: "已恢复提醒"}, nil

	case r.Action == "archive_event":
		if _, err := st.MutateEvent(ps.ID, func(e *Event) { e.Archived = true }); err != nil {
			return &wire.ActionResult{Toast: err.Error()}, nil
		}
		a.notifyUpdated()
		return &wire.ActionResult{Pop: true, Toast: "已归档"}, nil

	case r.Action == "save_event":
		imp, _ := strconv.Atoi(strings.TrimSpace(r.Values["importance"]))
		if imp < 1 || imp > 4 {
			imp = 3
		}
		pinned := r.Values["pinned"] == "true" || r.Values["pinned"] == "1"
		note := r.Values["note"]
		forecast := r.Values["forecast"]
		actual := r.Values["actual"]
		rawURL := r.Values["url"]
		var themes []string
		for _, part := range strings.FieldsFunc(r.Values["themes"], func(r rune) bool {
			return r == ',' || r == '，' || r == '、' || r == ';'
		}) {
			if t := strings.TrimSpace(part); t != "" {
				themes = append(themes, t)
			}
		}
		in := CustomEventInput{
			ID:         ps.ID,
			Title:      r.Values["title"],
			Date:       r.Values["date"],
			Time:       r.Values["time"],
			Region:     r.Values["region"],
			Kind:       r.Values["kind"],
			Importance: &imp,
			Forecast:   &forecast,
			Actual:     &actual,
			Note:       &note,
			URL:        &rawURL,
			Pinned:     &pinned,
		}
		if s := strings.TrimSpace(r.Values["us_equity_impact"]); s != "" {
			if v, err := strconv.ParseFloat(s, 64); err == nil {
				v = clampImpact(v)
				in.USEquityImpact = &v
			}
		}
		if s := strings.TrimSpace(r.Values["us_bond_impact"]); s != "" {
			if v, err := strconv.ParseFloat(s, 64); err == nil {
				v = clampImpact(v)
				in.USBondImpact = &v
			}
		}
		if s := strings.TrimSpace(r.Values["gold_impact"]); s != "" {
			if v, err := strconv.ParseFloat(s, 64); err == nil {
				v = clampImpact(v)
				in.GoldImpact = &v
			}
		}
		if s := strings.TrimSpace(r.Values["hk_equity_impact"]); s != "" {
			if v, err := strconv.ParseFloat(s, 64); err == nil {
				v = clampImpact(v)
				in.HKEquityImpact = &v
			}
		}
		if s := strings.TrimSpace(r.Values["a_share_impact"]); s != "" {
			if v, err := strconv.ParseFloat(s, 64); err == nil {
				v = clampImpact(v)
				in.AShareImpact = &v
			}
		}
		if s, ok := r.Values["impact_note"]; ok && strings.TrimSpace(s) != "" {
			in.ImpactNote = &s
		}
		if len(themes) > 0 || ps.ID != "" {
			in.Themes = themes
		}
		if _, err := st.UpsertEvent(in); err != nil {
			return &wire.ActionResult{Toast: err.Error()}, nil
		}
		a.notifyUpdated()
		return &wire.ActionResult{Pop: true, Toast: "已保存订阅"}, nil

	case r.Action == "back":
		ps.Page, ps.ID = "", ""
		r.State = ext.EncodeState(ps)
		return nil, nil
	}
	return nil, nil
}

func uiField(kind, name, label, value, placeholder string) wire.Component {
	return wire.Component{
		Type:        wire.ComponentField,
		Kind:        kind,
		Name:        name,
		Label:       label,
		Value:       value,
		Placeholder: placeholder,
	}
}

func msgView(msg string) *wire.View {
	return &wire.View{
		Title: uiTitle,
		Sections: []wire.Section{{
			Items: []wire.Component{{Type: wire.ComponentText, Text: msg, Tone: wire.ToneCaution}},
		}},
	}
}

func buildLiveMarketStats(markets map[string]MarketSeries) []wire.Stat {
	if len(markets) == 0 {
		return nil
	}
	stats := make([]wire.Stat, 0, 5)
	if ms, ok := markets[marketUSEquity]; ok && ms.Latest > 0 {
		stats = append(stats, wire.Stat{
			Label: "美股·标普500",
			Value: fmt.Sprintf("%.1f (%s)", ms.Latest, signedPct(ms.ChangePct)),
			Tone:  pctTone(ms.ChangePct),
		})
	}
	if y, ok := markets[marketUS10Y]; ok && y.Latest > 0 {
		stats = append(stats, wire.Stat{
			Label: "美债·10Y收益率",
			Value: fmt.Sprintf("%.2f%% (%s)", y.Latest, signedPct(y.ChangePct)),
			Tone:  pctTone(-y.ChangePct), // yield up = bond bearish
		})
	} else if bd, ok := markets[marketUSBond]; ok && bd.Latest > 0 {
		stats = append(stats, wire.Stat{
			Label: "美债·TLT",
			Value: fmt.Sprintf("$%.2f (%s)", bd.Latest, signedPct(bd.ChangePct)),
			Tone:  pctTone(bd.ChangePct),
		})
	}
	if ms, ok := markets[marketGold]; ok && ms.Latest > 0 {
		stats = append(stats, wire.Stat{
			Label: "金价·COMEX",
			Value: fmt.Sprintf("$%.1f (%s)", ms.Latest, signedPct(ms.ChangePct)),
			Tone:  pctTone(ms.ChangePct),
		})
	}
	if ms, ok := markets[marketHKEquity]; ok && ms.Latest > 0 {
		stats = append(stats, wire.Stat{
			Label: "港股·恒生指数",
			Value: fmt.Sprintf("%.0f (%s)", ms.Latest, signedPct(ms.ChangePct)),
			Tone:  pctTone(ms.ChangePct),
		})
	}
	if ms, ok := markets[marketAShare]; ok && ms.Latest > 0 {
		stats = append(stats, wire.Stat{
			Label: "A股·上证指数",
			Value: fmt.Sprintf("%.1f (%s)", ms.Latest, signedPct(ms.ChangePct)),
			Tone:  pctTone(ms.ChangePct),
		})
	}
	return stats
}

// buildCalendarAnnotatedSection renders the real-axis price/yield curve with directional macro impact arrows right below the calendar.
func buildCalendarAnnotatedSection(monthStr, monthTitle string, d Data, todayStr string, trend ImpactTrend, marketKey string, uiVersion int) wire.Section {
	spec := chartSpecFor(marketKey)
	items := make([]wire.Component, 0, 3)
	if stats := buildLiveMarketStats(d.Markets); len(stats) > 0 {
		items = append(items, wire.Component{Type: wire.ComponentStatGrid, Stats: stats})
	}
	items = append(items, wire.Component{
		Type: wire.ComponentSegmented,
		Key:  "chart-mode-seg",
		Name: "chart_mode",
		Choices: []wire.Choice{
			{Value: marketUS10Y, Title: "美债10Y"},
			{Value: marketUSEquity, Title: "美股标普"},
			{Value: marketGold, Title: "金价"},
			{Value: marketHKEquity, Title: "港股恒指"},
			{Value: marketAShare, Title: "A股上证"},
		},
		Value:  spec.Key,
		Action: &wire.Action{ID: "switch_chart_mode"},
	})
	items = append(items, buildAnnotatedChartComponent(spec, monthStr, d, todayStr, uiVersion))

	footer := fmt.Sprintf("%s五市场消息累计：美股 %s · 美债 %s · 金价 %s · 港股 %s · A股 %s（支持切换上月回看历史事件复盘；点击图表可全屏放大）",
		monthTitle, signedScore(trend.TotalUSEquity), signedScore(trend.TotalUSBond),
		signedScore(trend.TotalGold), signedScore(trend.TotalHKEquity), signedScore(trend.TotalAShare))
	return wire.Section{
		Title:  spec.Title + " · 真实走势与多空事件箭头图",
		Footer: footer,
		Items:  items,
	}
}

func buildAnnotatedMarketSection(marketKey, monthStr string, d Data, todayStr string, trend ImpactTrend, uiVersion int) wire.Section {
	spec := chartSpecFor(marketKey)
	ms := d.Markets[spec.Key]
	footer := "红▲ = 利好推动，绿▼ = 利空压制；左侧展示历史已落地事件实际冲击，右侧展示未来催化推演（切换上月可整月复盘）。"
	if spec.InverseYield {
		footer = "左轴为 10Y 美债真实收益率(%)：红▲ = 推高收益率(利空美债/压制港股估值)，绿▼ = 压低收益率(利好美债)。"
	}
	title := spec.Title
	if ms.Latest > 0 {
		title = fmt.Sprintf("%s（最新 %s，%s）", spec.Title, formatAxisValue(ms.Latest, spec), signedPct(ms.ChangePct))
	}
	return wire.Section{
		Title:  title,
		Footer: footer,
		Items:  []wire.Component{buildAnnotatedChartComponent(spec, monthStr, d, todayStr, uiVersion)},
	}
}

func buildAnnotatedChartComponent(spec chartThemeSpec, monthStr string, d Data, todayStr string, uiVersion int) wire.Component {
	if uiVersion >= 6 {
		ref := chartImageRef(spec.Key, monthStr, d.LastSyncAt, todayStr)
		caption := fmt.Sprintf("%s (%s) 真实日线走势 + 历史与未来宏观箭头标注（点击全屏放大）", spec.Title, spec.Symbol)
		return wire.Component{
			Type:    wire.ComponentImage,
			Key:     "img-" + spec.Key + "-" + sanitizeSnakeID(monthStr),
			Src:     &wire.ImageSource{Ref: ref, Width: 1280, Height: 720},
			Alt:     spec.Title + " 真实走势与宏观事件箭头标注图",
			Caption: caption,
			Aspect:  wire.ImageAspectAuto,
			Fit:     wire.ImageFitFit,
		}
	}
	// Graceful native line chart fallback for legacy clients (UI version < 6).
	ms := d.Markets[spec.Key]
	pts := make([]wire.ChartPoint, 0, min(len(ms.Points), 30))
	start := 0
	if len(ms.Points) > 30 {
		start = len(ms.Points) - 30
	}
	for _, p := range ms.Points[start:] {
		lbl := p.Date
		if len(lbl) >= 10 {
			lbl = lbl[5:7] + "/" + lbl[8:10]
		}
		pts = append(pts, wire.ChartPoint{Label: lbl, Value: p.Close, Display: formatAxisValue(p.Close, spec)})
	}
	if len(pts) == 0 {
		pts = []wire.ChartPoint{{Label: todayStr[5:], Value: 0}}
	}
	return wire.Component{
		Type:  wire.ComponentChart,
		Key:   "fb-" + spec.Key,
		Kind:  wire.ChartKindLine,
		Title: spec.Title + " 真实走势",
		Unit:  spec.Unit,
		Series: []wire.ChartSeries{
			{Name: spec.Title, Tone: wire.ToneCaution, Points: pts},
		},
	}
}

func pctTone(pct float64) string {
	switch {
	case pct >= 0.3:
		return wire.TonePositive
	case pct <= -0.3:
		return wire.ToneDanger
	default:
		return wire.ToneNeutral
	}
}

func scoreTone(v float64) string {
	switch {
	case v >= 0.8:
		return wire.TonePositive
	case v <= -0.8:
		return wire.ToneDanger
	default:
		return wire.ToneCaution
	}
}

func absf(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
