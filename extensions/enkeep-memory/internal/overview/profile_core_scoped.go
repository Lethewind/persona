package overview

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// profileCoreScopedPrompt is the core profile prompt used under on: a project,
// workspace or place that is the condition of an item stays in it.
//
//go:embed profile_core_scoped.md
var profileCoreScopedPrompt string

// syncProfileCoreScoped is SyncProfileCore under on. New items and candidates
// take the tightened gate (gateScoped): every live backing entry a fact about
// the user passes once backed; anything else is judged like a contract. An item
// that does not pass stays a candidate. A stock item is neither extended nor
// re-judged; its new members go to a suggestion. Candidates are selected by
// profileCoreCandidatesScoped (a same-text group is one candidate).
func (r *Runner) syncProfileCoreScoped(ctx context.Context, st *store.State, s *State, run *Run, cutoff, now string) ([]string, error) {
	cands := profileCoreCandidatesScoped(st, cutoff)
	run.Counts["profile_core_candidates"] = len(cands)
	if len(cands) == 0 {
		return nil, nil
	}
	sig := profileCoreSignature(cands)
	existing := s.Sorted(func(p *Pattern) bool { return p.IsProfileCore() && p.Lifecycle != Retired })
	if cutoff == "" && s.ProfileCoreSig == sig && len(existing) > 0 {
		run.Counts["profile_core_skipped_unchanged"]++
		return nil, nil
	}

	in := profileCoreInput{Lang: r.lang()}
	local := map[string]*entry.Entry{}
	for i, c := range cands {
		id := fmt.Sprintf("i%d", i+1)
		local[id] = c.e
		in.Items = append(in.Items, profileCoreItemInput{
			ID:        id,
			Type:      c.e.Type,
			Text:      clip(c.e.Shown(), 180),
			UserOwned: isUserOwned(c.e),
			Weeks:     len(c.t.weeks),
			Scenes:    c.t.sceneCount(),
			Quotes:    itemQuotes(st, c.e, cutoff, 2),
		})
	}
	localP := map[string]*Pattern{}
	for i, p := range existing {
		pid := fmt.Sprintf("p%d", i+1)
		localP[pid] = p
		in.Existing = append(in.Existing, profileCoreExistingInput{
			ID:   pid,
			Kind: p.RuleType,
			Text: clip(p.Text, 180),
		})
	}

	var out profileCoreOutput
	err := r.call(ctx, run, "profile_core", model.Medium, profileCoreScopedPrompt, profileCoreSchema, in, profileCoreMaxTokens, &out)
	if cause, ok := model.SplitCauseOf(err); ok {
		if cause == model.SplitCauseRefused {
			run.Counts["profile_core_refused"]++
			run.Notes = append(run.Notes, "profile_core: the model declined")
		} else {
			run.Counts["profile_core_unreadable"]++
			run.Notes = append(run.Notes, "profile_core: the model reply was unreadable")
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var touched []string
	kept := 0
	for _, prop := range out.Items {
		if kept >= profileCoreMaxItems {
			break
		}
		text := strings.TrimSpace(prop.Text)
		if text == "" {
			run.Counts["profile_core_dropped"]++
			continue
		}
		if norm.HasScriptContamination(text, r.lang()) {
			run.Counts["script_contaminated"]++
			run.Counts["profile_core_dropped"]++
			continue
		}
		isBoundary := strings.EqualFold(strings.TrimSpace(prop.Kind), "boundary")
		if !isBoundary && hasProperNounOrOps(text) {
			run.Counts["profile_core_dropped"]++
			continue
		}
		var members []string
		var covered []string
		for _, mid := range prop.Members {
			if e := local[mid]; e != nil && e.Live() {
				members = union(members, e.ID)
				if isUserOwned(e) || entry.IsGuardrailExempt(e) || isConfirmedSeed(e) {
					covered = union(covered, e.ID)
				}
			}
		}
		if len(members) == 0 {
			run.Counts["profile_core_dropped"]++
			continue
		}
		var p *Pattern
		if ext := localP[prop.Extends]; ext != nil && ext.IsProfileCore() {
			p = ext
		}
		id := patternID(KindProfileCore, "", "", prop.Kind+"|"+text)
		if p == nil {
			p = s.Patterns[id]
		}
		members = expandSameText(st, members)
		if p != nil && isStock(p) && p.Lifecycle != EraClosed {
			// A stock item is not extended or re-judged: its new members go to a
			// suggestion. A candidate takes them directly.
			r.emit(run, "profile_core", st, periodicEmit{Pass: passOf(run), Period: run.Period, Day: dayOfStamp(now), TargetID: p.ID,
				EvidenceIDs: union(slices.Clone(p.EvidenceIDs), members...), Summary: "profile core extension candidate",
				Action: "extend_profile_core", RelatedIDs: members, Reason: prop.Reason, SuggestBasis: members})
			continue
		}
		if p == nil {
			p = &Pattern{ID: id, Facet: string(entry.Persona), Kind: KindProfileCore, Lifecycle: Candidate, Created: now}
			s.Patterns[id] = p
			run.Counts["profile_core_new"]++
		}
		p.Lifecycle, p.Withdrawn = Candidate, ""
		p.Kind = KindProfileCore
		p.Facet = string(entry.Persona)
		p.RuleType = strings.TrimSpace(prop.Kind) // shown only; never part of a decision under on
		p.Text = text
		p.EvidenceIDs = union(p.EvidenceIDs, members...)
		if len(covered) > 0 {
			p.CoveredIDs = union(p.CoveredIDs, covered...)
			sort.Strings(p.CoveredIDs)
		}
		p.Reason = strings.TrimSpace(prop.Reason)
		p.UpdatedAt = now
		r.recountScopedFor(st, p, cutoff)
		if p.Gate == "" && len(p.Categories) == 0 && p.OriginSpace == "" {
			p.Lifecycle = Core
			p.Rooted = true
			kept++
		} else {
			p.Lifecycle = Candidate
		}
		touched = union(touched, p.ID)
		run.Counts["profile_core_synced"]++
	}
	if cutoff == "" {
		s.ProfileCoreSig = sig
	}
	return touched, nil
}

// profileCoreCandidatesScoped is profileCoreCandidates under on: a same-text
// group is one candidate (its first entry in id order stands for it) and its
// weeks and scenes are the union over the group.
func profileCoreCandidatesScoped(st *store.State, cutoff string) []candidate {
	var out []candidate
	idx := sameTextIndex(st)
	seen := map[string]bool{}
	ids := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		e := st.Entries[id]
		guardrail := entry.IsGuardrailExempt(e)
		if e == nil || !e.Live() || (e.Facet != entry.Persona && !guardrail) {
			continue
		}
		if e.Inferred || entry.IsAssistantNote(e.Origin) || st.EntryIsUntrustedAgentOnly(e) || entry.IsEphemeral(e) || (!guardrail && entry.IsOpsRunbookEntry(e)) {
			continue
		}
		if len(entry.PayloadCategories(entry.Persona, e.PayloadTexts()...)) > 0 {
			continue
		}
		if !guardrail && (e.OriginSpace != "" || len(e.Cats()) > 0) {
			continue
		}
		if cutoff != "" && e.First >= cutoff {
			continue
		}
		if e.Grain == entry.Action {
			if p := st.Entries[e.Parent]; p != nil && p.Live() {
				continue
			}
		}
		owned := isUserOwned(e)
		directAllowed := owned || guardrail || isConfirmedSeed(e)
		if !directAllowed && e.Status != entry.Stable {
			continue
		}
		if !usable(st, e) && !directAllowed {
			continue
		}
		t := count(st, groupOf(idx, e.ID), cutoff)
		if !directAllowed {
			if len(t.weeks) < MinWeeks || !t.crossScene() {
				continue
			}
		}
		g := curate.SameTextGroupID(e.ID)
		if seen[g] {
			continue
		}
		seen[g] = true
		out = append(out, candidate{e: e, t: t})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ao, bo := isUserOwned(a.e), isUserOwned(b.e)
		if ao != bo {
			return ao
		}
		if sa, sb := a.t.sceneCount(), b.t.sceneCount(); sa != sb {
			return sa > sb
		}
		if len(a.t.weeks) != len(b.t.weeks) {
			return len(a.t.weeks) > len(b.t.weeks)
		}
		if a.e.Count != b.e.Count {
			return a.e.Count > b.e.Count
		}
		return a.e.ID < b.e.ID
	})
	if len(out) > profileCoreCandMost {
		out = out[:profileCoreCandMost]
	}
	return out
}
