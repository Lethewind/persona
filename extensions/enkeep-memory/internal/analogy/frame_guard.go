package analogy

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// SourceContext carries provenance and privacy inputs used by deterministic
// Frame guards to block health-domain leakage, hard-constraint stripping,
// boilerplate rationales, de-entitization leaks, and private keywords.
type SourceContext struct {
	PositionID          string
	PositionDomain      string
	PositionTopic       string
	PositionProposition string
	PositionCondition   string
	OriginSpace         string
	OriginProjects      []string
	Entities            []string
	ForbiddenNames      []string
	OriginMonth         string
	SourceRefs          []string
	PrimedBy            string
	PrivateKeywords     []string
}

// SourceContextFromFrame builds a minimal SourceContext from an already
// persisted Frame so read-only audits can re-verify deterministic invariants.
func SourceContextFromFrame(f Frame) SourceContext {
	return SourceContext{
		PositionID:     f.PositionID,
		PositionDomain: f.Domain,
		OriginSpace:    f.OriginSpace,
		OriginProjects: slices.Clone(f.OriginProjects),
		OriginMonth:    f.OriginMonth,
		SourceRefs:     slices.Clone(f.SourceRefs),
		PrimedBy:       f.PrimedBy,
	}
}

// GuardOutcome is the deterministic result of GuardFrame.
type GuardOutcome struct {
	Accepted    bool
	Frame       Frame
	Reason      RejectReason
	Details     string
	LinkedSlots int
}

// GuardFrame validates and normalizes a candidate Frame through all
// deterministic quality, de-entitization, hard-constraint, privacy, and
// domain-wall gates.
func GuardFrame(cand Frame, src SourceContext) GuardOutcome {
	// 1. Strict domain hard wall: health is 100% forbidden on both source and output.
	if IsHealthDomain(src.PositionDomain) || IsHealthDomain(cand.Domain) {
		return GuardOutcome{
			Reason:  RejectHealthDomain,
			Details: "health domain is strictly blocked from analogy frames",
		}
	}
	dom := NormalizeAllowedDomain(cand.Domain)
	if dom == "" {
		return GuardOutcome{
			Reason:  RejectInvalidDomain,
			Details: fmt.Sprintf("domain %q must be work or life", cand.Domain),
		}
	}

	// Normalize core text fields.
	out := cand.Clone()
	out.Domain = dom
	if out.PositionID == "" {
		out.PositionID = strings.TrimSpace(src.PositionID)
	}
	if out.OriginSpace == "" {
		out.OriginSpace = strings.TrimSpace(src.OriginSpace)
	}
	if len(out.OriginProjects) == 0 && len(src.OriginProjects) > 0 {
		out.OriginProjects = cleanUniqueStrings(src.OriginProjects, 8)
	} else {
		out.OriginProjects = cleanUniqueStrings(out.OriginProjects, 8)
	}
	if out.OriginMonth == "" {
		out.OriginMonth = extractMonth(src.OriginMonth, out.CreatedAt, out.UpdatedAt)
	}
	if len(out.SourceRefs) == 0 && len(src.SourceRefs) > 0 {
		out.SourceRefs = cleanUniqueStrings(src.SourceRefs, 32)
	} else {
		out.SourceRefs = cleanUniqueStrings(out.SourceRefs, 32)
	}
	if out.PrimedBy == "" {
		out.PrimedBy = strings.TrimSpace(src.PrimedBy)
	}

	out.Actors = cleanUniqueStrings(out.Actors, 6)
	out.TensionA = collapseSpaces(out.TensionA)
	out.TensionB = collapseSpaces(out.TensionB)
	out.BindingConstraint = collapseSpaces(out.BindingConstraint)
	out.Move = collapseSpaces(out.Move)
	out.Because = collapseSpaces(out.Because)
	out.WouldFlipIf = collapseSpaces(out.WouldFlipIf)
	out.Outcome = NormalizeOutcome(out.Outcome)
	out.Status = NormalizeFrameStatus(out.Status)
	out.Soft = NormalizeSoftFeatures(out.Soft)

	// 2. Privacy keyword defense-in-depth before any further acceptance.
	if len(src.PrivateKeywords) > 0 && FrameMatchesPrivacyKeywords(out, src.PrivateKeywords) {
		return GuardOutcome{
			Reason:  RejectPrivacyKeyword,
			Details: "frame matched configured private keywords",
		}
	}

	// 3. Required structural slots check.
	if len(out.Actors) == 0 ||
		out.TensionA == "" ||
		out.TensionB == "" ||
		out.Move == "" ||
		out.Because == "" ||
		out.WouldFlipIf == "" {
		return GuardOutcome{
			Reason:  RejectMissingRequiredSlot,
			Details: "actors, tension_a, tension_b, move, because, and would_flip_if are all required",
		}
	}
	if strings.EqualFold(out.TensionA, out.TensionB) {
		return GuardOutcome{
			Reason:  RejectMissingRequiredSlot,
			Details: "tension_a and tension_b must represent distinct competing poles",
		}
	}

	// 4. Hard-constraint preservation check.
	if isPlaceholderConstraint(out.BindingConstraint) {
		return GuardOutcome{
			Reason:  RejectMissingHardConstraint,
			Details: "binding_constraint must state a concrete constraint rather than empty/placeholder text",
		}
	}
	srcHardCats := detectHardConstraintCategories(src.PositionProposition + " " + src.PositionCondition + " " + src.PositionTopic)
	if len(srcHardCats) > 0 {
		frameHardCats := detectHardConstraintCategories(out.BindingConstraint)
		if !hasCategoryOverlap(srcHardCats, frameHardCats) {
			return GuardOutcome{
				Reason:  RejectMissingHardConstraint,
				Details: "source physical/regulatory/irreversible hard constraint was dropped from binding_constraint",
			}
		}
	}

	// 5. Anti-boilerplate check:
	//    (a) reject generic platitudes ("limited resources so focus", etc.);
	//    (b) require `because` to explicitly link >= 2 distinct actor/constraint slots.
	if isBoilerplatePhrase(out.Because) {
		return GuardOutcome{
			Reason:  RejectBoilerplate,
			Details: "because matches generic boilerplate rationale",
		}
	}
	linkedSlots := countLinkedActorOrConstraintSlots(out.Because, out.Actors, out.BindingConstraint)
	if linkedSlots < 2 {
		return GuardOutcome{
			Reason:      RejectBoilerplate,
			Details:     fmt.Sprintf("because explicitly links only %d actor/constraint slot(s); minimum is 2", linkedSlots),
			LinkedSlots: linkedSlots,
		}
	}

	// 6. Build/clamp CompactSummary before entity-leak scan so CompactSummary is scanned too.
	out.CompactSummary = collapseSpaces(out.CompactSummary)
	if out.CompactSummary == "" {
		out.CompactSummary = out.TensionA + " vs " + out.TensionB + " -> " + out.Move
	}
	out.CompactSummary = TruncateUTF8Bytes(out.CompactSummary, MaxCompactSummaryBytes)

	// 7. De-entitization leak scan across all structural fields (including soft.tension_terms).
	if leakedField, leakedTerm := detectEntityLeak(out, src); leakedTerm != "" {
		return GuardOutcome{
			Reason:  RejectEntityLeak,
			Details: fmt.Sprintf("source entity leaked into %s", leakedField),
		}
	}

	// 8. Assign deterministic FrameID if missing.
	if strings.TrimSpace(out.FrameID) == "" {
		out.FrameID = DeterministicFrameID(out)
	}

	return GuardOutcome{
		Accepted:    true,
		Frame:       out,
		Reason:      RejectNone,
		LinkedSlots: linkedSlots,
	}
}

// FrameMatchesPrivacyKeywords checks every textual field of f against privateKeywords.
func FrameMatchesPrivacyKeywords(f Frame, privateKeywords []string) bool {
	if len(privateKeywords) == 0 {
		return false
	}
	fields := []string{
		f.OriginSpace,
		f.TensionA,
		f.TensionB,
		f.BindingConstraint,
		f.Move,
		f.Because,
		f.WouldFlipIf,
		f.CompactSummary,
	}
	for _, s := range fields {
		if s != "" && triage.PrivateLine(s, privateKeywords) {
			return true
		}
	}
	for _, list := range [][]string{f.OriginProjects, f.Actors, f.Soft.TensionTerms} {
		for _, item := range list {
			if item != "" && triage.PrivateLine(item, privateKeywords) {
				return true
			}
		}
	}
	return false
}

// boilerplatePatterns holds generic platitudes that explain nothing about the
// specific decision's roles or constraints.
var boilerplatePatterns = []string{
	"limited resources so focus",
	"resources are limited so focus",
	"resources are limited",
	"focus on what matters",
	"focus on top priorities",
	"focus on priorities",
	"weigh the pros and cons",
	"balance pros and cons",
	"balance short term and long term",
	"balance short-term and long-term",
	"depends on the situation",
	"case by case",
	"do more with less",
	"maximize value",
	"optimize roi",
	"reduce cost and increase efficiency",
	"best practices",
	"资源有限所以聚焦",
	"资源有限因此聚焦",
	"资源有限要聚焦",
	"资源有限需要聚焦",
	"因为资源有限",
	"权衡利弊",
	"综合考虑",
	"统筹兼顾",
	"降本增效",
	"具体问题具体分析",
	"根据实际情况",
	"平衡短期和长期",
	"先易后难",
	"以结果为导向",
}

func isBoilerplatePhrase(because string) bool {
	norm := strings.ToLower(collapseSpaces(because))
	if utf8.RuneCountInString(norm) < 12 {
		return true
	}
	for _, pat := range boilerplatePatterns {
		if strings.Contains(norm, pat) {
			return true
		}
	}
	// Catch split Chinese boilerplate: "资源有限" + "聚焦" in a short generic sentence.
	if strings.Contains(norm, "资源有限") && strings.Contains(norm, "聚焦") && utf8.RuneCountInString(norm) < 40 {
		return true
	}
	if strings.Contains(norm, "limited resource") && strings.Contains(norm, "focus") && utf8.RuneCountInString(norm) < 90 {
		return true
	}
	return false
}

var placeholderConstraints = map[string]bool{
	"":              true,
	"none":          true,
	"n/a":           true,
	"na":            true,
	"null":          true,
	"nil":           true,
	"-":             true,
	"unknown":       true,
	"tbd":           true,
	"general":       true,
	"no constraint": true,
	"无":             true,
	"无约束":           true,
	"暂无":            true,
	"没有":            true,
}

func isPlaceholderConstraint(s string) bool {
	norm := strings.ToLower(strings.TrimSpace(s))
	if placeholderConstraints[norm] {
		return true
	}
	return utf8.RuneCountInString(norm) < 4
}

// hardConstraintCategories groups physical, regulatory, contractual, and
// irreversibility constraint markers so GuardFrame verifies they are not washed out.
var hardConstraintCategories = map[string][]string{
	"regulatory": {
		"regulatory", "regulator", "compliance", "statutory", "legal", "law",
		"audit", "gdpr", "hipaa", "soc2", "license", "licensing", "jurisdiction",
		"privacy law", "data residency", "监管", "合规", "法定", "法务", "审计", "牌照", "数据出境",
	},
	"irreversible": {
		"irreversible", "one-way", "one way", "cannot undo", "cannot roll back",
		"no rollback", "lock-in", "lock in", "permanent", "destruct", "point of no return",
		"不可逆", "无法回滚", "不可撤销", "单向门", "永久锁定",
	},
	"physical": {
		"physical", "hardware", "bandwidth", "latency", "thermal", "memory limit",
		"cgroup", "oom", "disk", "capacity ceiling", "power budget", "speed of light",
		"物理", "硬件", "带宽", "内存上限", "算力上限", "容量上限",
	},
	"contractual": {
		"contractual", "contract", "sla", "penalty", "escrow", "warranty", "fiduciary",
		"binding agreement", "契约", "合同", "违约金", "服务协议",
	},
}

func detectHardConstraintCategories(text string) map[string]bool {
	lower := strings.ToLower(text)
	var hits map[string]bool
	for cat, cues := range hardConstraintCategories {
		for _, cue := range cues {
			if containsCue(lower, cue) {
				if hits == nil {
					hits = make(map[string]bool)
				}
				hits[cat] = true
				break
			}
		}
	}
	return hits
}

func hasCategoryOverlap(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

// slotStopwords lists ultra-generic function/filler words excluded when
// checking whether `because` explicitly links a Frame's actor/constraint slots.
var slotStopwords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true,
	"that": true, "this": true, "into": true, "onto": true, "over": true,
	"under": true, "have": true, "has": true, "will": true, "must": true,
	"should": true, "would": true, "could": true, "only": true, "also": true,
	"very": true, "more": true, "less": true, "most": true, "some": true,
	"each": true, "both": true, "when": true, "where": true, "what": true,
	"which": true, "while": true, "than": true, "then": true, "they": true,
	"them": true, "their": true, "there": true, "here": true, "just": true,
	"role": true, "party": true, "side": true, "main": true, "hard": true,
	"soft": true, "high": true, "low": true, "good": true, "make": true,
	"keep": true, "need": true, "want": true, "work": true, "life": true,
	"because": true, "since": true, "therefore": true, "cannot": true,
	"limit": true, "limited": true, "resource": true, "focus": true,
	"constraint": true, "binding": true,
}

var cjkStopwords = map[string]bool{
	"因为": true, "所以": true, "因此": true, "由于": true, "需要": true,
	"应该": true, "必须": true, "可以": true, "不能": true, "无法": true,
	"资源": true, "有限": true, "聚焦": true, "约束": true, "限制": true,
	"角色": true, "方面": true, "问题": true, "情况": true, "方式": true,
}

// countLinkedActorOrConstraintSlots counts how many distinct slots (each actor
// in Actors plus BindingConstraint) are explicitly referenced in because using
// distinct matched tokens so a single actor phrase repeated inside
// BindingConstraint can never be double-counted as two linked slots.
func countLinkedActorOrConstraintSlots(because string, actors []string, bindingConstraint string) int {
	becauseNorm := strings.ToLower(collapseSpaces(because))
	becauseTokens := extractSlotTokens(becauseNorm)
	if len(becauseTokens) == 0 {
		return 0
	}

	actorTokensUnion := make(map[string]bool)
	slotTokenSets := make([]map[string]bool, 0, len(actors)+1)
	for _, a := range actors {
		t := strings.ToLower(collapseSpaces(a))
		if t == "" {
			continue
		}
		toks := extractSlotTokens(t)
		for tok := range toks {
			actorTokensUnion[tok] = true
		}
		slotTokenSets = append(slotTokenSets, toks)
	}
	if bc := strings.ToLower(collapseSpaces(bindingConstraint)); bc != "" {
		rawBC := extractSlotTokens(bc)
		// Strip tokens already owned by actor labels so referencing a single actor
		// mentioned in BindingConstraint does not double-count as linking the constraint.
		bcDistinct := make(map[string]bool, len(rawBC))
		for tok := range rawBC {
			if !actorTokensUnion[tok] {
				bcDistinct[tok] = true
			}
		}
		if len(bcDistinct) > 0 {
			slotTokenSets = append(slotTokenSets, bcDistinct)
		} else {
			slotTokenSets = append(slotTokenSets, rawBC)
		}
	}

	// Build bipartite adjacency: slot index -> canonical matched token keys in `because`.
	slotMatches := make([][]string, len(slotTokenSets))
	for i, toks := range slotTokenSets {
		seenKey := make(map[string]bool)
		for tok := range toks {
			for _, matched := range matchTokensInBecause(tok, becauseTokens) {
				if !seenKey[matched] {
					seenKey[matched] = true
					slotMatches[i] = append(slotMatches[i], matched)
				}
			}
		}
	}

	// Maximum bipartite matching (Kuhn's algorithm; <=7 slots, microseconds).
	assigned := make(map[string]int)
	var dfs func(slotIdx int, visited map[string]bool) bool
	dfs = func(slotIdx int, visited map[string]bool) bool {
		for _, tok := range slotMatches[slotIdx] {
			if visited[tok] {
				continue
			}
			visited[tok] = true
			prev, taken := assigned[tok]
			if !taken || dfs(prev, visited) {
				assigned[tok] = slotIdx
				return true
			}
		}
		return false
	}

	linked := 0
	for i := range slotMatches {
		if len(slotMatches[i]) == 0 {
			continue
		}
		if dfs(i, make(map[string]bool)) {
			linked++
		}
	}
	return linked
}

func matchTokensInBecause(tok string, becauseTokens map[string]bool) []string {
	var out []string
	if becauseTokens[tok] {
		out = append(out, tok)
	}
	if isASCIIToken(tok) && len(tok) >= 5 {
		for bt := range becauseTokens {
			if bt != tok && isASCIIToken(bt) && len(bt) >= 5 && sharedPrefixLen(tok, bt) >= 5 {
				out = append(out, bt)
			}
		}
	}
	return out
}

func extractSlotTokens(s string) map[string]bool {
	out := make(map[string]bool)
	var asciiBuf []rune
	var cjkBuf []rune

	flushASCII := func() {
		if len(asciiBuf) == 0 {
			return
		}
		tok := stemASCII(strings.ToLower(string(asciiBuf)))
		asciiBuf = asciiBuf[:0]
		if len(tok) >= 3 && !slotStopwords[tok] {
			out[tok] = true
		}
	}
	flushCJK := func() {
		if len(cjkBuf) < 2 {
			cjkBuf = cjkBuf[:0]
			return
		}
		// Emit 2-rune CJK bigrams for resilient substring matching.
		for i := 0; i+1 < len(cjkBuf); i++ {
			bg := string(cjkBuf[i : i+2])
			if !cjkStopwords[bg] {
				out[bg] = true
			}
		}
		cjkBuf = cjkBuf[:0]
	}

	for _, r := range s {
		switch {
		case r <= unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			flushCJK()
			asciiBuf = append(asciiBuf, r)
		case unicode.Is(unicode.Han, r):
			flushASCII()
			cjkBuf = append(cjkBuf, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return out
}

func stemASCII(tok string) string {
	switch {
	case len(tok) > 5 && strings.HasSuffix(tok, "ies"):
		return tok[:len(tok)-3] + "y"
	case len(tok) > 5 && strings.HasSuffix(tok, "ing"):
		return tok[:len(tok)-3]
	case len(tok) > 4 && strings.HasSuffix(tok, "es") &&
		(strings.HasSuffix(tok, "ses") || strings.HasSuffix(tok, "xes") || strings.HasSuffix(tok, "ches") || strings.HasSuffix(tok, "shes")):
		return tok[:len(tok)-2]
	case len(tok) > 4 && strings.HasSuffix(tok, "s") && !strings.HasSuffix(tok, "ss"):
		return tok[:len(tok)-1]
	default:
		return tok
	}
}

func isASCIIToken(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > unicode.MaxASCII {
			return false
		}
	}
	return len(s) > 0
}

func sharedPrefixLen(a, b string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

// genericSpaceNames are domain/default space labels that should not trigger false
// positive entity-leak rejections when appearing in structural prose.
var genericSpaceNames = map[string]bool{
	"work": true, "life": true, "general": true, "default": true,
	"personal": true, "home": true, "main": true, "global": true,
}

// genericProjectSuffixes are broad generic nouns that may legally appear as role
// or system terms when stripped from a prefix like "proj-core".
var genericProjectSuffixes = map[string]bool{
	"core": true, "main": true, "ops": true, "data": true, "base": true,
	"prod": true, "test": true, "beta": true, "infra": true, "auth": true,
	"sync": true, "edge": true, "docs": true, "chat": true, "mail": true,
	"user": true, "team": true, "work": true, "life": true, "plan": true,
}

func hasForbiddenIdentifierToken(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "@") ||
		strings.Contains(lower, "://") ||
		strings.HasPrefix(lower, "person:") ||
		strings.HasPrefix(lower, "user:") ||
		strings.HasPrefix(lower, "proj-") ||
		strings.Contains(lower, " proj-")
}

// detectEntityLeak scans structural Frame fields (including soft.tension_terms)
// for literal source project names, entity/person names, or explicit handle/URI
// identifiers.
func detectEntityLeak(f Frame, src SourceContext) (fieldName, leakedTerm string) {
	// Reject explicit handles, emails, or source ID prefixes in Actors and TensionTerms.
	for _, actor := range f.Actors {
		if hasForbiddenIdentifierToken(actor) {
			return "actors", actor
		}
	}
	for _, term := range f.Soft.TensionTerms {
		if hasForbiddenIdentifierToken(term) {
			return "soft.tension_terms", term
		}
	}

	forbidden := buildForbiddenEntityList(f, src)
	if len(forbidden) == 0 {
		return "", ""
	}

	checks := []struct {
		name string
		text string
	}{
		{"actors", strings.Join(f.Actors, " | ")},
		{"tension_a", f.TensionA},
		{"tension_b", f.TensionB},
		{"binding_constraint", f.BindingConstraint},
		{"move", f.Move},
		{"because", f.Because},
		{"would_flip_if", f.WouldFlipIf},
		{"compact_summary", f.CompactSummary},
		{"soft.tension_terms", strings.Join(f.Soft.TensionTerms, " | ")},
	}

	for _, c := range checks {
		if c.text == "" {
			continue
		}
		lower := strings.ToLower(c.text)
		for _, term := range forbidden {
			if containsCue(lower, term) {
				return c.name, term
			}
		}
	}
	return "", ""
}

func buildForbiddenEntityList(f Frame, src SourceContext) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(raw string, allowSpaceGeneric bool) {
		t := strings.ToLower(strings.TrimSpace(raw))
		if utf8.RuneCountInString(t) < 2 {
			return
		}
		if allowSpaceGeneric && genericSpaceNames[t] {
			return
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
		// For prefixed identifiers like "proj-orion", "project orion", "team-falcon",
		// also block the standalone proper codename ("orion", "falcon") unless generic.
		for _, pfx := range []string{"proj-", "proj_", "project ", "project-", "team-", "team ", "client-", "client ", "org-", "app-"} {
			if strings.HasPrefix(t, pfx) {
				rest := strings.TrimSpace(strings.TrimPrefix(t, pfx))
				if utf8.RuneCountInString(rest) >= 4 && !genericProjectSuffixes[rest] && !seen[rest] {
					seen[rest] = true
					out = append(out, rest)
				}
			}
		}
	}

	for _, p := range src.OriginProjects {
		add(p, false)
	}
	for _, p := range f.OriginProjects {
		add(p, false)
	}
	for _, e := range src.Entities {
		add(e, false)
	}
	for _, n := range src.ForbiddenNames {
		add(n, false)
	}
	if src.OriginSpace != "" && utf8.RuneCountInString(strings.TrimSpace(src.OriginSpace)) >= 3 {
		add(src.OriginSpace, true)
	}
	if f.OriginSpace != "" && utf8.RuneCountInString(strings.TrimSpace(f.OriginSpace)) >= 3 {
		add(f.OriginSpace, true)
	}
	return out
}

// containsCue matches cue inside lowerText using word boundaries for ASCII
// alphanumeric edges and direct substring matching for CJK / non-ASCII text.
func containsCue(lowerText, lowerCue string) bool {
	if lowerText == "" || lowerCue == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(lowerCue)
	last, _ := utf8.DecodeLastRuneInString(lowerCue)
	needLeftBoundary := first <= unicode.MaxASCII && (unicode.IsLetter(first) || unicode.IsDigit(first))
	needRightBoundary := last <= unicode.MaxASCII && (unicode.IsLetter(last) || unicode.IsDigit(last))

	start := 0
	for {
		idx := strings.Index(lowerText[start:], lowerCue)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(lowerCue)

		leftOK := true
		if needLeftBoundary && pos > 0 {
			prev, _ := utf8.DecodeLastRuneInString(lowerText[:pos])
			if prev <= unicode.MaxASCII && (unicode.IsLetter(prev) || unicode.IsDigit(prev)) {
				leftOK = false
			}
		}
		rightOK := true
		if needRightBoundary && end < len(lowerText) {
			next, _ := utf8.DecodeRuneInString(lowerText[end:])
			if next <= unicode.MaxASCII && (unicode.IsLetter(next) || unicode.IsDigit(next)) {
				rightOK = false
			}
		}
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}
