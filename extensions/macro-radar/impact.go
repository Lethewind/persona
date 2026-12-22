package main

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ImpactAssessment holds the directional bullish(+)/bearish(-) impact of one event across 5 markets:
// US Equities (美股), US Treasuries price (美债; + = price up / yield down), Gold (金价), HK Equities (港股), and A-Shares (A股).
type ImpactAssessment struct {
	USEquity float64 `json:"us_equity"` // [-3.0, +3.0]
	USBond   float64 `json:"us_bond"`   // [-3.0, +3.0] (positive = bond price up / 10Y yield down)
	Gold     float64 `json:"gold"`      // [-3.0, +3.0]
	HKEquity float64 `json:"hk_equity"` // [-3.0, +3.0]
	AShare   float64 `json:"a_share"`   // [-3.0, +3.0]
	Reason   string  `json:"reason"`
	Manual   bool    `json:"manual,omitempty"`
}

func (a ImpactAssessment) ScoreFor(marketKey string) float64 {
	switch marketKey {
	case marketUSEquity:
		return a.USEquity
	case marketUSBond:
		return a.USBond
	case marketUS10Y:
		// 10Y Yield moves INVERSELY to US Bond price!
		// Positive score on US10Y means upward yield pressure (bearish for bond prices).
		return -a.USBond
	case marketGold:
		return a.Gold
	case marketHKEquity:
		return a.HKEquity
	case marketAShare:
		return a.AShare
	default:
		return a.USEquity
	}
}

// DailyImpactPoint aggregates all macro impacts on one calendar date plus running cumulative trends.
type DailyImpactPoint struct {
	Date           string  `json:"date"`
	Label          string  `json:"label"`
	DayUSEquity    float64 `json:"day_us_equity"`
	DayUSBond      float64 `json:"day_us_bond"`
	DayGold        float64 `json:"day_gold"`
	DayHKEquity    float64 `json:"day_hk_equity"`
	DayAShare      float64 `json:"day_a_share"`
	CumUSEquity    float64 `json:"cum_us_equity"`
	CumUSBond      float64 `json:"cum_us_bond"`
	CumGold        float64 `json:"cum_gold"`
	CumHKEquity    float64 `json:"cum_hk_equity"`
	CumAShare      float64 `json:"cum_a_share"`
	EventCount     int     `json:"event_count"`
	TopEventTitle  string  `json:"top_event_title"`
	TopEventReason string  `json:"top_event_reason"`
}

// ImpactDriver summarizes one key event driving the 5-market trends.
type ImpactDriver struct {
	Event      Event            `json:"event"`
	Assessment ImpactAssessment `json:"assessment"`
}

// ImpactTrend encapsulates the 5-market trend series and top drivers.
type ImpactTrend struct {
	Points        []DailyImpactPoint `json:"points"`
	Drivers       []ImpactDriver     `json:"drivers"`
	TotalUSEquity float64            `json:"total_us_equity"`
	TotalUSBond   float64            `json:"total_us_bond"`
	TotalGold     float64            `json:"total_gold"`
	TotalHKEquity float64            `json:"total_hk_equity"`
	TotalAShare   float64            `json:"total_a_share"`
	ScoredCount   int                `json:"scored_count"`
	EquityStance  string             `json:"equity_stance"`
	BondStance    string             `json:"bond_stance"`
	GoldStance    string             `json:"gold_stance"`
	HKStance      string             `json:"hk_stance"`
	AShareStance  string             `json:"a_share_stance"`
}

// AlignedOverlayPoint aligns real market cumulative % returns and cumulative macro impact scores on the same date.
type AlignedOverlayPoint struct {
	Date        string  `json:"date"`
	Label       string  `json:"label"`
	USEqPct     float64 `json:"us_eq_pct"`
	USEqClose   float64 `json:"us_eq_close"`
	USBdPct     float64 `json:"us_bd_pct"`
	USBdClose   float64 `json:"us_bd_close"`
	US10YClose  float64 `json:"us_10y_close"`
	GoldPct     float64 `json:"gold_pct"`
	GoldClose   float64 `json:"gold_close"`
	HKEqPct     float64 `json:"hk_eq_pct"`
	HKEqClose   float64 `json:"hk_eq_close"`
	ASharePct   float64 `json:"a_share_pct"`
	AShareClose float64 `json:"a_share_close"`
	CumUSEq     float64 `json:"cum_us_eq"`
	CumUSBd     float64 `json:"cum_us_bd"`
	CumGold     float64 `json:"cum_gold"`
	CumHKEq     float64 `json:"cum_hk_eq"`
	CumAShare   float64 `json:"cum_a_share"`
}

func clampImpact(v float64) float64 {
	if v > 3.0 {
		v = 3.0
	}
	if v < -3.0 {
		v = -3.0
	}
	return round1(v)
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func importanceWeight(imp int, pinned bool) float64 {
	w := 0.55
	switch {
	case imp >= 4:
		w = 1.0
	case imp == 3:
		w = 0.8
	case imp == 2:
		w = 0.55
	default:
		w = 0.35
	}
	if pinned {
		w = math.Min(1.1, w+0.15)
	}
	return w
}

func parseNumeric(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" || s == "--" || s == "待公布" || s == "已发布" {
		return 0, false
	}
	if parts := strings.Split(s, "-"); len(parts) == 2 && strings.TrimSpace(parts[0]) != "" {
		a, okA := parseSingleNumber(parts[0])
		b, okB := parseSingleNumber(parts[1])
		if okA && okB {
			return (a + b) / 2, true
		}
	}
	return parseSingleNumber(s)
}

func parseSingleNumber(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, ",", "")
	mult := 1.0
	lower := strings.ToLower(s)
	switch {
	case strings.HasSuffix(lower, "k"):
		mult = 1e3
		s = s[:len(s)-1]
	case strings.HasSuffix(lower, "m"):
		mult = 1e6
		s = s[:len(s)-1]
	case strings.HasSuffix(lower, "b"):
		mult = 1e9
		s = s[:len(s)-1]
	case strings.HasSuffix(s, "%"):
		s = s[:len(s)-1]
	case strings.HasSuffix(s, "万人"):
		s = strings.TrimSuffix(s, "万人")
	case strings.HasSuffix(s, "亿人民币"):
		s = strings.TrimSuffix(s, "亿人民币")
	}
	s = strings.TrimSpace(s)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return v * mult, true
}

func compareSignal(ev Event) (float64, string, bool) {
	act, hasAct := parseNumeric(ev.Actual)
	fcst, hasFcst := parseNumeric(ev.Forecast)
	prev, hasPrev := parseNumeric(ev.Previous)

	if hasAct && hasFcst {
		return act - fcst, fmt.Sprintf("实际 %s vs 预期 %s", ev.Actual+ev.Unit, ev.Forecast+ev.Unit), true
	}
	if hasAct && hasPrev {
		return act - prev, fmt.Sprintf("实际 %s vs 前值 %s", ev.Actual+ev.Unit, ev.Previous+ev.Unit), true
	}
	if hasFcst && hasPrev {
		return fcst - prev, fmt.Sprintf("预期 %s vs 前值 %s", ev.Forecast+ev.Unit, ev.Previous+ev.Unit), true
	}
	return 0, "", false
}

// assessEventImpact evaluates how an economic/policy event affects US Equities, US Treasuries, Gold, HK Equities, and A-Shares.
func assessEventImpact(ev Event) ImpactAssessment {
	if ev.USEquityImpact != nil || ev.USBondImpact != nil || ev.GoldImpact != nil || ev.HKEquityImpact != nil || ev.AShareImpact != nil {
		var eq, bd, gd, hk, as float64
		if ev.USEquityImpact != nil {
			eq = *ev.USEquityImpact
		}
		if ev.USBondImpact != nil {
			bd = *ev.USBondImpact
		}
		if ev.GoldImpact != nil {
			gd = *ev.GoldImpact
		}
		if ev.HKEquityImpact != nil {
			hk = *ev.HKEquityImpact
		}
		if ev.AShareImpact != nil {
			as = *ev.AShareImpact
		}
		reason := strings.TrimSpace(ev.ImpactNote)
		if reason == "" {
			reason = "已使用自定义五市场多空评分"
		}
		return ImpactAssessment{USEquity: round1(eq), USBond: round1(bd), Gold: round1(gd), HKEquity: round1(hk), AShare: round1(as), Reason: reason, Manual: true}
	}

	titleLower := strings.ToLower(ev.Title)
	noteLower := strings.ToLower(ev.Note)
	blob := titleLower + " " + noteLower
	w := importanceWeight(ev.Importance, ev.Pinned)
	delta, basis, hasDelta := compareSignal(ev)

	fomcPairScale := 1.0
	if strings.Contains(titleLower, "fomc利率决策") && (strings.Contains(titleLower, "上限") || strings.Contains(titleLower, "下限")) {
		fomcPairScale = 0.5
	}

	// 1. Federal Reserve & US Monetary Policy.
	if ev.Region == "US" && containsAny(blob, "fomc", "美联储", "联邦基金", "利率决策", "利率决议", "powell", "鲍威尔", "discount rate", "monetary policy") {
		switch {
		case hasDelta && delta > 0.01:
			return scaledImpact5(-2.2*w*fomcPairScale, -2.8*w*fomcPairScale, -2.2*w*fomcPairScale, -2.6*w*fomcPairScale, -1.0*w*fomcPairScale,
				fmt.Sprintf("美联储加息/利率上行（%s）→ 推高实际利率，重压美债、金价、港股与美股估值", basis))
		case hasDelta && delta < -0.01:
			return scaledImpact5(2.2*w*fomcPairScale, 2.8*w*fomcPairScale, 2.4*w*fomcPairScale, 2.6*w*fomcPairScale, 1.2*w*fomcPairScale,
				fmt.Sprintf("美联储降息/利率下行（%s）→ 实际利率回落，强利好美债、金价、港股与美股", basis))
		case containsAny(blob, "加息", "鹰派", "tightening", "hike"):
			return scaledImpact5(-1.8*w*fomcPairScale, -2.4*w*fomcPairScale, -1.9*w*fomcPairScale, -2.2*w*fomcPairScale, -0.9*w*fomcPairScale,
				"美联储加息/鹰派定价 → 推高美债收益率与美元，压制金价、港股与美股")
		case containsAny(blob, "降息", "鸽派", "easing", "cut"):
			return scaledImpact5(1.8*w*fomcPairScale, 2.4*w*fomcPairScale, 2.1*w*fomcPairScale, 2.2*w*fomcPairScale, 1.0*w*fomcPairScale,
				"美联储降息/鸽派预期 → 流动性宽松，强利好金价、美债与港股")
		case containsAny(titleLower, "罢免美联储理事"):
			return scaledImpact5(-1.5*w, -1.8*w, 2.2*w, -0.8*w, -0.3*w,
				"央行独立性受干扰 → 推升美债期限溢价、压制美股，但美元信用避险强利好金价")
		default:
			return scaledImpact5(-0.6*w*fomcPairScale, -0.8*w*fomcPairScale, -0.5*w*fomcPairScale, -0.8*w*fomcPairScale, -0.3*w*fomcPairScale,
				"美联储货币政策窗口 → 高通胀环境下警惕鹰派表态，美债、港股与金价短线承压")
		}
	}

	// 2. US Inflation (CPI / PCE / PPI).
	if ev.Region == "US" && containsAny(titleLower, "cpi", "pce", "通胀", "ppi") && !containsAny(titleLower, "期货", "kalshi") {
		if hasDelta {
			if delta > 0.01 {
				return scaledImpact5(-1.8*w, -2.4*w, -0.9*w, -2.0*w, -0.8*w,
					fmt.Sprintf("美国通胀走强（%s）→ 强化紧缩预期，重压美债与港股/美股，短线略压金价", basis))
			}
			if delta < -0.01 {
				return scaledImpact5(1.8*w, 2.4*w, 1.6*w, 2.0*w, 0.9*w,
					fmt.Sprintf("美国通胀降温（%s）→ 缓和加息焦虑，利好美债、金价、港股与美股", basis))
			}
		}
		if v, ok := parseNumeric(emptyFallback(ev.Actual, ev.Forecast)); ok {
			if strings.Contains(titleLower, "同比") && v >= 2.8 {
				return scaledImpact5(-1.4*w, -2.0*w, -0.7*w, -1.6*w, -0.6*w,
					fmt.Sprintf("美国通胀绝对水平偏高（%.1f%% 显著高于 2%%）→ 推高利率预期，压制美债与权益", v))
			}
			if strings.Contains(titleLower, "同比") && v <= 2.2 {
				return scaledImpact5(1.2*w, 1.6*w, 1.2*w, 1.4*w, 0.6*w,
					fmt.Sprintf("美国通胀回落至目标区附近（%.1f%%）→ 利好美债、金价与权益资产", v))
			}
		}
		return scaledImpact5(-0.5*w, -0.8*w, -0.3*w, -0.6*w, -0.2*w, "美国通胀数据窗口 → 高利率周期下警惕通胀黏性反复")
	}

	// 3. US Labor Market (NFP / ADP / Unemployment / Jobless Claims).
	if ev.Region == "US" && containsAny(titleLower, "非农", "non-farm", "payroll", "adp") {
		if hasDelta {
			if delta < 0 {
				val, okVal := parseNumeric(emptyFallback(ev.Actual, ev.Forecast))
				if okVal && val > 0 {
					return scaledImpact5(0.8*w, 2.0*w, 1.8*w, 1.4*w, 0.5*w,
						fmt.Sprintf("美国就业温和降温（%s）→ 压低利率预期，强利好美债、金价与港股", basis))
				}
				return scaledImpact5(-1.5*w, 2.4*w, 2.2*w, -0.6*w, -0.4*w,
					fmt.Sprintf("美国就业显著走弱（%s）→ 衰退担忧利空权益，避险强利好美债与金价", basis))
			}
			if delta > 0 {
				return scaledImpact5(0.5*w, -2.0*w, -1.6*w, -1.2*w, -0.4*w,
					fmt.Sprintf("美国就业超预期强劲（%s）→ 盈利韧性微利好美股，但强化加息压制美债、金价与港股", basis))
			}
		}
		return scaledImpact5(0.0, 0.5*w, 0.5*w, 0.3*w, 0.0, "美国就业数据窗口 → 关注劳动力市场降温节奏对美债利率与金价的影响")
	}
	if ev.Region == "US" && containsAny(titleLower, "失业率", "unemployment", "失业救济", "jobless", "初请") {
		if hasDelta {
			if delta > 0 {
				return scaledImpact5(-0.5*w, 1.4*w, 1.3*w, 0.8*w, 0.3*w,
					fmt.Sprintf("美国失业指标上升（%s）→ 就业放缓，利好美债、金价与港股流动性预期", basis))
			}
			if delta < 0 {
				return scaledImpact5(0.6*w, -1.3*w, -1.2*w, -0.8*w, -0.3*w,
					fmt.Sprintf("美国失业指标回落（%s）→ 就业偏紧，压制美债、金价与港股", basis))
			}
		}
		return scaledImpact5(0, 0, 0, 0, 0, "")
	}

	// 4. US Growth / Activity (ISM PMI, Retail Sales, GDP).
	if ev.Region == "US" && containsAny(titleLower, "ism", "pmi", "零售销售", "retail sales", "gdp", "耐用品", "工业产出", "消费者信心") {
		if hasDelta {
			if delta > 0 {
				return scaledImpact5(1.4*w, -1.4*w, -1.1*w, -0.5*w, 0.2*w,
					fmt.Sprintf("美国景气高于预期（%s）→ 利好美股盈利，但推高美债收益率压制美债与金价", basis))
			}
			if delta < 0 {
				return scaledImpact5(-1.2*w, 1.4*w, 1.2*w, 0.6*w, -0.2*w,
					fmt.Sprintf("美国景气走弱（%s）→ 偏利空美股，但降息/避险预期利好美债与金价", basis))
			}
		}
		if v, ok := parseNumeric(emptyFallback(ev.Actual, ev.Forecast)); ok && containsAny(titleLower, "ism", "pmi") {
			if v >= 52 {
				return scaledImpact5(1.0*w, -1.0*w, -0.8*w, -0.4*w, 0.1*w, fmt.Sprintf("美国景气扩张高位（%.1f）→ 利好美股盈利，偏压制美债与金价", v))
			}
			if v < 50 {
				return scaledImpact5(-1.0*w, 1.2*w, 1.0*w, 0.4*w, -0.2*w, fmt.Sprintf("美国景气跌破荣枯线（%.1f）→ 利空美股，利好美债与金价", v))
			}
		}
		return scaledImpact5(0, 0, 0, 0, 0, "")
	}

	// 5. US Fiscal, Tariffs, Trade Barriers & Policy Shocks (GOLD shines as safe haven!).
	if ev.Region == "US" && containsAny(blob, "政府拨款到期", "政府关门", "债务上限", "shutdown") {
		return scaledImpact5(-1.4*w, -1.0*w, 1.6*w, -0.8*w, -0.4*w,
			"美国财政拨款到期/关门风险 → 推升期限溢价压制美股与美债，但财政信用避险强利好金价")
	}
	if containsAny(blob, "加征关税", "关税", "tariff", "出口管制", "制裁", "反补贴") {
		if ev.Region == "US" {
			return scaledImpact5(-1.6*w, -1.2*w, 1.4*w, -2.0*w, -1.8*w,
				"美国关税/贸易摩擦升级 → 利空美股、美债、港股与A股，但滞胀与避险情绪强利好金价")
		}
		if ev.Region == "EU" {
			return scaledImpact5(-0.4*w, -0.3*w, 0.5*w, -1.2*w, -1.5*w,
				"欧盟贸易限制/配额摩擦 → 压制中国出海与新能源板块，微幅利好黄金避险")
		}
	}

	// 6. Regional Index Structure & Trade / Export Tax Catalysts.
	if containsAny(blob, "恒生科技指数", "恒科扩容", "指数检讨", "指数扩容") {
		return scaledImpact5(0.1*w, 0.0, 0.0, 1.8*w, 0.8*w,
			"港股指数结构扩容/检讨催化 → 改善指数权重与被动资金配置，重点利好港股、小幅带动A股科技")
	}
	if containsAny(blob, "出口退税", "消费税税率上调", "临时进口配额") {
		return scaledImpact5(-0.2*w, 0.0, 0.2*w, -1.2*w, -1.6*w,
			"出口财税或贸易配额壁垒调整 → 挤压相关制造产业链盈利预期，压制A股与港股相关板块")
	}

	// 7. China Macro Policy & Domestic Economic Data.
	if ev.Region == "CN" || ev.Region == "HK" {
		switch {
		case containsAny(blob, "中央经济工作会议", "国常会", "平准基金", "国家队", "降准", "降息"):
			return scaledImpact5(0.8*w, -0.5*w, 0.6*w, 2.2*w, 2.5*w,
				"中国顶层稳增长/稳市政策窗口 → 强提振A股与港股风险偏好，外溢利好美股与黄金消费")
		case containsAny(titleLower, "lpr"):
			if hasDelta && delta < 0 {
				return scaledImpact5(0.6*w, 0.3*w, 0.5*w, 1.6*w, 2.0*w, fmt.Sprintf("中国 LPR 下调（%s）→ 宽信用降成本，强利好A股与港股，小幅利好金价", basis))
			}
			return scaledImpact5(0.2*w, 0.0, 0.2*w, 0.7*w, 1.0*w, "中国 LPR 报价窗口 → 关注国内宽货币节奏对A股与港股高股息/地产链的提振")
		case containsAny(titleLower, "pmi", "社零", "社会消费品零售", "社融", "新增人民币贷款", "工业增加值", "m2", "工业企业利润"):
			if hasDelta {
				if delta > 0 {
					return scaledImpact5(0.7*w, -0.4*w, 0.4*w, 1.6*w, 1.8*w, fmt.Sprintf("中国宏观数据改善（%s）→ 内需/信用修复强利好A股与港股，小幅利好大宗与金价", basis))
				}
				if delta < 0 {
					return scaledImpact5(-0.6*w, 0.5*w, 0.2*w, -1.5*w, -1.6*w, fmt.Sprintf("中国宏观数据偏弱（%s）→ 内需担忧利空港股与A股，避险微利好美债与金价", basis))
				}
			}
			if v, ok := parseNumeric(emptyFallback(ev.Actual, ev.Previous)); ok && containsAny(titleLower, "pmi") {
				if v >= 50.5 {
					return scaledImpact5(0.4*w, -0.2*w, 0.2*w, 0.9*w, 1.1*w, fmt.Sprintf("中国 PMI 维持扩张区间（%.1f）→ 偏利好A股与港股", v))
				}
				if v < 50.0 {
					return scaledImpact5(-0.3*w, 0.2*w, 0.1*w, -0.8*w, -0.9*w, fmt.Sprintf("中国 PMI 位于荣枯线下（%.1f）→ 短线略压A股/港股", v))
				}
			}
			if containsAny(titleLower, "房地产开发投资") {
				if v, ok := parseNumeric(emptyFallback(ev.Actual, ev.Previous)); ok && v < -5 {
					return scaledImpact5(-0.2*w, 0.2*w, 0.2*w, -1.0*w, -1.1*w, fmt.Sprintf("房地产投资仍处深跌区间（前值 %.1f%%）→ 压制港股与A股信用预期", v))
				}
			}
		case containsAny(titleLower, "cpi", "ppi"):
			if hasDelta {
				if delta > 0 {
					return scaledImpact5(0.3*w, -0.2*w, 0.3*w, 1.0*w, 1.2*w, fmt.Sprintf("中国通胀温和回升（%s）→ 缓解通缩担忧，利好A股与港股", basis))
				}
				if delta < 0 {
					return scaledImpact5(-0.2*w, 0.2*w, 0.0, -0.9*w, -1.0*w, fmt.Sprintf("中国物价偏弱（%s）→ 有效需求不足担忧，偏利空港股与A股", basis))
				}
			}
		case containsAny(titleLower, "台积电", "鸿海"):
			return scaledImpact5(0.6*w, 0.0, 0.0, 0.6*w, 0.9*w, "全球 AI 硬件供应链月度营收风向标 → 牵动美股半导体、A股算力与港股科技")
		case containsAny(titleLower, "1+10"):
			return scaledImpact5(0.3*w, -0.1*w, 0.1*w, 0.8*w, 0.9*w, "高层与国际经济组织对话释放开放与稳增长信号 → 偏利好港股与A股情绪")
		}
	}

	// 8. US Tech & Market Structure Catalysts.
	if ev.Region == "US" && containsAny(titleLower, "英伟达", "黄仁勋", "nvidia", "特斯拉", "tesla", "通宵交易") {
		switch {
		case containsAny(titleLower, "听证会", "闭门问询", "调查", "诉讼"):
			return scaledImpact5(-0.9*w, 0.2*w, 0.3*w, -0.5*w, -0.5*w, "美国科技龙头面临国会问询/审查 → 压制美股与全球 AI 科技风险偏好，微利好避险")
		case containsAny(titleLower, "通宵交易", "峰会", "股东大会", "ai活动", "新品", "发布"):
			return scaledImpact5(0.9*w, -0.2*w, -0.2*w, 0.5*w, 0.5*w, "美国科技与市场流动性催化 → 提振美股及A股/港股科技映射情绪")
		}
	}

	// 9. Eurozone Spillovers.
	if ev.Region == "EU" {
		switch {
		case containsAny(titleLower, "欧洲央行", "再融资利率", "存款便利利率", "边际贷款利率"):
			if hasDelta && delta < 0 {
				return scaledImpact5(0.9*w, 0.9*w, 0.9*w, 0.8*w, 0.5*w, fmt.Sprintf("欧洲央行降息（%s）→ 全球利率中枢下移，普惠美股/美债/金价/港股/A股", basis))
			}
			if hasDelta && delta > 0 {
				return scaledImpact5(-0.9*w, -0.9*w, -0.8*w, -0.8*w, -0.4*w, fmt.Sprintf("欧洲央行加息（%s）→ 全球紧缩外溢，压制股债与金价", basis))
			}
			return scaledImpact5(0.3*w, 0.4*w, 0.5*w, 0.4*w, 0.2*w, "欧洲央行利率决议窗口 → 关注欧美货币政策分化对全球流动性与金价的传导")
		case containsAny(titleLower, "cpi", "ppi") && hasDelta:
			if delta < 0 {
				return scaledImpact5(0.5*w, 0.6*w, 0.5*w, 0.5*w, 0.3*w, fmt.Sprintf("欧元区通胀低于预期（%s）→ 缓解全球通胀焦虑，小幅利好股债与金价", basis))
			}
			if delta > 0 {
				return scaledImpact5(-0.5*w, -0.6*w, -0.2*w, -0.5*w, -0.2*w, fmt.Sprintf("欧元区通胀走高（%s）→ 全球通胀担忧外溢，略压制股债", basis))
			}
		}
	}

	return ImpactAssessment{}
}

func scaledImpact5(eq, bd, gd, hk, as float64, reason string) ImpactAssessment {
	return ImpactAssessment{
		USEquity: clampImpact(eq),
		USBond:   clampImpact(bd),
		Gold:     clampImpact(gd),
		HKEquity: clampImpact(hk),
		AShare:   clampImpact(as),
		Reason:   reason,
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// buildImpactTrend aggregates events chronologically into daily shocks and 5-market cumulative trend lines.
func buildImpactTrend(events []Event, loc *time.Location) ImpactTrend {
	if loc == nil {
		loc = time.Local
	}
	type dayAgg struct {
		date      string
		eq        float64
		bd        float64
		gd        float64
		hk        float64
		as        float64
		count     int
		topScore  float64
		topTitle  string
		topReason string
	}
	byDate := map[string]*dayAgg{}
	drivers := make([]ImpactDriver, 0, len(events))

	for _, ev := range events {
		if ev.Archived || ev.Muted {
			continue
		}
		a := assessEventImpact(ev)
		mag := math.Abs(a.USEquity) + math.Abs(a.USBond) + math.Abs(a.Gold) + math.Abs(a.HKEquity) + math.Abs(a.AShare)
		if mag < 0.05 {
			continue
		}
		drivers = append(drivers, ImpactDriver{Event: ev, Assessment: a})

		ds := ev.Date
		if ds == "" {
			if st := ev.scheduledTime(loc); !st.IsZero() {
				ds = st.Format("2006-01-02")
			}
		}
		if ds == "" {
			continue
		}
		agg, ok := byDate[ds]
		if !ok {
			agg = &dayAgg{date: ds}
			byDate[ds] = agg
		}
		agg.eq += a.USEquity
		agg.bd += a.USBond
		agg.gd += a.Gold
		agg.hk += a.HKEquity
		agg.as += a.AShare
		agg.count++
		if mag > agg.topScore {
			agg.topScore = mag
			agg.topTitle = ev.Title
			agg.topReason = a.Reason
		}
	}

	dates := make([]string, 0, len(byDate))
	for ds := range byDate {
		dates = append(dates, ds)
	}
	sort.Strings(dates)

	points := make([]DailyImpactPoint, 0, len(dates))
	cumEq, cumBd, cumGd, cumHK, cumAS := 0.0, 0.0, 0.0, 0.0, 0.0
	for _, ds := range dates {
		agg := byDate[ds]
		dayEq, dayBd, dayGd, dayHK, dayAS := round1(agg.eq), round1(agg.bd), round1(agg.gd), round1(agg.hk), round1(agg.as)
		cumEq = round1(cumEq + dayEq)
		cumBd = round1(cumBd + dayBd)
		cumGd = round1(cumGd + dayGd)
		cumHK = round1(cumHK + dayHK)
		cumAS = round1(cumAS + dayAS)
		lbl := ds
		if len(ds) >= 10 {
			lbl = ds[5:7] + "/" + ds[8:10]
		}
		points = append(points, DailyImpactPoint{
			Date:           ds,
			Label:          lbl,
			DayUSEquity:    dayEq,
			DayUSBond:      dayBd,
			DayGold:        dayGd,
			DayHKEquity:    dayHK,
			DayAShare:      dayAS,
			CumUSEquity:    cumEq,
			CumUSBond:      cumBd,
			CumGold:        cumGd,
			CumHKEquity:    cumHK,
			CumAShare:      cumAS,
			EventCount:     agg.count,
			TopEventTitle:  agg.topTitle,
			TopEventReason: agg.topReason,
		})
	}

	sort.SliceStable(drivers, func(i, j int) bool {
		mi := math.Abs(drivers[i].Assessment.USEquity) + math.Abs(drivers[i].Assessment.USBond) +
			math.Abs(drivers[i].Assessment.Gold) + math.Abs(drivers[i].Assessment.HKEquity) + math.Abs(drivers[i].Assessment.AShare)
		mj := math.Abs(drivers[j].Assessment.USEquity) + math.Abs(drivers[j].Assessment.USBond) +
			math.Abs(drivers[j].Assessment.Gold) + math.Abs(drivers[j].Assessment.HKEquity) + math.Abs(drivers[j].Assessment.AShare)
		if mi != mj {
			return mi > mj
		}
		return drivers[i].Event.Date < drivers[j].Event.Date
	})

	return ImpactTrend{
		Points:        points,
		Drivers:       drivers,
		TotalUSEquity: cumEq,
		TotalUSBond:   cumBd,
		TotalGold:     cumGd,
		TotalHKEquity: cumHK,
		TotalAShare:   cumAS,
		ScoredCount:   len(drivers),
		EquityStance:  stanceText(cumEq),
		BondStance:    stanceText(cumBd),
		GoldStance:    stanceText(cumGd),
		HKStance:      stanceText(cumHK),
		AShareStance:  stanceText(cumAS),
	}
}

// buildMarketOverlay aligns real daily market returns (normalized to 0% at window start) with cumulative macro event impact scores.
func buildMarketOverlay(markets map[string]MarketSeries, events []Event, now time.Time, loc *time.Location, lookbackDays int) []AlignedOverlayPoint {
	if len(markets) == 0 {
		return nil
	}
	if lookbackDays <= 0 {
		lookbackDays = 35
	}
	cutoff := now.In(loc).AddDate(0, 0, -lookbackDays).Format("2006-01-02")
	todayStr := now.In(loc).Format("2006-01-02")

	dateSet := map[string]bool{}
	for _, key := range []string{marketUSEquity, marketUSBond, marketUS10Y, marketGold, marketHKEquity, marketAShare} {
		ms, ok := markets[key]
		if !ok {
			continue
		}
		for _, pt := range ms.Points {
			if pt.Date >= cutoff && pt.Date <= todayStr {
				dateSet[pt.Date] = true
			}
		}
	}
	if len(dateSet) == 0 {
		return nil
	}
	dates := make([]string, 0, len(dateSet))
	for d := range dateSet {
		dates = append(dates, d)
	}
	sort.Strings(dates)

	dayEq, dayBd, dayGd, dayHK, dayAS := map[string]float64{}, map[string]float64{}, map[string]float64{}, map[string]float64{}, map[string]float64{}
	for _, ev := range events {
		if ev.Archived || ev.Muted || ev.Date < cutoff || ev.Date > todayStr {
			continue
		}
		a := assessEventImpact(ev)
		dayEq[ev.Date] += a.USEquity
		dayBd[ev.Date] += a.USBond
		dayGd[ev.Date] += a.Gold
		dayHK[ev.Date] += a.HKEquity
		dayAS[ev.Date] += a.AShare
	}

	lastKnown := func(key, d string) float64 {
		ms, ok := markets[key]
		if !ok || len(ms.Points) == 0 {
			return 0
		}
		val := 0.0
		for _, pt := range ms.Points {
			if pt.Date <= d {
				val = pt.Close
			} else {
				break
			}
		}
		if val == 0 {
			val = ms.Points[0].Close
		}
		return val
	}

	baseEq := lastKnown(marketUSEquity, dates[0])
	baseBd := lastKnown(marketUSBond, dates[0])
	baseGd := lastKnown(marketGold, dates[0])
	baseHK := lastKnown(marketHKEquity, dates[0])
	baseAS := lastKnown(marketAShare, dates[0])

	pctChange := func(cur, base float64) float64 {
		if base <= 0 || cur <= 0 {
			return 0
		}
		return round2((cur - base) / base * 100)
	}

	out := make([]AlignedOverlayPoint, 0, len(dates))
	cumEq, cumBd, cumGd, cumHK, cumAS := 0.0, 0.0, 0.0, 0.0, 0.0
	for _, d := range dates {
		cumEq = round1(cumEq + dayEq[d])
		cumBd = round1(cumBd + dayBd[d])
		cumGd = round1(cumGd + dayGd[d])
		cumHK = round1(cumHK + dayHK[d])
		cumAS = round1(cumAS + dayAS[d])

		cEq := lastKnown(marketUSEquity, d)
		cBd := lastKnown(marketUSBond, d)
		c10Y := lastKnown(marketUS10Y, d)
		cGd := lastKnown(marketGold, d)
		cHK := lastKnown(marketHKEquity, d)
		cAS := lastKnown(marketAShare, d)

		lbl := d
		if len(d) >= 10 {
			lbl = d[5:7] + "/" + d[8:10]
		}
		out = append(out, AlignedOverlayPoint{
			Date:        d,
			Label:       lbl,
			USEqPct:     pctChange(cEq, baseEq),
			USEqClose:   cEq,
			USBdPct:     pctChange(cBd, baseBd),
			USBdClose:   cBd,
			US10YClose:  c10Y,
			GoldPct:     pctChange(cGd, baseGd),
			GoldClose:   cGd,
			HKEqPct:     pctChange(cHK, baseHK),
			HKEqClose:   cHK,
			ASharePct:   pctChange(cAS, baseAS),
			AShareClose: cAS,
			CumUSEq:     cumEq,
			CumUSBd:     cumBd,
			CumGold:     cumGd,
			CumHKEq:     cumHK,
			CumAShare:   cumAS,
		})
	}
	return out
}

func stanceText(score float64) string {
	switch {
	case score >= 3.0:
		return "明显偏利好"
	case score >= 0.8:
		return "温和偏利好"
	case score <= -3.0:
		return "明显偏利空"
	case score <= -0.8:
		return "温和偏利空"
	default:
		return "多空均衡"
	}
}

func signedScore(v float64) string {
	v = round1(v)
	if v > 0 {
		return fmt.Sprintf("+%.1f", v)
	}
	return fmt.Sprintf("%.1f", v)
}

func signedPct(v float64) string {
	v = round2(v)
	if v > 0 {
		return fmt.Sprintf("+%.2f%%", v)
	}
	return fmt.Sprintf("%.2f%%", v)
}
