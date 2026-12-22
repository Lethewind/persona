package overview

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// contractsScopedPrompt is the contracts prompt used under on: scope and
// conditions stated by the rules are kept, never widened.
//
//go:embed contracts_scoped.md
var contractsScopedPrompt string

// syncContractsScoped is SyncContracts under on: the same steps (ops runbooks
// routed by the legacy rules, which keep them out of standing memory), the
// scoped contracts prompt, and applyContractProposalsScoped for the model's
// proposals.
func (r *Runner) syncContractsScoped(ctx context.Context, st *store.State, s *State, run *Run, cutoff, now string) ([]string, error) {
	skippedBatches := 0
	rules := contractCandidates(st, cutoff)
	run.Counts["contract_candidates"] = len(rules)
	if len(rules) == 0 {
		return nil, nil
	}
	sig := contractsSignature(rules)
	existingAll := s.Sorted(func(p *Pattern) bool {
		return (p.IsContract() || p.IsOpsRunbook()) && p.Lifecycle != Retired
	})
	if cutoff == "" && s.ContractsSig == sig && len(existingAll) > 0 {
		run.Counts["contracts_skipped_unchanged"]++
		return nil, nil
	}

	// Step 1: Deterministic ops_runbook diversion before any LLM call (guardrail-exempt entries are never diverted).
	var opsRules, universalRules []*entry.Entry
	for _, e := range rules {
		if !entry.IsGuardrailExempt(e) && (entry.ClassifyOpsRunbook(e) || hasProperNounOrOps(e.PayloadTexts()...)) {
			opsRules = append(opsRules, e)
		} else {
			universalRules = append(universalRules, e)
		}
	}
	run.Counts["contract_ops_diverted"] = len(opsRules)
	run.Counts["contract_universal_candidates"] = len(universalRules)

	var touched []string
	if len(opsRules) > 0 {
		touched = union(touched, syncOpsRunbookEntries(st, s, opsRules, cutoff, now, run)...)
	}

	// Step 2: Process remaining universal collaboration rules in small batches (<= contractBatchSize).
	for start := 0; start < len(universalRules); start += contractBatchSize {
		end := min(start+contractBatchSize, len(universalRules))
		batch := universalRules[start:end]
		run.Counts["contract_batches"]++

		in := contractInput{Lang: r.lang()}
		local := map[string]*entry.Entry{}
		for i, e := range batch {
			id := fmt.Sprintf("r%d", i+1)
			local[id] = e
			in.Rules = append(in.Rules, contractRuleInput{
				ID:        id,
				Facet:     string(e.Facet),
				Type:      e.Type,
				Text:      clip(e.Shown(), 180),
				Exception: clip(e.Exception, 140),
				Count:     e.Count,
				Hard:      st.EntryHard(e),
				UserOwned: isUserOwned(e),
				Quotes:    itemQuotes(st, e, cutoff, 2),
			})
		}
		existing := s.Sorted(func(p *Pattern) bool { return p.IsContract() && p.Lifecycle != Retired })
		localP := map[string]*Pattern{}
		for i, p := range existing {
			if i >= synthExisting {
				break
			}
			pid := fmt.Sprintf("p%d", i+1)
			localP[pid] = p
			in.Existing = append(in.Existing, contractExistingInput{
				ID:        pid,
				Facet:     p.Facet,
				Polarity:  p.Polarity,
				Text:      clip(p.Text, 200),
				Exception: clip(p.Exception, 120),
			})
		}

		var out contractOutput
		err := r.call(ctx, run, "contracts", model.Medium, contractsScopedPrompt, contractsSchema, in, contractMaxTokens, &out, len(universalRules) > contractBatchSize)
		if cause, ok := model.SplitCauseOf(err); ok {
			skippedBatches++
			if cause == model.SplitCauseRefused {
				run.Counts["contracts_refused"]++
				run.Notes = append(run.Notes, fmt.Sprintf("contracts: the model declined batch %d", run.Counts["contract_batches"]))
			} else {
				run.Counts["contracts_unreadable"]++
				run.Notes = append(run.Notes, fmt.Sprintf("contracts: the model reply was unreadable for batch %d", run.Counts["contract_batches"]))
			}
			continue
		}
		if err != nil {
			return touched, err
		}

		batchTouched := r.applyContractProposalsScoped(st, s, local, localP, out.Contracts, cutoff, now, r.lang(), run)
		touched = union(touched, batchTouched...)
	}

	// Do not advance ContractsSig when any batch was skipped in this run.
	if cutoff == "" && skippedBatches == 0 {
		s.ContractsSig = sig
	}
	return touched, nil
}

// applyContractProposalsScoped writes the model's proposals under on. A stock
// contract is not extended: its new members go to a suggestion. A new contract,
// an existing candidate (which takes the new members) or a retired one seen
// again is counted by recountScoped and promoted when it passes the tightened
// gate, as the legacy sync promotes on the old one. Members bring their live
// same-text siblings.
func (r *Runner) applyContractProposalsScoped(st *store.State, s *State, local map[string]*entry.Entry, localP map[string]*Pattern,
	proposals []contractProposal, cutoff, now, lang string, run *Run) []string {
	used := map[string]bool{}
	for _, prop := range proposals {
		for _, cid := range prop.Conflicting {
			used[cid] = true
		}
	}
	var touched []string
	day := dayOfStamp(now)
	for _, prop := range proposals {
		var members []*entry.Entry
		for _, rid := range prop.Rules {
			e := local[rid]
			if e == nil || used[rid] || !e.Live() {
				continue
			}
			if len(members) > 0 && e.Facet != members[0].Facet {
				continue
			}
			members = append(members, e)
			used[rid] = true
		}
		text := strings.TrimSpace(prop.Text)
		if text == "" || len(members) == 0 {
			run.Counts["contract_dropped"]++
			continue
		}
		if norm.HasScriptContamination(text, lang) {
			run.Counts["script_contaminated"]++
			run.Counts["contract_dropped"]++
			continue
		}
		facet := string(members[0].Facet)
		var p *Pattern
		if ext := localP[prop.Extends]; ext != nil && ext.Facet == facet {
			p = ext
		}
		if p == nil {
			p = s.Patterns[patternID(facet, prop.Situation, prop.Choice, text)]
		}
		var memberIDs, coveredIDs []string
		for _, e := range members {
			memberIDs = append(memberIDs, e.ID)
			if isUserOwned(e) {
				coveredIDs = append(coveredIDs, e.ID)
			}
		}
		memberIDs = expandSameText(st, memberIDs)
		if p != nil && isStock(p) && p.Lifecycle != EraClosed {
			r.emit(run, "contract", st, periodicEmit{Pass: passOf(run), Period: run.Period, Day: day, TargetID: p.ID,
				EvidenceIDs: union(slices.Clone(p.EvidenceIDs), memberIDs...), Summary: "contract extension candidate",
				Action: "extend_contract", RelatedIDs: memberIDs, Reason: prop.Reason, SuggestBasis: memberIDs})
			continue
		}
		if p == nil {
			id := patternID(facet, prop.Situation, prop.Choice, text)
			p = &Pattern{ID: id, Facet: facet, Kind: KindContract, Lifecycle: Candidate, Created: now}
			s.Patterns[id] = p
			run.Counts["contracts_new"]++
		}
		// A candidate takes the new members directly; a retired or era-closed
		// contract seen again is a candidate again and keeps its old evidence and
		// counters (their union with the new members), as the legacy sync does.
		if p.HardSource == HardSourceNone {
			p.Lifecycle, p.Withdrawn = Candidate, ""
			p.Text = text
		}
		p.Kind = KindContract
		if sit := strings.TrimSpace(prop.Situation); sit != "" && (p.HardSource == HardSourceNone || p.Situation == "") {
			p.Situation = sit
		}
		if ch := strings.TrimSpace(prop.Choice); ch != "" && (p.HardSource == HardSourceNone || p.Choice == "") {
			p.Choice = ch
		}
		if pol := normalizePolarity(prop.Polarity); pol != "" {
			p.Polarity = pol
		}
		if p.HardSource == HardSourceNone || p.Exception == "" {
			p.Exception = mergeExceptions(p.Exception, prop.Exception, members)
		}
		if p.RuleType == "" {
			p.RuleType = primaryRuleType(st, members) // shown only; never part of a decision under on
		}
		p.EvidenceIDs = union(p.EvidenceIDs, memberIDs...)
		if len(coveredIDs) > 0 {
			p.CoveredIDs = union(p.CoveredIDs, coveredIDs...)
			sort.Strings(p.CoveredIDs)
		}
		p.Reason = strings.TrimSpace(prop.Reason)
		p.UpdatedAt = now
		var exempt bool
		withEntryBasedExemption(p, func() { exempt = patternIsGuardrailExempt(st, p) })
		if p.HardSource == HardSourceNone && !exempt && patternIsOpsRunbook(p) {
			p.Kind = KindOpsRunbook
			p.Hard = false
			run.Counts["contracts_diverted_ops"]++
		}
		r.recountScopedFor(st, p, cutoff)
		promoteScoped(p)
		touched = union(touched, p.ID)
		run.Counts["contracts_synced"]++
	}
	return touched
}
