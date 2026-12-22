package ledger

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	ApplicabilityMergeOff        = "off"
	ApplicabilityMergeShadow     = "shadow"
	ApplicabilityMergeOn         = "on"
	ApplicabilityMergeEnv        = "ENKEEP_APPLICABILITY_MERGE"
	ApplicabilityMergeShadowFile = "applicability-merge-shadow-ledger.jsonl"

	PeriodicEvidenceFile    = "periodic-evidence.jsonl"
	PeriodicSuggestionsFile = "periodic-suggestions.jsonl"
	SourceTierPeriodic      = "periodic"

	maxPeriodicProvenance = 20
)

var ledgerApplicabilityMergeOnCoercedCount atomic.Int64

// ApplicabilityMergeOnCoercedCount returns how many times an environment
// variable value of "on" was downgraded to "shadow" in ledger.
func ApplicabilityMergeOnCoercedCount() int64 {
	return ledgerApplicabilityMergeOnCoercedCount.Load()
}

// NormalizeApplicabilityMerge canonicalizes raw mode strings. "on" is preserved
// here so internal callers and unit tests passing MapOptions.ApplicabilityMerge
// directly can exercise the "on" branch; external environment overrides coerce
// "on" to "shadow" in resolveApplicabilityMerge (and app-level config loading
// clamps configured "on" to "shadow").
func NormalizeApplicabilityMerge(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ApplicabilityMergeShadow:
		return ApplicabilityMergeShadow
	case ApplicabilityMergeOn:
		return ApplicabilityMergeOn
	default:
		return ApplicabilityMergeOff
	}
}

func resolveApplicabilityMerge(configured string) string {
	if env := strings.TrimSpace(os.Getenv(ApplicabilityMergeEnv)); env != "" {
		switch strings.ToLower(env) {
		case ApplicabilityMergeShadow:
			return ApplicabilityMergeShadow
		case ApplicabilityMergeOn:
			ledgerApplicabilityMergeOnCoercedCount.Add(1)
			return ApplicabilityMergeShadow
		default:
			return ApplicabilityMergeOff
		}
	}
	return NormalizeApplicabilityMerge(configured)
}

// LedgerShadowSnapshot is one append-only per-run snapshot line in
// applicability-merge-shadow-ledger.jsonl (content-free: rule IDs, counts, and
// byte deltas only; never read-modify-written across runs or packages).
type LedgerShadowSnapshot struct {
	Timestamp                   string   `json:"timestamp"`
	Kind                        string   `json:"kind"` // "map_offline" | "map_model"
	FallbackToFullRuleIDs       []string `json:"fallback_to_full_rule_ids,omitempty"`
	CompactsConditionsPreserved int      `json:"compacts_conditions_preserved"`
	FallbackBytesDelta          int      `json:"fallback_bytes_delta"`
	SemanticMergeTargetIDs      []string `json:"semantic_merge_target_ids,omitempty"`
	SemanticMergesDeferred      int      `json:"semantic_merges_deferred,omitempty"`
}

type ledgerShadowCollector struct {
	kind           string
	fallbackDeltas map[string]int
	deferredMerges map[string]bool
}

func newLedgerShadowCollector(kind string) *ledgerShadowCollector {
	return &ledgerShadowCollector{
		kind:           kind,
		fallbackDeltas: map[string]int{},
		deferredMerges: map[string]bool{},
	}
}

func (lc *ledgerShadowCollector) recordFallback(ruleID, legacy, scoped string) {
	if lc == nil || legacy == scoped {
		return
	}
	if ruleID == "" {
		ruleID = "unknown"
	}
	lc.fallbackDeltas[ruleID] = len(scoped) - len(legacy)
}

func (lc *ledgerShadowCollector) recordDeferredMerge(keepID string) {
	if lc == nil || keepID == "" {
		return
	}
	lc.deferredMerges[keepID] = true
}

func (lc *ledgerShadowCollector) empty() bool {
	return lc == nil || (len(lc.fallbackDeltas) == 0 && len(lc.deferredMerges) == 0)
}

func (lc *ledgerShadowCollector) flush(dir string, now time.Time, logf func(string, ...any)) {
	if lc == nil || lc.empty() || strings.TrimSpace(dir) == "" {
		return
	}
	ruleIDs := make([]string, 0, len(lc.fallbackDeltas))
	bytesDelta := 0
	for id, delta := range lc.fallbackDeltas {
		ruleIDs = append(ruleIDs, id)
		bytesDelta += delta
	}
	sort.Strings(ruleIDs)
	mergeIDs := make([]string, 0, len(lc.deferredMerges))
	for id := range lc.deferredMerges {
		mergeIDs = append(mergeIDs, id)
	}
	sort.Strings(mergeIDs)
	snap := LedgerShadowSnapshot{
		Timestamp:                   now.UTC().Format(time.RFC3339),
		Kind:                        lc.kind,
		FallbackToFullRuleIDs:       ruleIDs,
		CompactsConditionsPreserved: len(ruleIDs),
		FallbackBytesDelta:          bytesDelta,
		SemanticMergeTargetIDs:      mergeIDs,
		SemanticMergesDeferred:      len(mergeIDs),
	}
	if err := appendLedgerSidecarJSONL(dir, ApplicabilityMergeShadowFile, snap); err != nil && logf != nil {
		logf("ledger: shadow snapshot write (%s): %v", ApplicabilityMergeShadowFile, err)
	}
}

// PeriodicCitation is the ledger-package copy of the structured provenance
// reference appended to periodic-evidence.jsonl / periodic-suggestions.jsonl.
type PeriodicCitation struct {
	EntryID   string `json:"entry_id,omitempty"`
	Source    string `json:"source,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Day       string `json:"day,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Space     string `json:"space,omitempty"`
	Era       string `json:"era,omitempty"`
}

type PeriodicEvidenceRecord struct {
	ID              string             `json:"id"`
	TargetID        string             `json:"target_id"`
	TargetKind      string             `json:"target_kind"`
	SourceTier      string             `json:"source_tier"`
	Pass            string             `json:"pass"`
	Period          string             `json:"period"`
	Day             string             `json:"day"`
	Action          string             `json:"action,omitempty"`
	Summary         string             `json:"summary"`
	MemberIDs       []string           `json:"member_ids,omitempty"`
	Provenance      []PeriodicCitation `json:"provenance,omitempty"`
	ProvenanceTotal int                `json:"provenance_total,omitempty"`
	EvidenceDigest  string             `json:"evidence_digest,omitempty"`
}

type PeriodicSuggestionRecord struct {
	ID              string             `json:"id"`
	TargetID        string             `json:"target_id"`
	TargetKind      string             `json:"target_kind"`
	SourceTier      string             `json:"source_tier"`
	Pass            string             `json:"pass"`
	Period          string             `json:"period"`
	Day             string             `json:"day"`
	Action          string             `json:"action"`
	RelatedIDs      []string           `json:"related_ids,omitempty"`
	Reason          string             `json:"reason,omitempty"`
	Provenance      []PeriodicCitation `json:"provenance,omitempty"`
	ProvenanceTotal int                `json:"provenance_total,omitempty"`
	EvidenceDigest  string             `json:"evidence_digest,omitempty"`
}

type ledgerPeriodicDedupState struct {
	size    int64
	modNano int64
	exists  bool
	keys    map[string]bool
}

var (
	ledgerPeriodicDedupMu    sync.Mutex
	ledgerPeriodicDedupCache = map[string]*ledgerPeriodicDedupState{}
)

func ledgerPeriodicRecordID(prefix string, parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return prefix + "-" + hex.EncodeToString(h.Sum(nil))[:12]
}

func ledgerPeriodicDigest(cites []PeriodicCitation, ids []string) string {
	h := sha256.New()
	sids := slices.Clone(ids)
	sort.Strings(sids)
	for _, id := range sids {
		h.Write([]byte("id:"))
		h.Write([]byte(id))
		h.Write([]byte{0})
	}
	for _, c := range cites {
		h.Write([]byte(c.EntryID))
		h.Write([]byte{1})
		h.Write([]byte(c.Source))
		h.Write([]byte{1})
		h.Write([]byte(c.Ref))
		h.Write([]byte{1})
		h.Write([]byte(c.Day))
		h.Write([]byte{1})
		h.Write([]byte(c.Workspace))
		h.Write([]byte{1})
		h.Write([]byte(c.Space))
		h.Write([]byte{1})
		h.Write([]byte(c.Era))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func appendLedgerSidecarJSONL(dir, name string, rec any) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(raw)
	_ = f.Chmod(0o600)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func loadLedgerDedupLocked(path string) *ledgerPeriodicDedupState {
	fi, statErr := os.Stat(path)
	exists := statErr == nil
	var size, modNano int64
	if exists {
		size = fi.Size()
		modNano = fi.ModTime().UnixNano()
	}
	if st, ok := ledgerPeriodicDedupCache[path]; ok && st.exists == exists && st.size == size && st.modNano == modNano {
		return st
	}
	m := map[string]bool{}
	if exists {
		f, err := os.Open(path)
		if err == nil {
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				var hdr struct {
					TargetID       string             `json:"target_id"`
					Action         string             `json:"action"`
					Summary        string             `json:"summary"`
					EvidenceDigest string             `json:"evidence_digest"`
					MemberIDs      []string           `json:"member_ids"`
					RelatedIDs     []string           `json:"related_ids"`
					Provenance     []PeriodicCitation `json:"provenance"`
				}
				if json.Unmarshal([]byte(line), &hdr) != nil {
					continue
				}
				act := hdr.Action
				if act == "" {
					act = hdr.Summary
				}
				dig := hdr.EvidenceDigest
				if dig == "" {
					ids := hdr.RelatedIDs
					if len(ids) == 0 {
						ids = hdr.MemberIDs
					}
					dig = ledgerPeriodicDigest(hdr.Provenance, ids)
				}
				m[hdr.TargetID+"\x00"+act+"\x00"+dig] = true
			}
			_ = f.Close()
		}
	}
	st := &ledgerPeriodicDedupState{size: size, modNano: modNano, exists: exists, keys: m}
	ledgerPeriodicDedupCache[path] = st
	return st
}

func appendLedgerDedupPeriodicJSONL(dir, name, targetID, action, digest string, rec any) (bool, error) {
	if strings.TrimSpace(dir) == "" {
		return false, nil
	}
	path := filepath.Join(dir, name)
	key := targetID + "\x00" + action + "\x00" + digest
	ledgerPeriodicDedupMu.Lock()
	defer ledgerPeriodicDedupMu.Unlock()
	st := loadLedgerDedupLocked(path)
	if st.keys[key] {
		return false, nil
	}
	if err := appendLedgerSidecarJSONL(dir, name, rec); err != nil {
		return false, err
	}
	st.keys[key] = true
	if fi, err := os.Stat(path); err == nil {
		st.exists = true
		st.size = fi.Size()
		st.modNano = fi.ModTime().UnixNano()
	}
	return true, nil
}

func collectLedgerRuleCitations(st *store.State, rules ...*LedgerRule) ([]PeriodicCitation, bool) {
	seen := map[PeriodicCitation]bool{}
	var out []PeriodicCitation
	allHistory := true
	seenAnyEv := false
	add := func(c PeriodicCitation) {
		if c.Source == "" && c.Ref == "" && c.Day == "" && c.Workspace == "" && c.Space == "" {
			return
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, r := range rules {
		if r == nil {
			continue
		}
		if st != nil {
			for _, eid := range r.EvidenceIDs {
				e := st.Entries[eid]
				if e == nil {
					continue
				}
				for _, ev := range st.EntryEvidence(e) {
					seenAnyEv = true
					if ev.Era != entry.EraHistory {
						allHistory = false
					}
					add(PeriodicCitation{
						EntryID:   e.ID,
						Source:    strings.TrimSpace(ev.Source),
						Ref:       strings.TrimSpace(ev.Ref),
						Day:       strings.TrimSpace(ev.Day),
						Workspace: strings.TrimSpace(ev.Workspace),
						Space:     strings.TrimSpace(ev.Space),
						Era:       strings.TrimSpace(ev.Era),
					})
				}
			}
		}
		if r.Origin != "" && len(r.EvidenceIDs) == 0 {
			seenAnyEv = true
			allHistory = false
			add(PeriodicCitation{
				EntryID: r.ID,
				Source:  "ledger:" + string(r.Origin),
				Ref:     r.ID,
				Day:     strings.TrimSpace(r.FirstSeen),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		if out[i].EntryID != out[j].EntryID {
			return out[i].EntryID < out[j].EntryID
		}
		if out[i].Ref != out[j].Ref {
			return out[i].Ref < out[j].Ref
		}
		return out[i].Source < out[j].Source
	})
	return out, seenAnyEv && allHistory
}

func recordLedgerMergeSuggestion(dir string, st *store.State, keep *LedgerRule, drops []*LedgerRule, day, reason string, logf func(string, ...any)) {
	if keep == nil || len(drops) == 0 {
		return
	}
	rules := make([]*LedgerRule, 0, 1+len(drops))
	rules = append(rules, keep)
	dropIDs := make([]string, 0, len(drops))
	memberIDs := []string{keep.ID}
	for _, d := range drops {
		if d == nil {
			continue
		}
		rules = append(rules, d)
		dropIDs = append(dropIDs, d.ID)
		memberIDs = append(memberIDs, d.ID)
	}
	sort.Strings(dropIDs)
	sort.Strings(memberIDs)
	allCites, allHist := collectLedgerRuleCitations(st, rules...)
	capped := allCites
	if len(capped) > maxPeriodicProvenance {
		capped = slices.Clone(allCites[:maxPeriodicProvenance])
	}
	digest := ledgerPeriodicDigest(allCites, memberIDs)
	action := "merge_ledger_rules"
	evRec := PeriodicEvidenceRecord{
		ID:              ledgerPeriodicRecordID("pev", "ledger_map", day, keep.ID, strings.Join(dropIDs, ",")),
		TargetID:        keep.ID,
		TargetKind:      "ledger_rule",
		SourceTier:      SourceTierPeriodic,
		Pass:            "ledger_map",
		Period:          day,
		Day:             day,
		Action:          action,
		Summary:         "ledger semantic merge candidate",
		MemberIDs:       memberIDs,
		Provenance:      capped,
		ProvenanceTotal: len(allCites),
		EvidenceDigest:  digest,
	}
	if _, err := appendLedgerDedupPeriodicJSONL(dir, PeriodicEvidenceFile, evRec.TargetID, action, digest, evRec); err != nil && logf != nil {
		logf("ledger: periodic evidence write (%s): %v", PeriodicEvidenceFile, err)
	}
	if !allHist {
		sugRec := PeriodicSuggestionRecord{
			ID:              ledgerPeriodicRecordID("psg", "ledger_map", day, keep.ID, action, strings.Join(dropIDs, ",")),
			TargetID:        keep.ID,
			TargetKind:      "ledger_rule",
			SourceTier:      SourceTierPeriodic,
			Pass:            "ledger_map",
			Period:          day,
			Day:             day,
			Action:          action,
			RelatedIDs:      dropIDs,
			Reason:          clipRunes(strings.TrimSpace(reason), 120),
			Provenance:      capped,
			ProvenanceTotal: len(allCites),
			EvidenceDigest:  digest,
		}
		if _, err := appendLedgerDedupPeriodicJSONL(dir, PeriodicSuggestionsFile, sugRec.TargetID, action, digest, sugRec); err != nil && logf != nil {
			logf("ledger: periodic suggestion write (%s): %v", PeriodicSuggestionsFile, err)
		}
	}
}

// fullRuleWithException joins text and exception into a single-line canonical
// wording without blind rune truncation.
func fullRuleWithException(text, exception string) string {
	text = collapseWhitespace(text)
	exception = collapseWhitespace(exception)
	if text == "" {
		return exception
	}
	if exception == "" {
		return text
	}
	if strings.Contains(normClauseForMatch(text), normClauseForMatch(exception)) {
		return text
	}
	if hasHan(text) {
		return text + "（例外：" + exception + "）"
	}
	return text + " (Except: " + exception + ")"
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

var (
	// Keyword lists below ONLY trigger stricter verbatim preservation (more
	// fallbacks to full text), NEVER relax or allow a compact through.
	enConditionCueRe = regexp.MustCompile(`(?i)\b(when|if|before|after|while|during|until|unless|only|except|exempt|bypass|without|within|outside|in|on|for|project|workspace|channel|branch|repo|repository|staging|prod|production|env|environment)\b`)
	camelOrCodeRe    = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9]*(?:[A-Z][a-z0-9]+|[_./:-][A-Za-z0-9]+)+\b`)
	digitRe          = regexp.MustCompile(`[0-9]+`)
	zhConditionCues  = []string{
		"当", "时", "前", "后", "期间", "之前", "以后", "之后",
		"只", "仅", "除", "例外", "豁免", "除非", "不适用",
		"在", "里", "中", "内", "对", "凡", "如果", "若",
		"每次", "遇到", "处理", "修改", "涉及", "发布",
		"项目", "工作区", "频道", "环境", "分支", "仓库",
		"直到", "截至", "截止", "一旦", "只要", "针对", "关于",
	}
)

// normClauseForMatch applies light deterministic normalization (ASCII case,
// full-width/half-width punctuation folding, whitespace collapse) while
// preserving every lexical character in order.
func normClauseForMatch(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\u3000':
			b.WriteByte(' ')
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(unicode.ToLower(r - 0xFEE0))
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		case r == '，' || r == '、':
			b.WriteByte(',')
		case r == '。':
			b.WriteByte('.')
		case r == '；':
			b.WriteByte(';')
		case r == '：':
			b.WriteByte(':')
		case r == '！':
			b.WriteByte('!')
		case r == '？':
			b.WriteByte('?')
		case r == '（':
			b.WriteByte('(')
		case r == '）':
			b.WriteByte(')')
		case r == '【' || r == '「' || r == '『':
			b.WriteByte('[')
		case r == '】' || r == '」' || r == '』':
			b.WriteByte(']')
		case r == '“' || r == '”':
			b.WriteByte('"')
		case r == '‘' || r == '’':
			b.WriteByte('\'')
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(strings.Join(strings.Fields(b.String()), " "))
}

func trimClauseBoundaryPunct(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		if unicode.IsSpace(r) {
			return true
		}
		switch r {
		case ',', ';', ':', '.', '!', '?', '(', ')', '[', ']', '"', '\'', '-', '—', '–':
			return true
		}
		return false
	})
}

// splitNormClauses splits a normalized text on clause-boundary punctuation
// without splitting inside identifiers like config.json or v1.2.
func splitNormClauses(normText string) []string {
	if normText == "" {
		return nil
	}
	rs := []rune(normText)
	var out []string
	start := 0
	flush := func(end int) {
		seg := trimClauseBoundaryPunct(string(rs[start:end]))
		if seg != "" {
			out = append(out, seg)
		}
	}
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		isBreak := false
		switch r {
		case ',', ';', ':', '!', '?', '\n':
			isBreak = true
		case '.':
			// Only split on sentence-ending period (end of string or followed by space/non-alnum).
			if i+1 == len(rs) || rs[i+1] == ' ' {
				isBreak = true
			}
		}
		if isBreak {
			flush(i)
			start = i + 1
		}
	}
	flush(len(rs))
	return out
}

func clauseRequiresVerbatim(origClause, normClause string) bool {
	if normClause == "" {
		return false
	}
	if enConditionCueRe.MatchString(normClause) {
		return true
	}
	for _, cue := range zhConditionCues {
		if strings.Contains(normClause, cue) {
			return true
		}
	}
	if camelOrCodeRe.MatchString(origClause) || digitRe.MatchString(normClause) {
		return true
	}
	if strings.ContainsAny(normClause, "`/\\@") {
		return true
	}
	return false
}

// ensureConditionPreservingCompact validates a candidate compact_text against
// the rule's full text and exception under applicability_merge=on so
// compact_text never drops any condition clause, scope/project/channel/time
// qualifier, or explicit exception. Defaults to fullRuleWithException whenever
// uncertain; keyword cues only increase fallback and never relax checks.
//
// Rollout dependency: enabling applicability_merge=on must wait until resident
// exit line-length truncation (e.g. 260-byte line clips) is removed in the
// exit unification package so preserved full sentences are not clipped downstream.
func ensureConditionPreservingCompact(fullText, exception, candidate string) (string, bool) {
	full := fullRuleWithException(fullText, exception)
	cand := collapseWhitespace(candidate)
	if cand == "" {
		return full, full != ""
	}
	if full == "" {
		return cand, false
	}
	if !compactPreservesConditionsVerbatim(fullText, exception, cand) {
		return full, true
	}
	return cand, false
}

func compactPreservesConditionsVerbatim(fullText, exception, compact string) bool {
	compNorm := normClauseForMatch(compact)
	if compNorm == "" {
		return false
	}
	// 1. Named code/project/path identifiers in fullText or exception must appear verbatim.
	for _, ident := range camelOrCodeRe.FindAllString(fullText, -1) {
		if !strings.Contains(compNorm, strings.ToLower(ident)) {
			return false
		}
	}
	for _, ident := range camelOrCodeRe.FindAllString(exception, -1) {
		if !strings.Contains(compNorm, strings.ToLower(ident)) {
			return false
		}
	}
	// 2. Separate Exception field must appear verbatim (never eligible for compression).
	if exNorm := trimClauseBoundaryPunct(normClauseForMatch(exception)); exNorm != "" {
		if !strings.Contains(compNorm, exNorm) {
			return false
		}
	}
	// 3. Split fullText into clauses.
	//    - A single-clause rule cannot reliably separate condition from action,
	//      so any non-verbatim compact falls back to fullRuleWithException.
	//    - In multi-clause rules, every clause with condition/exception cues or
	//      identifiers MUST appear verbatim; at most ONE non-condition clause may
	//      be shortened, and it must not be dropped (must retain meaningful
	//      content in the non-verbatim remainder of compact).
	fullNorm := normClauseForMatch(fullText)
	origClauses := splitOrigClauses(fullText)
	normClauses := splitNormClauses(fullNorm)
	if len(normClauses) == 0 {
		return true
	}
	if len(normClauses) == 1 {
		return strings.Contains(compNorm, normClauses[0])
	}
	remainder := compNorm
	if exNorm := trimClauseBoundaryPunct(normClauseForMatch(exception)); exNorm != "" {
		remainder = strings.Replace(remainder, exNorm, " ", 1)
	}
	nonVerbatimNonCond := 0
	var compressedClause string
	for i, nc := range normClauses {
		oc := nc
		if i < len(origClauses) {
			oc = origClauses[i]
		}
		if strings.Contains(compNorm, nc) {
			remainder = strings.Replace(remainder, nc, " ", 1)
			continue
		}
		if clauseRequiresVerbatim(oc, nc) {
			return false
		}
		nonVerbatimNonCond++
		if nonVerbatimNonCond > 1 {
			return false
		}
		compressedClause = nc
	}
	if nonVerbatimNonCond == 1 && !compressedClauseRetained(compressedClause, remainder) {
		return false
	}
	return true
}

// compressedClauseRetained ensures the single allowed shortened non-condition
// clause was genuinely shortened rather than silently omitted (e.g. dropping an
// unlabeled leading topic/condition clause).
func compressedClauseRetained(clause, remainder string) bool {
	rem := trimClauseBoundaryPunct(collapseWhitespace(remainder))
	if rem == "" {
		return false
	}
	if hasHan(clause) {
		remRunes := map[rune]bool{}
		for _, r := range rem {
			if unicode.Is(unicode.Han, r) || unicode.IsLetter(r) || unicode.IsDigit(r) {
				remRunes[r] = true
			}
		}
		total, shared := 0, 0
		for _, r := range clause {
			if unicode.Is(unicode.Han, r) || unicode.IsLetter(r) || unicode.IsDigit(r) {
				total++
				if remRunes[r] {
					shared++
				}
			}
		}
		return total > 0 && shared >= 2 && shared*4 >= total
	}
	remWords := map[string]bool{}
	for _, w := range strings.Fields(rem) {
		w = trimClauseBoundaryPunct(w)
		if len(w) >= 3 {
			remWords[w] = true
		}
	}
	shared := 0
	seen := map[string]bool{}
	for _, w := range strings.Fields(clause) {
		w = trimClauseBoundaryPunct(w)
		if len(w) >= 3 && !seen[w] {
			seen[w] = true
			if remWords[w] {
				shared++
			}
		}
	}
	return shared >= 2
}

func splitOrigClauses(text string) []string {
	text = collapseWhitespace(text)
	if text == "" {
		return nil
	}
	rs := []rune(text)
	var out []string
	start := 0
	flush := func(end int) {
		seg := strings.TrimSpace(string(rs[start:end]))
		if seg != "" {
			out = append(out, seg)
		}
	}
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		isBreak := false
		switch r {
		case ',', '，', '、', ';', '；', ':', '：', '!', '！', '?', '？', '。', '\n':
			isBreak = true
		case '.':
			if i+1 == len(rs) || rs[i+1] == ' ' {
				isBreak = true
			}
		}
		if isBreak {
			flush(i)
			start = i + 1
		}
	}
	flush(len(rs))
	return out
}

func deterministicCompactScopedForRule(r *LedgerRule) string {
	if r == nil {
		return ""
	}
	if poles := compactPolesText(r.Poles); poles != "" && len(r.Poles) <= 2 {
		if guarded, fellBack := ensureConditionPreservingCompact(r.Text, r.Exception, poles); !fellBack {
			return guarded
		}
	}
	return fullRuleWithException(r.Text, r.Exception)
}

func ensureDeterministicCompactsScoped(s *State) int {
	n := 0
	for _, r := range s.Sorted(func(r *LedgerRule) bool {
		return r.MergedInto == "" && r.Status.StandingEligible() && !r.UserEdited && strings.TrimSpace(r.CompactText) == ""
	}) {
		r.CompactText = deterministicCompactScopedForRule(r)
		if r.CompactText != "" {
			n++
		}
	}
	return n
}
