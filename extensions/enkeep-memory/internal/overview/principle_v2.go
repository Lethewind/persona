package overview

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	settlepkg "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Transitional v2 prompt templates and schemas used exclusively by the
// overview_principle_v2 shadow evaluation. Legacy prompt files remain untouched
// while the switch defaults to "off" and will be removed in the post-shadow
// cutover commit.
var (
	//go:embed synth_v2.md
	synthV2Prompt string

	//go:embed synth_v2.schema.json
	synthV2Schema []byte

	//go:embed contracts_v2.md
	contractsV2Prompt string

	//go:embed contracts_v2.schema.json
	contractsV2Schema []byte

	//go:embed reconcile_v2.md
	reconcileV2Prompt string

	//go:embed merge_v2.md
	mergeV2Prompt string
)

const (
	// OverviewPrincipleV2Off keeps weekly and monthly overview prompts, schemas,
	// and outputs byte-for-byte identical to the baseline path.
	OverviewPrincipleV2Off = curate.OverviewPrincipleV2Off
	// OverviewPrincipleV2Shadow runs the transitional v2 dual-lane pass on a
	// minimal scratch clone without mutating live overview state or exits.
	OverviewPrincipleV2Shadow = curate.OverviewPrincipleV2Shadow
	// OverviewPrincipleV2Env overrides Runner.OverviewPrincipleV2 when non-empty.
	OverviewPrincipleV2Env = curate.OverviewPrincipleV2Env

	// PrincipleV2ShadowFile receives one append-only, content-free JSONL summary
	// per shadow pass in StateDir (0o600; IDs, counts, and rates only).
	PrincipleV2ShadowFile = "overview-principle-v2-shadow.jsonl"
	// PrincipleV2PromptVersion tags v2 shadow telemetry while overview.Prompt
	// stays unchanged until post-shadow cutover.
	PrincipleV2PromptVersion = "overview/5-v2"

	// Gate codes enforced by principle v2 guards.
	GateNoSituation     = "no_situation"
	GateProperNoun      = "proper_noun"
	GateParaphrase      = "paraphrase"
	GateNoContrastQuote = "no_contrast_quote"

	// MinPrincipleSubSituations is the minimum distinct normalized sub-situations
	// needed to admit a single-project principle without cross-project/source spread.
	MinPrincipleSubSituations = 2

	// DefaultPrincipleParaphraseMax is the temporary initial character-bigram
	// Jaccard cap against any single member user quote. It is a shadow-calibration
	// starting point, not a final cutover threshold; override it for a shadow run
	// with PrincipleParaphraseMax or PrincipleParaphraseMaxEnv.
	DefaultPrincipleParaphraseMax = 0.75
	// PrincipleParaphraseMaxEnv optionally overrides the shadow paraphrase cap
	// (0 < value <= 1) while the threshold is being calibrated. Empty or invalid
	// values fall back to PrincipleParaphraseMax and then the initial default.
	PrincipleParaphraseMaxEnv = "ENKEEP_OVERVIEW_PRINCIPLE_V2_PARAPHRASE_MAX"

	// principleSubSituationDedupJaccard merges near-identical sub-situation
	// phrasings so paraphrases of one scenario do not count as two sub-situations.
	principleSubSituationDedupJaccard = 0.70

	// DefaultPrincipleV2ShadowTimeout bounds one weekly or monthly shadow pass
	// so it cannot stall or time out the live pass while allowing the full
	// serial shadow workflow to finish.
	DefaultPrincipleV2ShadowTimeout = 12 * time.Minute
	// PrincipleV2ShadowTimeoutEnv optionally overrides
	// DefaultPrincipleV2ShadowTimeout when Runner.PrincipleV2ShadowTimeout <= 0.
	// Positive Go duration strings take effect; empty or invalid values fall
	// back to DefaultPrincipleV2ShadowTimeout.
	PrincipleV2ShadowTimeoutEnv      = "ENKEEP_OVERVIEW_PRINCIPLE_V2_TIMEOUT"
	principleV2ShadowMinParentRemain = 5 * time.Second
)

type (
	synthProposalV2 struct {
		Extends          string   `json:"extends"`
		Text             string   `json:"text"`
		Situation        string   `json:"situation"`
		Choice           string   `json:"choice"`
		Rejected         string   `json:"rejected"`
		Exception        string   `json:"exception"`
		ContrastQuoteRef string   `json:"contrast_quote_ref,omitempty"`
		SubSituations    []string `json:"sub_situations,omitempty"`
		Dimension        string   `json:"dimension"`
		DefaultContrast  string   `json:"default_contrast"`
		HoldsForAnyone   bool     `json:"holds_for_anyone"`
		Members          []string `json:"members"`
		Reason           string   `json:"reason"`
	}
	synthOutputV2 struct {
		Patterns []synthProposalV2 `json:"patterns"`
	}

	contractPrincipleCandidateProposal struct {
		Rules  []string `json:"rules"`
		Reason string   `json:"reason"`
	}
	contractOutputV2 struct {
		Contracts           []contractProposal                   `json:"contracts"`
		PrincipleCandidates []contractPrincipleCandidateProposal `json:"principle_candidates,omitempty"`
	}

	reconcilePatternInputV2 struct {
		ID        string `json:"id"`
		Kind      string `json:"kind"`
		Facet     string `json:"facet"`
		Polarity  string `json:"polarity,omitempty"`
		Dimension string `json:"dimension,omitempty"`
		Hard      bool   `json:"hard,omitempty"`
		Protected bool   `json:"protected,omitempty"`
		Text      string `json:"text"`
		Situation string `json:"situation,omitempty"`
		Choice    string `json:"choice,omitempty"`
		Exception string `json:"exception,omitempty"`
		Poles     []Pole `json:"poles,omitempty"`
	}
	reconcileInputV2 struct {
		Lang     string                    `json:"language"`
		Patterns []reconcilePatternInputV2 `json:"patterns"`
	}

	mergePatternV2 struct {
		ID        string `json:"id"`
		Kind      string `json:"kind"`
		Hard      bool   `json:"hard,omitempty"`
		Protected bool   `json:"protected,omitempty"`
		Text      string `json:"text"`
		Situation string `json:"situation,omitempty"`
		Choice    string `json:"choice,omitempty"`
		Exception string `json:"exception,omitempty"`
	}
	mergeInputV2 struct {
		Facet    string           `json:"facet"`
		Lang     string           `json:"language"`
		Patterns []mergePatternV2 `json:"patterns"`
	}
)

// PrincipleCandidateHint records entry IDs routed out of contracts_v2 toward
// the cognitive principle lane.
type PrincipleCandidateHint struct {
	EntryIDs []string `json:"entry_ids"`
	Reason   string   `json:"reason,omitempty"`
}

// PrincipleV2ShadowSnapshot is one append-only, content-free summary line
// written to overview-principle-v2-shadow.jsonl. It contains only IDs, enum
// labels, counts, and read-only holdout readings -- never pattern text or user
// quotes.
type PrincipleV2ShadowSnapshot struct {
	At                             string                    `json:"at"`
	Pass                           string                    `json:"pass"` // "overview_weekly" | "overview_monthly"
	Period                         string                    `json:"period"`
	PromptVersion                  string                    `json:"prompt_version"`
	Mode                           string                    `json:"mode"`
	Status                         string                    `json:"status"` // "ok" | "error" | "timeout" | "skipped_deadline" | "panic"
	ShadowCalls                    int                       `json:"shadow_calls"`
	ShadowErrors                   int                       `json:"shadow_errors,omitempty"`
	ShadowTimeouts                 int                       `json:"shadow_timeouts,omitempty"`
	ShadowRefused                  int                       `json:"shadow_refused,omitempty"`
	ShadowUnreadable               int                       `json:"shadow_unreadable,omitempty"`
	Counts                         map[string]int            `json:"counts,omitempty"`
	PrincipleUsedIDs               []string                  `json:"principle_used_ids,omitempty"`
	PrincipleCandidateIDs          []string                  `json:"principle_candidate_ids,omitempty"`
	ContractUsedIDs                []string                  `json:"contract_used_ids,omitempty"`
	PrincipleCandidateHintEntryIDs []string                  `json:"principle_candidate_hint_entry_ids,omitempty"`
	GuardBlocked                   map[string][]string       `json:"guard_blocked,omitempty"`
	LegacyVsV2UsedDiffIDs          []string                  `json:"legacy_vs_v2_used_diff_ids,omitempty"`
	HoldoutReading                 PrincipleV2HoldoutReading `json:"holdout_reading"`
}

// PrincipleV2ShadowResult holds the in-memory output of a shadow pass on its
// minimal scratch clone, used by shadow telemetry, local review, and unit tests.
type PrincipleV2ShadowResult struct {
	Scratch             *State
	Run                 *Run
	PrincipleCandidates []PrincipleCandidateHint
	Snapshot            PrincipleV2ShadowSnapshot
	Review              PrincipleV2ReviewRecord
	Err                 error
}

func (r *Runner) resolveOverviewPrincipleV2() (string, error) {
	if env := strings.TrimSpace(os.Getenv(OverviewPrincipleV2Env)); env != "" {
		return curate.ParseOverviewPrincipleV2(env)
	}
	if r == nil {
		return OverviewPrincipleV2Off, nil
	}
	return curate.ParseOverviewPrincipleV2(r.OverviewPrincipleV2)
}

func (r *Runner) principleParaphraseMax() float64 {
	if r != nil && r.PrincipleParaphraseMax > 0 && r.PrincipleParaphraseMax <= 1 {
		return r.PrincipleParaphraseMax
	}
	if raw := strings.TrimSpace(os.Getenv(PrincipleParaphraseMaxEnv)); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v > 0 && v <= 1 {
			return v
		}
	}
	return DefaultPrincipleParaphraseMax
}

// cloneOverviewForPrincipleV2Shadow copies only the active subset of overview
// state needed by v2 synthesis, contracts, reconciliation, and monthly merge:
// non-retired principle, contract, and ops_runbook patterns, plus a 1-entry
// sentinel when prior weeks exist. It performs zero JSON marshaling, never
// copies store.State, and omits Retired patterns, ProfileCore patterns, and
// historical Weeks/Months/Holdouts/Audits/Dead slices.
func cloneOverviewForPrincipleV2Shadow(s *State) *State {
	n := newState()
	if s == nil {
		return n
	}
	if len(s.Weeks) > 0 {
		n.Weeks["_prior"] = &Run{Period: "_prior"}
	}
	for id, p := range s.Patterns {
		if p == nil || p.Lifecycle == Retired || p.IsProfileCore() {
			continue
		}
		n.Patterns[id] = clonePatternForShadow(p)
	}
	return n
}

func clonePatternForShadow(p *Pattern) *Pattern {
	cp := *p
	cp.Poles = slices.Clone(p.Poles)
	cp.CoveredIDs = slices.Clone(p.CoveredIDs)
	cp.EvidenceIDs = slices.Clone(p.EvidenceIDs)
	cp.CounterIDs = slices.Clone(p.CounterIDs)
	cp.ActiveWeeks = slices.Clone(p.ActiveWeeks)
	cp.Categories = slices.Clone(p.Categories)
	cp.Subjects = slices.Clone(p.Subjects)
	cp.SubSituations = slices.Clone(p.SubSituations)
	return &cp
}

func resolvePrincipleV2ShadowTimeout(configured time.Duration, logf func(string, ...any)) time.Duration {
	if configured > 0 {
		return configured
	}
	if raw := strings.TrimSpace(os.Getenv(PrincipleV2ShadowTimeoutEnv)); raw != "" {
		d, err := time.ParseDuration(raw)
		if err == nil && d > 0 {
			return d
		}
		if logf != nil {
			logf("enkeep-memory: overview: ignoring invalid %s=%q; falling back to %s", PrincipleV2ShadowTimeoutEnv, raw, DefaultPrincipleV2ShadowTimeout)
		}
	}
	return DefaultPrincipleV2ShadowTimeout
}

func deriveShadowContext(ctx context.Context, customTimeout time.Duration, logf func(string, ...any)) (context.Context, context.CancelFunc, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, nil, true
	}
	d := resolvePrincipleV2ShadowTimeout(customTimeout, logf)
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if customTimeout <= 0 && rem <= principleV2ShadowMinParentRemain {
			return nil, nil, true
		}
		if customTimeout <= 0 && rem > 0 && rem/2 < d {
			d = rem / 2
		}
	}
	sctx, cancel := context.WithTimeout(ctx, d)
	return sctx, cancel, false
}

// ShadowWeeklyPrincipleV2 runs the transitional v2 weekly pass on a minimal
// scratch clone of s and returns the scratch state, run metadata, routed
// principle hints, and content-free shadow snapshot without modifying s.
func (r *Runner) ShadowWeeklyPrincipleV2(ctx context.Context, st *store.State, s *State, week, cutoff string) *PrincipleV2ShadowResult {
	scratch := cloneOverviewForPrincipleV2Shadow(s)
	return r.runWeeklyPrincipleV2OnScratch(ctx, st, s, scratch, week, cutoff)
}

// ShadowMonthlyPrincipleV2 runs the transitional v2 monthly pass on a minimal
// scratch clone of s and returns the scratch state, run metadata, and
// content-free shadow snapshot without modifying s.
func (r *Runner) ShadowMonthlyPrincipleV2(ctx context.Context, st *store.State, s *State, month, end string) *PrincipleV2ShadowResult {
	scratch := cloneOverviewForPrincipleV2Shadow(s)
	return r.runMonthlyPrincipleV2OnScratch(ctx, st, s, scratch, month, end)
}

func (r *Runner) executeWeeklyPrincipleV2Shadow(ctx context.Context, st *store.State, liveState, scratch *State, week string) {
	defer func() {
		if rec := recover(); rec != nil {
			r.logf("enkeep-memory: overview: principle_v2 weekly shadow panic: %v", rec)
			snap := buildPrincipleV2ErrorSnapshot("overview_weekly", week, stamp(r.now()), "panic", liveState, 0, 1, 0, 0, 0)
			if err := appendSidecarJSONL(r.StateDir, PrincipleV2ShadowFile, snap); err != nil {
				r.logf("enkeep-memory: overview: principle_v2 shadow write: %v", err)
			}
		}
	}()
	sctx, cancel, skipped := deriveShadowContext(ctx, r.PrincipleV2ShadowTimeout, r.logf)
	if skipped {
		snap := buildPrincipleV2ErrorSnapshot("overview_weekly", week, stamp(r.now()), "skipped_deadline", liveState, 0, 0, 0, 0, 0)
		if err := appendSidecarJSONL(r.StateDir, PrincipleV2ShadowFile, snap); err != nil {
			r.logf("enkeep-memory: overview: principle_v2 shadow write: %v", err)
		}
		return
	}
	defer cancel()
	res := r.runWeeklyPrincipleV2OnScratch(sctx, st, liveState, scratch, week, "")
	r.recordShadowOutcome(res, "weekly")
}

func (r *Runner) executeMonthlyPrincipleV2Shadow(ctx context.Context, st *store.State, liveState, scratch *State, month, end string) {
	defer func() {
		if rec := recover(); rec != nil {
			r.logf("enkeep-memory: overview: principle_v2 monthly shadow panic: %v", rec)
			snap := buildPrincipleV2ErrorSnapshot("overview_monthly", month, stamp(r.now()), "panic", liveState, 0, 1, 0, 0, 0)
			if err := appendSidecarJSONL(r.StateDir, PrincipleV2ShadowFile, snap); err != nil {
				r.logf("enkeep-memory: overview: principle_v2 shadow write: %v", err)
			}
		}
	}()
	sctx, cancel, skipped := deriveShadowContext(ctx, r.PrincipleV2ShadowTimeout, r.logf)
	if skipped {
		snap := buildPrincipleV2ErrorSnapshot("overview_monthly", month, stamp(r.now()), "skipped_deadline", liveState, 0, 0, 0, 0, 0)
		if err := appendSidecarJSONL(r.StateDir, PrincipleV2ShadowFile, snap); err != nil {
			r.logf("enkeep-memory: overview: principle_v2 shadow write: %v", err)
		}
		return
	}
	defer cancel()
	res := r.runMonthlyPrincipleV2OnScratch(sctx, st, liveState, scratch, month, end)
	r.recordShadowOutcome(res, "monthly")
}

func (r *Runner) recordShadowOutcome(res *PrincipleV2ShadowResult, label string) {
	if res == nil {
		return
	}
	if res.Err != nil {
		r.logf("enkeep-memory: overview: principle_v2 %s shadow failed (isolated): %v", label, res.Err)
	}
	if err := appendSidecarJSONL(r.StateDir, PrincipleV2ShadowFile, res.Snapshot); err != nil {
		r.logf("enkeep-memory: overview: principle_v2 shadow write: %v", err)
	}
	if res.Snapshot.Status == "ok" && len(res.Review.Items) > 0 {
		if err := appendSidecarJSONL(r.StateDir, PrincipleV2ReviewFile, res.Review); err != nil {
			r.logf("enkeep-memory: overview: principle_v2 review write: %v", err)
		}
	}
}

func (r *Runner) shadowRunnerCopy() *Runner {
	sr := *r
	sr.StateDir = ""
	sr.ApplicabilityMerge = ApplicabilityMergeOff
	sr.OverviewPrincipleV2 = OverviewPrincipleV2Off
	sr.passClaimsOK = false
	sr.passClaimsSt = nil
	sr.passClaimsSrc = nil
	return &sr
}

func (r *Runner) runWeeklyPrincipleV2OnScratch(ctx context.Context, st *store.State, liveState, scratch *State, week, cutoff string) *PrincipleV2ShadowResult {
	res := &PrincipleV2ShadowResult{Scratch: scratch}
	now := stamp(r.now())
	days, err := weekDays(week)
	if err != nil {
		res.Err = err
		res.Snapshot = buildPrincipleV2ErrorSnapshot("overview_weekly", week, now, "error", liveState, 0, 1, 0, 0, 0)
		return res
	}
	end := cutoff
	if end == "" {
		end = addDays(days[6], 1)
	}
	window := windowDays
	if len(scratch.Weeks) == 0 {
		window = bootstrapDays
	}
	from := addDays(end, -window)
	run := &Run{Period: week, At: now, Cutoff: cutoff, Counts: map[string]int{"window_days": window}}
	res.Run = run
	sr := r.shadowRunnerCopy()

	var touched []string
	var shards []timeShard
	if len(scratch.Weeks) == 0 {
		shards = bootstrapShards(st, end, cutoff)
		run.Counts["bootstrap_shards"] = len(shards)
	} else {
		shards = []timeShard{{from: from, until: ""}}
	}
	for si, sh := range shards {
		includeOldOwned := si == len(shards)-1
		for _, f := range PrincipleFacets {
			var cands []candidate
			if len(shards) == 1 {
				cands = candidates(st, f, sh.from, cutoff, nil)
			} else {
				cands = candidatesInShard(st, f, sh.from, sh.until, cutoff, includeOldOwned, nil)
			}
			cands, dropped := filterNonS6UserQuoteCandidates(st, cands, cutoff)
			if dropped > 0 {
				run.Counts["synth_filtered_non_user_quote"] += dropped
			}
			run.Counts["items_"+string(f)] += len(cands)
			if len(cands) < 3 {
				continue
			}
			ids, serr := sr.synthesizePrincipleV2(ctx, st, scratch, run, f, cands, cutoff, now)
			if serr != nil {
				res.Err = serr
				res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_weekly", week, now, shadowStatusFromErr(ctx, serr), liveState, scratch, run, res.PrincipleCandidates, 1, shadowTimeoutCount(ctx, serr))
				return res
			}
			touched = union(touched, ids...)
		}
	}
	cIDs, hints, cerr := sr.syncContractsPrincipleV2(ctx, st, scratch, run, cutoff, now)
	res.PrincipleCandidates = hints
	if cerr != nil {
		res.Err = cerr
		res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_weekly", week, now, shadowStatusFromErr(ctx, cerr), liveState, scratch, run, res.PrincipleCandidates, 1, shadowTimeoutCount(ctx, cerr))
		return res
	}
	touched = union(touched, cIDs...)
	if csErr := sr.counterSearchPrincipleV2(ctx, st, scratch, run, touched, end, cutoff, now); csErr != nil {
		res.Err = csErr
		res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_weekly", week, now, shadowStatusFromErr(ctx, csErr), liveState, scratch, run, res.PrincipleCandidates, 1, shadowTimeoutCount(ctx, csErr))
		return res
	}
	recIDs, rerr := sr.reconcilePrincipleV2(ctx, st, scratch, run, cutoff, now)
	if rerr != nil {
		res.Err = rerr
		res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_weekly", week, now, shadowStatusFromErr(ctx, rerr), liveState, scratch, run, res.PrincipleCandidates, 1, shadowTimeoutCount(ctx, rerr))
		return res
	}
	touched = union(touched, recIDs...)
	for _, id := range touched {
		p := scratch.Patterns[id]
		if p == nil {
			continue
		}
		run.Counts["lifecycle_"+p.Lifecycle]++
		if p.Gate != "" {
			run.Counts["gate_"+p.Gate]++
		}
	}
	run.Changed = touched
	prevWeekIDs := prevShadowWeeklyPrincipleIDs(r.StateDir, week)
	res.Review = sr.buildPrincipleV2ReviewRecord("overview_weekly", week, now, st, liveState, scratch, cutoff, prevWeekIDs)
	res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_weekly", week, now, "ok", liveState, scratch, run, res.PrincipleCandidates, 0, 0)
	accumulateCheckCounts(res.Snapshot.Counts, res.Review)
	return res
}

func (r *Runner) runMonthlyPrincipleV2OnScratch(ctx context.Context, st *store.State, liveState, scratch *State, month, end string) *PrincipleV2ShadowResult {
	res := &PrincipleV2ShadowResult{Scratch: scratch}
	now := stamp(r.now())
	run := &Run{Period: month, At: now, Counts: map[string]int{}}
	res.Run = run
	sr := r.shadowRunnerCopy()

	var touched []string
	// 1. Rescue dormant classes on principle facets with v2 prompts and guards.
	for _, f := range PrincipleFacets {
		cands := candidates(st, f, addDays(end, -rescueDays), "", func(e *entry.Entry) bool {
			return e.Status == entry.Dormant && e.Grain == entry.Class && e.Count >= rescueMinCount
		})
		cands, dropped := filterNonS6UserQuoteCandidates(st, cands, "")
		if dropped > 0 {
			run.Counts["synth_filtered_non_user_quote"] += dropped
		}
		run.Counts["rescue_items_"+string(f)] = len(cands)
		if len(cands) < 3 {
			continue
		}
		ids, serr := sr.synthesizePrincipleV2(ctx, st, scratch, run, f, cands[:min(len(cands), synthItems)], "", now)
		if serr != nil {
			res.Err = serr
			res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_monthly", month, now, shadowStatusFromErr(ctx, serr), liveState, scratch, run, nil, 1, shadowTimeoutCount(ctx, serr))
			return res
		}
		touched = union(touched, ids...)
		run.Counts["rescued"] += len(ids)
	}
	// 2. Kind-branched monthly merge: cross-domain convergence for principles,
	// strict per-facet same-scope merge for contracts.
	mIDs, merr := sr.monthlyMergePrincipleV2(ctx, st, scratch, run, now)
	if merr != nil {
		res.Err = merr
		res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_monthly", month, now, shadowStatusFromErr(ctx, merr), liveState, scratch, run, nil, 1, shadowTimeoutCount(ctx, merr))
		return res
	}
	touched = union(touched, mIDs...)
	// 3. Recount and re-check counter-examples.
	var check []string
	for _, p := range scratch.Patterns {
		if p.Lifecycle == Retired {
			continue
		}
		if p.IsPrinciple() {
			sr.recountPrincipleV2(st, p, "")
		} else {
			recount(st, p, "")
		}
		if p.Gate == "" || (p.IsPrinciple() && p.Gate == GateNoContrastQuote) {
			check = append(check, p.ID)
		} else if p.Used() {
			p.Lifecycle, p.Reason = Candidate, "no longer through the gate: "+p.Gate
			touched = union(touched, p.ID)
		}
	}
	slices.Sort(check)
	before := map[string]string{}
	for _, p := range scratch.Patterns {
		before[p.ID] = p.Lifecycle
	}
	if csErr := sr.counterSearchPrincipleV2(ctx, st, scratch, run, check, end, "", now); csErr != nil {
		res.Err = csErr
		res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_monthly", month, now, shadowStatusFromErr(ctx, csErr), liveState, scratch, run, nil, 1, shadowTimeoutCount(ctx, csErr))
		return res
	}
	// 4. Kind-branched reconciliation.
	recIDs, rerr := sr.reconcilePrincipleV2(ctx, st, scratch, run, "", now)
	if rerr != nil {
		res.Err = rerr
		res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_monthly", month, now, shadowStatusFromErr(ctx, rerr), liveState, scratch, run, nil, 1, shadowTimeoutCount(ctx, rerr))
		return res
	}
	touched = union(touched, recIDs...)
	// 5. Drift and era lifecycle (protected patterns are never drifted/era-closed).
	since := addDays(end, -eraDays)
	for _, p := range scratch.Patterns {
		if p.Lifecycle == Retired || isPatternProtectedV2(st, p) {
			continue
		}
		if p.Lifecycle == Drifting {
			p.DriftMonths++
			if p.DriftMonths >= driftRetire {
				p.Lifecycle, p.Reason = Retired, fmt.Sprintf("drifting %d months running", p.DriftMonths)
			}
		} else {
			p.DriftMonths = 0
		}
		if p.Used() && !p.Rooted && p.LastEvidence < since && projectBound(st, p) {
			p.Lifecycle, p.Reason = EraClosed, "its projects have been quiet for 90 days"
		}
		if before[p.ID] != p.Lifecycle {
			touched = union(touched, p.ID)
		}
	}
	for _, id := range touched {
		if p := scratch.Patterns[id]; p != nil {
			run.Counts["lifecycle_"+p.Lifecycle]++
			if p.Gate != "" {
				run.Counts["gate_"+p.Gate]++
			}
		}
	}
	run.Changed = touched
	res.Review = sr.buildPrincipleV2ReviewRecord("overview_monthly", month, now, st, liveState, scratch, "", nil)
	res.Snapshot = buildPrincipleV2ShadowSnapshot("overview_monthly", month, now, "ok", liveState, scratch, run, nil, 0, 0)
	accumulateCheckCounts(res.Snapshot.Counts, res.Review)
	return res
}

func shadowStatusFromErr(ctx context.Context, err error) string {
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return "timeout"
	}
	return "error"
}

func shadowTimeoutCount(ctx context.Context, err error) int {
	if shadowStatusFromErr(ctx, err) == "timeout" {
		return 1
	}
	return 0
}

func (r *Runner) synthesizePrincipleV2(ctx context.Context, st *store.State, s *State, run *Run, f entry.Facet, cands []candidate, cutoff, now string) ([]string, error) {
	var touched []string
	batches := clusterCandidates(cands)
	for _, batch := range batches {
		total := 0
		for _, cl := range batch {
			total += len(cl.items)
		}
		if total < synthClusterMin {
			continue
		}
		in := synthInput{Facet: string(f), Meaning: facetMeaning[f], Lang: r.lang()}
		local := map[string]string{}
		idx := 0
		for _, cl := range batch {
			for _, c := range cl.items {
				idx++
				id := fmt.Sprintf("i%d", idx)
				local[id] = c.e.ID
				var dim, hint, princ string
				if c.e.Leverage != nil {
					dim, hint, princ = c.e.Leverage.Dimension, st.EntryLeverageHint(c.e), clip(c.e.Leverage.Principle, 100)
				}
				in.Items = append(in.Items, synthItem{
					ID: id, Cluster: cl.label, Text: clip(c.e.Shown(), 160), Situation: clip(c.e.Situation, 80),
					Choice: clip(c.e.Choice, 80), Rejected: clip(c.e.Rejected, 60),
					Dimension: dim, Hint: hint, Principle: princ,
					Quotes:   itemNonS6UserQuotes(st, c.e, cutoff, 2),
					Projects: c.t.projects, Sources: c.t.groups,
					Weeks: len(c.t.weeks), Evidence: len(c.t.sources), People: len(c.t.people),
				})
			}
		}
		existing := s.Sorted(func(p *Pattern) bool { return p.Facet == string(f) && p.IsPrinciple() && p.Lifecycle != Retired })
		for i, p := range existing {
			if i >= synthExisting {
				break
			}
			id := fmt.Sprintf("p%d", i+1)
			local[id] = p.ID
			in.Existing = append(in.Existing, synthExistingPattern{ID: id, Text: clip(p.Text, 200), Situation: clip(p.Situation, 80),
				Choice: clip(p.Choice, 80), Exception: clip(p.Exception, 80)})
		}
		var out synthOutputV2
		err := r.call(ctx, run, "synth", model.Medium, synthV2Prompt, synthV2Schema, in, synthMaxTokens, &out, len(batches) >= 2)
		if cause, ok := model.SplitCauseOf(err); ok {
			if cause == model.SplitCauseRefused {
				run.Counts["synth_refused"]++
				run.Notes = append(run.Notes, fmt.Sprintf("%s: the model declined a batch", f))
			} else {
				run.Counts["synth_unreadable"]++
				run.Notes = append(run.Notes, fmt.Sprintf("%s: the model reply was unreadable", f))
			}
			continue
		}
		if err != nil {
			return touched, err
		}
		run.Counts["proposed"] += len(out.Patterns)
		for _, prop := range out.Patterns {
			var members []string
			for _, m := range prop.Members {
				if id, ok := local[m]; ok && strings.HasPrefix(m, "i") {
					members = union(members, id)
				}
			}
			text := strings.TrimSpace(prop.Text)
			if text == "" || len(members) == 0 {
				run.Counts["proposal_dropped"]++
				continue
			}
			if norm.HasScriptContamination(text, r.lang()) {
				run.Counts["script_contaminated"]++
				run.Counts["proposal_dropped"]++
				continue
			}
			var p *Pattern
			if ext, ok := local[prop.Extends]; ok && strings.HasPrefix(prop.Extends, "p") {
				p = s.Patterns[ext]
			}
			if p == nil {
				id := patternID(string(f), prop.Situation, prop.Choice, text)
				p = s.Patterns[id]
				if p == nil {
					p = &Pattern{ID: id, Facet: string(f), Kind: KindPrinciple, Lifecycle: Candidate, Created: now}
					s.Patterns[id] = p
					run.Counts["new"]++
				}
			}
			if p.Lifecycle == Retired || p.Lifecycle == EraClosed {
				p.Lifecycle = Candidate
			}
			p.Kind = KindPrinciple
			p.Text, p.Situation, p.Choice = text, strings.TrimSpace(prop.Situation), strings.TrimSpace(prop.Choice)
			p.Rejected, p.DefaultContrast = strings.TrimSpace(prop.Rejected), strings.TrimSpace(prop.DefaultContrast)
			p.HoldsForAnyone = prop.HoldsForAnyone
			if d := strings.TrimSpace(prop.Dimension); slices.Contains(entry.Dimensions, d) {
				p.Dimension = d
			}
			if x := strings.TrimSpace(prop.Exception); x != "" {
				p.Exception = x
			}
			if ref := strings.TrimSpace(prop.ContrastQuoteRef); ref != "" {
				// Only accept a local item ID from this batch. An unmapped or
				// malformed model value must never overwrite an existing valid
				// contrast reference or inject an arbitrary store entry ID.
				if id, ok := local[ref]; ok && strings.HasPrefix(ref, "i") {
					p.ContrastQuoteRef = id
				}
			}
			if len(prop.SubSituations) > 0 {
				p.SubSituations = cleanSubSituations(prop.SubSituations)
			}
			p.EvidenceIDs = union(p.EvidenceIDs, members...)
			for _, mid := range members {
				if e := st.Entries[mid]; isUserOwned(e) {
					p.CoveredIDs = union(p.CoveredIDs, mid)
				}
			}
			sort.Strings(p.CoveredIDs)
			p.Reason = strings.TrimSpace(prop.Reason)
			p.UpdatedAt = now
			if !patternIsGuardrailExempt(st, p) && patternIsOpsRunbook(p) {
				p.Kind = KindOpsRunbook
				p.Hard = false
				run.Counts["principle_diverted_ops"]++
				recount(st, p, cutoff)
			} else {
				r.recountPrincipleV2(st, p, cutoff)
			}
			touched = union(touched, p.ID)
		}
	}
	return touched, nil
}

func (r *Runner) syncContractsPrincipleV2(ctx context.Context, st *store.State, s *State, run *Run, cutoff, now string) ([]string, []PrincipleCandidateHint, error) {
	skippedBatches := 0
	rules := contractCandidates(st, cutoff)
	run.Counts["contract_candidates"] = len(rules)
	if len(rules) == 0 {
		return nil, nil, nil
	}
	sig := contractsSignature(rules)
	existingAll := s.Sorted(func(p *Pattern) bool {
		return (p.IsContract() || p.IsOpsRunbook()) && p.Lifecycle != Retired
	})
	if cutoff == "" && s.ContractsSig == sig && len(existingAll) > 0 {
		run.Counts["contracts_skipped_unchanged"]++
		return nil, nil, nil
	}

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
	var hints []PrincipleCandidateHint
	if len(opsRules) > 0 {
		touched = union(touched, syncOpsRunbookEntries(st, s, opsRules, cutoff, now, run)...)
	}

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

		var out contractOutputV2
		err := r.call(ctx, run, "contracts", model.Medium, contractsV2Prompt, contractsV2Schema, in, contractMaxTokens, &out, len(universalRules) > contractBatchSize)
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
			return touched, hints, err
		}

		claimedInContract := map[string]bool{}
		for _, prop := range out.Contracts {
			for _, rid := range prop.Rules {
				claimedInContract[rid] = true
			}
		}
		for _, pc := range out.PrincipleCandidates {
			var eids []string
			for _, rid := range pc.Rules {
				if claimedInContract[rid] {
					continue
				}
				if e := local[rid]; e != nil && e.Live() {
					eids = union(eids, e.ID)
				}
			}
			if len(eids) == 0 {
				continue
			}
			sort.Strings(eids)
			hints = append(hints, PrincipleCandidateHint{
				EntryIDs: eids,
				Reason:   strings.TrimSpace(pc.Reason),
			})
			run.Counts["contract_routed_to_principle"] += len(eids)
		}

		batchTouched := applyContractProposals(st, s, local, localP, out.Contracts, cutoff, now, r.lang(), run)
		touched = union(touched, batchTouched...)
	}

	if cutoff == "" && skippedBatches == 0 {
		s.ContractsSig = sig
	}
	return touched, hints, nil
}

func (r *Runner) counterSearchPrincipleV2(ctx context.Context, st *store.State, s *State, run *Run, ids []string, end, cutoff, now string) error {
	byFacet := map[string][]*Pattern{}
	for _, id := range ids {
		p := s.Patterns[id]
		if p == nil || p.IsProfileCore() || p.IsOpsRunbook() {
			continue
		}
		// Allow principles gated solely on GateNoContrastQuote to enter counter-search
		// so a verifiable user counter-example entry in store can be discovered and bound.
		if p.Gate != "" && !(p.IsPrinciple() && p.Gate == GateNoContrastQuote) {
			p.Lifecycle = Candidate
			continue
		}
		byFacet[p.Facet] = append(byFacet[p.Facet], p)
	}
	for _, f := range Facets {
		ps := byFacet[string(f)]
		if len(ps) == 0 {
			continue
		}
		sort.Slice(ps, func(i, j int) bool {
			return ps[i].SourcesCount*ps[i].ScenesCount > ps[j].SourcesCount*ps[j].ScenesCount
		})
		for len(ps) > 0 {
			batch := ps[:min(len(ps), counterPatterns)]
			ps = ps[len(batch):]
			if err := r.counterBatchPrincipleV2(ctx, st, run, batch, end, cutoff, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Runner) counterBatchPrincipleV2(ctx context.Context, st *store.State, run *Run, ps []*Pattern, end, cutoff, now string) error {
	in := counterInput{Lang: r.lang()}
	local := map[string]map[string]string{}
	byID := map[string]*Pattern{}
	for i, p := range ps {
		pid := fmt.Sprintf("p%d", i+1)
		byID[pid] = p
		local[pid] = map[string]string{}
		cp := counterPattern{ID: pid, Text: clip(p.Text, 200), Situation: clip(p.Situation, 80), Choice: clip(p.Choice, 80)}
		for j, e := range counterCandidates(st, p, end, cutoff) {
			cid := fmt.Sprintf("c%d", j+1)
			local[pid][cid] = e.ID
			cp.Candidates = append(cp.Candidates, counterCand{ID: cid, Text: clip(e.Shown(), 140), Situation: clip(e.Situation, 60),
				Choice: clip(e.Choice, 60), Day: e.Last})
		}
		in.Patterns = append(in.Patterns, cp)
	}
	var out counterOutput
	if len(in.Patterns) > 0 && slices.ContainsFunc(in.Patterns, func(p counterPattern) bool { return len(p.Candidates) > 0 }) {
		err := r.call(ctx, run, "counter", model.Small, counterPrompt, counterSchema, in, counterMaxTok, &out)
		if cause, ok := model.SplitCauseOf(err); ok {
			if cause == model.SplitCauseRefused {
				run.Counts["counter_refused"]++
			} else {
				run.Counts["counter_unreadable"]++
			}
			out = counterOutput{}
		} else if err != nil {
			return err
		}
	}
	verdicts := map[string]counterVerdict{}
	for _, v := range out.Verdicts {
		verdicts[v.ID] = v
	}
	pids := make([]string, 0, len(byID))
	for pid := range byID {
		pids = append(pids, pid)
	}
	sort.Strings(pids)
	for _, pid := range pids {
		p := byID[pid]
		v, answered := verdicts[pid]
		var counters []string
		for _, c := range v.Counters {
			if id, ok := local[pid][c]; ok {
				counters = union(counters, id)
			}
		}
		if p.IsPrinciple() {
			r.settlePrincipleV2(st, p, counters, v.Exception, v.Overturned, v.Reason, end, cutoff, answered || len(local[pid]) == 0)
		} else {
			settle(st, p, counters, v.Exception, v.Overturned, v.Reason, end, cutoff, answered || len(local[pid]) == 0)
		}
		if ends := cleanPoles(v.Poles); len(ends) == 2 && !v.Overturned && len(counters) > 0 {
			p.Poles = ends
		}
		p.UpdatedAt = now
	}
	return nil
}

func (r *Runner) settlePrincipleV2(st *store.State, p *Pattern, counters []string, exception string, overturned bool, reason, end, cutoff string, checked bool) {
	p.CounterIDs = counters
	live := liveIDs(st, followMerges(st, p.EvidenceIDs))
	if !verifyContrastQuoteEntry(st, p.ContrastQuoteRef, cutoff, live) {
		for _, cid := range counters {
			if verifyContrastQuoteEntry(st, cid, cutoff, live) {
				p.ContrastQuoteRef = followSingleMerge(st, cid)
				break
			}
		}
	}
	r.recountPrincipleV2(st, p, cutoff)
	if p.Gate != "" {
		p.Lifecycle = Candidate
		return
	}
	if !checked {
		p.Lifecycle, p.Reason = Candidate, "counter-search not answered"
		return
	}
	if reason != "" {
		p.Reason = strings.TrimSpace(reason)
	}
	if overturned {
		p.Lifecycle = Retired
		return
	}
	p.CounterRatio = 0
	if n := len(counters); n > 0 {
		p.CounterRatio = float64(n) / float64(n+p.SourcesCount)
	}
	recent := 0
	since := addDays(end, -recentDays)
	for _, id := range counters {
		if e := st.Entries[id]; e != nil && e.Last >= since {
			recent++
		}
	}
	if x := strings.TrimSpace(exception); x != "" {
		p.Exception = x
	}
	switch {
	case !patternIsGuardrailExempt(st, p) && p.CounterRatio >= driftRatio && recent*2 >= len(counters):
		p.Lifecycle = Drifting
	case p.Exception != "":
		p.Lifecycle = Scoped
	default:
		p.Lifecycle = Core
	}
}

func (r *Runner) reconcilePrincipleV2(ctx context.Context, st *store.State, s *State, run *Run, cutoff, now string) ([]string, error) {
	if s == nil {
		return nil, nil
	}
	var touched []string
	// Stage 0: divert non-protected ops runbooks out of principles/contracts.
	for _, p := range s.Sorted(func(p *Pattern) bool { return p.Used() && (p.IsPrinciple() || p.IsContract()) }) {
		if isPatternProtectedV2(st, p) {
			continue
		}
		if !patternIsGuardrailExempt(st, p) && patternIsOpsRunbook(p) {
			p.Kind = KindOpsRunbook
			p.Hard = false
			p.Reason = "ops_runbook: proper-noun/tool guard"
			p.UpdatedAt = now
			recount(st, p, cutoff)
			touched = union(touched, p.ID)
			run.Counts["reconcile_ops_diverted"]++
		}
	}

	ps := s.Sorted(func(p *Pattern) bool {
		return p.Used() && (p.IsPrinciple() || p.IsContract()) && len(p.Categories) == 0 && p.OriginSpace == ""
	})
	if len(ps) < 2 {
		return touched, nil
	}
	if len(ps) > reconcileMaxPatterns {
		ps = ps[:reconcileMaxPatterns]
	}

	in := reconcileInputV2{Lang: r.lang()}
	local := map[string]*Pattern{}
	for i, p := range ps {
		pid := fmt.Sprintf("p%d", i+1)
		local[pid] = p
		in.Patterns = append(in.Patterns, reconcilePatternInputV2{
			ID:        pid,
			Kind:      p.KindOf(),
			Facet:     p.Facet,
			Polarity:  p.Polarity,
			Dimension: p.Dimension,
			Hard:      p.Hard,
			Protected: isPatternProtectedV2(st, p),
			Text:      clip(p.Text, 200),
			Situation: clip(p.Situation, 80),
			Choice:    clip(p.Choice, 80),
			Exception: clip(p.Exception, 100),
			Poles:     p.Poles,
		})
	}

	var out reconcileOutput
	err := r.call(ctx, run, "reconcile", model.Medium, reconcileV2Prompt, reconcileSchema, in, reconcileMaxTokens, &out)
	if cause, ok := model.SplitCauseOf(err); ok {
		if cause == model.SplitCauseRefused {
			run.Counts["reconcile_refused"]++
		} else {
			run.Counts["reconcile_unreadable"]++
		}
		return touched, nil
	}
	if err != nil {
		return touched, err
	}

	mergeInto := func(keep, x *Pattern, reason string) {
		keep.EvidenceIDs = union(keep.EvidenceIDs, x.EvidenceIDs...)
		keep.CounterIDs = union(keep.CounterIDs, x.CounterIDs...)
		keep.CoveredIDs = union(keep.CoveredIDs, x.CoveredIDs...)
		if keep.ContrastQuoteRef == "" && x.ContrastQuoteRef != "" {
			keep.ContrastQuoteRef = x.ContrastQuoteRef
		}
		if len(x.SubSituations) > 0 {
			keep.SubSituations = cleanSubSituations(append(slices.Clone(keep.SubSituations), x.SubSituations...))
		}
		if keep.Exception == "" {
			keep.Exception = x.Exception
		}
		if len(keep.Poles) == 0 && len(x.Poles) > 0 {
			keep.Poles = slices.Clone(x.Poles)
		}
		if keep.Polarity == "" {
			keep.Polarity = x.Polarity
		}
		if keep.Dimension == "" {
			keep.Dimension = x.Dimension
		}
		x.Lifecycle, x.Reason, x.UpdatedAt = Retired, reason, now
		touched = union(touched, x.ID)
	}

	// 1. Same-kind merges, skipping protected/hard items in code.
	for _, g := range out.Merges {
		keep := local[g.Keep]
		if keep == nil || keep.Lifecycle == Retired || isPatternProtectedV2(st, keep) {
			if keep != nil && isPatternProtectedV2(st, keep) {
				run.Counts["reconcile_protected_skipped"]++
			}
			continue
		}
		n := 0
		for _, mid := range g.Merge {
			x := local[mid]
			if x == nil || x == keep || x.Lifecycle == Retired || x.KindOf() != keep.KindOf() || isPatternProtectedV2(st, x) {
				if x != nil && isPatternProtectedV2(st, x) {
					run.Counts["reconcile_protected_skipped"]++
				}
				continue
			}
			mergeInto(keep, x, "reconciled: merged into "+keep.ID)
			n++
		}
		if n == 0 {
			continue
		}
		if t := strings.TrimSpace(g.Text); t != "" {
			if norm.HasScriptContamination(t, r.lang()) {
				run.Counts["script_contaminated"]++
			} else {
				keep.Text = t
			}
		}
		if ex := strings.TrimSpace(g.Exception); ex != "" {
			keep.Exception = ex
		}
		if rsn := strings.TrimSpace(g.Reason); rsn != "" {
			keep.Reason = rsn
		}
		if !patternIsGuardrailExempt(st, keep) && patternIsOpsRunbook(keep) {
			keep.Kind = KindOpsRunbook
			keep.Hard = false
		}
		keep.UpdatedAt = now
		if keep.IsPrinciple() {
			r.recountPrincipleV2(st, keep, cutoff)
		} else {
			recount(st, keep, cutoff)
		}
		if keep.Gate == "" {
			if keep.Exception != "" || len(keep.Poles) >= 2 {
				keep.Lifecycle = Scoped
			} else {
				keep.Lifecycle = Core
			}
		} else {
			keep.Lifecycle = Candidate
		}
		touched = union(touched, keep.ID)
		run.Counts["reconcile_merged"] += n
	}

	// 2. Two-pole tension resolution strictly within non-protected principles.
	for _, g := range out.Tensions {
		keep := local[g.Keep]
		if keep == nil || keep.Lifecycle == Retired || !keep.IsPrinciple() || isPatternProtectedV2(st, keep) {
			if keep != nil && isPatternProtectedV2(st, keep) {
				run.Counts["reconcile_protected_skipped"]++
			}
			continue
		}
		poles := cleanPoles(g.Poles)
		if len(poles) < 2 {
			continue
		}
		for _, mid := range g.Merge {
			x := local[mid]
			if x == nil || x == keep || x.Lifecycle == Retired || !x.IsPrinciple() || isPatternProtectedV2(st, x) {
				if x != nil && isPatternProtectedV2(st, x) {
					run.Counts["reconcile_protected_skipped"]++
				}
				continue
			}
			mergeInto(keep, x, "reconciled: tension resolved into "+keep.ID)
		}
		if t := strings.TrimSpace(g.Text); t != "" {
			if norm.HasScriptContamination(t, r.lang()) {
				run.Counts["script_contaminated"]++
			} else {
				keep.Text = t
			}
		}
		keep.Poles = poles
		keep.Exception = ""
		if rsn := strings.TrimSpace(g.Reason); rsn != "" {
			keep.Reason = rsn
		}
		if !patternIsGuardrailExempt(st, keep) && patternIsOpsRunbook(keep) {
			keep.Kind = KindOpsRunbook
			keep.Hard = false
			recount(st, keep, cutoff)
		} else {
			r.recountPrincipleV2(st, keep, cutoff)
		}
		keep.UpdatedAt = now
		if keep.Gate == "" {
			keep.Lifecycle = Scoped
		} else {
			keep.Lifecycle = Candidate
		}
		touched = union(touched, keep.ID)
		run.Counts["reconcile_tensions"]++
	}

	// 3. Reclassify misplaced non-protected patterns.
	for _, rc := range out.Reclassify {
		p := local[rc.ID]
		if p == nil || p.Lifecycle == Retired || isPatternProtectedV2(st, p) {
			if p != nil && isPatternProtectedV2(st, p) {
				run.Counts["reconcile_protected_skipped"]++
			}
			continue
		}
		switch rc.TargetKind {
		case KindOpsRunbook:
			if patternIsGuardrailExempt(st, p) {
				continue
			}
			p.Kind = KindOpsRunbook
			p.Hard = false
		case KindContract:
			if !patternIsGuardrailExempt(st, p) && patternIsOpsRunbook(p) {
				p.Kind = KindOpsRunbook
				p.Hard = false
			} else {
				p.Kind = KindContract
			}
		default:
			continue
		}
		if rsn := strings.TrimSpace(rc.Reason); rsn != "" {
			p.Reason = "reconciled: " + rsn
		}
		p.UpdatedAt = now
		recount(st, p, cutoff)
		if p.Gate == "" {
			if p.Exception != "" || len(p.Poles) >= 2 {
				p.Lifecycle = Scoped
			} else {
				p.Lifecycle = Core
			}
		} else {
			p.Lifecycle = Candidate
		}
		touched = union(touched, p.ID)
		run.Counts["reconcile_reclassified"]++
	}

	return touched, nil
}

func (r *Runner) monthlyMergePrincipleV2(ctx context.Context, st *store.State, s *State, run *Run, now string) ([]string, error) {
	var touched []string
	mergePool := func(facetLabel string, ps []*Pattern) error {
		if len(ps) < 2 {
			return nil
		}
		ps = ps[:min(len(ps), mergeMost)]
		in := mergeInputV2{Facet: facetLabel, Lang: r.lang()}
		local := map[string]*Pattern{}
		for i, p := range ps {
			id := fmt.Sprintf("p%d", i+1)
			local[id] = p
			in.Patterns = append(in.Patterns, mergePatternV2{
				ID:        id,
				Kind:      p.KindOf(),
				Hard:      p.Hard,
				Protected: isPatternProtectedV2(st, p),
				Text:      clip(p.Text, 200),
				Situation: clip(p.Situation, 80),
				Choice:    clip(p.Choice, 80),
				Exception: clip(p.Exception, 80),
			})
		}
		var out mergeOutput
		err := r.call(ctx, run, "merge", model.Medium, mergeV2Prompt, mergeSchema, in, mergeMaxTok, &out)
		if cause, ok := model.SplitCauseOf(err); ok {
			if cause == model.SplitCauseRefused {
				run.Counts["merge_refused"]++
			} else {
				run.Counts["merge_unreadable"]++
			}
			return nil
		}
		if err != nil {
			return err
		}
		for _, g := range out.Groups {
			keep := local[g.Keep]
			if keep == nil || keep.Lifecycle == Retired || isPatternProtectedV2(st, keep) {
				if keep != nil && isPatternProtectedV2(st, keep) {
					run.Counts["merge_protected_skipped"]++
				}
				continue
			}
			n := 0
			for _, m := range g.Merge {
				x := local[m]
				if x == nil || x == keep || x.Lifecycle == Retired || x.KindOf() != keep.KindOf() || isPatternProtectedV2(st, x) {
					if x != nil && isPatternProtectedV2(st, x) {
						run.Counts["merge_protected_skipped"]++
					}
					continue
				}
				keep.EvidenceIDs = union(keep.EvidenceIDs, x.EvidenceIDs...)
				keep.CounterIDs = union(keep.CounterIDs, x.CounterIDs...)
				keep.CoveredIDs = union(keep.CoveredIDs, x.CoveredIDs...)
				if keep.ContrastQuoteRef == "" && x.ContrastQuoteRef != "" {
					keep.ContrastQuoteRef = x.ContrastQuoteRef
				}
				if len(x.SubSituations) > 0 {
					keep.SubSituations = cleanSubSituations(append(slices.Clone(keep.SubSituations), x.SubSituations...))
				}
				if keep.Exception == "" {
					keep.Exception = x.Exception
				}
				if len(keep.Poles) == 0 && len(x.Poles) > 0 {
					keep.Poles = slices.Clone(x.Poles)
				}
				if keep.Polarity == "" {
					keep.Polarity = x.Polarity
				}
				if keep.Dimension == "" {
					keep.Dimension = x.Dimension
				}
				x.Lifecycle, x.Reason, x.UpdatedAt = Retired, "merged into "+keep.ID, now
				touched = union(touched, x.ID)
				n++
			}
			if n == 0 {
				continue
			}
			if t := strings.TrimSpace(g.Text); t != "" {
				if norm.HasScriptContamination(t, r.lang()) {
					run.Counts["script_contaminated"]++
				} else {
					keep.Text = t
				}
			}
			keep.UpdatedAt = now
			if keep.IsPrinciple() {
				r.recountPrincipleV2(st, keep, "")
			} else {
				recount(st, keep, "")
			}
			if keep.Gate != "" {
				keep.Lifecycle = Candidate
			}
			touched = union(touched, keep.ID)
			run.Counts["merged"] += n
		}
		return nil
	}

	// Cross-domain principle convergence across all PrincipleFacets in one call.
	principles := s.Sorted(func(p *Pattern) bool { return p.IsPrinciple() && p.Lifecycle != Retired })
	if err := mergePool("principles", principles); err != nil {
		return touched, err
	}
	// Strict per-facet merge for contracts.
	for _, f := range ContractFacets {
		contracts := s.Sorted(func(p *Pattern) bool { return p.Facet == string(f) && p.IsContract() && p.Lifecycle != Retired })
		if err := mergePool(string(f), contracts); err != nil {
			return touched, err
		}
	}
	return touched, nil
}

// isPatternProtectedV2 reports whether p must not be rewritten, merged away,
// relaxed, or reclassified during v2 reconciliation or monthly merge.
func isPatternProtectedV2(st *store.State, p *Pattern) bool {
	if p == nil {
		return false
	}
	if p.Hard || len(p.CoveredIDs) > 0 {
		return true
	}
	if st == nil {
		return false
	}
	for _, id := range p.EvidenceIDs {
		e := st.Entries[id]
		if e != nil && e.Live() && (isUserOwned(e) || entry.IsGuardrailExempt(e)) {
			return true
		}
	}
	return false
}

// recountPrincipleV2 tallies a v2 principle pattern and enforces the sub-situation
// breadth gate and all three principle guards (anti-project-name, anti-paraphrase,
// verifiable counter-example quote).
func (r *Runner) recountPrincipleV2(st *store.State, p *Pattern, cutoff string) {
	p.EvidenceIDs = followMerges(st, p.EvidenceIDs)
	p.CounterIDs = followMerges(st, p.CounterIDs)
	sort.Strings(p.EvidenceIDs)
	if p.ContrastQuoteRef != "" {
		p.ContrastQuoteRef = followSingleMerge(st, p.ContrastQuoteRef)
	}
	live := liveIDs(st, p.EvidenceIDs)
	if evDim := inferDimension(st, live); evDim != "" {
		p.Dimension = evDim
	}
	t := count(st, live, cutoff)
	p.ScenesCount, p.SourcesCount, p.UniqueQuotes = t.sceneCount(), len(t.sources), len(t.uniqueQuotes)
	p.ActiveWeeks, p.LastEvidence = t.weeks, t.last
	p.Perspective = t.perspective()
	p.Rooted = len(t.weeks) >= 4
	p.Gate = r.gatePrincipleV2(st, p, live, t, cutoff)
	p.Categories, p.OriginSpace = tags(st, p, append(live, liveIDs(st, p.CounterIDs)...))
	p.Subjects = subjects(st, live)
}

func (r *Runner) gatePrincipleV2(st *store.State, p *Pattern, live []string, t tally, cutoff string) string {
	if len(t.sources) == 0 {
		return GateEmpty
	}
	if strings.TrimSpace(p.Situation) == "" {
		return GateNoSituation
	}
	// Guard 1: reject known project names in principle wording/condition.
	if principleHasKnownProjectName(st, p, live) {
		return GateProperNoun
	}
	// Guard 2a: require distinctive, non-identical default_contrast.
	if strings.TrimSpace(p.DefaultContrast) == "" ||
		norm.Q(p.DefaultContrast) == norm.Q(p.Text) ||
		(strings.TrimSpace(p.Choice) != "" && norm.Q(p.DefaultContrast) == norm.Q(p.Choice)) {
		return GateDefault
	}
	if p.HoldsForAnyone {
		return GateGeneric
	}
	// Guard 2b: reject near-verbatim single-quote paraphrases.
	if principleIsParaphrase(st, p, live, cutoff, r.principleParaphraseMax()) {
		return GateParaphrase
	}
	if t.unquoted > 0 {
		return GateQuotes
	}
	// Breadth gate: cross-project/source OR explicit unlimited place OR
	// same-project across >=2 distinct normalized sub-situations.
	claimsMode, claimsSrc, cleanupClaims := r.passClaimsSource(st)
	defer cleanupClaims()
	unlimited, _ := patternHasExplicitUnlimitedPlaceWithMode(st, live, claimsMode, claimsSrc)
	subSits := principleSubSituations(st, p, live, t)
	if !t.crossScene() && !unlimited && len(subSits) < MinPrincipleSubSituations {
		return GateScenes
	}
	if len(t.sources) < MinSources || len(t.uniqueQuotes) < MinSources {
		return GateSources
	}
	if len(t.weeks) < MinWeeks {
		return GateWeeks
	}
	// Guard 3a: require >=1 verifiable direct-user counter-example quote in store.
	if !principleHasVerifiableContrastQuote(st, p, live, cutoff) {
		return GateNoContrastQuote
	}
	return ""
}

// knownProjectsForPattern collects known project names from KB exits metadata
// and from the backing entries' project scopes and overview member summaries.
func knownProjectsForPattern(st *store.State, live []string) []string {
	var names []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len([]rune(norm.Q(s))) < 2 {
			return
		}
		k := strings.ToLower(s)
		if !seen[k] {
			seen[k] = true
			names = append(names, s)
		}
	}
	if st != nil && st.Exits != nil && len(st.Exits.Projects) > 0 {
		for _, n := range settlepkg.KnownProjectsFromKB(st.Exits.Projects) {
			add(n)
		}
	}
	if st != nil {
		visited := map[string]bool{}
		var walk func(e *entry.Entry, depth int)
		walk = func(e *entry.Entry, depth int) {
			if e == nil || visited[e.ID] {
				return
			}
			visited[e.ID] = true
			for _, pr := range projects(e) {
				add(pr)
			}
			if depth == 0 {
				if ms := st.MemberSummaryOf(e); ms != nil && ms.Overview != nil {
					for _, pt := range ms.Overview.Projects {
						add(pt.Name)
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
	}
	sort.Strings(names)
	return names
}

func principleHasKnownProjectName(st *store.State, p *Pattern, live []string) bool {
	if p == nil {
		return false
	}
	known := knownProjectsForPattern(st, live)
	if len(known) == 0 {
		return false
	}
	return textsContainKnownProject(known, p.Text, p.Situation, p.Choice)
}

func textsContainKnownProject(known []string, texts ...string) bool {
	for _, txt := range texts {
		if strings.TrimSpace(txt) == "" {
			continue
		}
		for _, name := range known {
			if containsProjectToken(txt, name) {
				return true
			}
		}
	}
	return false
}

func hasCJKRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// containsProjectToken matches CJK project names via canonical containment and
// Latin/ASCII project names on ASCII alphanumeric word boundaries so tokens like
// "bake" do not falsely match "bakery" while CJK-surrounded Latin tokens still match.
func containsProjectToken(text, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(norm.Q(name))) < 2 {
		return false
	}
	if hasCJKRune(name) {
		return norm.Contains(text, name)
	}
	lowText := strings.ToLower(text)
	lowName := strings.ToLower(name)
	start := 0
	for start <= len(lowText)-len(lowName) {
		idx := strings.Index(lowText[start:], lowName)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(lowName)
		prevOK := pos == 0 || !isASCIIAlnum(lowText[pos-1])
		nextOK := end == len(lowText) || !isASCIIAlnum(lowText[end])
		if prevOK && nextOK {
			return true
		}
		start = pos + 1
	}
	return false
}

// principleIsParaphrase checks whether p.Text has character-bigram Jaccard
// overlap >= maxOverlap against any single backing user quote (ignoring very
// short quotes under 6 canonical bigrams).
func principleIsParaphrase(st *store.State, p *Pattern, live []string, cutoff string, maxOverlap float64) bool {
	if st == nil || p == nil || maxOverlap <= 0 {
		return false
	}
	textBG := norm.NewBigramSet(p.Text)
	if textBG.Len() < 6 {
		return false
	}
	visited := map[string]bool{}
	var walk func(e *entry.Entry, depth int) bool
	walk = func(e *entry.Entry, depth int) bool {
		if e == nil || visited[e.ID] {
			return false
		}
		visited[e.ID] = true
		for _, ev := range st.EntryEvidence(e) {
			if !isPrincipleDirectUserQuote(st, ev, cutoff) {
				continue
			}
			q := strings.TrimSpace(st.QuoteOf(ev))
			qBG := norm.NewBigramSet(q)
			if qBG.Len() < 6 {
				continue
			}
			if norm.JaccardSets(textBG, qBG) >= maxOverlap {
				return true
			}
		}
		if depth >= 2 {
			return false
		}
		for _, mid := range e.Members {
			if m := st.Entries[mid]; m != nil && m.Live() {
				if walk(m, depth+1) {
					return true
				}
			}
		}
		return false
	}
	for _, id := range live {
		if walk(st.Entries[id], 0) {
			return true
		}
	}
	return false
}

// principleSubSituations collects distinct normalized sub-situations backing p
// from live entries (and non-proper-noun model sub_situations, capped by backing
// source count) deduplicated at principleSubSituationDedupJaccard so paraphrases
// of one occasion count once.
func principleSubSituations(st *store.State, p *Pattern, live []string, t tally) []string {
	known := knownProjectsForPattern(st, live)
	var out []string
	var sets []norm.BigramSet
	addSit := func(raw string, rejectProperNoun bool) {
		raw = strings.TrimSpace(raw)
		if raw == "" || len([]rune(norm.Q(raw))) < 3 {
			return
		}
		if rejectProperNoun && len(known) > 0 && textsContainKnownProject(known, raw) {
			return
		}
		bg := norm.NewBigramSet(raw)
		for _, existing := range sets {
			if existing.Canon() == bg.Canon() || norm.JaccardSets(existing, bg) >= principleSubSituationDedupJaccard {
				return
			}
		}
		sets = append(sets, bg)
		out = append(out, raw)
	}
	if st != nil {
		visited := map[string]bool{}
		var walk func(e *entry.Entry, depth int)
		walk = func(e *entry.Entry, depth int) {
			if e == nil || visited[e.ID] {
				return
			}
			visited[e.ID] = true
			if e.Situation != "" {
				addSit(e.Situation, false)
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
	}
	capN := max(len(live), len(t.sources))
	if p != nil && capN > 0 {
		for _, s := range p.SubSituations {
			if len(out) >= capN {
				break
			}
			addSit(s, true)
		}
	}
	return out
}

func cleanSubSituations(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		k := norm.Q(s)
		if s == "" || k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, clip(s, 80))
	}
	return out
}

func followSingleMerge(st *store.State, id string) string {
	id = strings.TrimSpace(id)
	if st == nil || id == "" {
		return id
	}
	for i := 0; i < 5; i++ {
		e := st.Entries[id]
		if e == nil || e.MergedInto == "" || st.Entries[e.MergedInto] == nil {
			break
		}
		id = e.MergedInto
	}
	return id
}

func principleHasVerifiableContrastQuote(st *store.State, p *Pattern, live []string, cutoff string) bool {
	if st == nil || p == nil {
		return false
	}
	if verifyContrastQuoteEntry(st, p.ContrastQuoteRef, cutoff, live) {
		return true
	}
	for _, cid := range p.CounterIDs {
		if verifyContrastQuoteEntry(st, cid, cutoff, live) {
			return true
		}
	}
	return false
}

// principleQuoteSupportIndex is the set of entry IDs (including member trees)
// and direct-user quote units already used by a principle's supporting evidence.
// A contrast entry must be separate from all of them so the same evidence cannot
// certify itself as a counter-example.
type principleQuoteSupportIndex struct {
	entryIDs map[string]bool
	units    map[string]bool
	texts    map[string]bool
}

func principleQuoteUnitKey(ev entry.Evidence) string {
	ref, day := strings.TrimSpace(ev.Ref), strings.TrimSpace(ev.Day)
	if ref == "" || day == "" {
		return ""
	}
	return ref + "@" + day
}

func buildPrincipleQuoteSupportIndex(st *store.State, liveMembers []string, cutoff string) *principleQuoteSupportIndex {
	idx := &principleQuoteSupportIndex{entryIDs: map[string]bool{}, units: map[string]bool{}, texts: map[string]bool{}}
	if st == nil {
		return idx
	}
	visited := map[string]bool{}
	var walk func(x *entry.Entry, depth int)
	walk = func(x *entry.Entry, depth int) {
		if x == nil || visited[x.ID] {
			return
		}
		visited[x.ID] = true
		idx.entryIDs[x.ID] = true
		for _, ev := range st.EntryEvidence(x) {
			if !isPrincipleDirectUserQuote(st, ev, cutoff) {
				continue
			}
			if unit := principleQuoteUnitKey(ev); unit != "" {
				idx.units[unit] = true
			}
			if text := norm.Q(st.QuoteOf(ev)); text != "" {
				idx.texts[text] = true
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
	for _, id := range liveMembers {
		id = followSingleMerge(st, id)
		if id != "" {
			walk(st.Entries[id], 0)
		}
	}
	return idx
}

// verifyContrastQuoteEntry checks that id resolves to a live, usable, non-seed,
// non-assistant entry outside the supporting members' full member trees, and
// carries at least one verifiable direct user quote whose unit/text is not
// already used by those supporting members.
func verifyContrastQuoteEntry(st *store.State, id, cutoff string, liveMembers []string) bool {
	if st == nil {
		return false
	}
	resolved := followSingleMerge(st, id)
	if resolved == "" {
		return false
	}
	e := st.Entries[resolved]
	if e == nil || !e.Live() || e.Origin == entry.Seed || entry.IsAssistantNote(e.Origin) || !usable(st, e) {
		return false
	}
	support := buildPrincipleQuoteSupportIndex(st, liveMembers, cutoff)
	if support.entryIDs[resolved] {
		return false
	}
	visited := map[string]bool{}
	sharedTree := false
	foundDistinctQuote := false
	var walk func(x *entry.Entry, depth int)
	walk = func(x *entry.Entry, depth int) {
		if x == nil || visited[x.ID] || entry.IsAssistantNote(x.Origin) || x.Origin == entry.Seed {
			return
		}
		if support.entryIDs[x.ID] {
			sharedTree = true
			return
		}
		visited[x.ID] = true
		for _, ev := range st.EntryEvidence(x) {
			if !isPrincipleDirectUserQuote(st, ev, cutoff) {
				continue
			}
			unit := principleQuoteUnitKey(ev)
			text := norm.Q(st.QuoteOf(ev))
			unitOverlap := unit != "" && support.units[unit]
			textOverlap := text != "" && support.texts[text]
			if unitOverlap || textOverlap {
				continue
			}
			foundDistinctQuote = true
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
	return !sharedTree && foundDistinctQuote
}

func filterNonS6UserQuoteCandidates(st *store.State, cands []candidate, cutoff string) ([]candidate, int) {
	if len(cands) == 0 {
		return nil, 0
	}
	var out []candidate
	dropped := 0
	for _, c := range cands {
		if hasDirectUserQuote(st, c.e, cutoff) {
			out = append(out, c)
		} else {
			dropped++
		}
	}
	return out, dropped
}

func hasDirectUserQuote(st *store.State, e *entry.Entry, cutoff string) bool {
	if st == nil || e == nil {
		return false
	}
	visited := map[string]bool{}
	var walk func(x *entry.Entry, depth int) bool
	walk = func(x *entry.Entry, depth int) bool {
		if x == nil || visited[x.ID] || entry.IsAssistantNote(x.Origin) || x.Origin == entry.Seed {
			return false
		}
		visited[x.ID] = true
		for _, ev := range st.EntryEvidence(x) {
			if isPrincipleDirectUserQuote(st, ev, cutoff) {
				return true
			}
		}
		if depth >= 2 {
			return false
		}
		for _, mid := range x.Members {
			if m := st.Entries[mid]; m != nil && m.Live() {
				if walk(m, depth+1) {
					return true
				}
			}
		}
		return false
	}
	return walk(e, 0)
}

func buildPrincipleV2ErrorSnapshot(pass, period, at, status string, liveState *State, calls, errs, timeouts, refused, unreadable int) PrincipleV2ShadowSnapshot {
	var holdouts []Holdout
	if liveState != nil {
		holdouts = liveState.Holdouts
	}
	return PrincipleV2ShadowSnapshot{
		At:               at,
		Pass:             pass,
		Period:           period,
		PromptVersion:    PrincipleV2PromptVersion,
		Mode:             OverviewPrincipleV2Shadow,
		Status:           status,
		ShadowCalls:      calls,
		ShadowErrors:     errs,
		ShadowTimeouts:   timeouts,
		ShadowRefused:    refused,
		ShadowUnreadable: unreadable,
		HoldoutReading:   SummarizePrincipleV2HoldoutReading(holdouts),
	}
}

func buildPrincipleV2ShadowSnapshot(pass, period, at, status string, liveState, scratch *State, shadowRun *Run, hints []PrincipleCandidateHint, errs, timeouts int) PrincipleV2ShadowSnapshot {
	var holdouts []Holdout
	if liveState != nil {
		holdouts = liveState.Holdouts
	}
	calls := 0
	refused := 0
	unreadable := 0
	counts := map[string]int{}
	if shadowRun != nil {
		calls = shadowRun.Calls
		for k, v := range shadowRun.Counts {
			counts[k] = v
			if strings.HasSuffix(k, "_refused") {
				refused += v
			}
			if strings.HasSuffix(k, "_unreadable") {
				unreadable += v
			}
		}
	}
	snap := PrincipleV2ShadowSnapshot{
		At:               at,
		Pass:             pass,
		Period:           period,
		PromptVersion:    PrincipleV2PromptVersion,
		Mode:             OverviewPrincipleV2Shadow,
		Status:           status,
		ShadowCalls:      calls,
		ShadowErrors:     errs,
		ShadowTimeouts:   timeouts,
		ShadowRefused:    refused,
		ShadowUnreadable: unreadable,
		Counts:           counts,
		HoldoutReading:   SummarizePrincipleV2HoldoutReading(holdouts),
	}
	guardBlocked := map[string][]string{}
	if scratch != nil {
		for _, p := range scratch.Sorted(nil) {
			switch {
			case p.IsPrinciple() && p.Used():
				snap.PrincipleUsedIDs = append(snap.PrincipleUsedIDs, p.ID)
			case p.IsPrinciple() && p.Lifecycle == Candidate:
				snap.PrincipleCandidateIDs = append(snap.PrincipleCandidateIDs, p.ID)
				if p.Gate != "" {
					guardBlocked[p.Gate] = append(guardBlocked[p.Gate], p.ID)
				}
			case p.IsContract() && p.Used():
				snap.ContractUsedIDs = append(snap.ContractUsedIDs, p.ID)
			}
		}
	}
	snap.PrincipleUsedIDs = sortedUnique(snap.PrincipleUsedIDs)
	snap.PrincipleCandidateIDs = sortedUnique(snap.PrincipleCandidateIDs)
	snap.ContractUsedIDs = sortedUnique(snap.ContractUsedIDs)
	for g, ids := range guardBlocked {
		guardBlocked[g] = sortedUnique(ids)
		counts["guard_blocked_"+g] = len(guardBlocked[g])
	}
	if len(guardBlocked) > 0 {
		snap.GuardBlocked = guardBlocked
	}
	for _, h := range hints {
		snap.PrincipleCandidateHintEntryIDs = union(snap.PrincipleCandidateHintEntryIDs, h.EntryIDs...)
	}
	snap.PrincipleCandidateHintEntryIDs = sortedUnique(snap.PrincipleCandidateHintEntryIDs)

	// Content-free symmetric diff of used principle/contract IDs between live and shadow.
	liveUsed := map[string]bool{}
	if liveState != nil {
		for id, p := range liveState.Patterns {
			if p != nil && p.Used() && (p.IsPrinciple() || p.IsContract()) {
				liveUsed[id] = true
			}
		}
	}
	v2Used := map[string]bool{}
	if scratch != nil {
		for id, p := range scratch.Patterns {
			if p != nil && p.Used() && (p.IsPrinciple() || p.IsContract()) {
				v2Used[id] = true
			}
		}
	}
	var diffIDs []string
	for id := range liveUsed {
		if !v2Used[id] {
			diffIDs = append(diffIDs, id)
		}
	}
	for id := range v2Used {
		if !liveUsed[id] {
			diffIDs = append(diffIDs, id)
		}
	}
	snap.LegacyVsV2UsedDiffIDs = sortedUnique(diffIDs)
	counts["principle_used"] = len(snap.PrincipleUsedIDs)
	counts["principle_candidate"] = len(snap.PrincipleCandidateIDs)
	counts["contract_used"] = len(snap.ContractUsedIDs)
	counts["principle_candidate_hints"] = len(snap.PrincipleCandidateHintEntryIDs)
	counts["legacy_vs_v2_used_diff"] = len(snap.LegacyVsV2UsedDiffIDs)
	return snap
}
