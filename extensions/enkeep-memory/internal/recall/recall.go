// Package recall is the look-up exit (0.2.0-beta.37, docs/exits.md "enkeep_recall"): the assistant or an agent asks
// for what the curator knows about a person, a project, a system or a kind of fork, and gets the best matching entry
// lines, each with its facet, status, last day and source kinds. It is what keeps the per-turn block short: facts,
// people and the ways of working that are not in the block stay here, asked for when needed (also after the
// conversation was compacted).
//
// The pool is every live entry outside the sensitive categories, candidates and dormant ones too (ranked lower); a
// people card's evaluation and inferred parts stay withheld by default and are returned only when the caller explicitly
// opts in with IncludePrivatePeople=true AND names the "relationships" category. Nothing calls a model;
// the line is the entry's exit wording when it has one, else its own text. The query is not kept anywhere.
package recall

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	DefaultLimit = 12
	MostLimit    = 30
	// MostBytes bounds the answer's lines together.
	MostBytes = 4000

	// v0.5 recall denoising constants:
	recallNearDupJaccard    = 0.60
	decisionSupersedeFactor = 0.40
	weakPassingStaleDays    = 14
)

// Query is one look-up.
type Query struct {
	Text   string
	Facets []entry.Facet // empty: every facet
	Limit  int
	// Categories are the categories the asker names (scene 3): an entry in a category
	// is given only when every one of its categories is named. Empty: general entries only.
	Categories []string
	// Today (optional YYYY-MM-DD) overrides the reference date for ephemeral (14/30d), passing-edge (14d), and
	// ops_runbook (45/60d) decay. When empty, Search falls back to the latest day in st.ActiveDays.
	Today string
	// IncludePrivatePeople opts into returning private people user_eval/inferred entries when Categories also names
	// entry.CatRelationships. Default false preserves strict exclusion.
	IncludePrivatePeople bool
}

// Hit is one entry line of an answer.
type Hit struct {
	ID     string
	Facet  entry.Facet
	Status entry.Status
	Last   string
	Kinds  []string
	Text   string
	Score  float64
	Cats   []string // the entry's categories (shown, so the asker knows what it was given)
	Hop    int      // 0: direct match; 1: 1-hop expanded via entity skeleton
	Via    string   // non-empty for 1-hop hits ("<entity>→<neighbor>")
	Quotes []string // up to 2 deduplicated L0 user original quote slices (<=80 runes, with date)
}

// Result is an answer, with what it counted (for the curator's per-day counts; the query itself is not kept).
type Result struct {
	Hits     []Hit
	Entities []EntityContext // 1-hop structural skeleton & anchored rules for matched entities
	Pool     int             // entries searched
}

var statusWeight = map[entry.Status]float64{entry.Stable: 1, entry.Shifting: 0.8, entry.Candidate: 0.7, entry.Dormant: 0.5}

var (
	weakNoisePredicates = map[string]bool{
		"about":       true,
		"same_circle": true,
	}
	weakPassingPredicates = map[string]bool{
		"allocated":  true,
		"blocked_by": true,
		"serves":     true,
		"waiting_on": true,
	}
	selfEndpointNames = map[string]bool{
		"self": true, "me": true, "myself": true, "user": true, "用户": true, "我": true, "本人": true, "自己": true,
	}
	selfCollabNoiseRe = regexp.MustCompile(`(?i)(?:(?:和|与|跟|同)\s*(?:self|me|用户|本人)\s*(?:合作|协作|共事)|(?:self|me|用户|本人)\s*(?:和|与|跟|同).{1,24}(?:合作|协作|共事)|\bcollaborates?\s+with\s+(?:self|me|user)\b|\bworks?\s+with\s+(?:self|me|user)\b)`)
	collabFillerRe    = regexp.MustCompile(`(?i)(?:合作关系|一起合作|共同合作|合作|协作|共事|一起工作|一起|工作|和|与|跟|同|有|在|的|进行|\bcollaborates?\b|\bworks?\b|\bworking\b|\bwith\b|\band\b)`)
	decisionCueRe     = regexp.MustCompile(`(?i)(?:决定|改为|切换为|切换到|定为|设为|调整为|升级为|迁移到|不再使用|已弃用|废弃|采用新|统一用|\b(?:decided\s+to|switched\s+to|changed\s+to|migrated\s+to|deprecated|replaced\s+with|set\s+to)\b)`)
)

func referenceDay(st *store.State, q Query) string {
	if q.Today != "" {
		return q.Today
	}
	if st != nil && len(st.ActiveDays) > 0 {
		return st.ActiveDays[len(st.ActiveDays)-1]
	}
	return ""
}

func contactName(st *store.State, person string) string {
	if st == nil || person == "" {
		return ""
	}
	if k := st.Contacts[person]; k != nil && k.Manual != "removed" {
		return graph.CanonicalName(k.Name, "person")
	}
	return ""
}

func userConfirmedRight(e *entry.Entry) bool {
	for i := len(e.Verdicts) - 1; i >= 0; i-- {
		if e.Verdicts[i].By == "user" {
			return e.Verdicts[i].Mark == "right"
		}
	}
	return false
}

func isSelfEndpoint(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	for _, p := range []string{"person:", "people:", "object:", "project:", "system:"} {
		s = strings.TrimPrefix(s, p)
	}
	return selfEndpointNames[strings.TrimSpace(s)]
}

// isWeakRelationEntry reports whether e is a noisy or stale relation triple that should be suppressed in recall
// (mirrors memsrc.IsWeakRelation plus bare "X 和 Y 合作" / "X 和 self 合作" noise triples).
func isWeakRelationEntry(st *store.State, e *entry.Entry, today string) bool {
	if e == nil || e.Facet != entry.World || strings.TrimSpace(e.Predicate) == "" {
		return false
	}
	if e.Pinned || (e.User != nil && strings.TrimSpace(e.User.Text) != "") || userConfirmedRight(e) {
		return false
	}
	p := strings.ToLower(strings.TrimSpace(e.Predicate))
	if weakNoisePredicates[p] || graph.IsStoppedPredicate(p) {
		return true
	}
	if weakPassingPredicates[p] {
		if today != "" && e.Last != "" {
			tNow, err1 := time.Parse("2006-01-02", today)
			tLast, err2 := time.Parse("2006-01-02", e.Last)
			if err1 == nil && err2 == nil && tNow.Sub(tLast) > weakPassingStaleDays*24*time.Hour {
				return true
			}
		}
		return false
	}
	if p == "collaborates_with" {
		if isSelfEndpoint(e.Subject) || isSelfEndpoint(e.Target) {
			return true
		}
		line := strings.TrimSpace(Line(e))
		if selfCollabNoiseRe.MatchString(line) {
			return true
		}
		// Strip Subject, Target, and generic collaboration filler words; if fewer than 4 substantive runes remain,
		// the entry is a bare boilerplate triple ("X 和 Y 合作") with no actionable context.
		rem := line
		for _, ep := range []string{cleanEntityRef(st, e.Subject), cleanEntityRef(st, e.Target), e.Subject, e.Target} {
			ep = strings.TrimSpace(ep)
			if ep != "" {
				rem = strings.ReplaceAll(rem, ep, " ")
				rem = strings.ReplaceAll(strings.ToLower(rem), strings.ToLower(ep), " ")
			}
		}
		rem = collabFillerRe.ReplaceAllString(rem, " ")
		if utf8.RuneCountInString(norm.Q(rem)) < 4 {
			return true
		}
	}
	return false
}

// EntryGateReason names the first recall admission gate that rejects an entry.
type EntryGateReason string

const (
	EntryGateAllowed            EntryGateReason = ""
	EntryGateNotLive            EntryGateReason = "not_live"
	EntryGateCategory           EntryGateReason = "category"
	EntryGateStatus             EntryGateReason = "status"
	EntryGatePrivatePeople      EntryGateReason = "private_people"
	EntryGateWorkOnlyLife       EntryGateReason = "work_only_life"
	EntryGateWeakRelation       EntryGateReason = "weak_relation"
	EntryGateGenericPeopleNoise EntryGateReason = "generic_people_noise"
	EntryGateEphemeralExpired   EntryGateReason = "ephemeral_expired"
)

// CheckEntryGate returns the first pool admission gate that rejects e. It runs
// the same predicates as usable, including contact-name normalization and
// removed-contact filtering, so read-only diagnostics share one source of truth.
func CheckEntryGate(st *store.State, e *entry.Entry, q Query, today string) EntryGateReason {
	if e == nil || !e.Live() {
		return EntryGateNotLive
	}
	if !e.Named(q.Categories) {
		return EntryGateCategory
	}
	if _, ok := statusWeight[e.Status]; !ok && !e.Pinned {
		return EntryGateStatus
	}
	if e.Facet == entry.People && (e.Part == entry.PartUserEval || e.Part == entry.PartInferred || e.Inferred) {
		if !(q.IncludePrivatePeople && slices.Contains(q.Categories, entry.CatRelationships)) {
			return EntryGatePrivatePeople
		}
	}
	if e.Domain == entry.Life && st != nil && st.Onboarding != nil && st.Onboarding.Use == entry.Work {
		return EntryGateWorkOnlyLife
	}
	if !e.Pinned && e.User == nil {
		if isWeakRelationEntry(st, e, today) {
			return EntryGateWeakRelation
		}
		if e.Facet == entry.People && entry.IsGenericPeopleNoise(e, contactName(st, e.Person)) {
			return EntryGateGenericPeopleNoise
		}
	}
	if today != "" && entry.EphemeralExpiredRecall(e, today) {
		return EntryGateEphemeralExpired
	}
	return EntryGateAllowed
}

// usable is the pool's gate: live, its categories all named by the look-up (none: general entries only),
// private people eval/inferred gated behind IncludePrivatePeople && relationships, not life content when the user
// chose "work only", not an expired ephemeral entry (>= 14d), not a weak relation triple, and not generic HR noise.
func usable(st *store.State, e *entry.Entry, q Query, today string) bool {
	return CheckEntryGate(st, e, q, today) == EntryGateAllowed
}

// Line is what an entry says in an answer: the user's own wording, else its exit wording, else its text; with when
// its rule does not hold (Exception) when that is not in it already.
func Line(e *entry.Entry) string { return Head(e) + Exception(e) }

// Head is Line without the exception.
func Head(e *entry.Entry) string {
	if e.Export != nil {
		if e.Export.User != "" {
			return e.Export.User
		}
		if e.Export.Text != "" && !e.Export.Withheld && e.User == nil {
			return e.Export.Text
		}
	}
	return e.Shown()
}

// exceptionMost is the longest exception a line carries, in characters.
const exceptionMost = 60

// Exception is "（例外：<when the rule does not hold>）" for a rule, a way of working or a choice that has one and whose
// line does not say it already; "" otherwise, and for what the user worded themselves.
func Exception(e *entry.Entry) string {
	x := strings.TrimSpace(e.Exception)
	if x == "" || e.User != nil || (e.Export != nil && e.Export.User != "") {
		return ""
	}
	switch e.Facet {
	case entry.Interaction, entry.Tools, entry.Workflow, entry.Judgement:
	default:
		return ""
	}
	x = strings.TrimRight(x, "。.；;")
	if strings.Contains(Head(e), x) {
		return ""
	}
	if r := []rune(x); len(r) > exceptionMost {
		x = string(r[:exceptionMost]) + "…"
	}
	return "（例外：" + x + "）"
}

// names are the canonical names an entry is about: its object, subject, target, scopes and card's person (plus aliases),
// enriched with canonical names of merged graph entities when available.
func names(st *store.State, e *entry.Entry) []string {
	return namesWithSkeleton(st, getSkeletonIdx(st), e)
}

func namesWithSkeleton(st *store.State, idx *skeletonIdx, e *entry.Entry) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		clean := graph.CanonicalName(s, "")
		if clean == "" {
			return
		}
		q := norm.Q(clean)
		if q != "" && !seen[q] {
			seen[q] = true
			out = append(out, clean)
		}
		if idx != nil && q != "" {
			for _, id := range idx.byNormIDs(q) {
				if cn := idx.nodeName(id); cn != "" {
					if cq := norm.Q(cn); cq != "" && !seen[cq] {
						seen[cq] = true
						out = append(out, cn)
					}
				}
			}
		}
	}
	add(e.Object)
	add(e.Subject)
	add(e.Target)
	for _, s := range e.Scopes {
		add(s.Name)
	}
	if e.Person != "" {
		if cn := contactName(st, e.Person); cn != "" {
			add(cn)
		}
		if st != nil {
			if k := st.Contacts[e.Person]; k != nil && k.Manual != "removed" {
				for _, alias := range k.Aliases {
					add(alias)
				}
			}
		}
	}
	return out
}

// bigrams are a normalized text's character pairs (a single character counts as one).
func bigrams(q string) map[string]int {
	r := []rune(q)
	out := map[string]int{}
	if len(r) == 1 {
		out[q]++
	}
	for i := 0; i+1 < len(r); i++ {
		out[string(r[i:i+2])]++
	}
	return out
}

// cover is the share of the query's bigrams the text has: how much of the query the text
// covers (a long entry is not penalised for saying more).
func cover(q, t map[string]int) float64 {
	n, hit := 0, 0
	for k, c := range q {
		n += c
		hit += min(c, t[k])
	}
	if n == 0 {
		return 0
	}
	return float64(hit) / float64(n)
}

// terms are the query's words of at least two characters (split at spaces and punctuation), normalized.
func terms(text string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == ',' || r == '，' || r == '、' || r == ';' || r == '；' || r == '/' || r == '|'
	}) {
		if q := norm.Q(f); utf8.RuneCountInString(q) >= 2 && !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	return out
}

type searchCand struct {
	e       *entry.Entry
	score   float64
	hop     int
	via     string
	text    string
	auth    int
	bg      norm.BigramSet
	bgReady bool
}

func (c *searchCand) ensureBG() norm.BigramSet {
	if !c.bgReady {
		c.bg = norm.NewBigramSet(c.text)
		c.bgReady = true
	}
	return c.bg
}

// entryAuthorityWeight ranks an entry's epistemic authority for v0.5 near-duplicate folding (higher wins).
func entryAuthorityWeight(e *entry.Entry) int {
	return entryAuthorityWeightWithState(nil, e)
}

func entryAuthorityWeightWithState(st *store.State, e *entry.Entry) int {
	if e == nil {
		return 0
	}
	if e.Pinned || entry.IsTrueUserOwned(e) {
		return 100
	}
	if e.Origin == entry.Seed && entry.NormalizeSeedTrustLevel(e.TrustLevel) == entry.SeedTrustUserConfirmed {
		return 95
	}
	bestEv := st.EntryBestEvidenceAuthorityWeight(e)
	if bestEv >= 0 {
		return bestEv
	}
	if e.Inferred || entry.IsAssistantNote(e.Origin) {
		return 30
	}
	return 60
}

// isUnverifiedReportedCandidate reports whether e is a non-Stable, non-pinned, non-user-edited entry whose
// evidence is exclusively reported or third-party attributed (such as an uncorroborated all-day ambient
// recording candidate). Such entries must not supersede older facts in recall or be pulled in as anchored
// decisions during entity expansion.
func isUnverifiedReportedCandidate(e *entry.Entry) bool {
	return isUnverifiedReportedCandidateWithState(nil, e)
}

func isUnverifiedReportedCandidateWithState(st *store.State, e *entry.Entry) bool {
	if e == nil || e.Status == entry.Stable || e.Pinned || e.User != nil {
		return false
	}
	return st.EntryEvidenceAllReported(e)
}

// isDecisionOrDurable reports whether e represents a decision or durable rule/declaration that should supersede
// older facts on the same topic.
func isDecisionOrDurable(e *entry.Entry, text string) bool {
	return isDecisionOrDurableWithState(nil, e, text)
}

func isDecisionOrDurableWithState(st *store.State, e *entry.Entry, text string) bool {
	if e == nil || isUnverifiedReportedCandidateWithState(st, e) {
		return false
	}
	t := strings.ToLower(strings.TrimSpace(e.Type))
	p := strings.ToLower(strings.TrimSpace(e.Predicate))
	switch t {
	case "decision", "decided", "committed", "rule", "correction":
		return true
	}
	switch p {
	case "decided", "decides", "committed":
		return true
	}
	if slices.Contains(e.Flags, "durable") || e.Clock == entry.ClockGuardrail || e.Clock == entry.ClockDeclaration {
		return true
	}
	if entry.IsTrueUserOwned(e) && e.Facet != entry.World {
		return true
	}
	return decisionCueRe.MatchString(text)
}

func topicEntityKeys(st *store.State, e *entry.Entry) map[string]bool {
	out := map[string]bool{}
	for _, n := range entryEntityNames(st, e) {
		nq := graph.NormKey(n, "")
		if utf8.RuneCountInString(nq) >= 2 && !isGenericOrHexEntity(nq) {
			out[nq] = true
		}
	}
	return out
}

func shareAnyTopicKey(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

// applyDecisionSupersedeDemotion applies a 0.4x score demotion to older facts when a strictly newer decision/durable
// entry covers the same entity/topic (preventing stale parameters from outranking newer decisions).
func applyDecisionSupersedeDemotion(st *store.State, cs []searchCand) {
	if len(cs) < 2 {
		return
	}
	var decIdx []int
	for i := range cs {
		if cs[i].e.Last != "" && isDecisionOrDurableWithState(st, cs[i].e, cs[i].text) {
			decIdx = append(decIdx, i)
		}
	}
	if len(decIdx) == 0 {
		return
	}
	// Sort decisions by Last DESC so inner loops break as soon as cs[j].e.Last <= cs[i].e.Last.
	sort.Slice(decIdx, func(a, b int) bool {
		return cs[decIdx[a]].e.Last > cs[decIdx[b]].e.Last
	})
	newestDecLast := cs[decIdx[0]].e.Last
	newestEmptyDecLast := ""
	for _, j := range decIdx {
		bg := cs[j].ensureBG()
		if bg.Len() == 0 && newestEmptyDecLast == "" {
			newestEmptyDecLast = cs[j].e.Last
		}
	}

	topics := make([]map[string]bool, len(cs))
	topicsReady := make([]bool, len(cs))
	topicsOf := func(idx int) map[string]bool {
		if !topicsReady[idx] {
			topics[idx] = topicEntityKeys(st, cs[idx].e)
			topicsReady[idx] = true
		}
		return topics[idx]
	}

	matchesTopic := func(i, j, shared, na, nb int) bool {
		overlap := float64(shared) / float64(min(na, nb))
		if overlap >= 0.35 || float64(shared)/float64(na+nb-shared) >= 0.25 {
			return true
		}
		if shared >= 2 || overlap >= 0.20 {
			return shareAnyTopicKey(topicsOf(i), topicsOf(j))
		}
		return false
	}

	if len(decIdx) <= 64 {
		for i := range cs {
			if cs[i].e.Pinned || cs[i].e.Last == "" || cs[i].e.Last >= newestDecLast {
				continue
			}
			bgI := cs[i].ensureBG()
			na := bgI.Len()
			if na == 0 {
				if newestEmptyDecLast > cs[i].e.Last {
					cs[i].score *= decisionSupersedeFactor
				}
				continue
			}
			for _, j := range decIdx {
				if cs[j].e.Last <= cs[i].e.Last {
					break
				}
				bgJ := cs[j].bg
				nb := bgJ.Len()
				if nb == 0 {
					continue
				}
				shared := norm.SharedSets(bgI, bgJ)
				if shared > 0 && matchesTopic(i, j, shared, na, nb) {
					cs[i].score *= decisionSupersedeFactor
					break
				}
			}
		}
		return
	}

	// Inverted bigram index over decIdx; each posting list inherits Last DESC order for early termination.
	byBigram := make(map[uint64][]int, len(decIdx)*8)
	for dPos, j := range decIdx {
		for _, g := range cs[j].bg.Values() {
			byBigram[g] = append(byBigram[g], dPos)
		}
	}
	counts := make([]int, len(decIdx))
	touched := make([]int, 0, 64)

	for i := range cs {
		if cs[i].e.Pinned || cs[i].e.Last == "" || cs[i].e.Last >= newestDecLast {
			continue
		}
		bgI := cs[i].ensureBG()
		na := bgI.Len()
		if na == 0 {
			if newestEmptyDecLast > cs[i].e.Last {
				cs[i].score *= decisionSupersedeFactor
			}
			continue
		}
		lastI := cs[i].e.Last
		for _, g := range bgI.Values() {
			for _, dPos := range byBigram[g] {
				if cs[decIdx[dPos]].e.Last <= lastI {
					break
				}
				if counts[dPos] == 0 {
					touched = append(touched, dPos)
				}
				counts[dPos]++
			}
		}
		demoted := false
		for _, dPos := range touched {
			j := decIdx[dPos]
			if matchesTopic(i, j, counts[dPos], na, cs[j].bg.Len()) {
				demoted = true
				break
			}
		}
		for _, dPos := range touched {
			counts[dPos] = 0
		}
		touched = touched[:0]
		if demoted {
			cs[i].score *= decisionSupersedeFactor
		}
	}
}

func preferDupWinner(a, b searchCand) bool {
	if math.Abs(a.score-b.score) > 0.25 {
		return a.score > b.score
	}
	if a.auth != b.auth {
		return a.auth > b.auth
	}
	if a.e.Last != b.e.Last {
		return a.e.Last > b.e.Last
	}
	if a.score != b.score {
		return a.score > b.score
	}
	wa, wb := a.e.Count*max(1, len(a.e.Kinds)), b.e.Count*max(1, len(b.e.Kinds))
	if wa != wb {
		return wa > wb
	}
	return a.e.ID < b.e.ID
}

// foldNearDuplicates collapses near-duplicate recall candidates (norm.Jaccard >= 0.60), retaining the higher-authority
// and newer representative within each duplicate cluster.
func foldNearDuplicates(cs []searchCand) []searchCand {
	return foldNearDuplicatesLimit(cs, 0)
}

// foldNearDuplicatesLimit folds near-duplicates on score-sorted cs with deterministic early termination for Top-K
// recall (limit > 0), avoiding O(N^2) bigram map churn on broad queries while preserving exact Top-K semantics.
func foldNearDuplicatesLimit(cs []searchCand, limit int) []searchCand {
	if len(cs) < 2 {
		return cs
	}
	maxKept := 0
	if limit > 0 {
		maxKept = max(limit*6, 128)
	}
	initCap := len(cs)
	if maxKept > 0 && initCap > maxKept {
		initCap = maxKept
	}
	kept := make([]searchCand, 0, initCap)
	minKeptScore := math.Inf(1)

	for idx := range cs {
		c := &cs[idx]
		if maxKept > 0 && len(kept) >= maxKept {
			// cs is sorted by score DESC: once c.score falls > 0.25 below minKeptScore, no remaining
			// candidate can replace any kept[j] via preferDupWinner or outrank kept[0..maxKept-1].
			if c.score < minKeptScore-0.25 {
				break
			}
			// Replacement-only fast path once kept has >= maxKept clusters scoring >= c.score (or 2*maxKept cap).
			if c.score <= minKeptScore || len(kept) >= maxKept*2 {
				var cBG norm.BigramSet
				cBGReady := false
				for j := range kept {
					if !preferDupWinner(*c, kept[j]) {
						continue
					}
					if !cBGReady {
						cBG = c.ensureBG()
						cBGReady = true
					}
					if kept[j].text != c.text && !norm.JaccardSetsAtLeast(kept[j].bg, cBG, recallNearDupJaccard) {
						continue
					}
					// Verify no earlier kept[m] (m < j) already claimed c as a near-duplicate.
					claimedEarlier := false
					for m := 0; m < j; m++ {
						if kept[m].text == c.text || norm.JaccardSetsAtLeast(kept[m].bg, cBG, recallNearDupJaccard) {
							claimedEarlier = true
							break
						}
					}
					if !claimedEarlier {
						kept[j] = *c
						kept[j].bg = cBG
						kept[j].bgReady = true
						if c.score < minKeptScore {
							minKeptScore = c.score
						}
					}
					break
				}
				continue
			}
		}

		cBG := c.ensureBG()
		merged := false
		for i := range kept {
			if kept[i].text == c.text || norm.JaccardSetsAtLeast(kept[i].bg, cBG, recallNearDupJaccard) {
				if preferDupWinner(*c, kept[i]) {
					kept[i] = *c
					kept[i].bg = cBG
					kept[i].bgReady = true
					if c.score < minKeptScore {
						minKeptScore = c.score
					}
				}
				merged = true
				break
			}
		}
		if !merged {
			nc := *c
			nc.bg = cBG
			nc.bgReady = true
			kept = append(kept, nc)
			if nc.score < minKeptScore {
				minKeptScore = nc.score
			}
		}
	}
	return kept
}

func sortSearchCands(cs []searchCand) {
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].score != cs[j].score {
			return cs[i].score > cs[j].score
		}
		if cs[i].auth != cs[j].auth {
			return cs[i].auth > cs[j].auth
		}
		wi, wj := cs[i].e.Count*max(1, len(cs[i].e.Kinds)), cs[j].e.Count*max(1, len(cs[j].e.Kinds))
		if wi != wj {
			return wi > wj
		}
		if cs[i].e.Last != cs[j].e.Last {
			return cs[i].e.Last > cs[j].e.Last
		}
		return cs[i].e.ID < cs[j].e.ID
	})
}

// Search ranks the pool for a query: how much of the query the entry's text and names cover, doubled when a query
// word is one of the names the entry is about, times the status weight; demotes stale facts superseded by newer
// same-topic decisions, folds Jaccard >= 0.60 near-duplicates preferring higher authority and recency, and caps by
// limit and MostBytes.
func Search(st *store.State, q Query) Result {
	var res Result
	qq := graph.NormKey(q.Text, "")
	if qq == "" {
		return res
	}
	today := referenceDay(st, q)
	qb := bigrams(qq)
	words := terms(q.Text)
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MostLimit)

	var cs []searchCand
	directIDs := map[string]bool{}
	for _, e := range st.Entries {
		if len(q.Facets) > 0 && !slices.Contains(q.Facets, e.Facet) {
			continue
		}
		if !usable(st, e, q, today) {
			continue
		}
		res.Pool++
		ns := names(st, e)
		if o := graph.CanonicalName(e.Impact.Object, ""); o != "" {
			ns = append(ns, o)
		}
		line := strings.Join(strings.Fields(Line(e)), " ")
		body := norm.Q(line + " " + e.Situation + " " + e.Choice + " " + strings.Join(ns, " "))
		s := cover(qb, bigrams(body))
		if strings.Contains(body, qq) {
			s += 0.5
		}
		for _, n := range ns {
			nq := norm.Q(n)
			if nq == "" {
				continue
			}
			if nq == qq || slices.Contains(words, nq) || (utf8.RuneCountInString(nq) >= 2 && strings.Contains(qq, nq)) {
				s *= 2
				break
			}
		}
		if s < 0.2 {
			continue
		}
		w := statusWeight[e.Status]
		if e.Pinned {
			w = 1
		}
		if today != "" {
			w *= entry.OpsRunbookWeight(e, today)
		}
		directIDs[e.ID] = true
		cs = append(cs, searchCand{e: e, score: s * w, text: line, auth: entryAuthorityWeightWithState(st, e)})
	}
	entities, hopCands := expandEntities(st, q, qq, words, today)
	return finalizeSearchResult(st, res, cs, directIDs, entities, hopCands, limit)
}

func finalizeSearchResult(st *store.State, res Result, cs []searchCand, directIDs map[string]bool, entities []EntityContext, hopCands map[string]hopCand, limit int) Result {
	res.Entities = entities
	for id, hc := range hopCands {
		if directIDs[id] {
			continue
		}
		line := strings.Join(strings.Fields(Line(hc.e)), " ")
		cs = append(cs, searchCand{e: hc.e, score: hc.score, hop: 1, via: hc.via, text: line, auth: entryAuthorityWeightWithState(st, hc.e)})
	}

	applyDecisionSupersedeDemotion(st, cs)
	sortSearchCands(cs)
	cs = foldNearDuplicatesLimit(cs, limit)
	sortSearchCands(cs)

	size := 0
	for _, c := range cs {
		if len(res.Hits) == limit {
			break
		}
		h := Hit{ID: c.e.ID, Facet: c.e.Facet, Status: c.e.Status, Last: c.e.Last, Kinds: c.e.Kinds, Text: c.text, Score: c.score,
			Cats: c.e.Cats(), Hop: c.hop, Via: c.via, Quotes: UserQuotesWith(st, c.e, quotesPerEntity)}
		if size+len(Format(h)) > MostBytes {
			continue
		}
		size += len(Format(h))
		res.Hits = append(res.Hits, h)
	}
	return res
}

// Index is an immutable, concurrency-safe inverted index over a read-only
// *store.State snapshot. Building it scans st.Entries once; repeated queries
// via SearchWithIndex narrow candidates through character-bigram and entity
// posting lists while running the exact same scoring, demotion, deduplication,
// and truncation logic as Search.
type Index struct {
	st                *store.State
	skel              *skeletonIdx
	docs              []indexedDoc
	byBigram          map[uint64][]int32
	byEntityNorm      map[string][]int32
	generalByFacet    map[entry.Facet]int
	generalTotal      int
	gatedDocs         []int32 // docs with categories or private-people gating
	dynamicExpiryDocs []int32 // un-gated docs subject to weak-passing or ephemeral decay
	graphEnts         []indexedEntity
	contactEnts       []indexedEntity
	fallbackEnts      []indexedFallbackEntity
	buildScans        int
}

type indexedDoc struct {
	e               *entry.Entry
	line            string
	body            string
	nameNorms       []string // non-empty norm.Q(n) for n in names+impact.object
	entityNorms     []string // graph.NormKey(n, "") in entryEntityNames order
	auth            int
	isPrivatePeople bool
	hasCats         bool
	isWeakPassing   bool
	isEphemeral     bool
	isAnchored      bool
	isSkeletonWorld bool
	worldPred       string
	worldSubj       string
	worldTgt        string
}

type indexedEntity struct {
	name       string
	typ        string
	nodeID     string
	canonNorm  string
	aliasNorms []string
	norms      map[string]bool
}

type indexedFallbackEntity struct {
	normKey string
	canon   string
}

// BuildScans reports how many full st.Entries scans NewIndex performed (1 for a
// non-nil state, 0 for nil).
func (idx *Index) BuildScans() int {
	if idx == nil {
		return 0
	}
	return idx.buildScans
}

func packBigram(a, b rune) uint64 {
	return (uint64(uint32(a)) << 32) | uint64(uint32(b))
}

func coverPacked(qb map[uint64]int, qTotal int, body string) float64 {
	if qTotal == 0 {
		return 0
	}
	hits := make(map[uint64]int, min(len(qb), 16))
	hit := 0
	var prev rune
	hasPrev := false
	for _, r := range body {
		if hasPrev {
			k := packBigram(prev, r)
			if want, ok := qb[k]; ok && hits[k] < want {
				hits[k]++
				hit++
				if hit == qTotal {
					return 1
				}
			}
		}
		prev = r
		hasPrev = true
	}
	return float64(hit) / float64(qTotal)
}

func cleanEntityRefWithSkeleton(st *store.State, skel *skeletonIdx, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(raw), "person:") && st != nil {
		if k := st.Contacts[raw]; k != nil && k.Manual != "removed" && k.Name != "" {
			raw = k.Name
		}
	}
	clean := graph.CanonicalName(raw, "")
	if skel != nil && clean != "" {
		if ids := skel.byNormIDs(norm.Q(clean)); len(ids) == 1 {
			if cn := skel.nodeName(ids[0]); cn != "" {
				return cn
			}
		}
	}
	return clean
}

func classifyStaticWeakRelation(st *store.State, e *entry.Entry) (reject bool, passing bool) {
	if e == nil || e.Facet != entry.World || strings.TrimSpace(e.Predicate) == "" {
		return false, false
	}
	if e.Pinned || (e.User != nil && strings.TrimSpace(e.User.Text) != "") || userConfirmedRight(e) {
		return false, false
	}
	p := strings.ToLower(strings.TrimSpace(e.Predicate))
	if weakNoisePredicates[p] || graph.IsStoppedPredicate(p) {
		return true, false
	}
	if weakPassingPredicates[p] {
		return false, true
	}
	if p == "collaborates_with" {
		return isWeakRelationEntry(st, e, ""), false
	}
	return false, false
}

// NewIndex builds an immutable recall inverted index over st in a single pass
// over st.Entries. The caller must treat st as read-only while using the index.
func NewIndex(st *store.State) *Index {
	if st == nil {
		return &Index{}
	}
	skel := getSkeletonIdx(st)
	idx := &Index{
		st:             st,
		skel:           skel,
		docs:           make([]indexedDoc, 0, len(st.Entries)),
		byBigram:       make(map[uint64][]int32, min(len(st.Entries)*4, 65536)),
		byEntityNorm:   make(map[string][]int32),
		generalByFacet: make(map[entry.Facet]int, len(entry.Facets)),
		buildScans:     1,
	}

	// Precompute graph entities in deterministic sorted ID order (mirrors matchEntities).
	if st.Graph != nil {
		allNames := map[string][]string{}
		var ids []string
		for id, n := range st.Graph.Nodes {
			if n == nil || n.Status == "not_entity" || n.Status == "archived" || id == "me" {
				continue
			}
			rootID := st.Graph.Resolve(id)
			root := st.Graph.Nodes[rootID]
			if rootID == "me" || !isActiveGraphNode(root) {
				continue
			}
			if id == rootID {
				ids = append(ids, id)
			}
			allNames[rootID] = append(allNames[rootID], n.Name)
			for _, a := range n.Aliases {
				allNames[rootID] = append(allNames[rootID], a.Name)
			}
		}
		sort.Strings(ids)
		idx.graphEnts = make([]indexedEntity, 0, len(ids))
		for _, id := range ids {
			n := st.Graph.Nodes[id]
			canon := graph.CanonicalName(n.Name, n.Type)
			if canon == "" {
				continue
			}
			key := norm.Q(canon)
			ns := map[string]bool{}
			if key != "" {
				ns[key] = true
			}
			aliasNorms := make([]string, 0, len(allNames[id]))
			for _, raw := range allNames[id] {
				aq := graph.NormKey(raw, n.Type)
				aliasNorms = append(aliasNorms, aq)
				if utf8.RuneCountInString(aq) >= 2 {
					ns[aq] = true
				}
			}
			idx.graphEnts = append(idx.graphEnts, indexedEntity{
				name:       canon,
				typ:        n.Type,
				nodeID:     id,
				canonNorm:  key,
				aliasNorms: aliasNorms,
				norms:      ns,
			})
		}
	} else if gh := st.GraphHotIndex(); gh != nil && len(gh.GraphEntities) > 0 {
		idx.graphEnts = make([]indexedEntity, 0, len(gh.GraphEntities))
		for _, ge := range gh.GraphEntities {
			canon := graph.CanonicalName(ge.Name, ge.Type)
			if canon == "" {
				continue
			}
			key := norm.Q(canon)
			ns := map[string]bool{}
			if key != "" {
				ns[key] = true
			}
			aliasNorms := make([]string, 0, len(ge.AllNames))
			for _, raw := range ge.AllNames {
				aq := graph.NormKey(raw, ge.Type)
				aliasNorms = append(aliasNorms, aq)
				if utf8.RuneCountInString(aq) >= 2 {
					ns[aq] = true
				}
			}
			idx.graphEnts = append(idx.graphEnts, indexedEntity{
				name:       canon,
				typ:        ge.Type,
				nodeID:     ge.NodeID,
				canonNorm:  key,
				aliasNorms: aliasNorms,
				norms:      ns,
			})
		}
	}

	// Precompute contacts in deterministic sorted key order (mirrors matchEntities).
	if len(st.Contacts) > 0 {
		contactKeys := make([]string, 0, len(st.Contacts))
		for k := range st.Contacts {
			contactKeys = append(contactKeys, k)
		}
		sort.Strings(contactKeys)
		idx.contactEnts = make([]indexedEntity, 0, len(contactKeys))
		for _, k := range contactKeys {
			ct := st.Contacts[k]
			if ct == nil || ct.Manual == "removed" {
				continue
			}
			cn := graph.CanonicalName(ct.Name, "person")
			if cn == "" || entry.IsGenericPersonName(cn) {
				continue
			}
			nq := norm.Q(cn)
			ns := map[string]bool{nq: true}
			aliasNorms := make([]string, 0, len(ct.Aliases))
			for _, alias := range ct.Aliases {
				aq := graph.NormKey(alias, "person")
				aliasNorms = append(aliasNorms, aq)
				if !isGenericOrHexEntity(aq) {
					ns[aq] = true
				}
			}
			idx.contactEnts = append(idx.contactEnts, indexedEntity{
				name:       cn,
				typ:        "person",
				canonNorm:  nq,
				aliasNorms: aliasNorms,
				norms:      ns,
			})
		}
	}

	// Single full scan over st.Entries in deterministic ID order.
	eids := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		eids = append(eids, id)
	}
	sort.Strings(eids)

	workOnly := st.Onboarding != nil && st.Onboarding.Use == entry.Work
	seenFallback := map[string]bool{}
	seenBG := map[uint64]struct{}{}
	seenEnt := map[string]struct{}{}

	for _, id := range eids {
		e := st.Entries[id]
		if e == nil {
			continue
		}
		baseNames := namesWithSkeleton(st, skel, e)
		for _, raw := range baseNames {
			nq := graph.NormKey(raw, "")
			if nq == "" || seenFallback[nq] {
				continue
			}
			seenFallback[nq] = true
			if !isGenericOrHexEntity(nq) {
				idx.fallbackEnts = append(idx.fallbackEnts, indexedFallbackEntity{
					normKey: nq,
					canon:   graph.CanonicalName(raw, ""),
				})
			}
		}

		// Static usability gate (independent of query and today).
		if !e.Live() {
			continue
		}
		if _, ok := statusWeight[e.Status]; !ok && !e.Pinned {
			continue
		}
		if e.Domain == entry.Life && workOnly {
			continue
		}
		isWeakPassing := false
		if !e.Pinned && e.User == nil {
			reject, passing := classifyStaticWeakRelation(st, e)
			if reject {
				continue
			}
			isWeakPassing = passing
			if e.Facet == entry.People && entry.IsGenericPeopleNoise(e, contactName(st, e.Person)) {
				continue
			}
		}

		ns := baseNames
		if o := graph.CanonicalName(e.Impact.Object, ""); o != "" {
			ns = append(slices.Clone(baseNames), o)
		}
		line := strings.Join(strings.Fields(Line(e)), " ")
		body := norm.Q(line + " " + e.Situation + " " + e.Choice + " " + strings.Join(ns, " "))

		var nameNorms []string
		var entityNorms []string
		if len(ns) > 0 {
			nameNorms = make([]string, 0, len(ns))
			entityNorms = make([]string, 0, len(ns))
			for _, n := range ns {
				if nq := norm.Q(n); nq != "" {
					nameNorms = append(nameNorms, nq)
				}
				if ek := graph.NormKey(n, ""); ek != "" {
					entityNorms = append(entityNorms, ek)
				}
			}
		}

		isPrivatePeople := e.Facet == entry.People && (e.Part == entry.PartUserEval || e.Part == entry.PartInferred || e.Inferred)
		hasCats := len(e.Cats()) > 0
		isEphemeral := !e.Pinned && !entry.NeverDormant(e) && entry.IsEphemeral(e)
		isAnchored := isAnchoredRuleOrDecisionWithState(st, e)
		isSkelWorld := e.Facet == entry.World && !graph.IsStoppedPredicate(e.Predicate) && entry.IsSkeletonPredicate(e.Predicate)
		var worldPred, worldSubj, worldTgt string
		if isSkelWorld {
			worldPred = strings.ToLower(strings.TrimSpace(e.Predicate))
			worldSubj = cleanEntityRefWithSkeleton(st, skel, e.Subject)
			worldTgt = cleanEntityRefWithSkeleton(st, skel, e.Target)
		}

		docIdx := int32(len(idx.docs))
		idx.docs = append(idx.docs, indexedDoc{
			e:               e,
			line:            line,
			body:            body,
			nameNorms:       nameNorms,
			entityNorms:     entityNorms,
			auth:            entryAuthorityWeightWithState(st, e),
			isPrivatePeople: isPrivatePeople,
			hasCats:         hasCats,
			isWeakPassing:   isWeakPassing,
			isEphemeral:     isEphemeral,
			isAnchored:      isAnchored,
			isSkeletonWorld: isSkelWorld,
			worldPred:       worldPred,
			worldSubj:       worldSubj,
			worldTgt:        worldTgt,
		})

		if hasCats || isPrivatePeople {
			idx.gatedDocs = append(idx.gatedDocs, docIdx)
		} else {
			idx.generalTotal++
			idx.generalByFacet[e.Facet]++
			if isWeakPassing || isEphemeral {
				idx.dynamicExpiryDocs = append(idx.dynamicExpiryDocs, docIdx)
			}
		}

		// Populate character-bigram inverted posting lists (deduped per doc).
		clear(seenBG)
		var prev rune
		hasPrev := false
		for _, r := range body {
			if hasPrev {
				k := packBigram(prev, r)
				if _, dup := seenBG[k]; !dup {
					seenBG[k] = struct{}{}
					idx.byBigram[k] = append(idx.byBigram[k], docIdx)
				}
			}
			prev = r
			hasPrev = true
		}

		// Populate normalized entity-name posting lists (deduped per doc).
		if len(entityNorms) > 0 {
			clear(seenEnt)
			for _, ek := range entityNorms {
				if _, dup := seenEnt[ek]; !dup {
					seenEnt[ek] = struct{}{}
					idx.byEntityNorm[ek] = append(idx.byEntityNorm[ek], docIdx)
				}
			}
		}
	}

	return idx
}

func docDynamicExpired(d *indexedDoc, today string, tNow time.Time, hasTNow bool) bool {
	if today == "" {
		return false
	}
	if d.isWeakPassing && hasTNow && d.e.Last != "" {
		if tLast, err := time.Parse("2006-01-02", d.e.Last); err == nil && tNow.Sub(tLast) > weakPassingStaleDays*24*time.Hour {
			return true
		}
	}
	if d.isEphemeral && entry.EphemeralExpiredRecall(d.e, today) {
		return true
	}
	return false
}

func docUsableDynamic(d *indexedDoc, q Query, today string, tNow time.Time, hasTNow bool) bool {
	if d.hasCats && !d.e.Named(q.Categories) {
		return false
	}
	if d.isPrivatePeople {
		if !(q.IncludePrivatePeople && slices.Contains(q.Categories, entry.CatRelationships)) {
			return false
		}
	}
	return !docDynamicExpired(d, today, tNow, hasTNow)
}

func (idx *Index) poolCount(q Query, today string, tNow time.Time, hasTNow bool) int {
	pool := 0
	if len(q.Facets) == 0 {
		pool = idx.generalTotal
	} else {
		seenF := make(map[entry.Facet]bool, len(q.Facets))
		for _, f := range q.Facets {
			if !seenF[f] {
				seenF[f] = true
				pool += idx.generalByFacet[f]
			}
		}
	}
	if today != "" {
		for _, di := range idx.dynamicExpiryDocs {
			d := &idx.docs[di]
			if len(q.Facets) > 0 && !slices.Contains(q.Facets, d.e.Facet) {
				continue
			}
			if docDynamicExpired(d, today, tNow, hasTNow) {
				pool--
			}
		}
	}
	for _, di := range idx.gatedDocs {
		d := &idx.docs[di]
		if len(q.Facets) > 0 && !slices.Contains(q.Facets, d.e.Facet) {
			continue
		}
		if docUsableDynamic(d, q, today, tNow, hasTNow) {
			pool++
		}
	}
	return pool
}

func matchEntitiesWithIndex(idx *Index, qq string, words []string) []matchedEntity {
	var cands []matchedEntity
	seen := map[string]bool{}
	matches := func(nq string) (ok, exact bool) {
		if isGenericOrHexEntity(nq) {
			return false, false
		}
		if isPureASCII(nq) {
			if len(nq) < 3 {
				return false, false
			}
			if nq == qq || slices.Contains(words, nq) {
				return true, true
			}
			return false, false
		}
		if nq == qq || slices.Contains(words, nq) {
			return true, true
		}
		if strings.Contains(qq, nq) {
			return true, false
		}
		return false, false
	}

	for i := range idx.graphEnts {
		ge := &idx.graphEnts[i]
		ok, exact := matches(ge.canonNorm)
		if !ok {
			for _, aq := range ge.aliasNorms {
				if aok, aex := matches(aq); aok {
					ok, exact = true, exact || aex
					break
				}
			}
		}
		if !ok || ge.canonNorm == "" || seen[ge.canonNorm] {
			continue
		}
		seen[ge.canonNorm] = true
		cands = append(cands, matchedEntity{
			name:   ge.name,
			typ:    ge.typ,
			nodeID: ge.nodeID,
			norms:  ge.norms,
			exact:  exact,
		})
	}

	for i := range idx.contactEnts {
		ce := &idx.contactEnts[i]
		if seen[ce.canonNorm] {
			continue
		}
		ok, exact := matches(ce.canonNorm)
		if !ok {
			for _, aq := range ce.aliasNorms {
				if aok, aex := matches(aq); aok {
					ok, exact = true, exact || aex
					break
				}
			}
		}
		if ok {
			seen[ce.canonNorm] = true
			cands = append(cands, matchedEntity{
				name:  ce.name,
				typ:   ce.typ,
				norms: ce.norms,
				exact: exact,
			})
		}
	}

	if len(cands) == 0 {
		for i := range idx.fallbackEnts {
			fe := &idx.fallbackEnts[i]
			if seen[fe.normKey] {
				continue
			}
			if ok, exact := matches(fe.normKey); ok {
				seen[fe.normKey] = true
				cands = append(cands, matchedEntity{
					name:  fe.canon,
					norms: map[string]bool{fe.normKey: true},
					exact: exact,
				})
			}
		}
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].exact != cands[j].exact {
			return cands[i].exact
		}
		li, lj := utf8.RuneCountInString(cands[i].name), utf8.RuneCountInString(cands[j].name)
		if li != lj {
			return li > lj
		}
		if (cands[i].nodeID != "") != (cands[j].nodeID != "") {
			return cands[i].nodeID != ""
		}
		return cands[i].name < cands[j].name
	})
	if len(cands) > maxMatchedEnts {
		cands = cands[:maxMatchedEnts]
	}
	return cands
}

func collectDocsByEntityNorms(byEntityNorm map[string][]int32, keys map[string]bool) []int32 {
	var out []int32
	seen := make(map[int32]struct{})
	for k := range keys {
		for _, di := range byEntityNorm[k] {
			if _, ok := seen[di]; !ok {
				seen[di] = struct{}{}
				out = append(out, di)
			}
		}
	}
	slices.Sort(out)
	return out
}

func collectDocsByNeighborMap(byEntityNorm map[string][]int32, neighbors map[string]string) []int32 {
	var out []int32
	seen := make(map[int32]struct{})
	for k := range neighbors {
		for _, di := range byEntityNorm[k] {
			if _, ok := seen[di]; !ok {
				seen[di] = struct{}{}
				out = append(out, di)
			}
		}
	}
	slices.Sort(out)
	return out
}

func expandEntitiesWithIndex(idx *Index, q Query, qq string, words []string, today string, tNow time.Time, hasTNow bool) ([]EntityContext, map[string]hopCand) {
	matched := matchEntitiesWithIndex(idx, qq, words)
	if len(matched) == 0 {
		return nil, nil
	}
	skel := idx.skel
	st := idx.st
	var contexts []EntityContext
	hopCands := map[string]hopCand{}

	for _, ent := range matched {
		ec := EntityContext{Name: ent.name, Type: ent.typ}
		edgeSeen := map[string]bool{}
		neighbors := map[string]string{}

		addEdge := func(se SkeletonEdge, otherName string) {
			u, v := norm.Q(se.From), norm.Q(se.To)
			key := u + "|" + se.Predicate + "|" + v
			if se.Predicate == "collaborates_with" && u > v {
				key = v + "|" + se.Predicate + "|" + u
			}
			if edgeSeen[key] || len(ec.Skeleton) >= maxSkeletonOut {
				return
			}
			edgeSeen[key] = true
			ec.Skeleton = append(ec.Skeleton, se)
			if otherName != "" && otherName != "用户" {
				if oq := norm.Q(otherName); !isGenericOrHexEntity(oq) && !ent.norms[oq] {
					neighbors[oq] = otherName
				}
			}
		}

		// 1. Structural skeleton edges from st.Graph.
		if skel != nil && ent.nodeID != "" {
			edges := skel.adjEdges(ent.nodeID)
			inDeps := 0
			for _, ae := range edges {
				if ae.edge.Predicate == "depends_on" && ent.norms[norm.Q(ae.edge.To)] && !ent.norms[norm.Q(ae.edge.From)] {
					inDeps++
				}
			}
			for _, ae := range edges {
				if inDeps > 2 && ae.edge.Predicate == "depends_on" && ent.norms[norm.Q(ae.edge.To)] && !ent.norms[norm.Q(ae.edge.From)] {
					continue
				}
				addEdge(ae.edge, ae.otherName)
			}
		}

		// 2. Structural skeleton edges & local rules / ops_runbooks anchored on ent.
		var ruleDocs []*indexedDoc
		for _, di := range collectDocsByEntityNorms(idx.byEntityNorm, ent.norms) {
			d := &idx.docs[di]
			if !docUsableDynamic(d, q, today, tNow, hasTNow) {
				continue
			}
			if d.isSkeletonWorld && d.worldSubj != "" && d.worldTgt != "" {
				if !(d.worldPred == "collaborates_with" && (isSelfEndpoint(d.worldSubj) || isSelfEndpoint(d.worldTgt))) {
					other := d.worldTgt
					if ent.norms[norm.Q(d.worldTgt)] {
						other = d.worldSubj
					}
					addEdge(SkeletonEdge{
						From:      d.worldSubj,
						Predicate: d.worldPred,
						To:        d.worldTgt,
						ValidFrom: firstNonEmptyStr(d.e.ValidFrom, d.e.Last),
					}, other)
				}
			}
			if len(q.Facets) > 0 && !slices.Contains(q.Facets, d.e.Facet) {
				continue
			}
			if d.isAnchored {
				ruleDocs = append(ruleDocs, d)
			}
		}

		sort.SliceStable(ruleDocs, func(i, j int) bool {
			wi, wj := entryRankWeight(st, ruleDocs[i].e, today), entryRankWeight(st, ruleDocs[j].e, today)
			if wi != wj {
				return wi > wj
			}
			if ruleDocs[i].e.Last != ruleDocs[j].e.Last {
				return ruleDocs[i].e.Last > ruleDocs[j].e.Last
			}
			return ruleDocs[i].e.ID < ruleDocs[j].e.ID
		})

		quoteSeen := map[string]bool{}
		for _, d := range ruleDocs {
			e := d.e
			qs := UserQuotesWith(st, e, quotesPerEntity)
			for _, qsItem := range qs {
				if len(ec.Quotes) >= quotesPerEntity {
					break
				}
				qk := norm.Q(qsItem)
				if !quoteSeen[qk] {
					quoteSeen[qk] = true
					ec.Quotes = append(ec.Quotes, qsItem)
				}
			}
			if len(ec.Rules) < maxRulesPerEnt {
				ruleText := d.line
				nearDup := false
				for _, prev := range ec.Rules {
					if prev.Text == ruleText || norm.Jaccard(prev.Text, ruleText) >= recallNearDupJaccard {
						nearDup = true
						break
					}
				}
				if nearDup {
					continue
				}
				ec.Rules = append(ec.Rules, Hit{
					ID:     e.ID,
					Facet:  e.Facet,
					Status: e.Status,
					Last:   e.Last,
					Kinds:  e.Kinds,
					Text:   ruleText,
					Cats:   e.Cats(),
					Quotes: qs,
				})
			}
		}

		// 3. 1-hop neighbor rules/decisions anchored on a 1-hop structural neighbor of ent.
		if len(neighbors) > 0 {
			for _, di := range collectDocsByNeighborMap(idx.byEntityNorm, neighbors) {
				d := &idx.docs[di]
				if !docUsableDynamic(d, q, today, tNow, hasTNow) {
					continue
				}
				if len(q.Facets) > 0 && !slices.Contains(q.Facets, d.e.Facet) {
					continue
				}
				if !d.isAnchored && !d.isSkeletonWorld {
					continue
				}
				nbName := ""
				for _, ek := range d.entityNorms {
					if nb, ok := neighbors[ek]; ok {
						nbName = nb
						break
					}
				}
				if nbName == "" {
					continue
				}
				e := d.e
				w := statusWeight[e.Status]
				if e.Pinned {
					w = 1
				}
				if today != "" {
					w *= entry.OpsRunbookWeight(e, today)
				}
				sc := 0.55 * w
				if old, ok := hopCands[e.ID]; !ok || sc > old.score {
					hopCands[e.ID] = hopCand{e: e, score: sc, via: ent.name + "→" + nbName}
				}
			}
		}

		if len(ec.Skeleton) > 0 || len(ec.Rules) > 0 {
			contexts = append(contexts, ec)
		}
	}
	return contexts, hopCands
}

// SearchWithIndex executes q against a prebuilt immutable Index, narrowing
// direct candidates via the inverted bigram index and entity expansion via the
// entity posting lists while preserving exact Search parity.
func SearchWithIndex(idx *Index, q Query) Result {
	var res Result
	if idx == nil || idx.st == nil {
		return res
	}
	qq := graph.NormKey(q.Text, "")
	if qq == "" {
		return res
	}
	today := referenceDay(idx.st, q)
	var tNow time.Time
	hasTNow := false
	if today != "" {
		if t, err := time.Parse("2006-01-02", today); err == nil {
			tNow = t
			hasTNow = true
		}
	}
	words := terms(q.Text)
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MostLimit)

	res.Pool = idx.poolCount(q, today, tNow, hasTNow)

	qRunes := []rune(qq)
	singleRune := len(qRunes) == 1
	var qbPacked map[uint64]int
	qTotal := 0
	var candDocs []int32
	if singleRune {
		candDocs = make([]int32, len(idx.docs))
		for i := range idx.docs {
			candDocs[i] = int32(i)
		}
	} else {
		qTotal = len(qRunes) - 1
		qbPacked = make(map[uint64]int, qTotal)
		for i := 0; i+1 < len(qRunes); i++ {
			qbPacked[packBigram(qRunes[i], qRunes[i+1])]++
		}
		seen := make(map[int32]struct{})
		for k := range qbPacked {
			for _, di := range idx.byBigram[k] {
				if _, ok := seen[di]; !ok {
					seen[di] = struct{}{}
					candDocs = append(candDocs, di)
				}
			}
		}
		slices.Sort(candDocs)
	}

	var cs []searchCand
	directIDs := map[string]bool{}
	for _, di := range candDocs {
		d := &idx.docs[di]
		e := d.e
		if len(q.Facets) > 0 && !slices.Contains(q.Facets, e.Facet) {
			continue
		}
		if !docUsableDynamic(d, q, today, tNow, hasTNow) {
			continue
		}
		var s float64
		if singleRune {
			if d.body == qq {
				s = 1
			}
		} else {
			s = coverPacked(qbPacked, qTotal, d.body)
		}
		if strings.Contains(d.body, qq) {
			s += 0.5
		}
		for _, nq := range d.nameNorms {
			if nq == qq || slices.Contains(words, nq) || (utf8.RuneCountInString(nq) >= 2 && strings.Contains(qq, nq)) {
				s *= 2
				break
			}
		}
		if s < 0.2 {
			continue
		}
		w := statusWeight[e.Status]
		if e.Pinned {
			w = 1
		}
		if today != "" {
			w *= entry.OpsRunbookWeight(e, today)
		}
		directIDs[e.ID] = true
		cs = append(cs, searchCand{e: e, score: s * w, text: d.line, auth: d.auth})
	}

	entities, hopCands := expandEntitiesWithIndex(idx, q, qq, words, today, tNow, hasTNow)
	return finalizeSearchResult(idx.st, res, cs, directIDs, entities, hopCands, limit)
}

var facetName = map[entry.Facet]string{entry.Interaction: "和AI打交道", entry.Tools: "机器和工具", entry.Judgement: "默认判断",
	entry.Workflow: "做事方式", entry.World: "人项目和事实", entry.People: "有来往的人", entry.Persona: "关于用户"}

var statusName = map[entry.Status]string{entry.Stable: "稳定", entry.Shifting: "在变", entry.Candidate: "候选", entry.Dormant: "较早"}

// Format is one hit as an answer line: facet and status, the line, the last day and source kinds, and the entry id
// (for enkeep_mark_wrong).
func Format(h Hit) string {
	st := statusName[h.Status]
	if st == "" {
		st = string(h.Status)
	}
	kinds := ""
	if len(h.Kinds) > 0 {
		kinds = "；来源 " + strings.Join(h.Kinds, "/")
	}
	cats := ""
	if len(h.Cats) > 0 {
		cats = "；分类 " + strings.Join(h.Cats, "/")
	}
	via := ""
	if h.Hop > 0 && h.Via != "" {
		via = "；1跳 " + h.Via
	}
	return fmt.Sprintf("- [%s·%s] %s（最后 %s%s%s%s）id:%s\n", facetName[h.Facet], st, h.Text, h.Last, kinds, cats, via, h.ID)
}

// FacetOf parses a facet name as the tool takes it (the internal names).
func FacetOf(s string) (entry.Facet, bool) {
	f := entry.Facet(strings.TrimSpace(strings.ToLower(s)))
	return f, slices.Contains(entry.Facets, f)
}
