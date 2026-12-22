package ledger

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

//go:embed map.md
var mapPrompt string

//go:embed map_scoped.md
var mapScopedPrompt string

//go:embed map.schema.json
var mapSchema []byte

// MapPromptVersion identifies the ledger mapping prompt version.
const MapPromptVersion = "ledger_map/2"

const (
	defaultMapMaxCandidates = 120
	defaultMapBatchSize     = 15
	defaultMapMaxTokens     = 12000
	defaultMapExistingCap   = 80
	defaultMapEffort        = "low"
	compactMaxRunes         = 65
	mapSituationMaxRunes    = 160
	mapCounterMaxRunes      = 160
)

// errUnreadableMapAnswer marks a model reply whose JSON cannot be parsed (for example,
// truncated output on an oversized batch), distinct from transport, refusal, or
// cancellation errors so Map can split batches or fall back deterministically.
var errUnreadableMapAnswer = errors.New("ledger_map: answer not readable")

// MapOptions configures a weekly or initial bootstrap ledger.Map pass.
type MapOptions struct {
	Model model.Model // nil runs deterministic offline mapping and compaction
	Tier  model.Tier  // defaults to model.Medium
	// Effort is forwarded as model.Request.Effort and defaults to "low". It takes effect only on a
	// candidate-chain call whose hub advertises model_candidate_effort. Purpose-model calls and older
	// hubs omit the wire field, so leaving the default does not change their request shape.
	Effort             string
	Lang               string // defaults to "zh-Hans"
	Now                func() time.Time
	AsOfDay            string  // YYYY-MM-DD; defaults to now UTC date
	MaxCandidates      int     // defaults to 120
	BatchSize          int     // defaults to 15
	MaxTokens          int     // defaults to 12000
	Force              bool    // ignore MappedSig unchanged check
	ReadOnlyEntries    bool    // when true, never mutate st.Entries[*].LedgerRef; return updates in MapResult.LinkedRefs only
	Policy             *Policy // nil uses DefaultPolicy() (shadow auto-promote + gated S6 backflow)
	Logf               func(format string, args ...any)
	ApplicabilityMerge string // off (default) | shadow | on (app/env coerce "on" to shadow)
	StateDir           string // state dir for applicability-merge-shadow-ledger.jsonl and periodic sidecars
}

// MapResult summarizes one ledger.Map pass.
type MapResult struct {
	Candidates         int
	Hydrated           int // already-mapped rules incrementally re-hydrated (0 LLM calls, separate from MaxCandidates)
	Attached           int
	Created            int
	Merged             int
	Compacted          int
	Skipped            int
	Refused            int // batches skipped due to model refusal in this map pass
	ScriptContaminated int
	Calls              int
	SkippedUnchanged   bool
	Proposals          []RuleProposal
	LinkedRefs         map[string]string        // entry ID -> LedgerRule ID to sync back under store lock
	ShadowManifest     *ShadowPromotionManifest // full shadow/active promotion audit manifest
}

type (
	mapExistingRule struct {
		ID           string   `json:"id"`
		Kind         string   `json:"kind"`
		Scope        string   `json:"scope"`
		Polarity     string   `json:"polarity,omitempty"`
		Text         string   `json:"text"`
		CompactText  string   `json:"compact_text,omitempty"`
		Exception    string   `json:"exception,omitempty"`
		Situation    string   `json:"situation,omitempty"`
		ScenarioTags []string `json:"scenario_tags,omitempty"`
		UserEdited   bool     `json:"user_edited,omitempty"`
	}
	mapCandidateEntry struct {
		ID          string   `json:"id"`
		Facet       string   `json:"facet"`
		Type        string   `json:"type,omitempty"`
		Text        string   `json:"text"`
		Situation   string   `json:"situation,omitempty"`
		Choice      string   `json:"choice,omitempty"`
		Rejected    string   `json:"rejected,omitempty"`
		Exception   string   `json:"exception,omitempty"`
		IsViolation bool     `json:"is_violation,omitempty"`
		Origin      string   `json:"origin,omitempty"`
		Quotes      []string `json:"quotes,omitempty"`
	}
	mapInput struct {
		Language    string              `json:"language"`
		Existing    []mapExistingRule   `json:"existing"`
		Candidates  []mapCandidateEntry `json:"candidates"`
		RetryNotice string              `json:"retry_notice,omitempty"`
	}
	mapAssignment struct {
		EntryID            string   `json:"entry_id"`
		Action             string   `json:"action"` // attach | new | skip
		RuleID             string   `json:"rule_id,omitempty"`
		Rel                string   `json:"rel,omitempty"`
		Kind               string   `json:"kind,omitempty"`
		Scope              string   `json:"scope,omitempty"`
		Polarity           string   `json:"polarity,omitempty"`
		Text               string   `json:"text,omitempty"`
		CompactText        string   `json:"compact_text,omitempty"`
		Exception          string   `json:"exception,omitempty"`
		Situation          string   `json:"situation,omitempty"`
		ScenarioTags       []string `json:"scenario_tags,omitempty"`
		CounterAction      string   `json:"counter_action,omitempty"`
		Poles              []Pole   `json:"poles,omitempty"`
		MemoryClass        string   `json:"memory_class,omitempty"`        // v0.6: universal_contract | workflow_policy | env_procedure | ephemeral
		PermissionPolarity string   `json:"permission_polarity,omitempty"` // v0.6: grant_or_relax | restrict_or_verify | neutral
		IsAdhocShell       bool     `json:"is_adhoc_shell,omitempty"`      // v0.6: true for one-off incident/troubleshooting shells
	}
	mapMerge struct {
		KeepID       string   `json:"keep_id"`
		DropIDs      []string `json:"drop_ids"`
		Text         string   `json:"text,omitempty"`
		CompactText  string   `json:"compact_text,omitempty"`
		Exception    string   `json:"exception,omitempty"`
		Situation    string   `json:"situation,omitempty"`
		ScenarioTags []string `json:"scenario_tags,omitempty"`
		Poles        []Pole   `json:"poles,omitempty"`
		Reason       string   `json:"reason"`
	}
	mapCompact struct {
		RuleID       string   `json:"rule_id"`
		CompactText  string   `json:"compact_text"`
		Situation    string   `json:"situation,omitempty"`
		ScenarioTags []string `json:"scenario_tags,omitempty"`
	}
	mapOutput struct {
		Mappings []mapAssignment `json:"mappings"`
		Merges   []mapMerge      `json:"merges"`
		Compacts []mapCompact    `json:"compacts"`
	}
)

// Map builds or refreshes the stateful rule ledger from unmapped high-stability L0 entries
// (interaction rules, guardrails, cognitive patterns, and corroborated S6 clues), merges
// semantically overlapping rules, and generates curated CompactText for resident compilation.
// When opt.Model is nil, Map runs a deterministic offline pass with zero LLM calls.
func Map(ctx context.Context, st *store.State, s *State, opt MapOptions) (*MapResult, error) {
	res := &MapResult{}
	if s == nil {
		return res, errors.New("ledger map: nil state")
	}
	s.init()
	now := time.Now
	if opt.Now != nil {
		now = opt.Now
	}
	asOf := strings.TrimSpace(opt.AsOfDay)
	if asOf == "" {
		asOf = now().UTC().Format("2006-01-02")
	}
	lang := strings.TrimSpace(opt.Lang)
	if lang == "" {
		lang = "zh-Hans"
	}
	maxCands := opt.MaxCandidates
	if maxCands <= 0 {
		maxCands = defaultMapMaxCandidates
	}
	batchSize := opt.BatchSize
	if batchSize <= 0 {
		batchSize = defaultMapBatchSize
	}
	maxTok := opt.MaxTokens
	if maxTok <= 0 {
		maxTok = defaultMapMaxTokens
	}
	tier := opt.Tier
	if tier == "" {
		tier = model.Medium
	}
	effort := strings.TrimSpace(opt.Effort)
	if effort == "" {
		effort = defaultMapEffort
	}

	pol := DefaultPolicy()
	if opt.Policy != nil {
		pol = opt.Policy.Normalized()
	}

	// Queue 1: Incremental re-hydration for already-mapped entries whose updated timestamp or
	// backing days/weeks/scene-types outpaced the rule. Runs deterministically with 0 LLM calls and NEVER
	// consumes the MaxCandidates (120) quota reserved for new unmapped entries.
	res.Hydrated = hydrateAlreadyMappedEntries(st, s)

	// Queue 2: Unmapped new candidates (bounded by maxCands).
	cands := mapCandidatesWithPolicy(st, s, maxCands, pol)
	res.Candidates = len(cands)
	needsCompact := hasRulesNeedingCompact(s)
	sig := mapSignature(cands, s)
	needsAutoPromote := hasPendingAutoPromotions(st, s, asOf, pol)
	if !opt.Force && len(cands) == 0 && res.Hydrated == 0 && !needsCompact && !needsAutoPromote && s.MappedRefused == 0 {
		res.SkippedUnchanged = true
		return res, nil
	}
	if !opt.Force && s.MappedSig != "" && s.MappedSig == sig && res.Hydrated == 0 && !needsCompact && !needsAutoPromote && s.MappedRefused == 0 {
		res.SkippedUnchanged = true
		return res, nil
	}

	// T0 lock: snapshot every user-edited rule before accounting/merge code runs, then restore the
	// four protected wording fields even if a lower-level helper fills an empty exception or compact.
	lockedFields := snapshotUserEditedRuleFields(s)
	defer lockedFields.restore(s)

	recordLink := func(e *entry.Entry, ruleID string) {
		if e == nil || ruleID == "" {
			return
		}
		if res.LinkedRefs == nil {
			res.LinkedRefs = map[string]string{}
		}
		res.LinkedRefs[e.ID] = ruleID
		if !opt.ReadOnlyEntries {
			e.LedgerRef = ruleID
		}
	}

	accountDeterministic := func(e *entry.Entry) {
		if e == nil {
			return
		}
		// Offline deterministic fallback leaves ScenarioTags unset so L0-derived tags
		// do not preempt later model curation; model-assisted paths fall back to L0 tags
		// only when the model omits them.
		ar := accountFromEntryWithPolicyOpts(s, st, e, "", asOf, pol, false)
		if ar.Tombstoned {
			res.Skipped++
			return
		}
		if ar.RuleID != "" {
			recordLink(e, ar.RuleID)
		}
		if ar.Created {
			res.Created++
		} else if ar.Matched {
			res.Attached++
		}
		if r := s.Resolve(ar.RuleID); r != nil {
			situation := clipRunes(strings.TrimSpace(e.Situation), mapSituationMaxRunes)
			applyRuleMeta(r, situation, nil)
			enrichSharpenProposals(ar.Proposals, r, situation,
				clipRunes(strings.TrimSpace(e.Rejected), mapCounterMaxRunes))
		}
		res.Proposals = append(res.Proposals, ar.Proposals...)
	}

	mode := resolveApplicabilityMerge(opt.ApplicabilityMerge)
	var shadowCol *ledgerShadowCollector

	// Deterministic offline fallback when no model is supplied (or when only incremental hydration ran).
	if opt.Model == nil || (len(cands) == 0 && !needsCompact) {
		if mode == ApplicabilityMergeShadow {
			shadowCol = newLedgerShadowCollector("map_offline")
		}
		for _, e := range cands {
			accountDeterministic(e)
		}
		if mode == ApplicabilityMergeOn {
			res.Compacted += ensureDeterministicCompactsScoped(s)
		} else {
			if mode == ApplicabilityMergeShadow {
				for _, r := range s.Sorted(func(r *LedgerRule) bool {
					return r.MergedInto == "" && r.Status.StandingEligible() && !r.UserEdited && strings.TrimSpace(r.CompactText) == ""
				}) {
					legacy := compactPolesText(r.Poles)
					if legacy == "" {
						legacy = clipRunes(strings.TrimSpace(r.Text), compactMaxRunes)
					}
					scoped := deterministicCompactScopedForRule(r)
					shadowCol.recordFallback(r.ID, legacy, scoped)
				}
			}
			res.Compacted += ensureDeterministicCompacts(s)
			if mode == ApplicabilityMergeShadow {
				shadowCol.flush(opt.StateDir, now(), opt.Logf)
			}
		}
		lockedFields.restore(s)
		finalizeMapState(st, s, sig, asOf, pol, res, opt.Logf)
		return res, nil
	}
	if mode == ApplicabilityMergeShadow {
		shadowCol = newLedgerShadowCollector("map_model")
	}

	// Model-assisted mapping & curation in bounded batches with adaptive halving
	// and deterministic single-entry fallback when a reply is truncated or unreadable.
	cacheSystem := false
	var processBatch func(batch []*entry.Entry) error
	processBatch = func(batch []*entry.Entry) error {
		// Restore after every batch (including adaptive recursive splits) so a protected value
		// cannot leak into the next batch's existing-rule input before the final restore.
		defer lockedFields.restore(s)
		if err := ctx.Err(); err != nil {
			return err
		}
		byID := map[string]*entry.Entry{}
		in := mapInput{Language: lang}
		for _, r := range s.Sorted(func(r *LedgerRule) bool {
			return r.MergedInto == "" && r.Status.Live()
		}) {
			if len(in.Existing) >= defaultMapExistingCap {
				break
			}
			in.Existing = append(in.Existing, mapExistingRule{
				ID:           r.ID,
				Kind:         string(r.Kind),
				Scope:        r.Scope,
				Polarity:     r.Polarity,
				Text:         clipRunes(r.Text, 180),
				CompactText:  clipRunes(r.CompactText, 100),
				Exception:    clipRunes(r.Exception, 100),
				Situation:    clipRunes(r.Situation, 120),
				ScenarioTags: entry.NormalizeScenarioTags(r.ScenarioTags),
				UserEdited:   r.UserEdited,
			})
		}
		for _, e := range batch {
			byID[e.ID] = e
			isViol := e.Facet == entry.Interaction && strings.EqualFold(e.Type, "correction")
			in.Candidates = append(in.Candidates, mapCandidateEntry{
				ID:          e.ID,
				Facet:       string(e.Facet),
				Type:        e.Type,
				Text:        clipRunes(e.Shown(), 180),
				Situation:   clipRunes(e.Situation, 80),
				Choice:      clipRunes(e.Choice, 80),
				Rejected:    clipRunes(e.Rejected, 60),
				Exception:   clipRunes(e.Exception, 80),
				IsViolation: isViol,
				Origin:      string(e.Origin),
				Quotes:      entryQuotes(st, e, 2),
			})
		}

		out, contaminated, err := callMapWithPurityGuard(ctx, opt.Model, tier, effort, lang, in, maxTok, mode == ApplicabilityMergeOn, res, cacheSystem)
		res.ScriptContaminated += contaminated
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				if errors.Is(err, ctxErr) {
					return err
				}
				return ctxErr
			}
			if cause, ok := model.SplitCauseOf(err); ok {
				if cause == model.SplitCauseRefused {
					res.Refused++
					if opt.Logf != nil {
						opt.Logf("ledger map: model declined batch of %d candidates", len(batch))
					}
					return nil
				}
				err = fmt.Errorf("%w: %w", errUnreadableMapAnswer, err)
			}
			if errors.Is(err, errUnreadableMapAnswer) {
				if len(batch) > 1 {
					mid := len(batch) / 2
					if opt.Logf != nil {
						opt.Logf("ledger map: unreadable JSON for batch of %d, splitting into %d + %d (%v)", len(batch), mid, len(batch)-mid, err)
					}
					if err := processBatch(batch[:mid]); err != nil {
						return err
					}
					return processBatch(batch[mid:])
				}
				if len(batch) == 1 {
					if opt.Logf != nil {
						opt.Logf("ledger map: unreadable JSON for single candidate %s, falling back to deterministic accounting (%v)", batch[0].ID, err)
					}
					accountDeterministic(batch[0])
					return nil
				}
				if opt.Logf != nil {
					opt.Logf("ledger map: unreadable JSON for compact-only batch, falling back to deterministic compacts (%v)", err)
				}
				return nil
			}
			return err
		}

		// Apply mappings (never trusting LLM counts; all counts come from Record()).
		handled := map[string]bool{}
		for _, m := range out.Mappings {
			e := byID[m.EntryID]
			if e == nil || handled[e.ID] {
				continue
			}
			handled[e.ID] = true
			switch m.Action {
			case "skip":
				if !opt.ReadOnlyEntries {
					if m.IsAdhocShell {
						entry.ApplyMemoryClassV06(e, entry.ClassEphemeral)
					} else if mc, ok := entry.ParseMemoryClassV06(m.MemoryClass); ok {
						entry.ApplyMemoryClassV06(e, mc)
					}
				}
				res.Skipped++
			case "attach":
				if m.IsAdhocShell || strings.EqualFold(strings.TrimSpace(m.MemoryClass), string(entry.ClassEphemeral)) {
					if !opt.ReadOnlyEntries {
						entry.ApplyMemoryClassV06(e, entry.ClassEphemeral)
					}
					res.Skipped++
					continue
				}
				rel := NormalizeRel(m.Rel)
				if r := s.Resolve(m.RuleID); r != nil && r.Status != StatusRetired {
					metaContam := 0
					situation := cleanModelText(m.Situation, e.Situation, lang, &metaContam)
					situation = clipRunes(situation, mapSituationMaxRunes)
					counterAction := cleanModelText(m.CounterAction, e.Rejected, lang, &metaContam)
					counterAction = clipRunes(counterAction, mapCounterMaxRunes)
					tags := m.ScenarioTags
					if len(entry.NormalizeScenarioTags(tags)) == 0 {
						tags = entry.DeriveEntryScenarioTags(e)
					}
					probe := *e
					probe.LedgerRef = r.ID
					probe.Situation = situation
					if normTags := entry.NormalizeScenarioTags(tags); len(normTags) > 0 {
						probe.Flags = entry.SetEntryScenarioTags(probe.Flags, normTags)
					}
					mc, mcOK := entry.ParseMemoryClassV06(m.MemoryClass)
					if mcOK {
						entry.ApplyMemoryClassV06(&probe, mc)
					}
					ar := AccountFromEntryWithPolicy(s, st, &probe, rel, asOf, pol)
					if ar.Tombstoned {
						res.Skipped++
						continue
					}
					targetID := r.ID
					if ar.RuleID != "" {
						targetID = ar.RuleID
					}
					tr := s.Resolve(targetID)
					if tr != nil && tr.PermissionPolarity != PermissionGrantOrRelax {
						if pp := entry.ClassifyPermissionPolarity(tr.Text, m.PermissionPolarity); pp != "" {
							if pp != PermissionGrantOrRelax || !grantHintBlockedByRestriction(tr.PermissionPolarity, tr.Text) {
								tr.PermissionPolarity = pp
							}
						}
					}
					if tr != nil {
						res.ScriptContaminated += metaContam
						applyRuleMeta(tr, situation, tags)
					}
					if !opt.ReadOnlyEntries && mcOK {
						entry.ApplyMemoryClassV06(e, mc)
					}
					effectiveMC := mc
					if !mcOK {
						effectiveMC = entry.ClassifyMemoryClassV06(&probe)
					}
					if tr != nil && len(ar.Proposals) > 0 {
						if blocked, _ := s.isPromoteHardBlocked(tr, st, effectiveMC); blocked {
							filtered := ar.Proposals[:0]
							for _, p := range ar.Proposals {
								if p.Kind == PropRulePromoteHard {
									continue
								}
								filtered = append(filtered, p)
							}
							ar.Proposals = filtered
						}
					}
					recordLink(e, targetID)
					res.Attached++
					enrichSharpenProposals(ar.Proposals, tr, situation, counterAction)
					res.Proposals = append(res.Proposals, ar.Proposals...)
				} else {
					res.Skipped++
				}
			case "new":
				mc, mcOK := entry.ParseMemoryClassV06(m.MemoryClass)
				if m.IsAdhocShell || mc == entry.ClassEphemeral || mc == entry.ClassEnvProcedure {
					if !opt.ReadOnlyEntries {
						if m.IsAdhocShell || mc == entry.ClassEphemeral {
							entry.ApplyMemoryClassV06(e, entry.ClassEphemeral)
						} else {
							entry.ApplyMemoryClassV06(e, entry.ClassEnvProcedure)
						}
					}
					res.Skipped++
					continue
				}
				text := cleanModelText(m.Text, e.Shown(), lang, &res.ScriptContaminated)
				compact := cleanModelText(m.CompactText, "", lang, &res.ScriptContaminated)
				if mode == ApplicabilityMergeOn && compact != "" {
					compact, _ = ensureConditionPreservingCompact(text, m.Exception, compact)
				} else if mode == ApplicabilityMergeShadow && compact != "" {
					scopedCompact, _ := ensureConditionPreservingCompact(text, m.Exception, compact)
					ruleKey := m.RuleID
					if ruleKey == "" {
						ruleKey = e.ID
					}
					shadowCol.recordFallback(ruleKey, compact, scopedCompact)
				}
				kind, ok := ParseRuleKind(m.Kind)
				if !ok {
					kind = RuleKindOfEntry(e)
				}
				scope := normalizeScope(m.Scope)
				if m.Scope == "" {
					scope = entryScopeString(e)
				}
				metaContam := 0
				situation := cleanModelText(m.Situation, e.Situation, lang, &metaContam)
				situation = clipRunes(situation, mapSituationMaxRunes)
				counterAction := cleanModelText(m.CounterAction, e.Rejected, lang, &metaContam)
				counterAction = clipRunes(counterAction, mapCounterMaxRunes)
				tags := m.ScenarioTags
				if len(entry.NormalizeScenarioTags(tags)) == 0 {
					tags = entry.DeriveEntryScenarioTags(e)
				}
				ev := buildEventFromEntry(st, e, kind, scope, NormalizePolarity(m.Polarity), text, compact, m.Exception, NormalizeRel(m.Rel))
				ev.Situation = situation
				ev.ScenarioTags = tags
				if mcOK {
					ev.MemoryClassV06 = mc
				}
				if pp := resolveObservationPermissionPolarity("", text, m.PermissionPolarity); pp != "" {
					ev.PermissionPolarity = pp
				}
				ar := RecordWithStorePolicy(s, st, ev, asOf, pol)
				if ar.Tombstoned {
					res.Skipped++
					continue
				}
				if ar.RuleID != "" {
					recordLink(e, ar.RuleID)
					if r := s.Resolve(ar.RuleID); r != nil {
						res.ScriptContaminated += metaContam
						HydrateFromEntry(r, st, e)
						applyRuleMeta(r, situation, tags)
						enrichSharpenProposals(ar.Proposals, r, situation, counterAction)
					}
					if !opt.ReadOnlyEntries && mcOK {
						entry.ApplyMemoryClassV06(e, mc)
					}
				}
				if ar.Created {
					res.Created++
				} else if ar.Matched {
					res.Attached++
				}
				res.Proposals = append(res.Proposals, ar.Proposals...)
			}
		}

		// Apply semantic merges (preserving all EvidenceIDs, violations, and T0 UserEdited locks).
		for _, mg := range out.Merges {
			if mg.KeepID == "" || len(mg.DropIDs) == 0 {
				continue
			}
			keep := s.Resolve(mg.KeepID)
			if keep == nil || keep.Status == StatusRetired {
				continue
			}
			situation := cleanModelText(mg.Situation, "", lang, &res.ScriptContaminated)
			applyRuleMeta(keep, clipRunes(situation, mapSituationMaxRunes), mg.ScenarioTags)
			if mode == ApplicabilityMergeOn {
				// Never auto-rewrite Poles without user reconciliation; emit PropRuleReconcile instead.
				if len(mg.Poles) > 0 {
					res.Proposals = append(res.Proposals, RuleProposal{
						Kind:     PropRuleReconcile,
						RuleID:   keep.ID,
						OtherIDs: slices.Clone(mg.DropIDs),
						Title:    "建议整合双端条件规则：" + clipRunes(keep.EffectiveText(), 42),
						Detail:   mg.Reason,
						Day:      dayPrefix(asOf),
					})
					continue
				}
				// Under applicability_merge=on, never let the model rewrite keep.Text
				// or retire DropIDs in place; emit periodic evidence + suggestion only.
				var validDrops []*LedgerRule
				seenDrop := map[string]bool{}
				for _, rawDropID := range mg.DropIDs {
					dr := s.Resolve(rawDropID)
					if dr != nil && dr.ID != keep.ID && dr.Status == StatusHard {
						logHardPolicyEvent(dr, "hard_merge_blocked", "status_hard")
						continue
					}
					if dr == nil || dr.ID == keep.ID || dr.Status == StatusRetired || dr.UserEdited || seenDrop[dr.ID] {
						continue
					}
					seenDrop[dr.ID] = true
					validDrops = append(validDrops, dr)
				}
				if len(validDrops) > 0 {
					recordLedgerMergeSuggestion(opt.StateDir, st, keep, validDrops, dayPrefix(asOf), mg.Reason, opt.Logf)
				}
				continue
			}
			mergedText := cleanModelText(mg.Text, "", lang, &res.ScriptContaminated)
			compactText := cleanModelText(mg.CompactText, "", lang, &res.ScriptContaminated)
			if mode == ApplicabilityMergeShadow && compactText != "" {
				fullBase := mergedText
				if fullBase == "" {
					fullBase = keep.Text
				}
				exBase := strings.TrimSpace(mg.Exception)
				if exBase == "" {
					exBase = keep.Exception
				}
				scopedCompact, _ := ensureConditionPreservingCompact(fullBase, exBase, compactText)
				shadowCol.recordFallback(keep.ID, compactText, scopedCompact)
			}
			// Never auto-rewrite Poles without user reconciliation; emit PropRuleReconcile instead.
			if len(mg.Poles) > 0 {
				res.Proposals = append(res.Proposals, RuleProposal{
					Kind:     PropRuleReconcile,
					RuleID:   keep.ID,
					OtherIDs: slices.Clone(mg.DropIDs),
					Title:    "建议整合双端条件规则：" + clipRunes(keep.EffectiveText(), 42),
					Detail:   mg.Reason,
					Day:      dayPrefix(asOf),
				})
				continue
			}
			before := countRetired(s)
			if err := s.MergeRules(keep.ID, mg.DropIDs, mergedText, compactText, mg.Exception, nil, asOf); err == nil {
				retiredNow := countRetired(s) - before
				res.Merged += retiredNow
				if mode == ApplicabilityMergeShadow && retiredNow > 0 {
					shadowCol.recordDeferredMerge(keep.ID)
				}
			}
		}

		// Apply curated compact text updates (never overwriting T0 UserEdited rules). Metadata is
		// handled first so a user-edited or hard rule can still receive missing scenario tags without
		// making its wording writable.
		for _, cp := range out.Compacts {
			r := s.Resolve(cp.RuleID)
			if r == nil || r.Status == StatusRetired {
				continue
			}
			situation := cleanModelText(cp.Situation, "", lang, &res.ScriptContaminated)
			applyRuleMeta(r, clipRunes(situation, mapSituationMaxRunes), cp.ScenarioTags)
			if r.UserEdited || r.Status == StatusHard {
				continue
			}
			ct := cleanModelText(cp.CompactText, "", lang, &res.ScriptContaminated)
			if ct == "" {
				continue
			}
			if mode == ApplicabilityMergeOn {
				r.CompactText, _ = ensureConditionPreservingCompact(r.Text, r.Exception, ct)
			} else {
				legacy := clipRunes(ct, compactMaxRunes+15)
				if mode == ApplicabilityMergeShadow {
					scoped, _ := ensureConditionPreservingCompact(r.Text, r.Exception, ct)
					shadowCol.recordFallback(r.ID, legacy, scoped)
				}
				r.CompactText = legacy
			}
			res.Compacted++
		}
		return nil
	}

	batches := chunkEntries(cands, batchSize)
	if len(batches) == 0 && needsCompact {
		// One compact/merge-only pass over existing rules.
		batches = [][]*entry.Entry{nil}
	}
	cacheSystem = model.BatchCache("ledger_map", len(batches) >= 2)
	for _, batch := range batches {
		err := processBatch(batch)
		lockedFields.restore(s)
		if err != nil {
			return res, err
		}
	}

	// Deterministic fallback compact text for any active/hard non-UserEdited rule still missing CompactText.
	if mode == ApplicabilityMergeOn {
		res.Compacted += ensureDeterministicCompactsScoped(s)
	} else {
		if mode == ApplicabilityMergeShadow {
			for _, r := range s.Sorted(func(r *LedgerRule) bool {
				return r.MergedInto == "" && r.Status.StandingEligible() && !r.UserEdited && strings.TrimSpace(r.CompactText) == ""
			}) {
				legacy := compactPolesText(r.Poles)
				if legacy == "" {
					legacy = clipRunes(strings.TrimSpace(r.Text), compactMaxRunes)
				}
				scoped := deterministicCompactScopedForRule(r)
				shadowCol.recordFallback(r.ID, legacy, scoped)
			}
		}
		res.Compacted += ensureDeterministicCompacts(s)
		if mode == ApplicabilityMergeShadow {
			shadowCol.flush(opt.StateDir, now(), opt.Logf)
		}
	}
	finalizeMapState(st, s, sig, asOf, pol, res, opt.Logf)
	return res, nil
}

func countLiveHardRules(s *State) int {
	if s == nil {
		return 0
	}
	n := 0
	for _, r := range s.Rules {
		if r != nil && r.MergedInto == "" && r.Status == StatusHard {
			n++
		}
	}
	return n
}

func finalizeMapState(st *store.State, s *State, sig, asOf string, pol Policy, res *MapResult, logf func(string, ...any)) {
	RecomputeRecentViolations(s, asOf)
	hardBefore := countLiveHardRules(s)
	var promoted, deferred int
	res.ShadowManifest, promoted, deferred = s.EvaluateAutoPromotionsBounded(st, asOf, pol, AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
	if logf != nil && pol.IsActive() {
		promotedHard := countLiveHardRules(s) - hardBefore
		logf("ledger map: auto-promotion promoted=%d hard=%d deferred=%d cap_total=%d cap_hard=%d",
			promoted, promotedHard, deferred, AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
	}
	if conflictProps := s.ResolveConflicts(st, asOf); len(conflictProps) > 0 {
		res.Proposals = append(res.Proposals, conflictProps...)
	}
	var activeDays []string
	if st != nil {
		activeDays = st.ActiveDays
	}
	for _, r := range s.Sorted(func(r *LedgerRule) bool { return r.MergedInto == "" && r.Active() }) {
		if _, prop := EvaluateCounters(r, activeDays, asOf); prop != nil {
			res.Proposals = append(res.Proposals, *prop)
		}
	}
	s.MappedRefused = res.Refused
	// Do not advance MappedSig when any batch was skipped due to refusal in this run.
	if res.Refused == 0 {
		s.MappedSig = sig
	}
	s.MappedAt = asOf
	s.UpdatedAt = asOf
}

// hasPendingAutoPromotions reports whether s currently holds any live proposed rule eligible
// for automatic standing promotion in active mode, so rules deferred by a bounded prior pass
// are re-evaluated on the next pass even when no new evidence arrived.
func hasPendingAutoPromotions(st *store.State, s *State, asOf string, pol Policy) bool {
	if s == nil || !pol.IsActive() || len(s.Rules) == 0 {
		return false
	}
	for _, r := range s.Rules {
		if r == nil || r.MergedInto != "" || r.Status != StatusProposed {
			continue
		}
		if ok, _, _ := s.MeetsSchemeA(r, st, asOf); ok {
			return true
		}
	}
	return false
}

// hydrateAlreadyMappedEntries replaces the v0.5 permanent alreadyMapped skip (map.go:459): any already-mapped
// L0 entry whose Updated timestamp or days/weeks/scene-types outpace its rule is deterministically re-hydrated
// into HydratedDays/HydratedWeeks/HydratedSceneTypes (0 LLM calls, never consumes the 120 new-candidate quota,
// and never mutates legacy DistinctDays or counts).
func hydrateAlreadyMappedEntries(st *store.State, s *State) int {
	if st == nil || s == nil || len(s.Rules) == 0 {
		return 0
	}
	rulesByBaseID := map[string][]*LedgerRule{}
	addMapping := func(rawID string, r *LedgerRule) {
		b := BaseEntryID(rawID)
		if b == "" {
			return
		}
		if !slices.Contains(rulesByBaseID[b], r) {
			rulesByBaseID[b] = append(rulesByBaseID[b], r)
		}
	}
	for _, r := range s.Sorted(func(r *LedgerRule) bool { return r.MergedInto == "" && r.Status.Live() }) {
		for _, eid := range r.EvidenceIDs {
			addMapping(eid, r)
		}
		for _, vid := range r.ViolationIDs {
			addMapping(vid, r)
		}
	}
	for _, e := range st.Entries {
		if e == nil || !e.Live() || strings.TrimSpace(e.LedgerRef) == "" {
			continue
		}
		if r := s.Resolve(e.LedgerRef); r != nil && r.Status.Live() {
			addMapping(e.ID, r)
		}
	}

	hydratedRules := map[string]bool{}
	entryIDs := make([]string, 0, len(rulesByBaseID))
	for id := range rulesByBaseID {
		entryIDs = append(entryIDs, id)
	}
	sort.Strings(entryIDs)
	for _, eid := range entryIDs {
		e := st.Entries[eid]
		if e == nil || !e.Live() {
			continue
		}
		for _, r := range rulesByBaseID[eid] {
			if needsRehydration(r, st, e) {
				if HydrateFromEntry(r, st, e) {
					hydratedRules[r.ID] = true
				}
			}
		}
	}
	return len(hydratedRules)
}

func needsRehydration(r *LedgerRule, st *store.State, e *entry.Entry) bool {
	if r == nil || e == nil {
		return false
	}
	if dayPrefix(e.Updated) > dayPrefix(r.LastEvidenceAt) {
		return true
	}
	for _, item := range expandEntryForHydration(st, e) {
		for _, d := range st.EntryActiveDays(item) {
			if dp := dayPrefix(d); dp != "" && !slices.Contains(r.HydratedDays, dp) {
				return true
			}
		}
		obsWeeks, obsScenes := st.EntryObservedProvenance(item)
		for _, w := range obsWeeks {
			if w != "" && !slices.Contains(r.HydratedWeeks, w) {
				return true
			}
		}
		for _, sc := range obsScenes {
			if sc != "" && !slices.Contains(r.HydratedSceneTypes, sc) {
				return true
			}
		}
		for _, ev := range st.EntryEvidence(item) {
			if dp := dayPrefix(ev.Day); dp != "" && !slices.Contains(r.HydratedDays, dp) {
				return true
			}
			hint := st.QuoteHint(ev.Ref)
			if entry.IsOwnerQuote(ev, hint, entry.ProfileDefault) {
				if w := entry.ISOWeekOfDay(ev.Day); w != "" && !slices.Contains(r.HydratedWeeks, w) {
					return true
				}
			}
			if sc := entry.SceneTypeOfEvidenceWithHint(ev, hint); sc != "" && !slices.Contains(r.HydratedSceneTypes, sc) {
				return true
			}
		}
	}
	if e.Grain == entry.Class && st.EntryEvidenceCount(e) == 0 {
		need := false
		workspaces := map[string]bool{}
		visitClassMemberLeaves(st, e, func(q classLeafQuote) bool {
			if q.Day != "" && !slices.Contains(r.HydratedDays, q.Day) {
				need = true
				return false
			}
			if w := entry.ISOWeekOfDay(q.Day); w != "" && !slices.Contains(r.HydratedWeeks, w) {
				need = true
				return false
			}
			if q.SceneType != "" && !slices.Contains(r.HydratedSceneTypes, q.SceneType) {
				need = true
				return false
			}
			if q.Workspace != "" {
				workspaces[q.Workspace] = true
			}
			return true
		})
		if need {
			return true
		}
		if len(workspaces) >= 2 && !slices.Contains(r.HydratedSceneTypes, entry.SceneMultiWorkspace) {
			return true
		}
		if !slices.Contains(r.HydratedSceneTypes, entry.SceneCrossDomain) &&
			hasDistinctCrossDomainEvents(st, []*entry.Entry{e}, []*entry.Entry{e}) {
			return true
		}
	}
	if e.Grain == entry.Abstract && st.EntryEvidenceCount(e) == 0 {
		if ms := st.MemberSummaryOf(e); ms != nil && ms.Ledger != nil && ms.Ledger.Hydrate != nil {
			h := ms.Ledger.Hydrate
			for _, dp := range h.Days {
				if dp != "" && !slices.Contains(r.HydratedDays, dp) {
					return true
				}
			}
			for _, w := range h.Weeks {
				if w != "" && !slices.Contains(r.HydratedWeeks, w) {
					return true
				}
			}
			for _, sc := range h.Scenes {
				if sc != "" && !slices.Contains(r.HydratedSceneTypes, sc) {
					return true
				}
			}
		}
	}
	return false
}

func mapCandidates(st *store.State, s *State, maxCands int) []*entry.Entry {
	return mapCandidatesWithPolicy(st, s, maxCands, DefaultPolicy())
}

func mapCandidatesWithPolicy(st *store.State, s *State, maxCands int, pol Policy) []*entry.Entry {
	if st == nil {
		return nil
	}
	alreadyMapped := map[string]bool{}
	for _, r := range s.Rules {
		if r == nil || r.Status == StatusRetired {
			continue
		}
		for _, eid := range r.EvidenceIDs {
			if b := BaseEntryID(eid); b != "" {
				alreadyMapped[b] = true
			}
		}
		for _, vid := range r.ViolationIDs {
			if b := BaseEntryID(vid); b != "" {
				alreadyMapped[b] = true
			}
		}
		for _, cid := range r.CounterIDs {
			if b := BaseEntryID(cid); b != "" {
				alreadyMapped[b] = true
			}
		}
	}
	s6Eligible := map[string]bool{}
	for _, e := range CorroboratedS6CandidatesWithPolicy(st, pol) {
		s6Eligible[e.ID] = true
	}

	var out []*entry.Entry
	for _, e := range st.Entries {
		if e == nil || !e.Live() || alreadyMapped[e.ID] {
			continue
		}
		if s.IsLineageTombstoned(e.LedgerRef, append([]string{e.ID}, e.Members...), e.Shown()) {
			continue
		}
		if entry.IsEphemeral(e) || entry.IsAdhocIncidentShell(e) || entry.IsAssistantReportingScript(e) {
			continue
		}
		if entry.IsAssistantNote(e.Origin) && !s6Eligible[e.ID] {
			continue
		}
		if !isLedgerEligibleEntry(e) {
			continue
		}
		out = append(out, e)
	}
	violWeight := func(e *entry.Entry) int {
		if strings.EqualFold(e.Type, "correction") {
			return 1
		}
		return 0
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if va, vb := violWeight(a), violWeight(b); va != vb {
			return va > vb
		}
		if da, db := st.EntryActiveDaysCount(a), st.EntryActiveDaysCount(b); da != db {
			return da > db
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		ao, bo := entry.IsTrueUserOwned(a), entry.IsTrueUserOwned(b)
		if ao != bo {
			return ao
		}
		if sa, sb := st.EntryScore(a), st.EntryScore(b); sa != sb {
			return sa > sb
		}
		return a.ID < b.ID
	})
	if len(out) > maxCands {
		out = out[:maxCands]
	}
	return out
}

func isLedgerEligibleEntry(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	if entry.IsGuardrailExempt(e) {
		return true
	}
	t := strings.ToLower(strings.TrimSpace(e.Type))
	switch t {
	case "guardrail", "boundary", "anti_misread", "cognitive_pattern", "communication_pattern":
		return true
	}
	if e.Predicate != "" {
		return false
	}
	// Open all four behavioral facets (Interaction, Judgement, Workflow, Tools)
	// when classified as universal_contract or workflow_policy; env_procedure and ephemeral stay out.
	if entry.IsWorkMethodFacet(e.Facet) {
		mc := entry.ClassifyMemoryClassV06(e)
		return mc == entry.ClassUniversalContract || mc == entry.ClassWorkflowPolicy
	}
	return false
}

func hasRulesNeedingCompact(s *State) bool {
	for _, r := range s.Rules {
		if r == nil || r.MergedInto != "" || !r.Status.StandingEligible() || r.UserEdited {
			continue
		}
		if strings.TrimSpace(r.CompactText) == "" {
			return true
		}
	}
	return false
}

func mapSignature(cands []*entry.Entry, s *State) string {
	h := sha256.New()
	for _, e := range cands {
		fmt.Fprintf(h, "c:%s@%s\n", e.ID, e.Updated)
	}
	for _, r := range s.Sorted(func(r *LedgerRule) bool { return r.MergedInto == "" && r.Status.Live() }) {
		fmt.Fprintf(h, "r:%s|%s|%s|%d|%d\n", r.ID, r.Status, r.CompactText, r.EvidenceCount, r.ViolationCount)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func callMapWithPurityGuard(ctx context.Context, m model.Model, tier model.Tier, effort, lang string, in mapInput, maxTok int, useScopedPrompt bool, res *MapResult, cacheSystem bool) (mapOutput, int, error) {
	var out mapOutput
	contaminated := 0
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return mapOutput{}, contaminated, err
		}
		sys := mapPrompt
		if useScopedPrompt {
			sys = mapScopedPrompt
		}
		attemptIn := in
		if attempt == 1 {
			// Keep System byte-identical on retries; the correction belongs to the varying User payload.
			attemptIn.RetryNotice = "CRITICAL RETRY: Your previous answer contained foreign script contamination. Write strictly in " + lang + " with zero stray Cyrillic, Arabic, Thai, Hangul, or other unexpected scripts."
		}
		body, _ := json.Marshal(attemptIn)
		resp, err := m.Complete(ctx, model.Request{
			Step:        "ledger_map",
			Tier:        tier,
			System:      sys,
			User:        string(body),
			MaxTokens:   maxTok,
			Schema:      mapSchema,
			Effort:      effort,
			CacheSystem: cacheSystem,
		})
		res.Calls++
		if err != nil {
			return mapOutput{}, contaminated, err
		}
		out = mapOutput{}
		if err := json.Unmarshal([]byte(extractJSON(resp.Text)), &out); err != nil {
			return mapOutput{}, contaminated, fmt.Errorf("%w: %w", errUnreadableMapAnswer, err)
		}
		if !outputHasScriptContamination(out, lang) {
			return out, contaminated, nil
		}
		contaminated++
	}
	return out, contaminated, nil
}

func outputHasScriptContamination(out mapOutput, lang string) bool {
	for _, m := range out.Mappings {
		if norm.HasScriptContamination(m.Text, lang) || norm.HasScriptContamination(m.CompactText, lang) ||
			norm.HasScriptContamination(m.Situation, lang) || norm.HasScriptContamination(m.CounterAction, lang) {
			return true
		}
	}
	for _, mg := range out.Merges {
		if norm.HasScriptContamination(mg.Text, lang) || norm.HasScriptContamination(mg.CompactText, lang) ||
			norm.HasScriptContamination(mg.Situation, lang) {
			return true
		}
	}
	for _, cp := range out.Compacts {
		if norm.HasScriptContamination(cp.CompactText, lang) || norm.HasScriptContamination(cp.Situation, lang) {
			return true
		}
	}
	return false
}

func cleanModelText(candidate, fallback, lang string, contaminated *int) string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return strings.TrimSpace(fallback)
	}
	if norm.HasScriptContamination(candidate, lang) {
		if contaminated != nil {
			*contaminated++
		}
		return strings.TrimSpace(fallback)
	}
	return candidate
}

// mergeRuleScenarioTags combines keep's canonical scenario tags with drop's tags
// (keeping existing tags on keep first) and caps the normalized result at entry.MaxScenarioTags.
func mergeRuleScenarioTags(keepTags, dropTags []string) []string {
	combined := make([]string, 0, len(keepTags)+len(dropTags))
	combined = append(combined, keepTags...)
	combined = append(combined, dropTags...)
	norm := entry.NormalizeScenarioTags(combined)
	if len(norm) == 0 {
		return nil
	}
	return norm
}

// applyRuleMeta fills missing trigger metadata without replacing curated wording. Existing valid
// tags are preserved (and deterministically normalized/capped); model tags are used only when the
// rule has none. A user-edited rule additionally keeps its Situation untouched; its tags may only
// be supplemented when empty.
func applyRuleMeta(r *LedgerRule, situation string, tags []string) {
	if r == nil {
		return
	}
	existing := entry.NormalizeScenarioTags(r.ScenarioTags)
	if len(existing) > 0 {
		r.ScenarioTags = existing
	} else {
		r.ScenarioTags = entry.NormalizeScenarioTags(tags)
		if len(r.ScenarioTags) == 0 {
			r.ScenarioTags = nil
		}
	}
	if r.UserEdited || strings.TrimSpace(r.Situation) != "" {
		return
	}
	if sit := strings.TrimSpace(situation); sit != "" {
		r.Situation = clipRunes(sit, mapSituationMaxRunes)
	}
}

type userEditedRuleFields struct {
	id        string
	text      string
	compact   string
	situation string
	exception string
}

type userEditedRuleSnapshot []userEditedRuleFields

func snapshotUserEditedRuleFields(s *State) userEditedRuleSnapshot {
	if s == nil {
		return nil
	}
	var out userEditedRuleSnapshot
	for _, r := range s.Rules {
		if r == nil || !r.UserEdited {
			continue
		}
		out = append(out, userEditedRuleFields{
			id: r.ID, text: r.Text, compact: r.CompactText,
			situation: r.Situation, exception: r.Exception,
		})
	}
	return out
}

func (snap userEditedRuleSnapshot) restore(s *State) {
	if s == nil {
		return
	}
	for _, f := range snap {
		r := s.Rules[f.id]
		if r == nil || !r.UserEdited {
			continue
		}
		r.Text = f.text
		r.CompactText = f.compact
		r.Situation = f.situation
		r.Exception = f.exception
	}
}

// enrichSharpenProposals appends a non-binding trigger/counter-action draft to high-frequency
// sharpen suggestions. It changes only proposal text: the rule itself and every user-edited field
// stay untouched, and the user still confirms any wording change separately.
func enrichSharpenProposals(props []RuleProposal, r *LedgerRule, situation, counterAction string) {
	if r == nil || r.ViolationCount < 2 {
		return
	}
	sit := strings.TrimSpace(r.Situation)
	if sit == "" {
		sit = strings.TrimSpace(situation)
	}
	counter := strings.TrimSpace(counterAction)
	if sit == "" && counter == "" {
		return
	}
	for i := range props {
		if props[i].Kind != PropRuleSharpen {
			continue
		}
		var add strings.Builder
		if sit != "" && !strings.Contains(props[i].Detail, "触发情境：") {
			add.WriteString("\n触发情境：")
			add.WriteString(clipRunes(sit, mapSituationMaxRunes))
		}
		if counter != "" && !strings.Contains(props[i].Detail, "反例动作草稿：") {
			add.WriteString("\n反例动作草稿：")
			add.WriteString(clipRunes(counter, mapCounterMaxRunes))
		}
		if add.Len() > 0 {
			props[i].Detail = strings.TrimSpace(props[i].Detail) + add.String()
		}
	}
}

func ensureDeterministicCompacts(s *State) int {
	n := 0
	for _, r := range s.Sorted(func(r *LedgerRule) bool {
		return r.MergedInto == "" && r.Status.StandingEligible() && !r.UserEdited && strings.TrimSpace(r.CompactText) == ""
	}) {
		if poles := compactPolesText(r.Poles); poles != "" {
			r.CompactText = poles
		} else {
			r.CompactText = clipRunes(strings.TrimSpace(r.Text), compactMaxRunes)
		}
		if r.CompactText != "" {
			n++
		}
	}
	return n
}

func buildEventFromEntry(st *store.State, e *entry.Entry, kind RuleKind, scope, polarity, text, compact, exception, rel string) ObservationEvent {
	origin := OriginExtracted
	userConfirmed := entry.IsTrueUserOwned(e)
	switch {
	case e.Origin == entry.SelfReport || e.Origin == entry.FromOnboarding:
		origin = OriginUserAuthored
		userConfirmed = true
	case e.Origin == entry.Seed:
		if strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustHypothesis) {
			origin = OriginSeedHypothesis
			userConfirmed = false
		} else {
			origin = OriginSeedConfirmed
			userConfirmed = true
		}
	case entry.IsAssistantNote(e.Origin):
		origin = OriginCorroboratedClue
		userConfirmed = false
	}
	day := dayPrefix(e.Last)
	scene := ""
	quote := ""
	var latestEv entry.Evidence
	foundLatestEv := false
	evs := st.EntryEvidence(e)
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		if !foundLatestEv && entry.IsOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault) {
			latestEv = ev
			foundLatestEv = true
		}
		if day == "" && ev.Day != "" {
			day = dayPrefix(ev.Day)
		}
		if quote == "" {
			if q := st.QuoteOf(ev); strings.TrimSpace(q) != "" {
				quote = q
			}
		}
		if scene == "" && ev.Ref != "" {
			scene = ev.Ref
		}
	}
	if !foundLatestEv && len(evs) > 0 {
		latestEv = evs[len(evs)-1]
	}
	if exception == "" {
		exception = e.Exception
	}
	isViolation := entry.IsWorkMethodFacet(e.Facet) &&
		strings.EqualFold(e.Type, "correction")
	obs := ObservationEvent{
		EntryID:            e.ID,
		LedgerRef:          e.LedgerRef,
		Rel:                rel,
		Kind:               kind,
		Scope:              scope,
		Polarity:           polarity,
		Text:               text,
		CompactText:        compact,
		Exception:          exception,
		Situation:          strings.TrimSpace(e.Situation),
		ScenarioTags:       entry.DeriveEntryScenarioTags(e),
		Day:                day,
		Scene:              scene,
		Quote:              quote,
		Origin:             origin,
		Hard:               (e.Seed != nil && e.Seed.Hard && origin == OriginSeedConfirmed) || e.Pinned,
		GuardrailExempt:    entry.IsGuardrailExempt(e) || kind == KindGuardrail,
		Categories:         e.Cats(),
		OriginSpace:        e.OriginSpace,
		IsViolation:        isViolation,
		UserConfirmed:      userConfirmed,
		Source:             latestEv.Source,
		SessionClass:       latestEv.SessionClass,
		Authority:          latestEv.Authority,
		Role:               latestEv.Role,
		Who:                latestEv.Who,
		Reported:           latestEv.Reported,
		SessionHint:        st.QuoteHint(latestEv.Ref),
		Workspace:          latestEv.Workspace,
		Domain:             e.Domain,
		MemoryClassV06:     entry.ClassifyMemoryClassV06(e),
		PermissionPolarity: entry.ClassifyEntryPermissionPolarity(e, ""),
		IsAdhocShell:       entry.IsAdhocIncidentShell(e),
	}
	PopulateExplicitHardCue(st, e, &obs)
	return obs
}

func entryQuotes(st *store.State, e *entry.Entry, limit int) []string {
	var out []string
	for _, ev := range st.EntryEvidence(e) {
		q := strings.TrimSpace(st.QuoteOf(ev))
		if q != "" && !ev.Reported && !slices.Contains(out, q) {
			out = append(out, clipRunes(q, 100))
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

func chunkEntries(es []*entry.Entry, size int) [][]*entry.Entry {
	if len(es) == 0 {
		return nil
	}
	var out [][]*entry.Entry
	for i := 0; i < len(es); i += size {
		out = append(out, es[i:min(i+size, len(es))])
	}
	return out
}

func countRetired(s *State) int {
	n := 0
	for _, r := range s.Rules {
		if r != nil && r.Status == StatusRetired {
			n++
		}
	}
	return n
}

func extractJSON(t string) string {
	i, j := strings.Index(t, "{"), strings.LastIndex(t, "}")
	if i < 0 || j < i {
		return t
	}
	return t[i : j+1]
}
