package overview

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

//go:embed profile_core.md
var profileCorePrompt string

//go:embed profile_core.schema.json
var profileCoreSchema []byte

const (
	profileCoreCandMost  = 40
	profileCoreMaxItems  = 6
	profileCoreMaxTokens = 4000
)

type (
	profileCoreItemInput struct {
		ID        string   `json:"id"`
		Type      string   `json:"type,omitempty"`
		Text      string   `json:"text"`
		UserOwned bool     `json:"user_owned,omitempty"`
		Weeks     int      `json:"weeks"`
		Scenes    int      `json:"scenes"`
		Quotes    []string `json:"quotes,omitempty"`
	}
	profileCoreExistingInput struct {
		ID   string `json:"id"`
		Kind string `json:"kind,omitempty"`
		Text string `json:"text"`
	}
	profileCoreInput struct {
		Lang     string                     `json:"language"`
		Items    []profileCoreItemInput     `json:"items"`
		Existing []profileCoreExistingInput `json:"existing,omitempty"`
	}
	profileCoreProposal struct {
		Extends string   `json:"extends"`
		Kind    string   `json:"kind"` // identity | constraint | boundary
		Text    string   `json:"text"`
		Members []string `json:"members"`
		Reason  string   `json:"reason"`
	}
	profileCoreOutput struct {
		Items []profileCoreProposal `json:"items"`
	}
)

// profileCoreCandidates selects T0 (SelfReport / FromOnboarding / Pinned / user-edited), user-confirmed seeds,
// anti-misread guardrails (GuardrailExempt), and T1 multi-week cross-scene stable Persona entries (v0.5).
// Strictly excludes untrusted-agent-only entries (entry.IsUntrustedAgentOnly), S6 assistant notes, non-exempt
// sensitive entries, restricted spaces, ephemeral entries, and ops runbooks.
func profileCoreCandidates(st *store.State, cutoff string) []candidate {
	var out []candidate
	for _, e := range st.Entries {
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
		t := count(st, []string{e.ID}, cutoff)
		if !directAllowed {
			if len(t.weeks) < MinWeeks || !t.crossScene() {
				continue
			}
		}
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

func profileCoreSignature(cands []candidate) string {
	h := sha256.New()
	for _, c := range cands {
		fmt.Fprintf(h, "%s@%s\n", c.e.ID, c.e.Updated)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// SyncProfileCore synthesizes 4–6 core profile items (user identity/stage/constraints + anti-misread boundaries)
// in a single model call from T0 and multi-week cross-scene T1 Persona facts.
func (r *Runner) SyncProfileCore(ctx context.Context, st *store.State, s *State, run *Run, cutoff, now string) ([]string, error) {
	if r.applicabilityMergeMode() == ApplicabilityMergeOn {
		return r.syncProfileCoreScoped(ctx, st, s, run, cutoff, now)
	}
	cands := profileCoreCandidates(st, cutoff)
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
	err := r.call(ctx, run, "profile_core", model.Medium, profileCorePrompt, profileCoreSchema, in, profileCoreMaxTokens, &out)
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
		if p == nil {
			id := patternID(KindProfileCore, "", "", prop.Kind+"|"+text)
			p = s.Patterns[id]
			if p == nil {
				p = &Pattern{ID: id, Facet: string(entry.Persona), Kind: KindProfileCore, Lifecycle: Core, Created: now}
				s.Patterns[id] = p
				run.Counts["profile_core_new"]++
			}
		}
		p.Kind = KindProfileCore
		p.Facet = string(entry.Persona)
		p.RuleType = strings.TrimSpace(prop.Kind)
		p.Text = text
		p.EvidenceIDs = union(p.EvidenceIDs, members...)
		if len(covered) > 0 {
			p.CoveredIDs = union(p.CoveredIDs, covered...)
			sort.Strings(p.CoveredIDs)
		}
		p.Reason = strings.TrimSpace(prop.Reason)
		p.UpdatedAt = now
		recount(st, p, cutoff)
		if p.Gate == "" && len(p.Categories) == 0 && p.OriginSpace == "" {
			p.Lifecycle = Core
			p.Rooted = true
			kept++
		} else {
			p.Lifecycle = Candidate
		}
		touched = union(touched, p.ID)
		run.Counts["profile_core_synced"]++
		if run.shadow != nil && p.Created != now {
			run.shadow.avoided("extend_profile_core", p.ID)
		}
	}
	if cutoff == "" {
		s.ProfileCoreSig = sig
	}
	return touched, nil
}
