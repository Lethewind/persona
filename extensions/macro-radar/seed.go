package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

func defaultWatchThemeNames() []string {
	return []string{
		"美债与利率",
		"美股与科技",
		"黄金与贵金属",
		"港股与中概",
		"A股与内需",
		"能源与大宗",
	}
}

func defaultThemeRules() []ThemeRule {
	return []ThemeRule{
		{
			Name: "美债与利率",
			Keywords: []string{
				"美联储", "fomc", "联邦基金", "利率决策", "利率决议", "鲍威尔", "美债",
				"美国cpi", "核心cpi", "pce", "非农", "失业率", "政府拨款", "欧央行", "欧洲央行",
				"non-farm", "payroll", "federal funds", "powell", "unemployment", "core cpi", "core pce", "rate decision",
			},
		},
		{
			Name: "美股与科技",
			Keywords: []string{
				"芯片", "半导体", "英伟达", "台积电", "ai", "人工智能", "算力",
				"纳指", "纳斯达克", "标普", "零售销售", "gdp", "耐用品",
				"ism制造业", "ism非制造业", "ism manufacturing", "nvidia", "semiconductor",
			},
		},
		{
			Name: "黄金与贵金属",
			Keywords: []string{
				"黄金", "金价", "白银", "贵金属", "避险", "美元", "实际利率",
				"通胀", "cpi", "pce", "非农", "美联储", "fomc", "地缘", "制裁", "关税",
				"non-farm", "payroll", "gold", "inflation", "tariff",
			},
		},
		{
			Name: "港股与中概",
			Keywords: []string{
				"恒生", "恒科", "港股", "香港", "港股通", "中概", "美联储", "fomc", "美债",
				"中央经济工作会议", "国常会", "社会消费品零售", "社零", "社融", "m2", "lpr",
			},
		},
		{
			Name: "A股与内需",
			Keywords: []string{
				"lpr", "降息", "降准", "社融", "新增人民币贷款", "m2", "国债", "pmi",
				"工业增加值", "社会消费品零售", "房地产", "财政", "国常会", "中央经济工作会议", "进出口",
			},
		},
		{
			Name: "能源与大宗",
			Keywords: []string{
				"原油", "油价", "opec", "eia", "铜", "煤炭", "天然气", "能源", "大宗商品",
				"ppi", "制造业pmi", "关税", "贸易", "crude oil", "tariff",
			},
		},
	}
}

// seedInitialData preloads evergreen public recurring macro schedule rules (PBOC LPR and China Official PMI).
// Public calendar events and 6 months of daily market closes are populated automatically on first sync.
func seedInitialData(loc *time.Location, now time.Time) Data {
	if loc == nil {
		loc = time.Local
	}
	rules := defaultThemeRules()
	recurring := []RecurringRule{
		{
			ID:         "cn_monthly_lpr",
			Title:      "中国贷款市场报价利率（1年期/5年期 LPR）公布",
			Region:     "CN",
			Kind:       kindData,
			Importance: 3,
			DayOfMonth: 20,
			Hour:       9,
			Minute:     0,
			Themes:     []string{"A股与内需", "港股与中概"},
			Note:       "每月 20 日（遇节假日顺延）上午 9:00 央行公布，影响国内信贷利率、地产与权益资产估值。",
			Enabled:    true,
		},
		{
			ID:         "cn_official_pmi",
			Title:      "中国官方制造业 / 非制造业 PMI",
			Region:     "CN",
			Kind:       kindData,
			Importance: 3,
			DayOfMonth: -1,
			Hour:       9,
			Minute:     30,
			Themes:     []string{"A股与内需", "港股与中概", "能源与大宗"},
			Note:       "每月最后一日上午 9:30 国家统计局发布，观察荣枯线（50）上下变化与景气斜率。",
			Enabled:    true,
		},
	}

	d := Data{
		SchemaVersion:  schemaVersion,
		Seeded:         true,
		Events:         []Event{},
		RecurringRules: recurring,
		ThemeRules:     rules,
		Sources:        map[string]SourceSync{},
	}
	materializeRecurring(&d, now, loc)
	return d
}

// materializeRecurring expands enabled monthly rules for the current month and next 2 months.
func materializeRecurring(d *Data, now time.Time, loc *time.Location) {
	if loc == nil {
		loc = time.Local
	}
	localNow := now.In(loc)
	existing := make(map[string]int, len(d.Events))
	for i, ev := range d.Events {
		existing[ev.ID] = i
	}
	stamp := localNow.Format(time.RFC3339)

	for _, rule := range d.RecurringRules {
		if !rule.Enabled || strings.TrimSpace(rule.ID) == "" {
			continue
		}
		for offset := 0; offset <= 2; offset++ {
			base := time.Date(localNow.Year(), localNow.Month()+time.Month(offset), 1, 0, 0, 0, 0, loc)
			day := rule.DayOfMonth
			lastDay := time.Date(base.Year(), base.Month()+1, 0, 0, 0, 0, 0, loc).Day()
			if day <= 0 || day > lastDay {
				day = lastDay
			}
			// For monthly LPR (20th), shift weekend to Monday per PBOC schedule convention.
			sched := time.Date(base.Year(), base.Month(), day, rule.Hour, rule.Minute, 0, 0, loc)
			if rule.ID == "cn_monthly_lpr" {
				if sched.Weekday() == time.Saturday {
					sched = sched.AddDate(0, 0, 2)
				} else if sched.Weekday() == time.Sunday {
					sched = sched.AddDate(0, 0, 1)
				}
			}
			monthKey := sched.Format("200601")
			id := fmt.Sprintf("recur_%s_%s", sanitizeSnakeID(rule.ID), monthKey)
			dateStr := sched.Format("2006-01-02")
			title := fmt.Sprintf("%s（%d月窗口）", rule.Title, int(sched.Month()))
			if idx, ok := existing[id]; ok {
				// Preserve user edits (Muted/Pinned/Archived/Note/Actual), only refresh metadata if untouched.
				if d.Events[idx].Title == "" {
					d.Events[idx].Title = title
				}
				continue
			}
			ev := Event{
				ID:          id,
				Title:       title,
				Region:      normalizeRegionCode(rule.Region),
				Kind:        normalizeKind(rule.Kind),
				Source:      sourceRecurring,
				ScheduledAt: sched.Format(time.RFC3339),
				Date:        dateStr,
				Importance:  rule.Importance,
				Themes:      append([]string(nil), rule.Themes...),
				Note:        rule.Note,
				RuleID:      rule.ID,
				UpdatedAt:   stamp,
			}
			d.Events = append(d.Events, ev)
			existing[id] = len(d.Events) - 1
		}
	}
}

// tagThemes matches an event against ThemeRules and merges with any existing manual themes.
func tagThemes(title, note, region string, existing []string, rules []ThemeRule) []string {
	haystack := strings.ToLower(title + " " + note)
	out := make([]string, 0, len(existing)+3)
	for _, t := range existing {
		t = strings.TrimSpace(t)
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	for _, r := range rules {
		if slices.Contains(out, r.Name) {
			continue
		}
		for _, kw := range r.Keywords {
			kw = strings.ToLower(strings.TrimSpace(kw))
			if kw == "" {
				continue
			}
			// Avoid matching bare "cpi"/"ppi" for irrelevant minor countries unless US/CN/EU/HK.
			if (kw == "cpi" || kw == "ppi" || kw == "失业率") && region != "US" && region != "CN" && region != "EU" && region != "HK" {
				continue
			}
			if strings.Contains(haystack, kw) {
				out = append(out, r.Name)
				break
			}
		}
	}
	return out
}
