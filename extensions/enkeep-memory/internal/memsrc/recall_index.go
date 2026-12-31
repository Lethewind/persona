package memsrc

import (
	"context"
	"math/bits"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

var ipRE = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)

// RecallSource is the read-only projection input. It is decoupled from the
// curated entry type so the six quality gates can be tested with synthetic
// English fixtures and the adapter can stay thin. The projection never
// mutates the source entry or cold layer.
type RecallSource struct {
	ID             string
	Kind           string // optional explicit kind; derived from Facet otherwise
	Facet          string
	MemoryClass    string
	Text           string
	Situation      string
	Choice         string
	Fix            string
	Pitfall        string
	Object         string
	Domain         string
	OriginSpace    string
	TaskType       string
	TaskHint       string
	WorkflowKind   string
	Steps          []string
	AntiPatterns   []string
	ToolScope      string
	ErrorSigs      []string
	Entities       []string
	LineageKey     string
	SourceRef      string
	UpdatedAt      string
	LastDay        string
	FirstDay       string
	ActiveDays     []string
	Sessions       int
	Count          int
	UserCorrected  bool
	UserEdited     bool
	Confirmed      bool
	Durable        bool // curator-promoted stable status
	SpeakerUser    bool
	AssistantOnly  bool
	SessionClasses []string
	Origin         string
	Flags          []string
	Rejected       bool
	Tombstoned     bool
	Categories     []string
	CounterCount   int
	AgainstCount   int
	HardRedline    string // optional hard-redline text for the Jaccard conflict gate

	// HasOrdinaryUserEvidence reports whether at least one direct owner
	// evidence row comes from a non-noise session.
	HasOrdinaryUserEvidence bool
	// SpaceDomains optionally supplies Hub-resolved space -> domain mappings.
	// Nil/absent keys preserve interface-layer legacy slug inference for older hubs.
	SpaceDomains map[string]string
}

// RecallIndexOptions tunes the bounded projection.
type RecallIndexOptions struct {
	// FocusOnly optionally narrows projection to incident_debug / solution_design
	// workflow cards and the tighter focus caps. Defaults to false so unified
	// recall covers engineering, non-engineering deliberation, coordination, and
	// private life domains under the same bounded pipeline.
	FocusOnly bool
	// WorkflowHardCap / ToolHardCap are the absolute index ceilings.
	WorkflowHardCap int
	ToolHardCap     int
	// FocusWorkflowCap / FocusToolCap are the opt-in focus caps when FocusOnly is true.
	FocusWorkflowCap int
	FocusToolCap     int
	// IncludesSidecars records whether the index already incorporates sidecar
	// sources (overview, portrait, ledger, verified stances) in addition to
	// state.Entries so lazy startup caches can upgrade once without changing
	// unrelated callers.
	IncludesSidecars bool
	NowDay           string
	HardRedlines     []string
	SpaceDomains     map[string]string
}

// DefaultRecallIndexOptions returns the default broad-domain caps (60/40 hard
// for workflow/tool, with opt-in 20/15 focus ceilings preserved).
func DefaultRecallIndexOptions() RecallIndexOptions {
	return RecallIndexOptions{
		FocusOnly:        false,
		WorkflowHardCap:  60,
		ToolHardCap:      40,
		FocusWorkflowCap: 20,
		FocusToolCap:     15,
	}
}

// RecallIndexStats reports projection counts and a conservative heap estimate.
type RecallIndexStats struct {
	WorkflowAdmitted int
	ToolAdmitted     int
	OtherAdmitted    int
	WorkflowRejected map[string]int
	ToolRejected     map[string]int
	OtherRejected    map[string]int
	EstimatedBytes   int
}

// Per-kind absolute hot-index ceilings for the four non-workflow/tool kinds.
// Together with 60 workflow + 40 tool cards and the strict 200 KB heap guard,
// they cover engineering judgment, open deliberation, key people, and private
// life facts while keeping retained heap well under 200 KB even under -race.
const (
	RecallStanceHardCap     = 32
	RecallRuleScopedHardCap = 24
	RecallEntityHardCap     = 40
	RecallPersonHardCap     = 32

	// RecallIndexHeapBudgetBytes is the hard structural heap ceiling (200 KB).
	RecallIndexHeapBudgetBytes = 200 * 1024
)

func otherKindHardCap(kind string) int {
	switch NormalizeRecallKind(kind) {
	case RecallKindStanceTension:
		return RecallStanceHardCap
	case RecallKindRuleScoped:
		return RecallRuleScopedHardCap
	case RecallKindEntityFact:
		return RecallEntityHardCap
	case RecallKindPersonProfile:
		return RecallPersonHardCap
	}
	return 0
}

// RecallIndex is the bounded, read-mostly hot projection. Build once after
// Publish; replace atomically. It is safe for concurrent reads.
type RecallIndex struct {
	mu               sync.RWMutex
	items            []RecallItem
	errorIndex       map[string][]int
	stats            RecallIndexStats
	builtAt          time.Time
	day              string
	includesSidecars bool
}

// ProjectRecallSource projects a single RecallSource through the exact same
// six read-only safety gates used by BuildRecallIndex. Callers that evaluate
// ephemeral query-matched live candidates use this helper so every candidate
// obeys identical tombstone, health-wall, secret, noise, and conflict gates.
func ProjectRecallSource(src RecallSource, opts RecallIndexOptions, day string) (RecallItem, string, bool) {
	if src.SpaceDomains == nil && len(opts.SpaceDomains) > 0 {
		src.SpaceDomains = opts.SpaceDomains
	}
	if day == "" {
		day = opts.NowDay
	}
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	kind := deriveSourceKind(src)
	if kind == "" {
		return RecallItem{}, "unknown_kind", false
	}
	if src.Tombstoned || src.Rejected {
		return RecallItem{}, "tombstone", false
	}
	switch kind {
	case RecallKindWorkflowCard:
		return projectWorkflow(src, opts)
	case RecallKindToolPitfall:
		return projectTool(src, opts, day)
	default:
		return projectOther(src, kind)
	}
}

// BuildRecallIndex projects sources through all six hard gates. It never
// touches the cold layer or state.json.
func BuildRecallIndex(sources []RecallSource, opts RecallIndexOptions) *RecallIndex {
	return BuildRecallIndexCtx(nil, sources, opts)
}

// BuildRecallIndexCtx behaves like BuildRecallIndex while checking ctx in
// batches so shutdown can abort an in-flight background build promptly.
// Returns nil when ctx is canceled before completion.
func BuildRecallIndexCtx(ctx context.Context, sources []RecallSource, opts RecallIndexOptions) *RecallIndex {
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	if opts.WorkflowHardCap <= 0 {
		opts.WorkflowHardCap = 60
	}
	if opts.ToolHardCap <= 0 {
		opts.ToolHardCap = 40
	}
	if opts.FocusWorkflowCap <= 0 {
		opts.FocusWorkflowCap = 20
	}
	if opts.FocusToolCap <= 0 {
		opts.FocusToolCap = 15
	}
	day := opts.NowDay
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}

	idx := &RecallIndex{
		errorIndex: map[string][]int{},
		stats: RecallIndexStats{
			WorkflowRejected: map[string]int{},
			ToolRejected:     map[string]int{},
			OtherRejected:    map[string]int{},
		},
		day:              day,
		builtAt:          time.Now(),
		includesSidecars: opts.IncludesSidecars,
	}

	var workflows, tools []RecallItem
	othersByKind := map[string][]RecallItem{
		RecallKindStanceTension: {},
		RecallKindRuleScoped:    {},
		RecallKindEntityFact:    {},
		RecallKindPersonProfile: {},
	}
	for i, src := range sources {
		if i&255 == 0 && ctx != nil && ctx.Err() != nil {
			return nil
		}
		if src.SpaceDomains == nil && len(opts.SpaceDomains) > 0 {
			src.SpaceDomains = opts.SpaceDomains
		}
		kind := deriveSourceKind(src)
		if src.Tombstoned || src.Rejected {
			// Count each rejected source exactly once, attributed to its kind.
			switch kind {
			case RecallKindWorkflowCard:
				idx.stats.WorkflowRejected["tombstone"]++
			case RecallKindToolPitfall:
				idx.stats.ToolRejected["tombstone"]++
			default:
				idx.stats.OtherRejected["tombstone"]++
			}
			continue
		}
		switch kind {
		case RecallKindWorkflowCard:
			if it, reason, ok := projectWorkflow(src, opts); ok {
				workflows = append(workflows, it)
			} else {
				idx.stats.WorkflowRejected[reason]++
			}
		case RecallKindToolPitfall:
			if it, reason, ok := projectTool(src, opts, day); ok {
				tools = append(tools, it)
			} else {
				idx.stats.ToolRejected[reason]++
			}
		default:
			if it, reason, ok := projectOther(src, kind); ok {
				k := NormalizeRecallKind(kind)
				othersByKind[k] = append(othersByKind[k], it)
			} else {
				idx.stats.OtherRejected[reason]++
			}
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return nil
	}

	// Capacity gate (gate 6): rank then truncate. Focus mode prioritizes the
	// two first-batch task types.
	workflows = rankProjection(workflows)
	tools = rankProjection(tools)
	wCap := opts.WorkflowHardCap
	tCap := opts.ToolHardCap
	if opts.FocusOnly {
		wCap = opts.FocusWorkflowCap
		tCap = opts.FocusToolCap
	}
	if len(workflows) > wCap {
		idx.stats.WorkflowRejected["capacity"] += len(workflows) - wCap
		workflows = workflows[:wCap]
	}
	if len(tools) > tCap {
		idx.stats.ToolRejected["capacity"] += len(tools) - tCap
		tools = tools[:tCap]
	}

	// Gate 6 for the other four kinds: rank, deduplicate shared lineages so
	// multi-source ingestion (state entries, overview, portrait, ledger,
	// verified stances) never wastes index slots on duplicates, then apply each
	// explicit hard cap.
	otherOrder := []string{
		RecallKindStanceTension, RecallKindRuleScoped, RecallKindEntityFact, RecallKindPersonProfile,
	}
	var others []RecallItem
	for _, k := range otherOrder {
		arr := rankProjection(othersByKind[k])
		arr, droppedDup := dedupProjectionByLineage(arr)
		if droppedDup > 0 {
			idx.stats.OtherRejected["duplicate_lineage"] += droppedDup
		}
		cap := otherKindHardCap(k)
		if len(arr) > cap {
			idx.stats.OtherRejected["capacity"] += len(arr) - cap
			arr = arr[:cap]
		}
		others = append(others, arr...)
	}

	// Enforce the structural 200 KB heap ceiling unconditionally with allocator
	// and -race headroom by trimming the lowest-ranked tail of non-workflow/tool
	// items first if a worst-case full corpus ever approaches the budget.
	const heapSoftCeiling = RecallIndexHeapBudgetBytes - 24*1024
	combinedBytes := estimateIndexBytes(workflows) + estimateIndexBytes(tools) + estimateIndexBytes(others)
	if combinedBytes > heapSoftCeiling && len(others) > 0 {
		others = rankProjection(others)
		for len(others) > 0 && combinedBytes > heapSoftCeiling {
			last := others[len(others)-1]
			others = others[:len(others)-1]
			combinedBytes -= estimateItemBytes(last)
			idx.stats.OtherRejected["heap_budget"]++
		}
	}

	// items is built once and treated as immutable after this point; SelectRecall
	// reads the backing slice directly via ItemsView to avoid a per-call copy.
	idx.items = make([]RecallItem, 0, len(workflows)+len(tools)+len(others))
	idx.items = append(idx.items, workflows...)
	idx.items = append(idx.items, tools...)
	idx.items = append(idx.items, others...)
	idx.stats.WorkflowAdmitted = len(workflows)
	idx.stats.ToolAdmitted = len(tools)
	idx.stats.OtherAdmitted = len(others)
	idx.stats.EstimatedBytes = estimateIndexBytes(idx.items)

	// O(1) tool-error inverted index keyed by normalized scope + signature.
	// Besides the full normalized signature, index bounded token-prefixes so a
	// concise curated fingerprint (e.g. "not_a_git_repository") matches a
	// longer derived pitfall signature. Every lookup remains a map get.
	for i := range idx.items {
		it := idx.items[i]
		if NormalizeRecallKind(it.Kind) != RecallKindToolPitfall || it.Triggers == nil {
			continue
		}
		for _, scope := range it.Triggers.ToolScopes {
			sk := normalizeToolScope([]string{scope})
			if sk == "" {
				continue
			}
			sigs := map[string]bool{}
			for _, sig := range it.Triggers.ErrorSigs {
				sg := NormalizeErrorSignature(sig)
				if sg == "" {
					continue
				}
				sigs[sg] = true
				for _, p := range signaturePrefixes(sg) {
					sigs[p] = true
				}
			}
			for sg := range sigs {
				key := sk + "|" + sg
				idx.errorIndex[key] = append(idx.errorIndex[key], i)
			}
		}
	}

	return idx
}

// Items returns a defensive copy of the projected items.
func (i *RecallIndex) Items() []RecallItem {
	if i == nil {
		return nil
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	out := make([]RecallItem, len(i.items))
	copy(out, i.items)
	return out
}

// ItemsView returns the immutable backing slice. The caller must not mutate
// it; the index never changes after publication.
func (i *RecallIndex) ItemsView() []RecallItem {
	if i == nil {
		return nil
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.items
}

// Stats returns the projection statistics.
func (i *RecallIndex) Stats() RecallIndexStats {
	if i == nil {
		return RecallIndexStats{}
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.stats
}

// IncludesSidecars reports whether the index was built with sidecar sources
// (overview, portrait, ledger, verified stances) in addition to state.Entries.
func (i *RecallIndex) IncludesSidecars() bool {
	if i == nil {
		return false
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.includesSidecars
}

// LookupToolErrorCandidates performs bounded O(1) hash lookups and returns all
// deduped candidates for a (scope, signature). It first tries the exact
// normalized signature; on a miss it tries the request signature's token
// prefixes from long to short, which covers the asymmetric case where the
// stored fingerprint is shorter than the observed long error. The index itself
// also contains prefixes of long stored signatures, so a short request matches
// directly. Callers apply the domain wall and pick the best candidate.
func (i *RecallIndex) LookupToolErrorCandidates(scope, sig string) []RecallItem {
	if i == nil {
		return nil
	}
	sk := normalizeToolScope([]string{scope})
	sg := NormalizeErrorSignature(sig)
	if sk == "" || sg == "" {
		return nil
	}
	keys := []string{sg}
	pref := signaturePrefixes(sg) // ascending token count, 3..full
	for k := len(pref) - 1; k >= 0; k-- {
		if pref[k] == sg {
			continue // already tried as the exact key
		}
		keys = append(keys, pref[k])
	}

	i.mu.RLock()
	defer i.mu.RUnlock()
	seen := map[int]bool{}
	var out []RecallItem
	for _, key := range keys {
		for _, idx := range i.errorIndex[sk+"|"+key] {
			if idx < 0 || idx >= len(i.items) || seen[idx] {
				continue
			}
			seen[idx] = true
			out = append(out, i.items[idx])
		}
	}
	return out
}

// LookupToolError keeps the single-best convenience wrapper for callers that do
// not need domain filtering; new selection code should use Candidates.
func (i *RecallIndex) LookupToolError(scope, sig string) (RecallItem, bool) {
	cs := i.LookupToolErrorCandidates(scope, sig)
	if len(cs) == 0 {
		return RecallItem{}, false
	}
	return cs[0], true
}

// ---- kind derivation ----

var facetKindMap = map[string]string{
	"workflow": RecallKindWorkflowCard, "tools": RecallKindToolPitfall,
	"judgement": RecallKindStanceTension, "interaction": RecallKindRuleScoped,
	"world": RecallKindEntityFact, "persona": RecallKindPersonProfile, "people": RecallKindPersonProfile,
}

func deriveSourceKind(s RecallSource) string {
	if k := NormalizeRecallKind(s.Kind); ValidRecallKind(k) {
		return k
	}
	if k := facetKindMap[strings.ToLower(strings.TrimSpace(s.Facet))]; k != "" {
		return k
	}
	switch s.MemoryClass {
	case string(entry.ClassWorkflowPolicy):
		return RecallKindWorkflowCard
	case string(entry.ClassEnvProcedure):
		return RecallKindToolPitfall
	case string(entry.ClassPrinciple):
		return RecallKindStanceTension
	}
	return ""
}

// ---- gate 1-6 projection: workflow cards ----

var validTaskTypes = map[string]bool{
	"problem_discovery": true, "solution_design": true, "build_and_ship": true,
	"incident_debug": true, "cross_party_coord": true, "open_deliberation": true,
	"review_and_retro": true, "personal_affair": true,
}

func projectWorkflow(s RecallSource, opts RecallIndexOptions) (RecallItem, string, bool) {
	cls := ClassifyRecallSourcePrivacy(s)
	dom := RecallPrivacyToWireDomain(s.Domain, cls)
	// Gate 1: structural completeness — >=2 ordered steps and a closed task type.
	steps := deriveWorkflowSteps(s)
	if len(steps) < 2 {
		return RecallItem{}, "structure_steps", false
	}
	tt := strings.ToLower(strings.TrimSpace(s.TaskType))
	if tt == "" {
		tt = inferTaskType(s, dom)
	}
	if !validTaskTypes[tt] {
		return RecallItem{}, "structure_task_type", false
	}
	if opts.FocusOnly && tt != "incident_debug" && tt != "solution_design" {
		return RecallItem{}, "focus_task_type", false
	}

	// Gate 3: noise blacklist.
	if reason, bad := workflowNoiseBlacklisted(s); bad {
		return RecallItem{}, reason, false
	}

	// Gate 4: speaker and domain compliance.
	if s.AssistantOnly && !s.UserCorrected && !s.UserEdited {
		return RecallItem{}, "speaker_ai_only", false
	}
	if reason, blocked := recallPrivacyRejected(cls); blocked {
		return RecallItem{}, reason, false
	}
	if dom == WireDomainLife && tt != "personal_affair" {
		// Life workflow cards stay out of the work-focused first batch but are
		// retained for private-space recall via a non-focus projection.
		if opts.FocusOnly {
			return RecallItem{}, "domain_life_work", false
		}
	}

	// Gate 2: evidence strength.
	confirmed := s.UserCorrected || s.UserEdited || s.Confirmed
	multiScene := len(nonEmptyDays(s.ActiveDays)) >= 2 || s.Sessions >= 2 || s.Count >= 2
	if !confirmed && !multiScene {
		return RecallItem{}, "evidence_weak", false
	}

	// Gate 5: conflict / timeliness. e.Counters are counter-example references
	// (against the entry), so both verdict "wrong" counts and CounterCount are
	// opposition. Ratio is opposition over the total observed sample.
	if againstRatio(s) >= 0.3 {
		return RecallItem{}, "conflict_ratio", false
	}
	if conflictsWithHardRedline(s, opts.HardRedlines) {
		return RecallItem{}, "hard_redline_overlap", false
	}

	text := compactWorkflowText(s, steps)
	if len(text) > RecallMaxItemTextBytes {
		text = truncateBytes(text, RecallMaxItemTextBytes)
	}
	it := RecallItem{
		ID:           s.ID,
		Text:         text,
		Status:       "active",
		Domain:       dom,
		Kind:         RecallKindWorkflowCard,
		SubKind:      s.WorkflowKind,
		TaskType:     tt,
		Steps:        steps,
		AntiPatterns: cleanSteps(s.AntiPatterns),
		LineageKey:   firstNonEmpty(s.LineageKey, s.ID),
		SourceRef:    s.SourceRef,
		UpdatedAt:    firstNonEmpty(s.UpdatedAt, s.LastDay),
		Verified:     confirmed,
		Rank:         700,
		TTLPolicy:    "clock_b_durable",
		Triggers: &RecallTriggers{
			TaskTypes: []string{tt},
			TaskHint:  truncateBytes(strings.TrimSpace(s.TaskHint), RecallMaxHintBytes),
			Entities:  normalizeEntities(s.Entities),
		},
	}
	return it, "", true
}

func compactWorkflowText(s RecallSource, steps []string) string {
	hint := strings.TrimSpace(s.TaskHint)
	var b strings.Builder
	if hint != "" {
		b.WriteString("[")
		b.WriteString(hint)
		b.WriteString("] ")
	}
	b.WriteString(strings.Join(steps, " -> "))
	if len(s.AntiPatterns) > 0 {
		b.WriteString(" | avoid: ")
		b.WriteString(strings.Join(cleanSteps(s.AntiPatterns), "; "))
	}
	return b.String()
}

// IsNoiseSessionClass reports whether c is one of the automated or meta-dev
// session classes blocked when no ordinary-session direct owner evidence exists.
func IsNoiseSessionClass(c string) bool {
	switch strings.ToLower(strings.TrimSpace(c)) {
	case "dispatched_task", "meta_dev", "scheduled":
		return true
	}
	return false
}

func workflowNoiseBlacklisted(s RecallSource) (string, bool) {
	if isBlacklistedOrigin(s.Origin) {
		return "noise_origin", true
	}
	if !s.HasOrdinaryUserEvidence && slices.ContainsFunc(s.SessionClasses, IsNoiseSessionClass) {
		return "noise_session_class", true
	}
	for _, f := range s.Flags {
		lf := strings.ToLower(f)
		if strings.Contains(lf, "v04_cron_prompt") || strings.Contains(lf, "cron_prompt") {
			return "noise_cron_prompt", true
		}
	}
	if s.Origin == string(entry.OriginAssistantNote) || strings.EqualFold(s.Origin, "assistant_note") {
		// An assistant note is only admissible when the user directly corrected
		// or edited the same entry.
		if !s.UserCorrected && !s.UserEdited {
			return "noise_assistant_note", true
		}
	}
	return "", false
}

// ---- gate 1-6 projection: tool pitfalls ----

var toolErrorHardNoisePatterns = []string{
	"429", "502", "503", "504", "too many requests", "rate limit",
	"timeout", "timed out", "device offline", "peripheral offline",
}

var toolErrorSoftNoisePatterns = []string{
	"connection reset", "network is unreachable", "econnrefused", "no such host",
}

func projectTool(s RecallSource, opts RecallIndexOptions, day string) (RecallItem, string, bool) {
	scope := normalizeToolScope([]string{s.ToolScope})
	// Gate 1: required anchored scope in the narrowed families + explicit fix.
	if scope == "" || isBlacklistedToolScope(scope) {
		return RecallItem{}, "structure_scope", false
	}
	fix := strings.TrimSpace(firstNonEmpty(s.Fix, s.Choice))
	if fix == "" {
		return RecallItem{}, "structure_do_instead", false
	}

	// Gate 3: transient / one-off noise and tombstone lineage. Rate-limit,
	// 5xx and timeout/offline classes are hard blacklisted regardless of
	// session count; they are not durable environment contracts.
	blob := strings.ToLower(s.Text + " " + s.Pitfall + " " + fix)
	for _, p := range toolErrorHardNoisePatterns {
		if strings.Contains(blob, p) {
			return RecallItem{}, "noise_transient", false
		}
	}
	for _, p := range toolErrorSoftNoisePatterns {
		if strings.Contains(blob, p) && !hasDurableAnchor(s) {
			return RecallItem{}, "noise_transient", false
		}
	}
	if isSingleCodeBug(s) && !s.UserCorrected {
		return RecallItem{}, "noise_code_bug", false
	}
	// Gate 3 shared provenance/session-class blacklist (dispatched/meta/scheduled).
	if reason, bad := workflowNoiseBlacklisted(s); bad {
		return RecallItem{}, reason, false
	}

	// Gate 4: speaker / domain compliance.
	if s.AssistantOnly && !s.UserCorrected && !s.UserEdited {
		return RecallItem{}, "speaker_ai_only", false
	}
	cls := ClassifyRecallSourcePrivacy(s)
	if reason, blocked := recallPrivacyRejected(cls); blocked {
		return RecallItem{}, reason, false
	}
	dom := RecallPrivacyToWireDomain(s.Domain, cls)
	if containsSecretPattern(blob) {
		return RecallItem{}, "privacy_secret", false
	}

	// Gate 2: evidence strength.
	confirmed := s.UserCorrected || s.UserEdited
	multiSession := s.Sessions >= 2
	if !confirmed && !multiSession {
		return RecallItem{}, "evidence_weak", false
	}

	// Gate 5: unresolved counter-evidence / conflict ratio.
	if againstRatio(s) >= 0.3 {
		return RecallItem{}, "conflict_ratio", false
	}

	// Gate 5: recent validation within 90 days.
	last := firstNonEmpty(s.LastDay, s.UpdatedAt)
	if !withinDays(last, day, 90) {
		return RecallItem{}, "stale_90d", false
	}

	// Rendering cap: single antidote <=256 B, enforced by the same helper the
	// engine uses so the hard limit can never be bypassed.
	text := strings.TrimSpace(firstNonEmpty(s.Pitfall, s.Text))
	if len(text) > 120 {
		text = truncateBytes(text, 120)
	}
	do := truncateBytes(fix, RecallToolErrorItemMaxBytes-len(text)-4)
	it := RecallItem{
		ID:         s.ID,
		Text:       text,
		DoInstead:  do,
		Status:     "active",
		Domain:     dom,
		Kind:       RecallKindToolPitfall,
		LineageKey: firstNonEmpty(s.LineageKey, s.ID),
		SourceRef:  s.SourceRef,
		UpdatedAt:  last,
		Verified:   confirmed,
		Rank:       760,
		TTLPolicy:  "rolling_30d",
		Triggers: &RecallTriggers{
			ToolScopes: []string{scope},
			ErrorSigs:  cleanErrorSigs(s.ErrorSigs),
			Entities:   normalizeEntities(s.Entities),
		},
	}
	it = capToolErrorItem(it)
	return it, "", true
}

// againstRatio returns opposition / total observed sample. e.Counters are
// counter-example references (against the entry); verdict "wrong" counts are
// opposition too. Count is the positive occurrence count.
func againstRatio(s RecallSource) float64 {
	against := s.AgainstCount + s.CounterCount
	total := s.Count + against
	if total <= 0 {
		return 0
	}
	return float64(against) / float64(total)
}

// projectOther applies the shared safety gates to the four remaining kinds.
// It returns a machine-readable rejection reason so callers can count it.
func projectOther(s RecallSource, kind string) (RecallItem, string, bool) {
	text := strings.TrimSpace(s.Text)
	if text == "" {
		text = strings.TrimSpace(s.Choice)
	}
	if text == "" {
		return RecallItem{}, "empty_text", false
	}
	if s.Tombstoned || s.Rejected {
		return RecallItem{}, "tombstone", false
	}
	if s.AssistantOnly && !s.UserCorrected && !s.UserEdited && !s.Confirmed {
		return RecallItem{}, "speaker_ai_only", false
	}
	cls := ClassifyRecallSourcePrivacy(s)
	if reason, blocked := recallPrivacyRejected(cls); blocked {
		return RecallItem{}, reason, false
	}
	dom := RecallPrivacyToWireDomain(s.Domain, cls)
	if containsSecretPattern(strings.ToLower(s.Text + " " + s.Choice + " " + s.Fix)) {
		return RecallItem{}, "privacy_secret", false
	}
	if reason, bad := workflowNoiseBlacklisted(s); bad {
		return RecallItem{}, reason, false
	}
	if againstRatio(s) >= 0.3 {
		return RecallItem{}, "conflict_ratio", false
	}

	confirmed := s.UserCorrected || s.UserEdited || s.Confirmed
	multiScene := len(nonEmptyDays(s.ActiveDays)) >= 2 || s.Sessions >= 2 || s.Count >= 2 || s.Durable
	entities := normalizeEntities(s.Entities)
	switch NormalizeRecallKind(kind) {
	case RecallKindStanceTension, RecallKindRuleScoped:
		if !confirmed && !multiScene {
			return RecallItem{}, "evidence_weak", false
		}
	case RecallKindEntityFact, RecallKindPersonProfile:
		if !confirmed && !multiScene && len(entities) == 0 {
			return RecallItem{}, "evidence_weak", false
		}
	}

	tt := strings.ToLower(strings.TrimSpace(s.TaskType))
	if tt != "" && !validTaskTypes[tt] {
		tt = ""
	}
	if tt == "" {
		tt = inferOtherTaskType(s, kind, dom)
	}
	var taskTypes []string
	if tt != "" {
		taskTypes = []string{tt}
	}

	hint := strings.TrimSpace(s.TaskHint)
	if hint == "" {
		hint = strings.TrimSpace(firstNonEmpty(s.Choice, s.Situation))
	}
	it := RecallItem{
		ID:         s.ID,
		Text:       truncateBytes(text, RecallMaxItemTextBytes),
		Status:     "active",
		Domain:     dom,
		Kind:       kind,
		SubKind:    s.WorkflowKind,
		TaskType:   tt,
		LineageKey: firstNonEmpty(s.LineageKey, s.ID),
		SourceRef:  s.SourceRef,
		UpdatedAt:  firstNonEmpty(s.UpdatedAt, s.LastDay),
		Verified:   confirmed,
		Rank:       otherProjectionRank(s, kind, confirmed, multiScene),
		Triggers: &RecallTriggers{
			TaskTypes: taskTypes,
			Entities:  entities,
			TaskHint:  truncateBytes(hint, RecallMaxHintBytes),
		},
	}
	return it, "", true
}

func otherProjectionRank(s RecallSource, kind string, confirmed, multiScene bool) int {
	rank := 700
	if confirmed {
		rank += 20
	}
	if multiScene {
		rank += 10
	}
	if s.Sessions >= 4 || s.Count >= 4 {
		rank += 5
	}
	if isCuratedAuthorityRef(s.SourceRef) {
		rank += 15
	}
	if len(s.Entities) > 0 {
		rank += 5
	}
	return rank
}

func isCuratedAuthorityRef(ref string) bool {
	ref = strings.ToLower(strings.TrimSpace(ref))
	for _, prefix := range []string{"overview:", "portrait:", "ledger:", "stance:", "contact:"} {
		if strings.HasPrefix(ref, prefix) {
			return true
		}
	}
	return false
}

func inferOtherTaskType(s RecallSource, kind, dom string) string {
	// Life-domain facts and private profiles are strictly query/entity-driven;
	// never tag them with a blanket task_type that would drag unrelated
	// personal facts into every personal_affair turn.
	if dom == WireDomainLife {
		return ""
	}
	k := NormalizeRecallKind(kind)
	if k == RecallKindEntityFact {
		return ""
	}
	if tt := inferTaskType(s, dom); tt != "" && tt != "personal_affair" {
		return tt
	}
	switch k {
	case RecallKindStanceTension:
		if isCuratedAuthorityRef(s.SourceRef) {
			return "open_deliberation"
		}
	case RecallKindPersonProfile:
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.SourceRef)), "portrait:") {
			return "open_deliberation"
		}
	}
	return ""
}

var catalogTaskLabels = map[string]string{
	"incident_debug": "incident-debug", "solution_design": "solution-design",
	"problem_discovery": "problem-discovery", "build_and_ship": "build-ship",
	"cross_party_coord": "cross-party", "open_deliberation": "deliberation",
	"review_and_retro": "review-retro", "personal_affair": "personal-affair",
}

func catalogTaskLabel(tt string) string {
	if lbl := catalogTaskLabels[tt]; lbl != "" {
		return lbl
	}
	return tt
}

func scopeFamily(scope string) string {
	scope = strings.ToLower(strings.TrimSpace(scope))
	for _, fam := range []string{"cli", "host", "shell", "runtime"} {
		if strings.HasPrefix(scope, fam+":") {
			return fam
		}
	}
	return ""
}

// ---- ranking / capacity ----

func rankProjection(items []RecallItem) []RecallItem {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Verified != items[j].Verified {
			return items[i].Verified
		}
		if items[i].Rank != items[j].Rank {
			return items[i].Rank > items[j].Rank
		}
		return items[i].ID < items[j].ID
	})
	return items
}

func dedupProjectionByLineage(items []RecallItem) ([]RecallItem, int) {
	if len(items) <= 1 {
		return items, 0
	}
	seenLineage := make(map[string]bool, len(items))
	seenText := make(map[string]bool, len(items))
	out := make([]RecallItem, 0, len(items))
	dropped := 0
	for _, it := range items {
		lk := strings.ToLower(strings.TrimSpace(it.LineageKey))
		tk := strings.ToLower(strings.TrimSpace(it.Text))
		if (lk != "" && seenLineage[lk]) || (tk != "" && seenText[tk]) {
			dropped++
			continue
		}
		if lk != "" {
			seenLineage[lk] = true
		}
		if tk != "" {
			seenText[tk] = true
		}
		out = append(out, it)
	}
	return out, dropped
}

func estimateIndexBytes(items []RecallItem) int {
	total := 0
	for _, it := range items {
		total += estimateItemBytes(it)
	}
	return total
}

func estimateItemBytes(it RecallItem) int {
	// Conservative per-item retained heap overhead (RecallItem struct, allocator
	// size-class rounding, slice headers, and inverted-index buckets) plus owned
	// string bytes.
	total := 320
	total += len(it.ID) + len(it.Text) + len(it.DoInstead) + len(it.LineageKey) + len(it.SourceRef)
	for _, s := range it.Steps {
		total += len(s) + 32
	}
	if it.Triggers != nil {
		total += 192
		for _, group := range [][]string{it.Triggers.TaskTypes, it.Triggers.ToolScopes, it.Triggers.ErrorSigs, it.Triggers.Entities} {
			for _, s := range group {
				total += len(s) + 24
			}
		}
		total += len(it.Triggers.ErrorSigs) * 96
		total += len(it.Triggers.TaskHint)
	}
	return total
}

// ---- small deterministic helpers ----

var workflowStepSeps = []string{" -> ", string(rune(0x2192)), string(rune(0xff1b)), "; ", "\n"}

// HasMultiStepSeparator reports whether raw contains an explicit multi-step delimiter.
func HasMultiStepSeparator(raw string) bool {
	for _, sep := range workflowStepSeps {
		if strings.Contains(raw, sep) {
			return true
		}
	}
	return false
}

// deriveWorkflowSteps prefers explicit structured Steps; only when Steps is
// empty does it deterministically split an ordered Choice or Text sequence so
// legacy multi-step workflow entries are not silently dropped.
func deriveWorkflowSteps(s RecallSource) []string {
	if len(s.Steps) > 0 {
		return cleanSteps(s.Steps)
	}
	raw := strings.TrimSpace(firstNonEmpty(s.Choice, s.Text))
	if raw == "" {
		return nil
	}
	var parts []string
	for _, sep := range workflowStepSeps {
		if strings.Contains(raw, sep) {
			parts = strings.Split(raw, sep)
			break
		}
	}
	if len(parts) < 2 {
		return nil
	}
	out := make([]string, 0, min(len(parts), 5))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if len([]rune(p)) < 4 {
			continue
		}
		out = append(out, truncateBytes(p, 160))
		if len(out) >= 5 {
			break
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

func cleanSteps(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, truncateBytes(s, 160))
		}
	}
	return out
}

func cleanErrorSigs(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		s = NormalizeErrorSignature(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, truncateBytes(s, 120))
	}
	return out
}

// NormalizeErrorSignature collapses an error string to a compact lower-case
// underscore token signature (alphanumeric runs joined by "_"). It makes the
// O(1) tool_error lookup robust to spaces vs underscores and punctuation.
func NormalizeErrorSignature(raw string) string {
	var b strings.Builder
	prevSep := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			prevSep = false
		default:
			if !prevSep && b.Len() > 0 {
				b.WriteByte('_')
				prevSep = true
			}
		}
		if b.Len() >= 96 {
			break
		}
	}
	return strings.Trim(b.String(), "_")
}

// signaturePrefixes returns bounded token-boundary prefixes (>=3 tokens) of a
// normalized signature so a concise fingerprint matches a longer derived one.
func signaturePrefixes(sig string) []string {
	tokens := strings.Split(sig, "_")
	if len(tokens) < 3 {
		return nil
	}
	out := make([]string, 0, len(tokens)-2)
	for n := 3; n <= len(tokens); n++ {
		out = append(out, strings.Join(tokens[:n], "_"))
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func nonEmptyDays(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, d := range in {
		d = strings.TrimSpace(d)
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// RecallPrivacyClass is the single closed three-tier privacy verdict shared by
// hot indexing, live lookup, explicit ID expansion, catalog generation, and
// every sidecar adapter.
type RecallPrivacyClass uint8

const (
	RecallPrivacyPublicOrWork RecallPrivacyClass = iota
	RecallPrivacyOwnerPrivate
	RecallPrivacyBlock
)

// recallAllowLifeDomain is the single compile-time/default kill-switch for
// life-domain recall (set to false to exclude all owner-private life items from
// index projection, catalog counts/labels, and recall without adding config).
var recallAllowLifeDomain = true

// SetRecallAllowLifeDomainForTest toggles recallAllowLifeDomain for tests and returns a restore func.
func SetRecallAllowLifeDomainForTest(allow bool) func() {
	prev := recallAllowLifeDomain
	recallAllowLifeDomain = allow
	return func() { recallAllowLifeDomain = prev }
}

func recallPrivacyRejected(cls RecallPrivacyClass) (string, bool) {
	if cls == RecallPrivacyBlock {
		return "domain_health", true
	}
	if !recallAllowLifeDomain && cls == RecallPrivacyOwnerPrivate {
		return "domain_life_disabled", true
	}
	return "", false
}

var (
	healthASCIIMarkers = []string{
		"apple health", "blood pressure", "heart rate", "resting heart",
		"blood oxygen", "medication", "prescription", "clinic visit",
		"medical record", "sleep stage", "biometric", "diagnosis",
	}
	healthCJKTextMarkers = []string{
		string([]rune{0x5fc3, 0x7387}), string([]rune{0x8840, 0x6c27}),
		string([]rune{0x8840, 0x538b}), string([]rune{0x533b, 0x7597}),
		string([]rune{0x533b, 0x9662}), string([]rune{0x5403, 0x836f}),
		string([]rune{0x7761, 0x7720, 0x5206, 0x671f}), string([]rune{0x6162, 0x6027, 0x75c5}),
	}
	healthASCIITags       = []string{"health", "medical", "clinical", "symptom", "diagnos"}
	healthCJKTags         = []string{string([]rune{0x5065, 0x5eb7}), string([]rune{0x533b, 0x7597})}
	lifeCategoryASCIITags = []string{
		"finance", "relationship", "emotion", "legal_id", "legal", "family", "personal",
		"spouse", "wife", "husband", "parent", "child", "sibling", "brother", "sister",
		"relative", "friend", "alumni",
	}
	lifeSpaceASCIITags = []string{"life", "personal", "family", "visa", "private"}
	lifeCJKTags        = []string{
		string([]rune{0x8d22, 0x52a1}), string([]rune{0x91d1, 0x878d}),
		string([]rune{0x5173, 0x7cfb}), string([]rune{0x60c5, 0x611f}),
		string([]rune{0x60c5, 0x7eea}), string([]rune{0x8bc1, 0x4ef6}),
		string([]rune{0x5bb6, 0x5ead}), string([]rune{0x751f, 0x6d3b}),
		string([]rune{0x79c1, 0x4eba}),
	}
	healthTextFirstByte  [256]uint32
	healthTextSecondByte [256]uint32
)

func init() {
	setASCII := func(tbl *[256]uint32, b byte, bit uint32) {
		tbl[b] |= bit
		if b >= 'a' && b <= 'z' {
			tbl[b-('a'-'A')] |= bit
		}
	}
	for i, kw := range healthASCIIMarkers {
		bit := uint32(1) << uint(i)
		setASCII(&healthTextFirstByte, kw[0], bit)
		setASCII(&healthTextSecondByte, kw[1], bit)
	}
	base := uint(len(healthASCIIMarkers))
	for i, kw := range healthCJKTextMarkers {
		bit := uint32(1) << (base + uint(i))
		healthTextFirstByte[kw[0]] |= bit
		healthTextSecondByte[kw[1]] |= bit
	}
}

func hasPrefixASCIIFold(s, lower string) bool {
	if len(s) < len(lower) {
		return false
	}
	for i := 0; i < len(lower); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

func hasPrefixHealthMarkerFold(s, lower string) bool {
	if len(s) < len(lower) {
		return false
	}
	for i := 0; i < len(lower); i++ {
		c := s[i]
		if lower[i] == ' ' {
			if c != ' ' && c != '-' && c != '_' {
				return false
			}
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

func matchesHealthText(hay string) bool {
	n := len(hay)
	if n < 6 {
		return false
	}
	nASCII := len(healthASCIIMarkers)
	for i := 0; i < n-5; i++ {
		mask := healthTextFirstByte[hay[i]] & healthTextSecondByte[hay[i+1]]
		if mask == 0 {
			continue
		}
		for mask != 0 {
			tz := bits.TrailingZeros32(mask)
			mask &= mask - 1
			if tz < nASCII {
				if hasPrefixHealthMarkerFold(hay[i+2:], healthASCIIMarkers[tz][2:]) {
					return true
				}
			} else if strings.HasPrefix(hay[i+2:], healthCJKTextMarkers[tz-nASCII][2:]) {
				return true
			}
		}
	}
	return false
}

func containsASCIIFoldSubstr(hay, needleLower string) bool {
	n := len(needleLower)
	if n == 0 || n > len(hay) {
		return false
	}
	first := needleLower[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	for i, limit := 0, len(hay)-n; i <= limit; i++ {
		if (hay[i] == first || hay[i] == firstUpper) && hasPrefixASCIIFold(hay[i+1:], needleLower[1:]) {
			return true
		}
	}
	return false
}

func matchesAnyFoldOrCJK(s string, ascii, cjk []string) bool {
	if s == "" {
		return false
	}
	for _, kw := range ascii {
		if containsASCIIFoldSubstr(s, kw) {
			return true
		}
	}
	for _, kw := range cjk {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func isHealthTag(s string) bool { return matchesAnyFoldOrCJK(s, healthASCIITags, healthCJKTags) }

// IsKnownPublicRecallDomain reports whether a raw domain string is empty or a
// known public/work domain ("work", "workspace", "general").
func IsKnownPublicRecallDomain(dom string) bool {
	dom = strings.TrimSpace(dom)
	return dom == "" || dom == WireDomainWork || dom == WireDomainGeneral ||
		strings.EqualFold(dom, WireDomainWork) || strings.EqualFold(dom, "workspace") || strings.EqualFold(dom, WireDomainGeneral)
}

// RecallPrivacyInput carries named fields for ClassifyRecallPrivacy so callers
// cannot accidentally pass space names, tags, or dimensions as body text.
type RecallPrivacyInput struct {
	Domain       string
	Categories   []string          // categories, subjects, tags, portrait dimensions, relation predicates
	OriginSpaces []string          // origin space slugs/IDs/names (including stance Where places/reincluded)
	Entities     []string          // returnable entity, scope, and ref identifiers (clinical health phrase guard)
	Texts        []string          // body text fields only (clinical/biometric phrase guard)
	SpaceDomains map[string]string // optional Hub-resolved space -> domain map; absent spaces use legacy fallback
}

// ClassifyRecallPrivacy is the single source of truth for item-side privacy.
// Precedence (fail-closed):
//  1. Health in domain, Hub-resolved space domain, origin spaces, categories,
//     returnable entities, or text -> RecallPrivacyBlock.
//  2. Non-public domain (life or unrecognized), Hub-resolved life space domain,
//     legacy life origin space (when Hub omitted the space's domain), or
//     sensitive life category (overrides work) -> RecallPrivacyOwnerPrivate.
//  3. Empty or known work/general domain with no matches -> RecallPrivacyPublicOrWork.
func ClassifyRecallPrivacy(in RecallPrivacyInput) RecallPrivacyClass {
	knownPublic := IsKnownPublicRecallDomain(in.Domain)
	if !knownPublic {
		if d := strings.TrimSpace(in.Domain); isHealthTag(d) || (len(d) >= 6 && matchesHealthText(d)) {
			return RecallPrivacyBlock
		}
	}
	for _, sp := range in.OriginSpaces {
		if sp == "" {
			continue
		}
		if hubDom, ok := ResolveSpaceDomain(sp, in.SpaceDomains); ok && hubDom == WireDomainHealth {
			return RecallPrivacyBlock
		}
		if isHealthTag(sp) || (len(sp) >= 6 && matchesHealthText(sp)) {
			return RecallPrivacyBlock
		}
	}
	for _, c := range in.Categories {
		if isHealthTag(c) || (len(c) >= 6 && matchesHealthText(c)) {
			return RecallPrivacyBlock
		}
	}
	for _, ent := range in.Entities {
		if len(ent) >= 6 && matchesHealthText(ent) {
			return RecallPrivacyBlock
		}
	}
	for _, txt := range in.Texts {
		if len(txt) >= 6 && matchesHealthText(txt) {
			return RecallPrivacyBlock
		}
	}
	if !knownPublic {
		return RecallPrivacyOwnerPrivate
	}
	for _, sp := range in.OriginSpaces {
		if sp == "" {
			continue
		}
		if hubDom, ok := ResolveSpaceDomain(sp, in.SpaceDomains); ok {
			if hubDom == WireDomainLife {
				return RecallPrivacyOwnerPrivate
			}
			continue
		}
		if matchesAnyFoldOrCJK(sp, lifeSpaceASCIITags, lifeCJKTags) {
			return RecallPrivacyOwnerPrivate
		}
	}
	for _, c := range in.Categories {
		if matchesAnyFoldOrCJK(c, lifeCategoryASCIITags, lifeCJKTags) {
			return RecallPrivacyOwnerPrivate
		}
	}
	return RecallPrivacyPublicOrWork
}

// ClassifyRecallSourcePrivacy applies ClassifyRecallPrivacy to s with named
// fields (never passing entity names or tags as body text or life tags).
func ClassifyRecallSourcePrivacy(s RecallSource) RecallPrivacyClass {
	spBuf := [1]string{s.OriginSpace}
	var spaces []string
	if s.OriginSpace != "" {
		spaces = spBuf[:]
	}
	var entBuf [16]string
	ents := append(entBuf[:0], s.SourceRef, s.ID, s.LineageKey, s.WorkflowKind, s.UpdatedAt, s.LastDay, s.ToolScope)
	ents = append(ents, s.Entities...)
	ents = append(ents, s.ErrorSigs...)
	var buf [16]string
	texts := append(buf[:0], s.Text, s.Situation, s.Choice, s.Object, s.TaskHint, s.Pitfall, s.Fix)
	texts = append(texts, s.Steps...)
	texts = append(texts, s.AntiPatterns...)
	return ClassifyRecallPrivacy(RecallPrivacyInput{Domain: s.Domain, Categories: s.Categories, OriginSpaces: spaces, Entities: ents, Texts: texts, SpaceDomains: s.SpaceDomains})
}

// RecallPrivacyToWireDomain maps a raw domain and unified privacy verdict to
// the canonical closed wire domain ("health" | "life" | "work" | "general").
func RecallPrivacyToWireDomain(rawDomain string, cls RecallPrivacyClass) string {
	switch cls {
	case RecallPrivacyBlock:
		return WireDomainHealth
	case RecallPrivacyOwnerPrivate:
		return WireDomainLife
	default:
		d := strings.TrimSpace(rawDomain)
		if strings.EqualFold(d, WireDomainWork) || strings.EqualFold(d, "workspace") {
			return WireDomainWork
		}
		return WireDomainGeneral
	}
}

// RecallRequestAllowsLife applies the strict request-side allowlist: life items
// are admitted only when recallAllowLifeDomain is enabled, IsOwnerPrivateSpace
// is explicitly true, and the normalized request Domain is empty, general, or life.
// Work, work aliases, health, and unrecognized domains are always rejected.
func RecallRequestAllowsLife(req RecallRequest) bool {
	if !recallAllowLifeDomain || !req.IsOwnerPrivateSpace {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(req.Domain)) {
	case "", WireDomainGeneral, WireDomainLife, "personal":
		return true
	default:
		return false
	}
}

func isBlacklistedOrigin(o string) bool {
	switch strings.ToLower(strings.TrimSpace(o)) {
	case "dispatched_task", "meta_dev", "scheduled", "cron", "v04_cron_prompt":
		return true
	}
	return false
}

func inferTaskType(s RecallSource, dom string) string {
	if dom == WireDomainLife {
		return "personal_affair"
	}
	blob := strings.ToLower(s.Text + " " + s.Situation + " " + s.TaskHint)
	switch {
	case containsAny(blob, "debug", "root cause", "root-cause", "incident", "troubleshoot", "fail", "error"):
		return "incident_debug"
	case containsAny(blob, "design", "architecture", "tradeoff", "trade-off", "plan", "approach"):
		return "solution_design"
	case containsAny(blob, "review", "retro", "postmortem", "retrospective"):
		return "review_and_retro"
	case containsAny(blob, "coord", "align", "stakeholder", "handoff", "delegate", "meeting", "1:1"):
		return "cross_party_coord"
	case containsAny(blob, "build", "ship", "release", "deploy", "implement"):
		return "build_and_ship"
	case containsAny(blob, "discover", "diagnos", "investigat", "audit", "verify", "first-hand", "source of truth"):
		return "problem_discovery"
	case containsAny(blob, "deliberat", "brainstorm", "open-ended", "framing", "strategy", "thesis", "principle", "pragmatic", "editorial"):
		return "open_deliberation"
	case containsAny(blob, "travel", "visa", "dining", "restaurant", "family", "personal", "trip", "appointment", "subscription", "immigration"):
		return "personal_affair"
	}
	return ""
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func isSingleCodeBug(s RecallSource) bool {
	blob := strings.ToLower(s.Text + " " + s.Pitfall)
	return containsAny(blob, "syntax error", "compile error", "compilation", "type error", "undefined:", "panic:") &&
		s.Sessions < 2 && !s.UserCorrected
}

func hasDurableAnchor(s RecallSource) bool {
	return strings.TrimSpace(s.Object) != "" || len(s.Entities) > 0 || s.Sessions >= 2 || s.UserCorrected
}

var secretPatterns = []string{
	"api_key=", "apikey=", "secret=", "password=", "passwd=", "token=", "bearer ",
	"-----begin", "/home/", "c:\\users\\",
}

func containsSecretPattern(blob string) bool {
	lower := strings.ToLower(blob)
	for _, p := range secretPatterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	// Bare IPv4 literal.
	if ipRE.MatchString(blob) {
		return true
	}
	return false
}

func conflictsWithHardRedline(s RecallSource, redlines []string) bool {
	if len(redlines) == 0 {
		return false
	}
	cur := norm.NewBigramSet(s.Text)
	for _, r := range redlines {
		if strings.TrimSpace(r) == "" {
			continue
		}
		if norm.JaccardSetsAtLeast(cur, norm.NewBigramSet(r), RecallDedupJaccard) {
			return true
		}
	}
	return false
}

func withinDays(date, day string, days int) bool {
	date = strings.TrimSpace(date)
	day = strings.TrimSpace(day)
	if date == "" || day == "" {
		return false
	}
	// Accept YYYY-MM-DD prefixes of RFC3339 timestamps.
	if len(date) >= 10 {
		date = date[:10]
	}
	if len(day) >= 10 {
		day = day[:10]
	}
	d1, err1 := time.Parse("2006-01-02", date)
	d2, err2 := time.Parse("2006-01-02", day)
	if err1 != nil || err2 != nil {
		return false
	}
	diff := d2.Sub(d1).Hours() / 24
	return diff >= -1 && diff <= float64(days)
}
