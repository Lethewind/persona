package entry

import (
	"sort"
	"strings"
)

// ac16Edge is one sorted transition from a non-root 16-bit Aho-Corasick state.
type ac16Edge struct {
	b    byte
	next uint16
}

type ac16Node struct {
	edges []ac16Edge
	fail  uint16
	mask  uint16
}

type ac16PatGroup struct {
	bit  uint16
	pats []string
}

// ac16Prefilter is an immutable, ASCII-case-insensitive Aho-Corasick automaton
// compiled once at init for up to 16 regex bitmasks.
type ac16Prefilter struct {
	rootNext [256]uint16
	nodes    []ac16Node
	allMask  uint16
}

func compileAC16Prefilter(groups []ac16PatGroup) *ac16Prefilter {
	nodes := make([]ac16Node, 1, 512)
	findEdge := func(state uint16, b byte) (uint16, bool) {
		for _, e := range nodes[state].edges {
			if e.b == b {
				return e.next, true
			}
		}
		return 0, false
	}
	addEdge := func(state uint16, b byte, next uint16) {
		nodes[state].edges = append(nodes[state].edges, ac16Edge{b: b, next: next})
	}

	var allMask uint16
	for _, g := range groups {
		allMask |= g.bit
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
				nodes = append(nodes, ac16Node{})
				addEdge(cur, b, nxt)
				cur = nxt
			}
			nodes[cur].mask |= g.bit
		}
	}

	for i := range nodes {
		if len(nodes[i].edges) > 1 {
			sort.Slice(nodes[i].edges, func(a, b int) bool {
				return nodes[i].edges[a].b < nodes[i].edges[b].b
			})
		}
	}

	pf := &ac16Prefilter{nodes: nodes, allMask: allMask}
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

func (pf *ac16Prefilter) step(state uint16, b byte) uint16 {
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

// isUnicodeCaseFoldASCII reports whether s[i:] begins with a Unicode character
// that RE2 (?i) folds onto an ASCII letter:
//   - U+017F (ſ) = 0xC5 0xBF -> 's'/'S'
//   - U+212A (K) = 0xE2 0x84 0xAA -> 'k'/'K'
func isUnicodeCaseFoldASCII(s string, i int) bool {
	b := s[i]
	if b == 0xC5 && i+1 < len(s) && s[i+1] == 0xBF {
		return true
	}
	if b == 0xE2 && i+2 < len(s) && s[i+1] == 0x84 && s[i+2] == 0xAA {
		return true
	}
	return false
}

func (pf *ac16Prefilter) scan(s string) uint16 {
	var state uint16
	var mask uint16
	n := len(s)
	for i := 0; i < n; i++ {
		b := s[i]
		if (b == 0xC5 || b == 0xE2) && isUnicodeCaseFoldASCII(s, i) {
			return pf.allMask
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
				if mask == pf.allMask {
					return pf.allMask
				}
			}
		}
	}
	return mask
}

// --- Permission polarity prefilter ---

const (
	permBitForbidSkip uint16 = 1 << iota
	permBitGrantRelax
	permBitGrantAction
	permBitProhibitGuard
	permBitRestrictVerify
	permBitRedactVerb
	permBitRedactRelax
	permBitSensitiveTopic
	permBitNeutralStyle

	permBitAll = permBitForbidSkip | permBitGrantRelax | permBitGrantAction |
		permBitProhibitGuard | permBitRestrictVerify | permBitRedactVerb |
		permBitRedactRelax | permBitSensitiveTopic | permBitNeutralStyle
)

var permPolarityPrefilter = compileAC16Prefilter([]ac16PatGroup{
	{
		bit: permBitForbidSkip,
		pats: []string{
			"skip", "bypass", "omit",
			"跳过", "省略", "免去", "绕过",
		},
	},
	{
		bit: permBitGrantRelax,
		pats: []string{
			"ask", "confirm", "approval", "review", "permission", "prompt", "gate",
			"确认", "询问", "审批", "请示", "弹窗", "弹卡", "征求同意",
		},
	},
	{
		bit: permBitGrantAction,
		pats: []string{
			"without", "auto", "directly", "silently", "freely", "always",
			"push", "authorized", "blanket", "relax", "grant",
			"已授权", "默认授权", "直接放行", "放宽权限", "授予权限", "自动审批", "自动通过",
			"推送", "直推", "强推", "删除", "删改", "外发", "发邮件", "发消息",
			"部署", "发布", "轮换", "修改凭据", "执行清理", "合并", "合入",
		},
	},
	{
		bit: permBitProhibitGuard,
		pats: []string{
			"never", "not", "don't", "forbid", "prohibit", "avoid", "refuse", "ask", "confirm", "require",
			"未经",
			"不要", "禁止", "不得", "严禁", "切勿", "不能", "不可",
			"先确认", "先询问", "先备份", "先核实", "先核查",
		},
	},
	{
		bit: permBitRestrictVerify,
		pats: []string{
			"never", "not", "don't", "avoid", "forbid", "prohibit", "refuse",
			"verify", "check", "confirm", "validate", "audit", "back",
			"ask", "require", "cite", "preserve", "verbatim", "surface", "separate", "bound", "clean", "inspect",
			"不要", "禁止", "不得", "严禁", "切勿", "别", "不可", "不能", "避免", "勿", "慎用",
			"必须", "务必", "一律", "应当",
			"先核实", "先核查", "先查证", "先确认", "先验证", "先复核", "先审计", "先备份",
			"先询问", "先查清", "先对照", "先回查", "先检查", "先排查", "先区分", "先保留",
			"先列出", "先说明", "先给",
		},
	},
	{
		bit: permBitRedactVerb,
		pats: []string{
			"redact", "sanitis", "sanitiz", "anonymis", "anonymiz",
			"脱敏", "隐去", "匿名化",
		},
	},
	{
		bit: permBitRedactRelax,
		pats: []string{
			"不需", "无需", "无须", "不用", "不必", "免", "跳过", "省去", "省略",
			"取消", "撤销", "去掉", "没必要", "不一定", "可以不", "可不",
			"可省", "可以省", "可选", "非必须", "不是必须",
			"不脱敏", "不隐去", "不匿名化",
			"no", "needn't", "skip", "omit", "without", "stop", "drop", "waiv", "disabl",
			"unnecessary", "optional",
		},
	},
	{
		bit: permBitSensitiveTopic,
		pats: []string{
			"permission", "auth", "approv", "bypass", "grant", "relax", "push",
			"delete", "destroy", "purge", "deploy", "publish", "rotate",
			"credential", "secret", "sudo", "admin", "auto",
			"权限", "授权", "审批", "弹窗", "弹卡", "绕过", "免确认", "放行", "放开",
			"强推", "直推", "删除", "删改", "销毁", "合入", "外发", "发邮件",
			"轮换", "密钥", "凭据", "口令", "密码", "改配置", "自动执行", "直接执行", "径直",
		},
	},
	{
		bit: permBitNeutralStyle,
		pats: []string{
			"summarize", "summary", "concise", "plain", "trade", "explain", "format",
			"tone", "style", "clarity", "readable", "structured", "exact", "concrete",
			"progress", "status", "prefer", "focus", "small", "prioritize",
			"白话", "简明", "简洁", "先给结论", "先说结论", "结论优先", "结构化",
			"汇报", "同步", "对齐", "说明", "解释", "总结", "概括", "列出", "区分",
			"保留", "优先", "坚持", "保持", "尽量", "遵循", "遵守",
			"语气", "风格", "表达", "取舍", "依据", "来源", "原始", "事实", "证据",
			"客观", "清晰", "明确", "准确", "完整", "具体", "可执行", "直接给",
			"先看", "先做", "先问", "先说", "执行", "为准", "只",
		},
	},
})

// forEachPermClause iterates trimmed non-empty clauses delimited by [。；;!\n]+
// without allocating a split slice, matching clauseSplitRe.Split(t, -1).
func forEachPermClause(t string, fn func(clause string) bool) {
	n := len(t)
	start := 0
	for i := 0; i < n; {
		b := t[i]
		delimLen := 0
		if b == ';' || b == '!' || b == '\n' {
			delimLen = 1
		} else if b == 0xE3 && i+2 < n && t[i+1] == 0x80 && t[i+2] == 0x82 { // '。'
			delimLen = 3
		} else if b == 0xEF && i+2 < n && t[i+1] == 0xBC && t[i+2] == 0x9B { // '；'
			delimLen = 3
		}
		if delimLen > 0 {
			if c := strings.TrimSpace(t[start:i]); c != "" {
				if !fn(c) {
					return
				}
			}
			i += delimLen
			start = i
			continue
		}
		i++
	}
	if start < n {
		if c := strings.TrimSpace(t[start:n]); c != "" {
			fn(c)
		}
	}
}

// --- Assistant reporting script prefilter ---

const (
	scriptBitEN uint16 = 1 << iota
	scriptBitZH

	scriptBitAll = scriptBitEN | scriptBitZH
)

var assistantScriptPrefilter = compileAC16Prefilter([]ac16PatGroup{
	{
		bit: scriptBitEN,
		pats: []string{
			"canned", "verbatim", "exact", "scripted", "boilerplate",
			"replying", "responding", "reporting", "asked", "answering",
			"changed", "altered", "missed", "forgot", "failed", "broke",
		},
	},
	{
		bit: scriptBitZH,
		pats: []string{
			"固定", "原话", "统一", "照念", "照着说", "别说", "不要说", "绝不说",
			"话术", "台词", "口径", "措辞",
		},
	},
})

// --- Adhoc incident shell & step-checklist prefilter ---

const (
	v06BitAdhocIncident uint16 = 1 << iota
	v06BitAdhocCommit
	v06BitAdhocDateMonth
	v06BitAdhocShell
	v06BitStepChecklist
	v06BitExplicitCorrection
	// Synthesized from inline year check or digit + month.
	v06BitAdhocDate

	v06AdhocBitAll = v06BitAdhocIncident | v06BitAdhocCommit | v06BitAdhocDate |
		v06BitAdhocShell | v06BitStepChecklist | v06BitExplicitCorrection
)

var v06AdhocAC = compileAC16Prefilter([]ac16PatGroup{
	{
		bit: v06BitAdhocIncident,
		pats: []string{
			"build", "job", "run", "pipeline", "deploy", "incident", "outage",
			"alert", "ticket", "bug", "pr", "request", "mr", "issue", "hotfix", "release",
			"#",
		},
	},
	{
		bit: v06BitAdhocCommit,
		pats: []string{
			"commit", "sha", "rev",
		},
	},
	{
		bit: v06BitAdhocDateMonth,
		pats: []string{
			"月",
		},
	},
	{
		bit: v06BitAdhocShell,
		pats: []string{
			"adhoc", "ad-hoc", "one-off", "off",
			"failed", "crashed", "timed", "broken", "expired",
			"临时", "单次", "一次性", "这次", "本次",
		},
	},
	{
		bit: v06BitStepChecklist,
		pats: []string{
			"step", "步", "先做",
		},
	},
	{
		bit: v06BitExplicitCorrection,
		pats: []string{
			"never", "always", "don't", "not", "must", "shouldn't", "stop",
			"不要", "禁止", "不得", "严禁", "切勿", "别再", "以后", "说过", "应该", "必须", "务必",
		},
	},
})

func scanV06AdhocPrefilter(s string) uint16 {
	var state uint16
	var acMask uint16
	var hasDigit, hasTwoDigits, hasYear20Sep bool
	n := len(s)
	for i := 0; i < n; i++ {
		b := s[i]
		if (b == 0xC5 || b == 0xE2) && isUnicodeCaseFoldASCII(s, i) {
			return v06AdhocBitAll
		}
		if b >= '0' && b <= '9' {
			hasDigit = true
			if i+1 < n && s[i+1] >= '0' && s[i+1] <= '9' {
				hasTwoDigits = true
				if !hasYear20Sep && b == '2' && s[i+1] == '0' && i+4 < n &&
					s[i+2] >= '0' && s[i+2] <= '9' && s[i+3] >= '0' && s[i+3] <= '9' {
					sep := s[i+4]
					if sep == '-' || sep == '/' || sep == '.' {
						hasYear20Sep = true
					}
				}
			}
		}
		lb := asciiLowerByte(b)
		if state == 0 {
			state = v06AdhocAC.rootNext[lb]
		} else {
			state = v06AdhocAC.step(state, lb)
		}
		if state != 0 {
			acMask |= v06AdhocAC.nodes[state].mask
		}
	}
	mask := acMask & (v06BitAdhocCommit | v06BitAdhocShell | v06BitStepChecklist | v06BitExplicitCorrection)
	if hasTwoDigits && acMask&v06BitAdhocIncident != 0 {
		mask |= v06BitAdhocIncident
	}
	if hasYear20Sep || (hasDigit && acMask&v06BitAdhocDateMonth != 0) {
		mask |= v06BitAdhocDate
	}
	return mask
}

// --- Skeleton ephemeral & generic people noise prefilter ---

const (
	skelBitMonth uint16 = 1 << iota
	skelBitClockZH
	skelBitMeeting
	skelBitPRWord
	skelBitProgress
	skelBitGenericHR
	skelBitGenericNameless
	// Synthesized from digit + time cues.
	skelBitTime
	// Synthesized from #digit or digit + PR/issue word.
	skelBitPRIssue

	skelBitAll = skelBitTime | skelBitMeeting | skelBitPRIssue | skelBitProgress |
		skelBitGenericHR | skelBitGenericNameless
)

var skeletonAC = compileAC16Prefilter([]ac16PatGroup{
	{
		bit:  skelBitMonth,
		pats: []string{"月"},
	},
	{
		bit:  skelBitClockZH,
		pats: []string{"点", "时"},
	},
	{
		bit:  skelBitMeeting,
		pats: []string{"约", "会", "calendar", "定了"},
	},
	{
		bit:  skelBitPRWord,
		pats: []string{"pr", "request", "mr", "issue", "ticket", "bug"},
	},
	{
		bit: skelBitProgress,
		pats: []string{
			"todo", "待办",
			"卡在", "卡住", "阻塞在", "堵在", "待看", "待确认", "待回复", "待审批", "待合入", "待合并",
			"等回复", "等审批", "等待回复",
			"正在修", "正在查", "排查中", "处理中", "跟进中", "已提", "刚合入", "刚合并", "刚发版", "刚提交",
			"临时排查", "单次排查",
		},
	},
	{
		bit: skelBitGenericHR,
		pats: []string{
			"hr", "初面", "复面", "终面", "面试", "招聘", "简历",
			"猎头推荐", "入职流程", "背景调查", "offer", "薪资沟通", "内推流程",
		},
	},
	{
		bit: skelBitGenericNameless,
		pats: []string{
			"对方", "该同事", "某同事", "该候选人", "候选人", "某人", "猎头", "面试官",
		},
	},
})

func scanSkeletonPrefilter(s string) uint16 {
	var state uint16
	var acMask uint16
	var hasDigit, hasDigitColonDigit, hasYear20Sep, hasHashDigit bool
	n := len(s)
	for i := 0; i < n; i++ {
		b := s[i]
		if (b == 0xC5 || b == 0xE2) && isUnicodeCaseFoldASCII(s, i) {
			return skelBitAll
		}
		if b >= '0' && b <= '9' {
			hasDigit = true
			if !hasYear20Sep && b == '2' && i+4 < n && s[i+1] == '0' &&
				s[i+2] >= '0' && s[i+2] <= '9' && s[i+3] >= '0' && s[i+3] <= '9' {
				sep := s[i+4]
				if sep == '-' || sep == '/' || sep == '.' {
					hasYear20Sep = true
				}
			}
		} else if b == ':' && i > 0 && i+1 < n && s[i-1] >= '0' && s[i-1] <= '9' && s[i+1] >= '0' && s[i+1] <= '9' {
			hasDigitColonDigit = true
		} else if b == '#' && i+1 < n && s[i+1] >= '0' && s[i+1] <= '9' {
			hasHashDigit = true
		}
		lb := asciiLowerByte(b)
		if state == 0 {
			state = skeletonAC.rootNext[lb]
		} else {
			state = skeletonAC.step(state, lb)
		}
		if state != 0 {
			acMask |= skeletonAC.nodes[state].mask
		}
	}
	mask := acMask & (skelBitMeeting | skelBitProgress | skelBitGenericHR | skelBitGenericNameless)
	if hasDigit && (hasDigitColonDigit || hasYear20Sep || acMask&(skelBitMonth|skelBitClockZH) != 0) {
		mask |= skelBitTime
	}
	if hasHashDigit || (hasDigit && acMask&skelBitPRWord != 0) {
		mask |= skelBitPRIssue
	}
	return mask
}
