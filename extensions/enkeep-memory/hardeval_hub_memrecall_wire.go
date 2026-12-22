package main

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

// hubCandidateFromEntry converts one offline wire entry into a selector candidate.
// The Hub scores the validated source text and normalized subjects; offline pools
// already carry the same wire fields, and hubRecallSubjects applies the same
// normalization bounds.
func hubCandidateFromEntry(e memsrc.Entry, order int) hubRecallCandidate {
	text := strings.TrimSpace(e.Text)
	return hubRecallCandidate{
		id:         e.ID,
		rawID:      e.ID,
		text:       text,
		matchText:  text,
		facet:      e.Facet,
		tags:       hubRecallSubjects(e),
		categories: e.Categories,
		rank:       e.Rank,
		order:      order,
		source:     e,
	}
}

// hubRecallSNRMulti runs the SNR selector for each query tag. Each tag keeps the
// historical per-call byte budget, while IDs and normalized texts selected by an
// earlier tag suppress later duplicates.
func hubRecallSNRMulti(pool []memsrc.Entry, tags []string, visible func(memsrc.Entry) bool, maxBytes int) (string, []memsrc.Entry) {
	priorIDs := map[string]bool{}
	priorNorms := map[string]bool{}
	tier1Used := 0
	var lines []string
	var hits []memsrc.Entry

	for _, rawTag := range tags {
		if len(hubRecallTerms(rawTag)) == 0 {
			continue
		}
		candidates := make([]hubRecallCandidate, 0, len(pool))
		for i, e := range pool {
			if visible != nil && !visible(e) {
				continue
			}
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			candidates = append(candidates, hubCandidateFromEntry(e, len(pool)-1-i))
		}
		delivered := func(id, norm string) bool {
			if id = strings.TrimSpace(id); id != "" && priorIDs[id] {
				return true
			}
			if norm = strings.TrimSpace(norm); norm != "" && priorNorms[norm] {
				return true
			}
			return false
		}
		chosen, tier1Added := hubSelectRecallSNR(candidates, rawTag, "", "", delivered, tier1Used, maxBytes, normalizeHubMemoryLine)
		tier1Used += tier1Added
		for _, selected := range chosen {
			id := strings.TrimSpace(selected.entry.id)
			norm := strings.TrimSpace(selected.norm)
			if id != "" {
				priorIDs[id] = true
			}
			if norm != "" {
				priorNorms[norm] = true
			}
			text := selected.entry.text
			lines = append(lines, fmt.Sprintf("- [%s] %s", selected.entry.id, text))
			hits = append(hits, selected.entry.source)
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", hits
}

// hubSelectionAccounting separates selected candidates, duplicates suppressed by
// turn state or an identical selected entry, and other candidates that did not fit
// the selector's remaining budget/quota/gates.
type hubSelectionAccounting struct {
	selected  map[int]bool
	duplicate map[int]bool
}

func hubAccountSelection(
	sorted []hubScoredCandidate,
	chosen []hubSelectedRecallEntry,
	delivered func(id, norm string) bool,
) hubSelectionAccounting {
	acct := hubSelectionAccounting{selected: map[int]bool{}, duplicate: map[int]bool{}}
	selectedIDs := map[string]bool{}
	selectedNorms := map[string]bool{}
	for _, c := range chosen {
		acct.selected[c.index] = true
		if id := strings.TrimSpace(c.entry.id); id != "" {
			selectedIDs[id] = true
		}
		if norm := strings.TrimSpace(c.norm); norm != "" {
			selectedNorms[norm] = true
		}
	}
	for _, c := range sorted {
		if acct.selected[c.index] {
			continue
		}
		id := strings.TrimSpace(c.entry.id)
		norm := strings.TrimSpace(c.norm)
		duplicate := delivered != nil && delivered(id, norm)
		if !duplicate && id != "" && selectedIDs[id] {
			duplicate = true
		}
		if !duplicate && norm != "" && selectedNorms[norm] {
			duplicate = true
		}
		if duplicate {
			acct.duplicate[c.index] = true
		}
	}
	return acct
}

// recallWithLedgerSNR is the SNR branch of RecallWithLedger. The session mutex is
// held across candidate selection and commit so concurrent calls cannot double
// admit entries or exceed the turn Tier 1 allowance.
func (l *hubTurnRecallLedger) recallWithLedgerSNR(
	req hubRecallRequest,
	maxBytes int,
	visible func(memsrc.Entry) bool,
	projSlug, projName string,
	res hubRecallCallResult,
) hubRecallCallResult {
	req.Session = strings.TrimSpace(req.Session)
	var slot *hubTurnSessionSlot
	if l != nil && strings.TrimSpace(req.Session) != "" {
		slot = l.getOrCreateSlot(req.Session)
		slot.mu.Lock()
		defer slot.mu.Unlock()
	}

	delivered := func(id, norm string) bool {
		if slot == nil {
			return false
		}
		if id = strings.TrimSpace(id); id != "" && slot.delivered[id] {
			return true
		}
		if norm = strings.TrimSpace(norm); norm != "" && slot.normTexts[norm] {
			return true
		}
		return false
	}
	commit := func(id, norm string) {
		if slot == nil {
			return
		}
		if id = strings.TrimSpace(id); id != "" {
			slot.delivered[id] = true
		}
		if norm = strings.TrimSpace(norm); norm != "" {
			slot.normTexts[norm] = true
		}
	}

	hasActiveProject := projSlug != "" || projName != ""
	candidates := make([]hubRecallCandidate, 0, len(req.Pool))
	for i, e := range req.Pool {
		if e.Status != "" && e.Status != "active" {
			continue
		}
		if !visible(e) {
			continue
		}
		if delivered(e.ID, normalizeHubMemoryLine(e.Text)) {
			res.SkippedByLedger++
			continue
		}
		if hasActiveProject {
			hasScope, matched := hubRecallEntryProjectMatch(hubRecallSubjects(e), projSlug, projName)
			if hasScope && !matched {
				res.ExcludedByProject++
				continue
			}
		}
		if strings.TrimSpace(e.Text) == "" {
			continue
		}
		candidates = append(candidates, hubCandidateFromEntry(e, len(req.Pool)-1-i))
	}
	tier1Used := 0
	if slot != nil {
		tier1Used = slot.tier1Bytes
	}
	chosen, sorted, tier1Added := hubSelectRecallSNRWithDetails(
		candidates, req.Tag, projSlug, projName, delivered, tier1Used, maxBytes, normalizeHubMemoryLine,
	)
	acct := hubAccountSelection(sorted, chosen, delivered)
	res.CandidatesBeforePack = len(sorted)
	for _, c := range sorted {
		if acct.selected[c.index] || acct.duplicate[c.index] {
			continue
		}
		res.TruncatedByBudget++
	}
	res.Tier1Bytes = tier1Added
	for _, selected := range chosen {
		commit(selected.entry.id, selected.norm)
		text := selected.entry.text
		res.UsedBytes += len(text)
		res.Hits = append(res.Hits, selected.entry.source)
		res.Lines = append(res.Lines, fmt.Sprintf("- [%s] %s", selected.entry.id, text))
		res.SelectedTiers = append(res.SelectedTiers, selected.matchTier)
		res.SelectedLayers = append(res.SelectedLayers, selected.layer)
		if selected.layer == hubRecallLayerSummary {
			res.SummaryHits++
		}
	}
	if slot != nil && tier1Added > 0 {
		slot.tier1Bytes += tier1Added
	}
	if len(res.Lines) > 0 {
		res.Text = strings.Join(res.Lines, "\n") + "\n"
	}
	return res
}

// SessionTier1Bytes returns the cumulative Tier 1 bytes committed in the current
// turn for session.
func (l *hubTurnRecallLedger) SessionTier1Bytes(session string) int {
	session = strings.TrimSpace(session)
	if l == nil || session == "" {
		return 0
	}
	l.mu.Lock()
	slot := l.slots[session]
	l.mu.Unlock()
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	return slot.tier1Bytes
}

func (l *hubTurnRecallLedger) lookupSlot(session string) *hubTurnSessionSlot {
	session = strings.TrimSpace(session)
	l.mu.Lock()
	defer l.mu.Unlock()
	slot := l.slots[session]
	if slot != nil {
		l.seq++
		slot.lastSeq = l.seq
	}
	return slot
}

// hubSelectRecallSNRInTurn runs the selector with the same no-active-turn fallback
// as the Hub ledger and commits chosen entries plus Tier 1 bytes atomically.
func hubSelectRecallSNRInTurn(
	entries []hubRecallCandidate,
	query, projectSlug, projectName string,
	ledger *hubTurnRecallLedger,
	session string,
	maxBytes int,
	normText func(string) string,
) (out []hubSelectedRecallEntry) {
	run := func(
		delivered func(string, string) bool,
		commit func(string, string),
		tier1Used int,
		addTier1 func(int),
	) {
		chosen, added := hubSelectRecallSNR(entries, query, projectSlug, projectName, delivered, tier1Used, maxBytes, normText)
		for _, selected := range chosen {
			commit(selected.entry.id, selected.norm)
			out = append(out, selected)
		}
		addTier1(added)
	}

	session = strings.TrimSpace(session)
	if ledger == nil || session == "" {
		run(hubNeverDelivered, hubNoopCommit, 0, hubNoopAddTier1)
		return out
	}
	slot := ledger.lookupSlot(session)
	if slot == nil {
		run(hubNeverDelivered, hubNoopCommit, 0, hubNoopAddTier1)
		return out
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.turnGen == 0 {
		run(hubNeverDelivered, hubNoopCommit, 0, hubNoopAddTier1)
		return out
	}
	delivered := func(id, norm string) bool {
		if id = strings.TrimSpace(id); id != "" && slot.delivered[id] {
			return true
		}
		if norm = strings.TrimSpace(norm); norm != "" && slot.normTexts[norm] {
			return true
		}
		return false
	}
	commit := func(id, norm string) {
		if id = strings.TrimSpace(id); id != "" {
			slot.delivered[id] = true
		}
		if norm = strings.TrimSpace(norm); norm != "" {
			slot.normTexts[norm] = true
		}
	}
	addTier1 := func(n int) {
		if n > 0 {
			slot.tier1Bytes += n
		}
	}
	run(delivered, commit, slot.tier1Bytes, addTier1)
	return out
}

// hubRecallSNRWithTrace keeps delivery-replay output identical to hubRecall under
// the SNR switch while retaining one trace row for every query-matched candidate.
func hubRecallSNRWithTrace(
	pool []memsrc.Entry,
	tags []string,
	visible func(memsrc.Entry) bool,
	tierOf func(memsrc.Entry) string,
	maxBytes int,
) (string, []memsrc.Entry, []hubRecallTagTrace) {
	if tierOf == nil {
		tierOf = func(e memsrc.Entry) string { return classifyPoolEntryTier(e, nil, nil) }
	}
	priorIDs := map[string]bool{}
	priorNorms := map[string]bool{}
	tier1Used := 0
	var lines []string
	var hits []memsrc.Entry
	traces := make([]hubRecallTagTrace, 0, len(tags))

	for tagIdx, rawTag := range tags {
		terms := hubRecallTerms(rawTag)
		tt := hubRecallTagTrace{TagIndex: tagIdx, TermCount: len(terms)}
		if len(terms) == 0 {
			traces = append(traces, tt)
			continue
		}
		candidates := make([]hubRecallCandidate, 0, len(pool))
		for i, e := range pool {
			if visible != nil && !visible(e) {
				continue
			}
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			candidates = append(candidates, hubCandidateFromEntry(e, len(pool)-1-i))
		}
		delivered := func(id, norm string) bool {
			if id = strings.TrimSpace(id); id != "" && priorIDs[id] {
				return true
			}
			if norm = strings.TrimSpace(norm); norm != "" && priorNorms[norm] {
				return true
			}
			return false
		}
		chosen, sorted, tier1Added := hubSelectRecallSNRWithDetails(
			candidates, rawTag, "", "", delivered, tier1Used, maxBytes, normalizeHubMemoryLine,
		)
		tier1Used += tier1Added
		acct := hubAccountSelection(sorted, chosen, delivered)
		tt.CandidatesTotal = len(sorted)
		tt.SelectedCount = len(chosen)
		tt.Candidates = make([]hubRecallCandTrace, 0, len(sorted))
		used := 0
		for idx, c := range sorted {
			e := c.entry.source
			text := c.entry.text
			poolTier := tierOf(e)
			selected := acct.selected[c.index]
			duplicate := acct.duplicate[c.index]
			ct := hubRecallCandTrace{
				ID:               e.ID,
				Tier:             poolTier,
				Standing:         e.Standing,
				Rank:             e.Rank,
				FullMatch:        c.fullMatch,
				MatchedTerms:     c.matchedTerms,
				TotalTerms:       len(terms),
				SubjectHits:      c.subjectHits,
				ExactSubjectHits: c.exactSubjectHits,
				Score:            c.legacyScore,
				MatchTier:        c.matchTier,
				Layer:            c.layer,
				WindowRank:       idx + 1,
				TextBytes:        len(text),
				Selected:         selected,
				DuplicateSkipped: duplicate,
			}
			if selected {
				ct.ByteStart = used
				used += len(text)
				ct.ByteEnd = used
				if poolTier == poolTierC {
					tt.TierCSelected++
					tt.TierCBytes += len(text)
				}
				if id := strings.TrimSpace(c.entry.id); id != "" {
					priorIDs[id] = true
				}
				if norm := strings.TrimSpace(c.norm); norm != "" {
					priorNorms[norm] = true
				}
				lines = append(lines, fmt.Sprintf("- [%s] %s", c.entry.id, text))
				hits = append(hits, e)
			} else if !duplicate {
				ct.SkippedByBudget = true
				ct.TruncatedAtByte = used
				ct.RemainingBytes = maxBytes - used
				tt.TruncatedCount++
				if tt.TruncatedCount == 1 {
					tt.FirstTruncateByte = used
				}
			}
			tt.Candidates = append(tt.Candidates, ct)
		}
		tt.UsedBytes = used
		if tt.SelectedCount > 0 {
			tt.TierCShare = float64(tt.TierCSelected) / float64(tt.SelectedCount)
		}
		if tt.UsedBytes > 0 {
			tt.TierCBytesShare = float64(tt.TierCBytes) / float64(tt.UsedBytes)
		}
		traces = append(traces, tt)
	}
	if len(lines) == 0 {
		return "", nil, traces
	}
	return strings.Join(lines, "\n") + "\n", hits, traces
}
