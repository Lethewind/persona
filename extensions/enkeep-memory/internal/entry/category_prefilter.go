package entry

import (
	"sort"
	"strings"
)

const (
	catBitHealth uint8 = 1 << iota
	catBitFinanceStrict
	catBitFinanceSoft
	catBitRelationships
	catBitEmotion
	catBitLegalID
	catBitLicai

	catBitAll = catBitHealth | catBitFinanceStrict | catBitFinanceSoft |
		catBitRelationships | catBitEmotion | catBitLegalID | catBitLicai
)

// acEdge is one sorted transition from a non-root Aho-Corasick state.
type acEdge struct {
	b    byte
	next uint16
}

type acNode struct {
	edges []acEdge
	fail  uint16
	mask  uint8
}

// payloadCatPrefilter is an immutable, ASCII-case-insensitive Aho-Corasick
// automaton compiled once at init. Each pattern is a guaranteed literal
// substring of one or more branches of the corresponding PayloadCategories
// regex, so if scan(t) returns a bitmask with bit k == 0, regex k is
// mathematically guaranteed not to match t.
type payloadCatPrefilter struct {
	rootNext [256]uint16
	nodes    []acNode
}

var catPrefilter = compilePayloadCatPrefilter()

func asciiLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func compilePayloadCatPrefilter() *payloadCatPrefilter {
	type patGroup struct {
		bit  uint8
		pats []string
	}
	groups := []patGroup{
		{
			bit: catBitHealth,
			pats: []string{
				"体检", "病历", "医学诊断", "临床诊断", "医生诊断", "医院确诊", "确诊为", "确诊病例", "病理诊断",
				"就诊", "复诊", "门诊", "看病", "住院", "手术", "吃药", "服药", "用药", "处方", "剂量", "药量",
				"药物副作用", "吃药副作用", "服药副作用", "不良反应", "过敏", "哮喘",
				"高血压", "糖尿病", "甲状腺", "肿瘤", "结节", "发烧", "咳嗽", "头痛", "胃痛", "胸闷", "心悸",
				"血压", "血糖", "血脂", "心率", "静息心率", "血氧",
				"hrv", "体脂率", "bmi", "体温", "睡眠障碍", "失眠", "睡不着", "打鼾", "呼吸暂停",
				"怀孕", "备孕", "产检", "流产", "疫苗", "看医生", "挂号", "理疗", "康复训练",
				"慢病", "慢性病", "痛风", "颈椎病", "腰椎", "近视手术", "牙科", "拔牙", "根管", "脂肪肝",
				"diagnos", "symptom", "prescription", "medication", "dosage",
				"blood pressure", "blood sugar", "cholesterol", "heart rate", "spo2",
				"lab result", "medical record", "hospitaliz", "surgery", "pregnan",
				"illness", "chronic disease", "insomnia", "allergy", "clinic", "doctor", "follow-up visit",
			},
		},
		{
			bit: catBitEmotion,
			pats: []string{
				"抑郁", "焦虑症", "重度焦虑", "持续焦虑", "严重焦虑", "惊恐发作", "恐慌", "心理咨询", "心理治疗",
				"精神内耗", "情绪低谷", "情绪崩溃", "崩溃大哭", "想哭", "绝望", "无助", "孤独感", "空虚",
				"自卑", "自我怀疑", "自我否定", "讨厌自己", "压力太大", "喘不过气",
				"情绪耗竭", "倦怠感", "心累", "难过", "伤心", "委屈", "痛苦", "失落", "内疚", "愧疚",
				"恐惧", "害怕失去", "创伤", "ptsd",
				"depress", "anxiety", "anxious", "panic attack", "therapy", "therapist", "psycholog",
				"mental health", "emotional", "burnout", "lonely", "loneliness", "grief", "trauma",
				"suicid", "doubt", "feel",
			},
		},
		{
			bit: catBitFinanceStrict,
			pats: []string{
				"工资", "薪资", "薪水", "年薪", "月薪", "底薪", "年终奖", "绩效奖金", "个人所得税", "个税",
				"退税", "报税", "房贷", "车贷", "按揭", "首付",
				"买房", "购房", "还贷", "贷款", "负债", "存款", "储蓄", "身家", "净资产", "家庭资产", "个人资产",
				"理财", "股票持仓", "基金持仓", "基金定投", "股票定投", "定投计划", "每月定投", "每周定投", "炒股",
				"信用卡账", "还款日", "个人账单", "银行卡", "工资入账", "资金入账", "款项入账", "汇款入账",
				"银行入账", "货款入账", "到账", "转账", "汇款", "扣款", "股权激励", "期权归属", "股票期权",
				"salary", "annual income", "paycheck", "payslip", "stub", "bonus", "mortgage",
				"down payment", "net worth", "personal ", "bank ", "credit card ",
				"wire transfer", "direct deposit", "minimum payment", "401k", "ira", "rsu", "vest", "tax return",
			},
		},
		{
			bit: catBitFinanceSoft,
			pats: []string{
				"账户余额", "可用额度", "信用卡", "账单", "balance", "statement ",
			},
		},
		{
			bit: catBitRelationships,
			pats: []string{
				"配偶", "伴侣", "老婆", "老公", "妻子", "丈夫", "女友", "男友", "女朋友", "男朋友",
				"谈对象", "处对象", "找对象", "未婚妻", "未婚夫",
				"前任", "前妻", "前夫", "前女友", "前男友", "恋爱", "谈恋爱", "相亲",
				"约会对象", "初次约会", "浪漫约会", "结婚", "婚姻", "离婚", "分手", "冷战",
				"家庭矛盾", "婆媳", "父母", "爸爸", "妈妈", "父亲", "母亲", "岳父", "岳母",
				"公公", "婆婆", "儿子", "女儿", "孩子", "宝宝", "家人", "亲戚", "闺蜜", "死党",
				"spouse", "partner", "wife", "husband", "girlfriend", "boyfriend", "fianc", "ex-",
				"marriage", "divorce", "breakup", "dating", "romance", "parents", "mother", "father",
				"daughter", "son", "kids", "children", "family conflict", "in-laws",
			},
		},
		{
			bit: catBitLegalID,
			pats: []string{
				"身份证", "护照", "签证", "驾驶证", "驾照", "户口本", "户口簿", "迁户口", "落户",
				"户籍证明", "户籍信息", "居住证", "绿卡", "社保号", "医保卡号", "税号",
				"美国工卡", "ead工卡", "实体工卡", "工卡审批", "工卡办理", "ead", "居留许可",
				"私人合同", "购房合同", "租房合同", "劳动仲裁", "诉讼", "起诉", "成为被告", "列为被告",
				"起诉被告", "原告方", "被告方", "民事诉讼", "刑事诉讼", "官司", "律师函", "仲裁",
				"判决书", "离婚协议", "遗嘱",
				"passport", "visa", "green card", "driver", "social security", "ssn",
				"national id", "id card", "tax id", "lawsuit", "litigation", "sued",
				"arbitration", "court order", "subpoena", "legal dispute", "prenup",
			},
		},
		{
			bit:  catBitLicai,
			pats: []string{"理财"},
		},
	}

	nodes := make([]acNode, 1, 2048)

	findEdge := func(state uint16, b byte) (uint16, bool) {
		for _, e := range nodes[state].edges {
			if e.b == b {
				return e.next, true
			}
		}
		return 0, false
	}
	addEdge := func(state uint16, b byte, next uint16) {
		nodes[state].edges = append(nodes[state].edges, acEdge{b: b, next: next})
	}

	for _, g := range groups {
		for _, p := range g.pats {
			if p == "" {
				continue
			}
			cur := uint16(0)
			for i := 0; i < len(p); i++ {
				b := asciiLowerByte(p[i])
				if nxt, ok := findEdge(cur, b); ok {
					cur = nxt
					continue
				}
				nxt := uint16(len(nodes))
				nodes = append(nodes, acNode{})
				addEdge(cur, b, nxt)
				cur = nxt
			}
			nodes[cur].mask |= g.bit
		}
	}

	// Sort edges per node for deterministic lookup.
	for i := range nodes {
		if len(nodes[i].edges) > 1 {
			sort.Slice(nodes[i].edges, func(a, b int) bool {
				return nodes[i].edges[a].b < nodes[i].edges[b].b
			})
		}
	}

	// Build Aho-Corasick failure links via BFS.
	pf := &payloadCatPrefilter{nodes: nodes}
	queue := make([]uint16, 0, len(nodes))
	for _, e := range nodes[0].edges {
		pf.rootNext[e.b] = e.next
		nodes[e.next].fail = 0
		queue = append(queue, e.next)
	}
	for head := 0; head < len(queue); head++ {
		u := queue[head]
		for _, e := range nodes[u].edges {
			v := e.next
			f := nodes[u].fail
			for f != 0 {
				if nxt, ok := findEdge(f, e.b); ok {
					f = nxt
					break
				}
				f = nodes[f].fail
			}
			if f == 0 {
				f = pf.rootNext[e.b]
			}
			nodes[v].fail = f
			nodes[v].mask |= nodes[f].mask
			queue = append(queue, v)
		}
	}
	pf.nodes = nodes
	return pf
}

func (pf *payloadCatPrefilter) step(state uint16, b byte) uint16 {
	for state != 0 {
		edges := pf.nodes[state].edges
		if len(edges) <= 6 {
			for i := range edges {
				if edges[i].b == b {
					return edges[i].next
				}
				if edges[i].b > b {
					break
				}
			}
		} else {
			lo, hi := 0, len(edges)
			for lo < hi {
				mid := int(uint(lo+hi) >> 1)
				if edges[mid].b < b {
					lo = mid + 1
				} else {
					hi = mid
				}
			}
			if lo < len(edges) && edges[lo].b == b {
				return edges[lo].next
			}
		}
		state = pf.nodes[state].fail
	}
	return pf.rootNext[b]
}

// scan returns a bitmask of category regexes that may match s. Any unset bit
// guarantees the corresponding regex cannot match s. Falls back to catBitAll
// if s contains Unicode characters (U+017F long s, U+212A Kelvin sign) that
// RE2 (?i) folds onto ASCII letters.
func (pf *payloadCatPrefilter) scan(s string) uint8 {
	var state uint16
	var mask uint8
	n := len(s)
	for i := 0; i < n; i++ {
		b := s[i]
		// Guard Unicode (?i) ASCII-folding edge cases:
		//   U+017F (ſ) = 0xC5 0xBF -> folds to 's'/'S'
		//   U+212A (K) = 0xE2 0x84 0xAA -> folds to 'k'/'K'
		if b == 0xC5 && i+1 < n && s[i+1] == 0xBF {
			return catBitAll
		}
		if b == 0xE2 && i+2 < n && s[i+1] == 0x84 && s[i+2] == 0xAA {
			return catBitAll
		}
		lb := asciiLowerByte(b)
		if state == 0 {
			state = pf.rootNext[lb]
		} else {
			state = pf.step(state, lb)
		}
		if state != 0 {
			if m := pf.nodes[state].mask; m != 0 {
				mask |= m
				if mask == catBitAll {
					return catBitAll
				}
			}
		}
	}
	return mask
}

// payloadCategoriesRegexOnly preserves the exact unprefiltered regex
// evaluation for differential equivalence testing against PayloadCategories.
func payloadCategoriesRegexOnly(facet Facet, texts ...string) []string {
	matched := map[string]bool{}
	for _, raw := range texts {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		ft := crossWordLicaiRe.ReplaceAllString(t, "${1}理 财")
		if payloadHealthRe.MatchString(t) {
			if !(apiQuotaCtxRe.MatchString(t) && !clinicalHealthRe.MatchString(t)) {
				matched[CatHealth] = true
			}
		}
		if payloadFinanceStrictRe.MatchString(ft) ||
			(payloadFinanceSoftRe.MatchString(ft) && !(IsWorkMethodFacet(facet) && (payloadEngCostCtxRe.MatchString(ft) || payloadWorkVerifyCtxRe.MatchString(ft)))) {
			matched[CatFinance] = true
		}
		if payloadRelationshipsRe.MatchString(t) {
			if !(fictionContextRe.MatchString(t) && !selfFamilyExplicitRe.MatchString(t)) {
				matched[CatRelationships] = true
			}
		}
		if payloadEmotionRe.MatchString(t) {
			matched[CatEmotion] = true
		}
		if payloadLegalIDRe.MatchString(t) {
			matched[CatLegalID] = true
		}
	}
	if len(matched) == 0 {
		return nil
	}
	out := make([]string, 0, len(matched))
	for _, name := range CategoryNames {
		if matched[name] {
			out = append(out, name)
		}
	}
	return out
}
