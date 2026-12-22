package overview

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	// PrincipleV2ReviewFile is a local-only review sidecar in StateDir (0o600,
	// never sent to hub or exits) pairing each shadow v2 principle with its
	// member entry/quote IDs, counter-example entry/quote IDs, and diagnostic
	// 7-check readings so independent review can verify quotes directly.
	PrincipleV2ReviewFile = "overview-principle-v2-review.jsonl"
)

var (
	principleIdentifierURLRe   = regexp.MustCompile(`https?://\S+`)
	principleIdentifierPathRe  = regexp.MustCompile(`(?:^|[\s(])(?:/|~/)[A-Za-z0-9._/-]{2,}`)
	principleIdentifierAtRe    = regexp.MustCompile(`(?:^|[\s(])@[A-Za-z0-9_.-]{2,}`)
	principleIdentifierHostRe  = regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.(?:local|internal|lan|home|arpa|io|dev|com|net|org)|(?:\d{1,3}\.){3}\d{1,3})\b`)
	principleIdentifierCamelRe = regexp.MustCompile(`\b(?:[A-Z][a-z]+[A-Z][A-Za-z0-9]*|[a-z]+[A-Z][A-Za-z0-9]*)\b`)
	principleIdentifierHyphRe  = regexp.MustCompile(`\b[A-Za-z0-9]+-[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*\b`)
	principleHardBanCueRe      = regexp.MustCompile(`禁止|必须|不得|绝不|严禁|不许|一律|(?i)\b(?:never|must|forbid(?:den)?|prohibit(?:ed)?)\b`)
)

// PrincipleV2HoldoutReading is a read-only observational summary of weekly
// two-order strict 2/2 holdout runs. Holdout evaluation is recorded as a
// passive reading only and is not an admission or release gate.
type PrincipleV2HoldoutReading struct {
	QualifyingWeeks         int      `json:"qualifying_weeks"`
	ConsecutiveWeeks        int      `json:"consecutive_weeks"`
	CumulativeHardQuestions int      `json:"cumulative_hard_questions"`
	OverviewHits            int      `json:"overview_hits"`
	ScatterHits             int      `json:"scatter_hits"`
	NoneHits                int      `json:"none_hits"`
	OverviewRate            float64  `json:"overview_rate"`
	ScatterRate             float64  `json:"scatter_rate"`
	NoneRate                float64  `json:"none_rate"`
	MarginOverNone          float64  `json:"margin_over_none"`
	MarginOverScatter       float64  `json:"margin_over_scatter"`
	Weeks                   []string `json:"weeks,omitempty"`
}

// PrincipleV2MechanicalChecks records deterministic count-only diagnostic
// readings for the seven shadow verification checks on one v2 principle.
// Overlap and cross-week text-similarity thresholds remain shadow-calibrated
// rather than hardcoded admission cutoffs.
type PrincipleV2MechanicalChecks struct {
	// 1. Proper-noun scan (KnownProjects, member scopes/subjects, identifier regex).
	KnownProjectHit    bool `json:"known_project_hit,omitempty"`
	MemberScopeSubjHit bool `json:"member_scope_subject_hit,omitempty"`
	IdentifierRegexHit bool `json:"identifier_regex_hit,omitempty"`
	// 2. Evidence binding (>=3 live members, all passing entry.IsOwnerQuote(..., ProfileDefault), >=2 ISO weeks, >=2 scenes or sub-situations).
	LiveMemberCount   int  `json:"live_member_count"`
	NonS6MemberCount  int  `json:"non_s6_member_count"`
	EvidenceBindingOK bool `json:"evidence_binding_ok"`
	// 3. Verifiable direct-user counter-example quote outside member set.
	ContrastQuoteOK bool `json:"contrast_quote_ok"`
	// 4. Anti-paraphrase readings (overlap values recorded for shadow calibration; exact substring check on Situation).
	MaxTextQuoteOverlap      float64 `json:"max_text_quote_overlap,omitempty"`
	MaxSituationQuoteOverlap float64 `json:"max_situation_quote_overlap,omitempty"`
	SituationQuoteSubstring  bool    `json:"situation_quote_substring,omitempty"`
	// 5. Structural completeness (Situation, Choice, Exception/Poles non-empty + distinctive DefaultContrast).
	StructureCompleteOK bool `json:"structure_complete_ok"`
	// 6. Hard-ban lexical cue and relax-polarity intersection with protected/hard overview contracts' Subjects.
	HardBanCueHit               bool `json:"hard_ban_cue_hit,omitempty"`
	ProtectedSubjectConflictHit bool `json:"protected_subject_conflict_hit,omitempty"`
	// 7. Two-week stability (exact normalized ID repeat from the previous weekly shadow record).
	SeenInPrevShadowWeek bool `json:"seen_in_prev_shadow_week,omitempty"`
}

// PrincipleV2ReviewQuoteRef maps one backing entry ID to its direct-user quote
// keys (QuoteRef when externalized, otherwise Ref@Day) in local store.
type PrincipleV2ReviewQuoteRef struct {
	EntryID   string   `json:"entry_id"`
	QuoteRefs []string `json:"quote_refs,omitempty"`
}

// PrincipleV2ReviewItem is one principle entry written to the local review
// sidecar so independent review can inspect the principle alongside its member
// quote IDs and counter-example quote IDs.
type PrincipleV2ReviewItem struct {
	ID                string                      `json:"id"`
	Facet             string                      `json:"facet"`
	Lifecycle         string                      `json:"lifecycle"`
	Gate              string                      `json:"gate,omitempty"`
	Text              string                      `json:"text"`
	Situation         string                      `json:"situation,omitempty"`
	Choice            string                      `json:"choice,omitempty"`
	Rejected          string                      `json:"rejected,omitempty"`
	Exception         string                      `json:"exception,omitempty"`
	DefaultContrast   string                      `json:"default_contrast,omitempty"`
	Poles             []Pole                      `json:"poles,omitempty"`
	MemberEntryIDs    []string                    `json:"member_entry_ids"`
	MemberQuoteRefs   []PrincipleV2ReviewQuoteRef `json:"member_quote_refs,omitempty"`
	ContrastEntryID   string                      `json:"contrast_entry_id,omitempty"`
	ContrastQuoteRefs []string                    `json:"contrast_quote_refs,omitempty"`
	Checks            PrincipleV2MechanicalChecks `json:"checks"`
}

// PrincipleV2ReviewRecord is one append-only line in overview-principle-v2-review.jsonl.
type PrincipleV2ReviewRecord struct {
	At            string                  `json:"at"`
	Pass          string                  `json:"pass"`
	Period        string                  `json:"period"`
	PromptVersion string                  `json:"prompt_version"`
	Items         []PrincipleV2ReviewItem `json:"items"`
}

// SummarizePrincipleV2HoldoutReading computes a read-only observational summary
// of consecutive live weekly two-order strict 2/2 hard-question holdout runs.
// It never promotes patterns, blocks exits, or enforces a pass/fail gate.
func SummarizePrincipleV2HoldoutReading(holdouts []Holdout) PrincipleV2HoldoutReading {
	type wkHoldout struct {
		h      Holdout
		monday string
	}
	byWeek := map[string]wkHoldout{}
	for _, h := range holdouts {
		if h.Backtest || h.N <= 0 {
			continue
		}
		if slices.ContainsFunc(h.Notes, func(n string) bool {
			return strings.Contains(n, "fell back to unfiltered candidates")
		}) {
			continue
		}
		days, err := weekDays(h.Week)
		if err != nil {
			continue
		}
		byWeek[h.Week] = wkHoldout{h: h, monday: days[0]}
	}
	var valid []wkHoldout
	for _, item := range byWeek {
		valid = append(valid, item)
	}
	sort.Slice(valid, func(i, j int) bool { return valid[i].monday < valid[j].monday })

	out := PrincipleV2HoldoutReading{
		QualifyingWeeks: len(valid),
	}
	if len(valid) == 0 {
		return out
	}
	streak := []wkHoldout{valid[len(valid)-1]}
	for i := len(valid) - 2; i >= 0; i-- {
		if addDays(valid[i].monday, 7) == streak[0].monday {
			streak = append([]wkHoldout{valid[i]}, streak...)
		} else {
			break
		}
	}
	out.ConsecutiveWeeks = len(streak)
	for _, item := range streak {
		out.Weeks = append(out.Weeks, item.h.Week)
		out.CumulativeHardQuestions += item.h.N
		out.OverviewHits += item.h.Hits[ArmOverview]
		out.ScatterHits += item.h.Hits[ArmScatter]
		out.NoneHits += item.h.Hits[ArmNone]
	}
	if out.CumulativeHardQuestions > 0 {
		denom := float64(out.CumulativeHardQuestions)
		out.OverviewRate = float64(out.OverviewHits) / denom
		out.ScatterRate = float64(out.ScatterHits) / denom
		out.NoneRate = float64(out.NoneHits) / denom
		out.MarginOverNone = out.OverviewRate - out.NoneRate
		out.MarginOverScatter = out.OverviewRate - out.ScatterRate
	}
	return out
}

// isPrincipleDirectUserQuote reuses the unified owner-quote predicate
// (entry.IsOwnerQuote(..., ProfileDefault)) together with cutoff, self-speaker,
// and non-empty quote checks so v2 synthesis and guards never duplicate S6/seed
// filtering rules.
func isPrincipleDirectUserQuote(st *store.State, ev entry.Evidence, cutoff string) bool {
	if st == nil || ev.Day == "" || (cutoff != "" && ev.Day >= cutoff) {
		return false
	}
	if !entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
		return false
	}
	// Require an explicitly resolved user speaker. An empty Who is not proof
	// that the line came from the user (notably in multi-person chats).
	if ev.Who != entry.WhoSelf {
		return false
	}
	return strings.TrimSpace(st.QuoteOf(ev)) != ""
}

// itemNonS6UserQuotes returns up to n distinct representative direct-user quotes
// under e (before cutoff), strictly filtered by entry.IsOwnerQuote(..., ProfileDefault).
func itemNonS6UserQuotes(st *store.State, e *entry.Entry, cutoff string, n int) []string {
	if st == nil || e == nil || n <= 0 || entry.IsAssistantNote(e.Origin) {
		return nil
	}
	var out []string
	seenUnit := map[string]bool{}
	seenText := map[string]bool{}
	visited := map[string]bool{}
	var walk func(x *entry.Entry, depth int)
	walk = func(x *entry.Entry, depth int) {
		if x == nil || visited[x.ID] || entry.IsAssistantNote(x.Origin) || len(out) >= n {
			return
		}
		visited[x.ID] = true
		for _, ev := range st.EntryEvidence(x) {
			if len(out) >= n {
				return
			}
			if !isPrincipleDirectUserQuote(st, ev, cutoff) {
				continue
			}
			unitKey := ev.Ref + "@" + ev.Day
			q := strings.TrimSpace(st.QuoteOf(ev))
			qk := norm.Q(q)
			if qk == "" || seenUnit[unitKey] || seenText[qk] {
				continue
			}
			seenUnit[unitKey] = true
			seenText[qk] = true
			out = append(out, clip(q, 100))
		}
		if depth >= 2 {
			return
		}
		for _, mid := range x.Members {
			if m := st.Entries[mid]; m != nil && m.Live() {
				walk(m, depth+1)
			}
		}
	}
	walk(e, 0)
	return out
}

func directUserQuoteRefsForEntry(st *store.State, e *entry.Entry, cutoff string) []string {
	if st == nil || e == nil || entry.IsAssistantNote(e.Origin) {
		return nil
	}
	var refs []string
	seen := map[string]bool{}
	visited := map[string]bool{}
	var walk func(x *entry.Entry, depth int)
	walk = func(x *entry.Entry, depth int) {
		if x == nil || visited[x.ID] || entry.IsAssistantNote(x.Origin) {
			return
		}
		visited[x.ID] = true
		for _, ev := range st.EntryEvidence(x) {
			if !isPrincipleDirectUserQuote(st, ev, cutoff) {
				continue
			}
			ref := strings.TrimSpace(ev.QuoteRef)
			if ref == "" {
				ref = ev.Ref + "@" + ev.Day
			}
			if ref != "" && !seen[ref] {
				seen[ref] = true
				refs = append(refs, ref)
			}
		}
		if depth >= 2 {
			return
		}
		for _, mid := range x.Members {
			if m := st.Entries[mid]; m != nil && m.Live() {
				walk(m, depth+1)
			}
		}
	}
	walk(e, 0)
	sort.Strings(refs)
	return refs
}

func memberScopeAndSubjectTokens(st *store.State, live []string) []string {
	if st == nil || len(live) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len([]rune(norm.Q(s))) < 2 {
			return
		}
		k := strings.ToLower(s)
		if !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	visited := map[string]bool{}
	var walk func(e *entry.Entry, depth int)
	walk = func(e *entry.Entry, depth int) {
		if e == nil || visited[e.ID] {
			return
		}
		visited[e.ID] = true
		for _, sc := range e.Scopes {
			add(sc.Name)
		}
		if depth >= 2 {
			return
		}
		for _, mid := range e.Members {
			if m := st.Entries[mid]; m != nil && m.Live() {
				walk(m, depth+1)
			}
		}
	}
	for _, id := range live {
		walk(st.Entries[id], 0)
	}
	for _, subj := range subjects(st, live) {
		add(subj)
	}
	sort.Strings(out)
	return out
}

func textsHaveIdentifierPattern(texts ...string) bool {
	for _, txt := range texts {
		if strings.TrimSpace(txt) == "" {
			continue
		}
		if principleIdentifierURLRe.MatchString(txt) ||
			principleIdentifierPathRe.MatchString(txt) ||
			principleIdentifierAtRe.MatchString(txt) ||
			principleIdentifierHostRe.MatchString(txt) ||
			principleIdentifierCamelRe.MatchString(txt) ||
			principleIdentifierHyphRe.MatchString(txt) {
			return true
		}
	}
	return false
}

func principleQuoteOverlapDiagnostics(st *store.State, p *Pattern, live []string, cutoff string) (maxText, maxSit float64, sitSub bool) {
	if st == nil || p == nil {
		return 0, 0, false
	}
	textBG := norm.NewBigramSet(p.Text)
	sitBG := norm.NewBigramSet(p.Situation)
	sitCanon := norm.Q(p.Situation)
	checkSitSub := len([]rune(sitCanon)) >= 4

	visited := map[string]bool{}
	var walk func(e *entry.Entry, depth int)
	walk = func(e *entry.Entry, depth int) {
		if e == nil || visited[e.ID] || entry.IsAssistantNote(e.Origin) {
			return
		}
		visited[e.ID] = true
		for _, ev := range st.EntryEvidence(e) {
			if !isPrincipleDirectUserQuote(st, ev, cutoff) {
				continue
			}
			q := strings.TrimSpace(st.QuoteOf(ev))
			if checkSitSub && norm.Contains(q, p.Situation) {
				sitSub = true
			}
			qBG := norm.NewBigramSet(q)
			if qBG.Len() < 6 {
				continue
			}
			if textBG.Len() >= 6 {
				if ov := norm.JaccardSets(textBG, qBG); ov > maxText {
					maxText = ov
				}
			}
			if sitBG.Len() >= 6 {
				if ov := norm.JaccardSets(sitBG, qBG); ov > maxSit {
					maxSit = ov
				}
			}
		}
		if depth >= 2 {
			return
		}
		for _, mid := range e.Members {
			if m := st.Entries[mid]; m != nil && m.Live() {
				walk(m, depth+1)
			}
		}
	}
	for _, id := range live {
		walk(st.Entries[id], 0)
	}
	return maxText, maxSit, sitSub
}

func principleHasHardBanCue(p *Pattern) bool {
	if p == nil {
		return false
	}
	return principleHardBanCueRe.MatchString(p.Text) || principleHardBanCueRe.MatchString(p.Choice)
}

func protectedContractSubjectSet(st *store.State, states ...*State) map[string]bool {
	out := map[string]bool{}
	for _, s := range states {
		if s == nil {
			continue
		}
		for _, p := range s.Patterns {
			if p == nil || p.Lifecycle == Retired || !p.IsContract() || !isPatternProtectedV2(st, p) {
				continue
			}
			for _, subj := range p.Subjects {
				if k := norm.Q(subj); k != "" {
					out[k] = true
				}
			}
		}
	}
	return out
}

func principleHasProtectedSubjectConflict(p *Pattern, protectedSubjects map[string]bool) bool {
	if p == nil || len(protectedSubjects) == 0 {
		return false
	}
	pol := entry.ClassifyPermissionPolarity(strings.TrimSpace(p.Text+" "+p.Choice), "")
	if pol != entry.PermissionGrantOrRelax {
		return false
	}
	for _, subj := range p.Subjects {
		if k := norm.Q(subj); k != "" && protectedSubjects[k] {
			return true
		}
	}
	return false
}

func prevShadowWeeklyPrincipleIDs(dir, currentPeriod string) map[string]bool {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	f, err := os.Open(filepath.Join(dir, PrincipleV2ShadowFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	var prevIDs map[string]bool
	rd := bufio.NewReader(f)
	for {
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 {
			var snap PrincipleV2ShadowSnapshot
			if json.Unmarshal(line, &snap) == nil &&
				snap.Pass == "overview_weekly" &&
				snap.Status == "ok" &&
				snap.Period != "" &&
				snap.Period != currentPeriod {
				ids := map[string]bool{}
				for _, id := range snap.PrincipleUsedIDs {
					ids[id] = true
				}
				for _, id := range snap.PrincipleCandidateIDs {
					ids[id] = true
				}
				prevIDs = ids
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return prevIDs
			}
			break
		}
	}
	return prevIDs
}

func (r *Runner) evaluatePrincipleV2Checks(st *store.State, p *Pattern, cutoff string, protectedSubjects, prevWeekIDs map[string]bool) PrincipleV2MechanicalChecks {
	live := liveIDs(st, followMerges(st, p.EvidenceIDs))
	t := count(st, live, cutoff)
	claimsMode, claimsSrc, cleanupClaims := r.passClaimsSource(st)
	defer cleanupClaims()
	unlimited, _ := patternHasExplicitUnlimitedPlaceWithMode(st, live, claimsMode, claimsSrc)
	subSits := principleSubSituations(st, p, live, t)

	nonS6Count := 0
	for _, id := range live {
		if hasDirectUserQuote(st, st.Entries[id], cutoff) {
			nonS6Count++
		}
	}
	evidenceOK := len(live) >= MinSources &&
		nonS6Count == len(live) &&
		len(t.weeks) >= MinWeeks &&
		(t.crossScene() || unlimited || len(subSits) >= MinPrincipleSubSituations)

	contrastOK := principleHasVerifiableContrastQuote(st, p, live, cutoff)
	maxTextOv, maxSitOv, sitSub := principleQuoteOverlapDiagnostics(st, p, live, cutoff)

	distinctContrast := strings.TrimSpace(p.DefaultContrast) != "" &&
		norm.Q(p.DefaultContrast) != norm.Q(p.Text) &&
		(strings.TrimSpace(p.Choice) == "" || norm.Q(p.DefaultContrast) != norm.Q(p.Choice))
	structureOK := strings.TrimSpace(p.Situation) != "" &&
		strings.TrimSpace(p.Choice) != "" &&
		(strings.TrimSpace(p.Exception) != "" || len(p.Poles) >= 2) &&
		distinctContrast

	scopeSubjTokens := memberScopeAndSubjectTokens(st, live)
	return PrincipleV2MechanicalChecks{
		KnownProjectHit:             principleHasKnownProjectName(st, p, live),
		MemberScopeSubjHit:          len(scopeSubjTokens) > 0 && textsContainKnownProject(scopeSubjTokens, p.Text, p.Situation),
		IdentifierRegexHit:          textsHaveIdentifierPattern(p.Text, p.Situation),
		LiveMemberCount:             len(live),
		NonS6MemberCount:            nonS6Count,
		EvidenceBindingOK:           evidenceOK,
		ContrastQuoteOK:             contrastOK,
		MaxTextQuoteOverlap:         maxTextOv,
		MaxSituationQuoteOverlap:    maxSitOv,
		SituationQuoteSubstring:     sitSub,
		StructureCompleteOK:         structureOK,
		HardBanCueHit:               principleHasHardBanCue(p),
		ProtectedSubjectConflictHit: principleHasProtectedSubjectConflict(p, protectedSubjects),
		SeenInPrevShadowWeek:        prevWeekIDs[p.ID],
	}
}

func resolvedContrastEntryID(st *store.State, p *Pattern, live []string, cutoff string) string {
	if st == nil || p == nil {
		return ""
	}
	if verifyContrastQuoteEntry(st, p.ContrastQuoteRef, cutoff, live) {
		return followSingleMerge(st, p.ContrastQuoteRef)
	}
	for _, cid := range p.CounterIDs {
		if verifyContrastQuoteEntry(st, cid, cutoff, live) {
			return followSingleMerge(st, cid)
		}
	}
	return ""
}

func (r *Runner) buildPrincipleV2ReviewRecord(pass, period, at string, st *store.State, liveState, scratch *State, cutoff string, prevWeekIDs map[string]bool) PrincipleV2ReviewRecord {
	rec := PrincipleV2ReviewRecord{
		At:            at,
		Pass:          pass,
		Period:        period,
		PromptVersion: PrincipleV2PromptVersion,
	}
	if scratch == nil {
		return rec
	}
	protectedSubjs := protectedContractSubjectSet(st, liveState, scratch)
	for _, p := range scratch.Sorted(func(p *Pattern) bool { return p.IsPrinciple() && p.Lifecycle != Retired }) {
		live := sortedUnique(liveIDs(st, followMerges(st, p.EvidenceIDs)))
		var memberRefs []PrincipleV2ReviewQuoteRef
		for _, id := range live {
			memberRefs = append(memberRefs, PrincipleV2ReviewQuoteRef{
				EntryID:   id,
				QuoteRefs: directUserQuoteRefsForEntry(st, st.Entries[id], cutoff),
			})
		}
		contrastID := resolvedContrastEntryID(st, p, live, cutoff)
		var contrastRefs []string
		if contrastID != "" && st != nil {
			contrastRefs = directUserQuoteRefsForEntry(st, st.Entries[contrastID], cutoff)
		}
		rec.Items = append(rec.Items, PrincipleV2ReviewItem{
			ID:                p.ID,
			Facet:             p.Facet,
			Lifecycle:         p.Lifecycle,
			Gate:              p.Gate,
			Text:              p.Text,
			Situation:         p.Situation,
			Choice:            p.Choice,
			Rejected:          p.Rejected,
			Exception:         p.Exception,
			DefaultContrast:   p.DefaultContrast,
			Poles:             slices.Clone(p.Poles),
			MemberEntryIDs:    live,
			MemberQuoteRefs:   memberRefs,
			ContrastEntryID:   contrastID,
			ContrastQuoteRefs: contrastRefs,
			Checks:            r.evaluatePrincipleV2Checks(st, p, cutoff, protectedSubjs, prevWeekIDs),
		})
	}
	return rec
}

func accumulateCheckCounts(counts map[string]int, rec PrincipleV2ReviewRecord) {
	if counts == nil {
		return
	}
	for _, item := range rec.Items {
		c := item.Checks
		if c.KnownProjectHit {
			counts["check1_known_project_hits"]++
		}
		if c.MemberScopeSubjHit {
			counts["check1_member_scope_subject_hits"]++
		}
		if c.IdentifierRegexHit {
			counts["check1_identifier_regex_hits"]++
		}
		if c.EvidenceBindingOK {
			counts["check2_evidence_binding_ok"]++
		} else {
			counts["check2_evidence_binding_fail"]++
		}
		if c.ContrastQuoteOK {
			counts["check3_contrast_quote_ok"]++
		} else {
			counts["check3_contrast_quote_fail"]++
		}
		if c.SituationQuoteSubstring {
			counts["check4_situation_substring_hits"]++
		}
		if c.StructureCompleteOK {
			counts["check5_structure_complete_ok"]++
		} else {
			counts["check5_structure_complete_fail"]++
		}
		if c.HardBanCueHit {
			counts["check6_hard_ban_cue_hits"]++
		}
		if c.ProtectedSubjectConflictHit {
			counts["check6_protected_subject_conflict_hits"]++
		}
		if c.SeenInPrevShadowWeek {
			counts["check7_seen_prev_shadow_week"]++
		}
	}
}
