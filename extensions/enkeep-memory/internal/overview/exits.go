package overview

import (
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Exit projection: used L1 principles and collaboration contracts go to the hub through the
// extension's own memory source, memory.entries, beside the curated entries; the connector and the memory source keep
// their ids.
//
//   - a pattern with no category and no restricted space: "ov:pattern:<id>", rank 950–985 by its spread when recalled,
//     and a candidate for the three-bucket standing set with its Score and L1 metadata (memsrc decides whether it
//     stands, never the maker);
//   - one resting on any categorised evidence or said in a space: "ov:cat:<category>:<id>", never standing, rank 900,
//     with every category and the space, for the hub to grade by scene.
const (
	rankTop           = 985
	rankBottom        = 950
	rankRunbookTop    = 940
	rankRunbookBottom = 840
	rankCat           = 900
)

// genericRuleTypes name no specific occasion and do not trigger the per-group 20% cap in the contract bucket.
var genericRuleTypes = map[string]bool{"": true, "correction": true, "preference": true, "纠正": true}

// independentQuotes returns the pattern's distinct normalised user quote count, falling back to SourcesCount for
// older states written before UniqueQuotes was recorded.
func independentQuotes(p *Pattern) int {
	if p.UniqueQuotes > 0 {
		return p.UniqueQuotes
	}
	return p.SourcesCount
}

// Score ranks a used L1 pattern within its standing bucket by multi-dimensional leverage:
//   - Hard contract:     80 + min(20, viol*4) + min(24, scenes*6) + min(16, quotes*2) + owned(12+min(18,cov*3)) + check(6);
//     capped at 70 when confined to a single scene and not user-owned (keeps narrow incidents in entity recall).
//   - Regular contract:  lifecycle(core:30 / scoped:24) + min(24, scenes*6) + min(20, quotes*2) + min(16, weeks*4)
//   - owned(15+min(15,cov*3)); single-scene non-owned capped at 70.
//   - Principle:         lifecycle(core:30 / scoped:26) + min(25, scenes*5) + min(20, weeks*4) + min(15, quotes*2)
//   - hasPolesOrException(10) + owned(18) + decisionOrAttention(8) + judgementOrWorkflow(6)
func Score(p *Pattern) int {
	if p == nil || !p.Used() {
		return 0
	}
	quotes := independentQuotes(p)
	weeks := len(p.ActiveWeeks)
	cov := len(p.CoveredIDs)
	owned := cov > 0
	if p.IsProfileCore() {
		s := 110 + min(20, p.ScenesCount*5) + min(15, weeks*3) + min(10, quotes*2)
		if owned {
			s += 15
		}
		return s
	}
	if p.IsOpsRunbook() {
		s := 40 + min(20, p.ScenesCount*5) + min(20, quotes*3)
		if owned {
			s += 10
		}
		return s
	}
	if p.IsContract() {
		if p.Hard {
			s := 80 + min(20, p.ViolationCount*4) + min(24, p.ScenesCount*6) + min(16, quotes*2)
			if owned {
				s += 12 + min(18, cov*3)
			}
			if p.Polarity == PolarityCheck {
				s += 6
			}
			if p.ScenesCount <= 1 && !owned {
				s = min(s, 70)
			}
			return s
		}
		base := 24
		if p.Lifecycle == Core {
			base = 30
		}
		s := base + min(24, p.ScenesCount*6) + min(20, quotes*2) + min(16, weeks*4)
		if owned {
			s += 15 + min(15, cov*3)
		}
		if p.ScenesCount <= 1 && !owned {
			s = min(s, 70)
		}
		return s
	}
	base := 26
	if p.Lifecycle == Core {
		base = 30
	}
	bonus := 0
	if poleText(p.Poles) != "" || strings.TrimSpace(p.Exception) != "" {
		bonus += 10
	}
	if owned {
		bonus += 18
	}
	if p.Dimension == "decision" || p.Dimension == "attention" {
		bonus += 8
	}
	if p.Facet == string(entry.Judgement) || p.Facet == string(entry.Workflow) {
		bonus += 6
	}
	return base + min(25, p.ScenesCount*5) + min(20, weeks*4) + min(15, quotes*2) + bonus
}

// facetLabel names a facet in the entry's text, so a pattern read alone says which side of the user it is about.
var facetLabel = map[string]string{
	string(entry.Interaction): "和 AI 打交道",
	string(entry.Tools):       "AI 和工具",
	string(entry.Judgement):   "默认判断",
	string(entry.Workflow):    "做事方式",
	string(entry.World):       "人、项目和事实",
	string(entry.Persona):     "关于用户",
}

// suffixOf returns the boundary suffix ("（两端：…）" or "（例外：…）") for p, or "" if none applies or if the exception
// merely repeats p.Text.
func suffixOf(p *Pattern) string {
	if ends := poleText(p.Poles); ends != "" {
		return "（两端：" + ends + "）"
	}
	x := strings.TrimSpace(p.Exception)
	if x == "" {
		return ""
	}
	body := strings.TrimSpace(p.Text)
	if strings.Contains(body, x) || norm.Jaccard(body, x) >= 0.45 || norm.Overlap(body, x) >= 0.55 {
		return ""
	}
	if qb, qx := norm.Q(body), norm.Q(x); qx != "" && strings.Contains(qb, qx) {
		return ""
	}
	return "（例外：" + x + "）"
}

// Text is a pattern as one line the assistant can act on (for recall and UI). A pattern whose evidence goes both ways
// says both ends, each with when it holds (Poles), not "X unless W".
func Text(p *Pattern) string {
	return "跨事模式（" + facetLabel[p.Facet] + "）：" + strings.TrimSpace(p.Text) + suffixOf(p)
}

// polesRestate is how much of a pattern's statement its two ends already say (bigram overlap) for the standing line
// to carry the ends alone.
const polesRestate = 0.5

// StandingParts are a pattern's standing line in its compact form, body and suffix: both ends as "A时→X；B时→Y" with no
// "（两端：…）" wrapper; when the statement only sums up its two ends (polesRestate), the ends alone are the line, so
// the room goes to the content and not to saying it twice. A pattern without ends keeps its statement and exception.
func StandingParts(p *Pattern) (body, suffix string) {
	body = strings.TrimSpace(p.Text)
	ends := compactPoles(p.Poles)
	if ends == "" {
		return body, suffixOf(p)
	}
	if norm.Overlap(body, ends) >= polesRestate || norm.Contains(ends, body) {
		return ends + "。", ""
	}
	return strings.TrimRight(body, "。.") + "：" + ends + "。", ""
}

// compactPoles is both ends of a pattern as "A时→X；B时→Y"; "" unless there are two.
func compactPoles(ps []Pole) string {
	var parts []string
	for _, p := range ps {
		w, c := strings.TrimSpace(p.When), strings.TrimRight(strings.TrimSpace(p.Choice), "。.")
		if w == "" || c == "" {
			continue
		}
		parts = append(parts, strings.TrimSuffix(w, "时")+"时→"+c)
	}
	if len(parts) < 2 {
		return ""
	}
	return strings.Join(parts[:2], "；")
}

// poleText is both ends of a pattern, "在 A 时 X；在 B 时 Y"; "" unless there are two.
func poleText(ps []Pole) string {
	var parts []string
	for _, p := range ps {
		w, c := strings.TrimSpace(p.When), strings.TrimSpace(p.Choice)
		if w == "" || c == "" {
			continue
		}
		parts = append(parts, strings.TrimSuffix(w, "时")+"时，"+c)
	}
	if len(parts) < 2 {
		return ""
	}
	return strings.Join(parts[:2], "；")
}

// contractGroup returns "<facet>:<normalized rule_type>" for a contract's non-generic occasion/type, or "".
func contractGroup(p *Pattern) string {
	if !p.IsContract() {
		return ""
	}
	rt := strings.ToLower(strings.TrimSpace(p.RuleType))
	if genericRuleTypes[rt] {
		return ""
	}
	q := norm.Q(p.RuleType)
	if q == "" {
		return ""
	}
	return p.Facet + ":" + q
}

// patternIdent matches high-specificity ASCII tool, command, host, service, or repo names inside an L1 pattern text
// (e.g. task_plan, agent_start, todo_complete, a host or service name) so on-demand recall and decisions_query
// can reach non-standing L1 contracts and principles by concrete tool/entity tags.
var patternIdent = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_.-]{2,}`)

var patternIdentStop = map[string]bool{
	"the": true, "and": true, "for": true, "not": true, "all": true, "true": true, "false": true,
	"ttl": true, "api": true, "cli": true, "url": true, "pdf": true, "json": true, "md": true,
}

type patternOccasionRule struct {
	cues []string
	tags []string
}

var patternOccasions = []patternOccasionRule{
	{cues: []string{"派活", "派发", "派 Agent", "主管", "task_plan", "agent_start", "agent_send", "conversation_send"}, tags: []string{"派活", "dispatch"}},
	{cues: []string{"汇报", "交付", "结论", "摘要", "进展", "耗时", "时间戳"}, tags: []string{"汇报", "report"}},
	{cues: []string{"提问", "追问", "请示", "确认", "待定", "选项", "大白话", "授权卡", "卡片"}, tags: []string{"提问", "ask"}},
	{cues: []string{"开工", "执行", "plan mode", "大纲", "框架", "方案"}, tags: []string{"开工", "task"}},
	{cues: []string{"验收", "核实", "核对", "源头", "门禁", "测试", "编译"}, tags: []string{"验收", "门禁"}},
	{cues: []string{"排期", "估时间", "工期", "估计交付"}, tags: []string{"排期", "估时间"}},
	{cues: []string{"密钥", "凭据", "token", "密码管理器", "password manager", "secret_env"}, tags: []string{"密钥", "凭据"}},
	{cues: []string{"配置", "升级", "回滚", "镜像", "备份"}, tags: []string{"配置", "升级"}},
	{cues: []string{"待办", "todo_complete", "STATE.md"}, tags: []string{"待办"}},
	{cues: []string{"飞书", "云文档", "多维表格"}, tags: []string{"飞书"}},
	{cues: []string{"评审", "质疑", "分歧", "独立判断"}, tags: []string{"评审", "review"}},
}

// EnrichSubjects builds up to memsrc.MaxSubjects recallable subjects for an L1 pattern by preserving its existing
// Subjects and deterministically adding high-specificity tool/entity identifiers and occasion words present in its
// text/exception. This keeps the ~60 non-standing L1 contracts and principles reachable via decisions_query and
// contextual recall without re-running L1 models.
func EnrichSubjects(p *Pattern) []string {
	if p == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(out) >= memsrc.MaxSubjects {
			return
		}
		k := strings.ToLower(s)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, s)
	}
	for _, s := range p.Subjects {
		add(s)
	}
	src := strings.TrimSpace(p.Text) + " " + strings.TrimSpace(p.Exception)
	for _, m := range patternIdent.FindAllString(src, -1) {
		m = strings.Trim(m, ".-_")
		if len(m) < 3 || patternIdentStop[strings.ToLower(m)] {
			continue
		}
		hasLetter := false
		for i := 0; i < len(m); i++ {
			if (m[i] >= 'a' && m[i] <= 'z') || (m[i] >= 'A' && m[i] <= 'Z') {
				hasLetter = true
				break
			}
		}
		if !hasLetter {
			continue
		}
		add(m)
	}
	low := strings.ToLower(src)
	for _, r := range patternOccasions {
		for _, cue := range r.cues {
			if strings.Contains(low, strings.ToLower(cue)) {
				for _, tag := range r.tags {
					add(tag)
				}
				break
			}
		}
	}
	if p.Facet == string(entry.Tools) {
		add("工具")
		add("tool")
	}
	return out
}

// patternIsUntrustedAgentOnly reports whether p (when backed by live entries in st) rests exclusively on
// untrusted coding/dispatched/meta-dev agent evidence as determined by
// entry.IsUntrustedAgentOnly. Patterns backed by SessionDirectHuman or direct self-statements pass.
func patternIsUntrustedAgentOnly(st *store.State, p *Pattern) bool {
	if st == nil || p == nil || len(p.EvidenceIDs) == 0 {
		return false
	}
	if p.Facet != string(entry.Persona) && !p.IsProfileCore() {
		return false
	}
	liveBacked := 0
	for _, id := range p.EvidenceIDs {
		e := st.Entries[id]
		if e == nil || !e.Live() {
			continue
		}
		liveBacked++
		if !st.EntryIsUntrustedAgentOnly(e) {
			return false
		}
	}
	return liveBacked > 0
}

// exitIsGuardrailExempt reports whether p is an explicit v0.5 anti-misread guardrail eligible for Band 1A [界]
// (ov:guardrail:*, memsrc.BucketGuardrail) and exempt from non-user sensitive-category eviction.
func exitIsGuardrailExempt(st *store.State, p *Pattern) bool {
	if p == nil {
		return false
	}
	flagged := strings.EqualFold(strings.TrimSpace(p.RuleType), entry.LedgerKindGuardrail) ||
		strings.EqualFold(strings.TrimSpace(p.Dimension), entry.PortraitDimGuardrails)
	if !flagged && st != nil {
		for _, id := range p.EvidenceIDs {
			if e := st.Entries[id]; e != nil && e.Live() && entry.IsGuardrailExempt(e) {
				flagged = true
				break
			}
		}
	}
	if !flagged {
		return false
	}
	return entry.CanExemptGuardrail(&entry.Entry{
		Facet:           entry.Facet(p.Facet),
		Type:            entry.LedgerKindGuardrail,
		Text:            p.Text,
		Exception:       p.Exception,
		GuardrailExempt: true,
	})
}

// expandedCoveredIDs builds the complete L1 semantic coverage set for p:
// p.CoveredIDs + p.EvidenceIDs + live member L0 IDs of class/abstract evidence entries when st is provided.
func expandedCoveredIDs(st *store.State, p *Pattern) []string {
	if p == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range p.CoveredIDs {
		add(id)
	}
	for _, id := range p.EvidenceIDs {
		add(id)
		if st != nil {
			if e := st.Entries[id]; e != nil && e.Live() {
				for _, mid := range e.Members {
					if m := st.Entries[mid]; m != nil {
						if m.Live() {
							add(mid)
						}
					} else if ms := st.MemberSummaryOf(e); ms != nil && !slices.Contains(ms.DeadMembers, mid) {
						add(mid)
					}
				}
			}
		}
	}
	return out
}

// Exits are the patterns as memory.entries entries, each with its last evidence day, score, L1 metadata,
// semantic coverage IDs, and guardrail-exemption flags for the four-section standing compiler.
func Exits(s *State) []memsrc.Extra {
	return ExitsWithState(nil, s)
}

// ExitsWithState is Exits with live L0 state awareness: enforces entry.IsUntrustedAgentOnly on persona/profile-core
// patterns, propagates GuardrailExempt from backing L0 entries, and expands CoveredIDs across live class members.
func ExitsWithState(st *store.State, s *State) []memsrc.Extra {
	if s == nil {
		return nil
	}
	var out []memsrc.Extra
	for _, p := range s.Sorted(func(p *Pattern) bool { return p.Used() }) {
		if patternIsUntrustedAgentOnly(st, p) {
			continue
		}
		hex := strings.TrimPrefix(p.ID, "ov:")
		x := memsrc.Entry{Text: clip(Text(p), memsrc.MaxText), Facet: p.Facet, Status: "active", Subjects: EnrichSubjects(p)}
		kind := ""
		l1Kind := ""
		guardExempt, boundaryProfileExempt := exitExemptions(st, p)
		if guardExempt {
			// Pure anti-misread guardrail: exempt from sensitive-category eviction and routed to Band 1A [界].
			x.ID = "ov:guardrail:" + hex
			x.Rank = rankTop
			kind = entry.KindRules
			l1Kind = memsrc.BucketGuardrail
		} else if !boundaryProfileExempt && (len(p.Categories) > 0 || p.OriginSpace != "") {
			cat := "space"
			if len(p.Categories) > 0 {
				cat = p.Categories[0]
			}
			x.ID = "ov:cat:" + cat + ":" + hex
			x.Categories = p.Categories[:min(len(p.Categories), memsrc.MaxCats)]
			x.OriginSpace = p.OriginSpace
			x.Rank = rankCat
		} else if p.IsOpsRunbook() || patternIsOpsRunbook(p) {
			// Class C ops_runbook: never enters global standing (kind="" / l1Kind=""), stays high-rank (840-940)
			// in on-demand recall with enriched tool/host/command Subjects.
			x.ID = "ov:runbook:" + hex
			x.Rank = min(rankRunbookTop, rankRunbookBottom+p.ScenesCount*p.SourcesCount*4)
			kind = ""
			l1Kind = ""
		} else if p.IsProfileCore() {
			x.ID = "ov:profile:" + hex
			x.Rank = rankTop
			kind = entry.KindUnderstanding
			l1Kind = memsrc.BucketProfile
		} else {
			x.ID = "ov:pattern:" + hex
			x.Rank = min(rankTop, rankBottom+p.ScenesCount*p.SourcesCount/2)
			kind = entry.KindOfFacet(p.Facet)
			if p.IsContract() {
				l1Kind = memsrc.BucketContract
			} else {
				l1Kind = memsrc.BucketPrinciple
			}
		}
		body, suffix := StandingParts(p)
		out = append(out, memsrc.Extra{
			Entry:           x,
			Last:            p.LastEvidence,
			Score:           Score(p),
			Kind:            kind,
			Evidence:        slices.Clone(p.EvidenceIDs),
			L1Kind:          l1Kind,
			Hard:            p.Hard,
			Polarity:        p.Polarity,
			Dimension:       p.Dimension,
			Group:           contractGroup(p),
			Quotes:          independentQuotes(p),
			Body:            body,
			Suffix:          suffix,
			CoveredIDs:      expandedCoveredIDs(st, p),
			ViolationCount:  p.ViolationCount,
			GuardrailExempt: guardExempt || boundaryProfileExempt,
		})
	}
	return out
}

// Exit classes of a used pattern, as ExitsWithState routes it (v0.7 single-source migration input).
const (
	ExitClassUntrusted = "untrusted" // never exported (agent-only persona evidence)
	ExitClassGuardrail = "guardrail" // pure anti-misread guardrail ([界], ov:guardrail:)
	ExitClassSensitive = "sensitive" // sensitive category or space: recall only (ov:cat:)
	ExitClassRunbook   = "runbook"   // ops runbook: recall only (ov:runbook:)
	ExitClassProfile   = "profile"   // profile core ([画], ov:profile:)
	ExitClassContract  = "contract"  // collaboration contract ([契]/[硬], ov:pattern:)
	ExitClassPrinciple = "principle" // cross-event principle ([原], ov:pattern:)
)

// ExitClass returns how ExitsWithState routes p, or "" when p is not used.
func ExitClass(st *store.State, p *Pattern) string {
	if p == nil || !p.Used() {
		return ""
	}
	if patternIsUntrustedAgentOnly(st, p) {
		return ExitClassUntrusted
	}
	guardExempt, boundaryProfileExempt := exitExemptions(st, p)
	switch {
	case guardExempt:
		return ExitClassGuardrail
	case !boundaryProfileExempt && (len(p.Categories) > 0 || p.OriginSpace != ""):
		return ExitClassSensitive
	case p.IsOpsRunbook() || patternIsOpsRunbook(p):
		return ExitClassRunbook
	case p.IsProfileCore():
		return ExitClassProfile
	case p.IsContract():
		return ExitClassContract
	default:
		return ExitClassPrinciple
	}
}

// ExitID is the memory.entries ID ExitsWithState gives p ("" when p is not exported).
func ExitID(st *store.State, p *Pattern) string {
	hex := strings.TrimPrefix(p.ID, "ov:")
	switch ExitClass(st, p) {
	case ExitClassGuardrail:
		return "ov:guardrail:" + hex
	case ExitClassSensitive:
		cat := "space"
		if len(p.Categories) > 0 {
			cat = p.Categories[0]
		}
		return "ov:cat:" + cat + ":" + hex
	case ExitClassRunbook:
		return "ov:runbook:" + hex
	case ExitClassProfile:
		return "ov:profile:" + hex
	case ExitClassContract, ExitClassPrinciple:
		return "ov:pattern:" + hex
	}
	return ""
}

// ExitsRecallOnly is ExitsWithState for single-source recall-only mode: every used pattern stays in
// on-demand recall with its rank, subjects and coverage, but none is a standing candidate (Kind "" and no L1 kind), so
// Band 3 and every other band take the overview's content only through the ledger and the portrait.
func ExitsRecallOnly(st *store.State, s *State) []memsrc.Extra {
	out := ExitsWithState(st, s)
	for i := range out {
		out[i].Kind = ""
		out[i].L1Kind = ""
		out[i].Hard = false
	}
	return out
}

// exitMode is the configured applicability_merge for the exits, set by the
// app from its folded mode (a configured on arrives as shadow); the
// environment override still wins (resolveApplicabilityMerge, which runs an
// on from the environment as shadow).
var exitMode atomic.Value

// SetExitApplicabilityMerge records the configured applicability_merge for the
// exits.
func SetExitApplicabilityMerge(mode string) {
	exitMode.Store(NormalizeApplicabilityMerge(mode))
}

func exitApplicabilityMerge() string {
	v, _ := exitMode.Load().(string)
	return resolveApplicabilityMerge(v)
}

// exitExemptions are the pure-guardrail and boundary-profile exemptions of a
// used pattern. Under on the model-given RuleType takes no part: they are
// judged on a copy without it, by the payload and the backing entries (with no
// state, no entry can grant them). Off and shadow are the legacy calls.
func exitExemptions(st *store.State, p *Pattern) (guard, boundary bool) {
	if exitApplicabilityMerge() == ApplicabilityMergeOn {
		cp := *p
		cp.RuleType = ""
		p = &cp
	}
	guard = exitIsGuardrailExempt(st, p)
	boundary = !guard && patternIsGuardrailExempt(st, p)
	return guard, boundary
}
