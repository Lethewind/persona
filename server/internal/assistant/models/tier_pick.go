package models

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Picking a tier's candidate (#14700, docs/assistant/model-profiles.md "Candidates and aliases"). A tier (an Agent
// preset) lists one or more ordered candidates; every start on a tier goes through pickTierCandidate, so the plan
// card's preview, a task's start, agent_start and conversation_new all take the same one:
//
//   - the tier is found by its name, else by an alias (strong still finds core);
//   - one candidate keeps its preset; a task dispatch still checks its quota;
//   - with several, a candidate whose launcher this computer lacks or whose latest health check failed is passed over,
//     and the first usable one in the user's order is taken; with none usable, the first, so the start's own refusal
//     or health detour says why as it always did.
//
// Nothing outside the tier's list is ever chosen. Among the usable candidates the scorer (candidate_score.go, #14701)
// picks by quota headroom and measured efficiency, keeping the user's order on a tie; tierRank, when set, replaces it.
// A continuation or retry keeps the candidate its previous Agent ran on (candidate_keep.go) unless a clear problem
// re-picks it.

const (
	TierReasonOverride    = "execution_override"
	TierReasonOnly        = "only"        // the tier lists one candidate
	TierReasonFirst       = "first"       // the first candidate, usable (or none was)
	TierReasonUnavailable = "unavailable" // an earlier candidate cannot start on this computer now
	dispatchPolicyArg     = "policy"      // dispatch args: the non-default candidate policy
)

// TierFacts are what a pick knows of the start.
type TierFacts struct {
	Machine string        // the computer the start is for ("" unknown: availability is then not judged on a list)
	Profile *ModelProfile // nil: the profile in use; a trial (#14702) passes one that is not
	// Keep is the previous Agent's dispatch of the same task and what the re-pick rule reads (nil: a first start).
	Keep *TierKeep
	// Launcher and Model are the start's explicit fields, applied before candidate validation: a different
	// launcher bypasses the tier, while an explicit model replaces the saved candidate model for the check.
	Launcher string
	Model    string
	// ExcludeFamilies are model families (CandidateFamily) this start must not run on: a review names the family
	// that did the work, so another one reads it. A candidate of such a family is passed over; when no other
	// candidate can start, the pick waits for one or is refused, and never falls back to an excluded family.
	ExcludeFamilies []string
	TaskDispatch    bool `json:"-"`
	ScheduledChat   bool `json:"-"`
	// Manual marks a person-triggered scheduled run. It keeps ScheduledChat's catalog rules while classifying the
	// work as interactive for soft guardrails.
	Manual                           bool `json:"-"`
	RequireTaskCatalog               bool `json:"-"`
	legacyLaunch                     bool
	effectiveDefault                 bool // unnamed launch with collaboration roles enabled
	runtimeOverride, channelOverride string
	launchRejected                   map[int]error
}

// TierPick is the candidate chosen for a start on a tier, and why.
type TierPick struct {
	headroom     *modelCandidateHeadroom
	Profile      string    // the profile's id
	Active       bool      // the profile is the one in use (a trial's is not)
	Name         string    // the tier's own name (an alias resolved)
	description  string    // the tier's description, used for runbook/ops classification
	Tier         ModelTier // the chosen candidate as a one-candidate tier, with the tier's description
	Policy       string    // pace (the default) or ordered
	Balanced     bool      // a balanced pool (ModelTier.Balanced): families compete by headroom alone
	Candidate    int       // its position, 0 the first
	Of           int       // how many the tier lists
	Reason       string    // tierReasonOnly, tierReasonFirst, tierReasonUnavailable, or the ranker's
	Checks       []TierCandidateCheck
	QuotaNote    string `json:"-"`
	QuotaBlocked bool   `json:"-"`
	// Scores is every candidate's score, headroom and efficiency when the scorer chose (several candidates only).
	Scores []candidateScore
	// Args are the reason's arguments beyond the passed-over list: the kept candidate, the rule that switched.
	Args map[string]any
	// Bypass leaves an explicitly named launcher alone: the tier neither validates nor fills this start.
	Bypass           bool
	executionMatches []bool
	launchRejected   map[int]error
	// ResolvedModel is the caller's explicit model as accepted by the launcher's catalog (its resolved spelling).
	ResolvedModel string
	// quotaClass is the tier's quota class; excludeFamilies the start's (TierFacts.ExcludeFamilies).
	quotaClass      string
	excludeFamilies []string
	// auto names, by position, the candidates quota routing added for this pick from unlimited pools (the pool's id):
	// they are not the tier's own and are never saved. shadowAuto are the ones it would add, in shadow mode.
	auto       map[int]string
	shadowAuto []autoQuotaCandidate
	// routing is quota routing's reading of the decision (ModelRoutingDetail.Routing); nil when it is off.
	routing *tierRouting
	// workload is the guardrail class derived for this start. snaps are the checked quota documents of the decision.
	workload string
	snaps    []quotaSnapshot
	// guardrailBlocked marks the selected candidate's own soft or hard pause. Schedule callers use it to skip or
	// hold work without counting a failure; it never changes launcher health.
	guardrailBlocked bool
	guardrailLevel   string
	guardrailRetry   time.Time
}

// TierCandidateCheck is one candidate as the pick judged it (several candidates only).
type TierCandidateCheck struct {
	Index            int    `json:"index"`
	Launcher         string `json:"launcher"`
	Model            string `json:"model,omitempty"`
	Available        bool   `json:"available"`
	ModelRejected    bool   `json:"model_rejected,omitempty"`
	CapacityCooldown bool   `json:"capacity_cooldown,omitempty"`
	Reason           string `json:"reason,omitempty"`
	agent            string
	label            string
	headroom         candidateHeadroom
	QuotaReset       time.Time `json:"-"`
	// familyExcluded: passed over for its model family (TierFacts.ExcludeFamilies); never a fallback.
	familyExcluded bool
	// target is the launcher as the computer reported it, with the identity its quota is kept under (its quota
	// scope, source and whether it is the assistant's own): quota routing reads the candidate's usage accounts by it,
	// as the earlier headroom does.
	target proto.Launcher
	// guardrailLevel is the source's normalized level when a guardrail applied to this candidate.
	guardrailLevel string
}

// TierRankInput is what a ranker is given: the tier, the computer, and every candidate as judged, the usable ones
// (Available) in the user's order.
type TierRankInput struct {
	Profile     string
	Active      bool
	Tier        string
	Description string
	Machine     string
	Policy      string
	Balanced    bool
	Exclude     int
	List        []TierCandidate
	Checks      []TierCandidateCheck
	// QuotaClass is the tier's quota class (assistantwire.ModelTier.QuotaClassFor); empty reads as execution.
	QuotaClass string
	// ExcludeFamilies are the model families the start must not run on (TierFacts.ExcludeFamilies). Their candidates
	// arrive already judged unavailable in Checks.
	ExcludeFamilies []string
	// auto names the positions in List that quota routing added from unlimited pools. shadowAuto and shadowChecks
	// are the candidates it would add in shadow mode, judged like the others; they follow List in its reading only.
	auto         map[int]string
	shadowAuto   []TierCandidate
	shadowChecks []TierCandidateCheck
	// preview: a view asks, not a dispatch, so nothing is recorded (no quality hold starts).
	preview bool
	// workload is the derived guardrail class; empty means interactive_main.
	workload string
}

// tierRanker picks among the usable candidates: the index of one of them with its reason, or false to keep the
// user's order. An index that is not a usable candidate is ignored.
type tierRanker func(ctx context.Context, in TierRankInput) (index int, reason string, ok bool)

// PickTierCandidate is the candidate a start on a live role runs on (or on a trial profile).
func (c *Component) PickTierCandidate(ctx context.Context, tier string, facts TierFacts) (TierPick, error) {
	p, active := facts.Profile, false
	if p == nil {
		var dangling string
		var err error
		if facts.effectiveDefault {
			p, dangling, err = c.activeRoleCatalog(ctx)
		} else {
			p, dangling, err = c.executionTierCatalog(ctx)
		}
		if err != nil {
			return TierPick{}, err
		}
		if facts.effectiveDefault {
			tier = EffectiveDefaultRole(p.Tiers, string(p.DefaultRole))
			if tier == "" {
				return TierPick{}, nil
			}
		}
		if dangling != "" && (p == nil || strings.TrimPrefix(strings.TrimSpace(tier), "@") != SuperviseRole) {
			return TierPick{}, missingRoleProfile(dangling)
		}
		if p == nil {
			return TierPick{}, i18n.ErrEnglish("assistant-model_profiles.err_no_active_profile")
		}
		active = true
	}
	return c.pickTierCandidateKeeping(ctx, p, active, tier, facts)
}

// pickTierCandidateIn is pickTierCandidate in profile p, which is the one in use when active.
func (c *Component) pickTierCandidateIn(ctx context.Context, p *ModelProfile, active bool, tier, machine string) (TierPick, error) {
	return c.pickTierCandidateKeeping(ctx, p, active, tier, TierFacts{Machine: machine})
}

// pickTierCandidateKeeping is pickTierCandidateIn for a start that may keep its previous Agent's candidate (keep).
func (s *Component) pickTierCandidateKeeping(ctx context.Context, p *ModelProfile, active bool, tier string, facts TierFacts) (TierPick, error) {
	rolesEnabled := !facts.legacyLaunch && s.collaborationRolesEnabled(ctx)
	name, ok := p.LookupTier(tier)
	if rolesEnabled && facts.TaskDispatch && (name == SuperviseRole || strings.TrimPrefix(strings.TrimSpace(tier), "@") == SuperviseRole) {
		var handles []string
		for _, handle := range slices.Sorted(maps.Keys(p.Tiers)) {
			if handle != SuperviseRole {
				handles = append(handles, "@"+handle)
			}
		}
		return TierPick{}, i18n.Err("assistant-model_profiles.err_system_role_dispatch", i18n.Args{
			"tiers": i18n.Verbatim(cmp.Or(strings.Join(handles, ", "), "—")),
		})
	}
	if !ok {
		args := i18n.Args{
			"tier":  i18n.Verbatim(strings.TrimSpace(tier)),
			"tiers": i18n.Verbatim(strings.Join(slices.Sorted(maps.Keys(p.Tiers)), ", ")),
		}
		if p.ID == "" {
			return TierPick{}, i18n.ErrEnglish("assistant-model_profiles.err_live_role_not_found", args)
		}
		args["profile"] = i18n.Verbatim(cmp.Or(p.Name, p.ID))
		return TierPick{}, i18n.ErrEnglish("assistant-model_profiles.err_tier_not_found", args)
	}
	t := p.Tiers[name]
	configured := slices.Clone(s.ReprojectCandidates(ctx, t.List()))
	if facts.ScheduledChat {
		var err error
		configured, err = s.host.TaskTierCandidates(ctx, name, facts.Machine, configured, facts.RequireTaskCatalog)
		if err != nil {
			return TierPick{}, err
		}
	}
	list := slices.Clone(configured)
	pick := TierPick{Profile: p.ID, Active: active, Name: name, description: t.Description, Policy: t.Policy(),
		Balanced: t.Balanced && t.Policy() == CandidatePolicyPace, Of: len(list), Reason: TierReasonOnly,
		launchRejected: facts.launchRejected, quotaClass: t.QuotaClassFor(name), excludeFamilies: facts.ExcludeFamilies,
		workload: guardrailWorkload(ctx, facts)}
	if !rolesEnabled && facts.Launcher != "" && facts.Launcher != list[0].Launcher {
		pick.Candidate, pick.Bypass = -1, true
		return pick, nil
	}
	explicitExecution := facts.runtimeOverride != "" || facts.channelOverride != ""
	if explicitExecution || rolesEnabled && facts.Launcher != "" {
		var decl ExecDecl
		if explicitExecution {
			decl = s.ExecDecl(ctx)
		}
		live := sync.OnceValue(func() []proto.Launcher {
			if facts.Machine == "" {
				return nil
			}
			list, _ := s.LaunchersHere(ctx, facts.Machine)
			return list
		})
		pick.executionMatches = make([]bool, len(list))
		for i, candidate := range list {
			pick.executionMatches[i] = (facts.Launcher == "" || facts.Launcher == candidate.Launcher) &&
				tierCandidateMatchesExecution(candidate, facts, decl, live)
		}
		if !slices.Contains(pick.executionMatches, true) {
			pick.Candidate, pick.Bypass, pick.Reason = -1, true, TierReasonOverride
			pick.Tier = t.On(TierCandidate{})
			return pick, nil
		}
	}
	if facts.Model != "" {
		for i := range list {
			list[i].Model = facts.Model
		}
	}
	avail := s.dispatchAvailability(ctx, facts.Machine, facts.TaskDispatch)
	pick.snaps = s.quotaSnapshots(avail.now)
	if facts.Launcher == "" && facts.Model == "" && !explicitExecution && len(facts.launchRejected) == 0 {
		// An execution tier may draw on healthy unlimited pools next to its own candidates (quota_routing.go). With
		// quota routing on they join this pick's list; in shadow mode they are only read, for a tier that is scored.
		cfg := s.quotaRoutingConfig(ctx)
		autos := s.autoQuotaCandidates(ctx, cfg, pick.quotaClass, pick.Policy, facts.Machine, pick.workload, list, avail.now)
		switch {
		case cfg.Mode() != quotaroute.ModeOn:
			if len(list) > 1 {
				pick.shadowAuto = autos
			}
		case len(autos) > 0:
			pick.auto = map[int]string{}
			for _, a := range autos {
				pick.auto[len(list)] = a.pool
				list, configured = append(list, TierCandidate{Launcher: a.launcher}), append(configured, TierCandidate{Launcher: a.launcher})
			}
			pick.Of = len(list)
		}
	}
	// A tier with one candidate is usually not chosen among. It is when a start refused a launch, when quota routing
	// added candidates, or when the start names families it must not run on: the one candidate may be of them.
	catalogChoice := slices.ContainsFunc(list, func(c TierCandidate) bool {
		_, unlisted := s.unlistedTierCandidate(ctx, facts.Machine, c)
		return unlisted
	})
	if !s.keepTierCandidate(ctx, p, avail, facts.Keep, &pick, list) &&
		(len(t.List()) > 1 || len(facts.launchRejected) > 0 || len(pick.auto) > 0 || len(pick.excludeFamilies) > 0 || catalogChoice) {
		usable := s.chooseTierCandidate(ctx, avail, &pick, list, -1)
		if !usable && (allTierModelsRejected(pick.Checks) || pick.Candidate < 0) {
			return TierPick{}, s.tierCandidatesRejected(ctx, name, pick.Checks)
		}
	}
	if pick.Candidate < 0 || pick.Candidate >= len(list) {
		return TierPick{}, s.tierCandidatesRejected(ctx, name, pick.Checks)
	}
	if len(list) == 1 || pick.Reason == DispatchKept {
		candidate := list[pick.Candidate]
		var status launcherAvailabilityResult
		var snapshot candidateHeadroom
		if avail.taskDispatch && len(list) == 1 {
			status = avail.CheckQuota(ctx, candidate.Launcher, candidate.Model)
			check := avail.candidateCheck(ctx, candidate, status, pick.Policy)
			snapshot = check.headroom
			if !check.QuotaReset.IsZero() {
				pick.Checks = []TierCandidateCheck{check}
			}
		} else if avail.loaded {
			// A retained candidate already passed the launcher check. Reuse its inventory without probing again.
			status.agent = avail.agentOf(candidate.Launcher)
			for _, l := range avail.list {
				if l.Name == candidate.Launcher {
					status.target = l
					break
				}
			}
			if row, ok := avail.hiddenRows[candidate.Launcher]; ok && row.usable {
				status.target, status.agent = row.launcher, row.agent
			}
		}
		// Role lookups without a target machine have no local usage context.
		if avail.machine != "" && !snapshot.Known && !snapshot.Stale {
			snapshot = avail.headroom(ctx, candidate, status, pick.Policy)
		}
		h := headroomView(snapshot)
		pick.headroom = &h
	}
	if pick.Candidate >= 0 && pick.Candidate < len(list) {
		c := list[pick.Candidate]
		reading := s.guardrailFor(ctx, pick.snaps, facts.Machine, c.Launcher, c.Model, pick.workload, avail.now)
		pick.guardrailLevel = reading.level
		if reading.blocked() {
			pick.guardrailBlocked, pick.guardrailRetry = true, guardrailRetryAt(avail.now)
			if pick.Candidate < len(pick.Checks) {
				markGuardrailBlocked(&pick.Checks[pick.Candidate], pick.guardrailRetry)
			} else if len(pick.Checks) == 0 {
				check := TierCandidateCheck{Index: pick.Candidate, Launcher: c.Launcher, Model: c.Model}
				markGuardrailBlocked(&check, pick.guardrailRetry)
				pick.Checks = append(pick.Checks, check)
			}
			pick.QuotaNote, pick.QuotaBlocked = quotaRefusal(s.host.Lang(ctx), avail.now, pick.guardrailRetry), true
		}
	}
	if !pick.guardrailBlocked {
		pick.QuotaNote, pick.QuotaBlocked = pick.QuotaExplanation(s.host.Lang(ctx), avail.now)
	}
	if pick.QuotaBlocked {
		if pick.Args == nil {
			pick.Args = map[string]any{}
		}
		recoversAt := pick.quotaRecovery(avail.now)
		if pick.guardrailBlocked {
			recoversAt = pick.guardrailRetry
		}
		pick.Args["recovers_at"] = recoversAt.UTC().Format(time.RFC3339)
		if pick.AllCapacityCooldown(avail.now) {
			pick.Args["capacity_queued"] = true
		}
	} else if len(pick.Checks) > 1 && pick.Candidate > 0 && pick.Checks[0].CapacityCooldown {
		if pick.Args == nil {
			pick.Args = map[string]any{}
		}
		pick.Args["capacity_switched"] = true
	}
	if pick.auto[pick.Candidate] != "" {
		if pick.Args == nil {
			pick.Args = map[string]any{}
		}
		pick.Args["auto"] = true // an unlimited pool's launcher, not one of the tier's own candidates
	}
	c := list[pick.Candidate]
	if proto.IsExternalLauncher(c.Launcher) {
		return TierPick{}, i18n.Err("external-adapter.purpose_unsupported")
	}
	if facts.Model != "" {
		pick.ResolvedModel = c.Model
		c = configured[pick.Candidate]
	}
	pick.Tier = t.On(c)
	return pick, nil
}

func tierCandidateMatchesExecution(candidate TierCandidate, facts TierFacts, decl ExecDecl, live func() []proto.Launcher) bool {
	if facts.runtimeOverride == "" && facts.channelOverride == "" {
		return true
	}
	runtime, channel := candidate.Runtime, candidate.Channel
	if runtime == "" || channel == "" {
		if alias, ok := decl.Alias(candidate.Launcher); ok {
			runtime, channel = cmp.Or(runtime, alias.Spec.Runtime), cmp.Or(channel, alias.Spec.Channel)
		} else {
			launchers := live()
			if i := slices.IndexFunc(launchers, func(l proto.Launcher) bool { return l.Name == candidate.Launcher }); i >= 0 {
				rt := snapshotRuntime(launchers[i])
				ch, _ := snapshotChannel(launchers[i], rt)
				runtime, channel = cmp.Or(runtime, rt), cmp.Or(channel, ch)
			}
		}
	}
	return (facts.runtimeOverride == "" || runtime == facts.runtimeOverride) && (facts.channelOverride == "" || channel == facts.channelOverride)
}

func (p *TierPick) matchesExecution(index int) bool {
	return p.launchRejected[index] == nil && (p.executionMatches == nil || p.executionMatches[index])
}

// unlistedTierCandidate applies the same last-complete-catalog rule to a candidate and to an empty candidate's
// provider default. Other launchers and unavailable catalogs stay unknown and preserve the existing health path.
func (s *Component) unlistedTierCandidate(ctx context.Context, machine string, candidate TierCandidate) (string, bool) {
	return s.UnlistedGatewayCandidate(ctx, machine, candidate.Launcher, candidate.Model)
}

// chooseTierCandidate judges every candidate of a tier with several on machine and takes the first usable one in
// order (the scorer, or tierRank when set, may take another usable one); with none usable, the first one no catalog
// refused, so a health detour can explain it. exclude (-1: none) is a candidate a continuation switched away from,
// judged unusable for this pick.
func (s *Component) chooseTierCandidate(ctx context.Context, avail *launcherAvailability, pick *TierPick, list []TierCandidate, exclude int) bool {
	machine := avail.machine
	usable, paused := -1, -1
	for i, c := range list {
		check := TierCandidateCheck{Index: i, Launcher: c.Launcher, Model: c.Model}
		if err := pick.launchRejected[i]; IsEffortRefusal(err) {
			check.ModelRejected, check.Reason = true, err.Error()
		} else if !pick.matchesExecution(i) {
			// An explicit selection or a prior refusal rules this candidate out.
		} else if proto.IsExternalLauncher(c.Launcher) {
			check.Reason = "no Agent starts on " + c.Launcher
		} else if i == exclude {
			check.Reason = "the previous Agent's candidate, switched away from"
		} else {
			var status launcherAvailabilityResult
			if model, unlisted := s.unlistedTierCandidate(ctx, machine, c); unlisted {
				check.Model, check.ModelRejected = model, true
				check.Reason = i18n.T(s.host.Lang(ctx), "assistant-model_profiles.err_tier_model_not_listed",
					i18n.Args{"launcher": i18n.Verbatim(c.Launcher), "model": i18n.Verbatim(model)})
			} else {
				status = avail.CheckQuota(ctx, c.Launcher, c.Model)
				if status.Available && strings.TrimSpace(c.Model) != "" {
					resolved, offered := s.ResolveCandidateModel(ctx, machine, c.Launcher, c.Model)
					if offered {
						list[i].Model = resolved
						if !strings.EqualFold(resolved, strings.TrimSpace(c.Model)) {
							status = avail.CheckQuota(ctx, c.Launcher, resolved)
						}
					} else {
						check.Available, check.ModelRejected = false, true
						check.Reason = i18n.T(s.host.Lang(ctx), "assistant-model_profiles.err_tier_model_not_listed",
							i18n.Args{"launcher": i18n.Verbatim(c.Launcher), "model": i18n.Verbatim(c.Model)})
					}
				}
			}
			if !check.ModelRejected {
				check = avail.candidateCheck(ctx, list[i], status, pick.Policy)
				check.Index = i
			}
			if check.Available && pick.auto[i] != "" && status.target.Name != c.Launcher {
				// An added candidate has to be a launcher this computer is known to have.
				check.Available = false
				check.Reason = i18n.T(s.host.Lang(ctx), "assistant-start.candidate_launcher_missing", i18n.Args{"launcher": i18n.Verbatim(c.Launcher)})
			}
			if family := CandidateFamily(check.agent, list[i].Model); check.Available && family != "" && slices.Contains(pick.excludeFamilies, family) {
				check.Available, check.familyExcluded = false, true
				check.Reason = i18n.T(s.host.Lang(ctx), "assistant-start.candidate_family_excluded",
					i18n.Args{"candidate": i18n.Verbatim(cmp.Or(list[i].Model, list[i].Launcher)), "family": i18n.Verbatim(family)})
			}
			if !check.ModelRejected && !check.familyExcluded {
				reading := s.guardrailFor(ctx, pick.snaps, machine, c.Launcher, list[i].Model, pick.workload, avail.now)
				check.guardrailLevel = reading.level
				if reading.blocked() {
					if check.Available && paused < 0 && pick.auto[i] == "" {
						paused = i
					}
					markGuardrailBlocked(&check, guardrailRetryAt(avail.now))
					check.Reason = i18n.T(s.host.Lang(ctx), "assistant-start.model_quota_unavailable",
						i18n.Args{"model": i18n.Verbatim(cmp.Or(list[i].Model, c.Launcher))})
				}
			}
		}
		pick.Checks = append(pick.Checks, check)
		if check.Available && usable < 0 {
			usable = i
		}
	}
	switch {
	case usable < 0:
		// Never fall back to a model a non-empty catalog refused. If another candidate is only unhealthy, keep the
		// existing first-candidate path so the start's own health detour says why; when every candidate is refused by
		// a catalog, the caller turns this into the tier diagnostic.
		// Prefer a bounded quota wait for an otherwise usable candidate over an unhealthy launcher,
		// regardless of their order. Schedulers must see the same pause as the tier picker.
		pick.Candidate, pick.Reason = paused, TierReasonFirst
		// A candidate passed over for its model family, or one added from an unlimited pool, is never the fallback:
		// with no other candidate left the caller refuses the start, or waits for one that recovers.
		excluded := false
		for i, check := range pick.Checks {
			excluded = excluded || check.familyExcluded
			if pick.Candidate < 0 && pick.matchesExecution(i) && !check.ModelRejected && !check.familyExcluded && pick.auto[i] == "" {
				pick.Candidate = i
			}
		}
		if pick.Candidate < 0 && pick.executionMatches == nil && len(pick.launchRejected) == 0 && !excluded {
			pick.Candidate = 0
		}
		return false
	case usable == 0:
		pick.Candidate, pick.Reason = 0, TierReasonFirst
	default:
		pick.Candidate, pick.Reason = usable, TierReasonUnavailable
	}
	in := TierRankInput{Profile: pick.Profile, Active: pick.Active, Tier: pick.Name, Description: pick.description,
		Machine: machine, Policy: pick.Policy, Balanced: pick.Balanced, Exclude: exclude, List: list, Checks: pick.Checks,
		QuotaClass: pick.quotaClass, ExcludeFamilies: pick.excludeFamilies, auto: pick.auto, workload: pick.workload}
	if s.tierRank == nil || pick.Policy == CandidatePolicyOrdered {
		for _, a := range pick.shadowAuto {
			c := TierCandidate{Launcher: a.launcher}
			check := TierCandidateCheck{Index: len(list) + len(in.shadowAuto), Launcher: a.launcher}
			if status := avail.CheckQuota(ctx, a.launcher, ""); status.Available && status.target.Name == a.launcher {
				check = avail.candidateCheck(ctx, c, status, pick.Policy)
				check.Index = len(list) + len(in.shadowAuto)
			}
			in.shadowAuto, in.shadowChecks = append(in.shadowAuto, c), append(in.shadowChecks, check)
		}
		choice := s.scoreTier(ctx, in)
		pick.Scores, pick.routing = choice.Scores, choice.routing
		if len(choice.wait) > 0 {
			// Quota routing decided and every usable candidate is out of quota: none starts, and the pick carries
			// when the first may be looked at again, so the start queues as it does for a usage limit.
			first := -1
			for i := range pick.Checks {
				at, waits := choice.wait[i]
				if !waits {
					continue
				}
				check := &pick.Checks[i]
				check.Available = false
				if at.After(check.QuotaReset) {
					check.QuotaReset = at
				}
				if check.Reason == "" {
					check.Reason = i18n.T(s.host.Lang(ctx), "assistant-start.model_quota_unavailable",
						i18n.Args{"model": i18n.Verbatim(cmp.Or(check.Model, check.Launcher))})
				}
				if first < 0 && pick.auto[i] == "" {
					first = i
				}
			}
			// Nothing starts. The pick names the first of the tier's own candidates that waits; when only added
			// candidates wait, the first of its own that was not refused, or none: never an added one, and never a
			// candidate as if it could start.
			reason := DispatchQuota
			if first < 0 {
				reason = TierReasonFirst
				for i, check := range pick.Checks {
					if pick.auto[i] == "" && pick.matchesExecution(i) && !check.ModelRejected && !check.familyExcluded {
						first = i
						break
					}
				}
			}
			pick.Candidate, pick.Reason = first, reason
			return false
		}
		if i := choice.Index; i >= 0 && i < len(list) && pick.Checks[i].Available {
			pick.Candidate, pick.Reason = i, choice.Reason
		}
		return true
	}
	if i, reason, ok := s.tierRank(ctx, in); ok && i >= 0 && i < len(list) && pick.Checks[i].Available && reason != "" {
		pick.Candidate, pick.Reason = i, reason
	}
	return true
}

// WriteIntent names the part of a dispatch that asks for write capability, or "" when it is read-only or asks for
// nothing. A read-only role refuses the former and settles the latter itself.
func WriteIntent(capability, permissionMode, planThen string) string {
	for _, value := range []string{capability, permissionMode} {
		switch strings.TrimSpace(value) {
		case "", "readonly", "plan":
			continue
		default:
			return strings.TrimSpace(value)
		}
	}
	if planThen = strings.TrimSpace(planThen); planThen != "" {
		return "plan_then " + planThen
	}
	return ""
}

// allTierModelsRejected is true when every candidate was ruled out by a non-empty authoritative model catalog,
// rather than by a missing launcher or health check. That exhaustion is a model-selection refusal with its own
// diagnostic; launcher/health exhaustion keeps the existing first-candidate path.
func allTierModelsRejected(checks []TierCandidateCheck) bool {
	return len(checks) > 0 && slices.ContainsFunc(checks, func(c TierCandidateCheck) bool { return c.ModelRejected }) &&
		!slices.ContainsFunc(checks, func(c TierCandidateCheck) bool { return !c.ModelRejected })
}

// tierCandidatesRejected names the tier and every catalog refusal. The caller never starts a probe conversation for it.
func (s *Component) tierCandidatesRejected(ctx context.Context, tier string, checks []TierCandidateCheck) error {
	reasons := make([]string, 0, len(checks))
	for _, c := range checks {
		reason := c.Reason
		if reason == "" {
			reason = i18n.T(s.host.Lang(ctx), "assistant-model_profiles.err_tier_model_not_listed",
				i18n.Args{"launcher": i18n.Verbatim(c.Launcher), "model": i18n.Verbatim(c.Model)})
		}
		reasons = append(reasons, c.Launcher+"/"+cmp.Or(c.Model, "-")+": "+reason)
	}
	return i18n.Err("assistant-model_profiles.err_tier_models", i18n.Args{
		"tier": i18n.Verbatim(tier), "reasons": i18n.Verbatim(strings.Join(reasons, "; ")),
	})
}

// ---- what a dispatch records ----

// TaskDispatch is the hub's record of how a plan task's tier was resolved at its latest start (PlanTask.Dispatch): the
// tier, the candidate taken of how many, what it runs, and the reason code the clients render. Hub-owned: a tool call
// never sets it.
type TaskDispatch struct {
	Tier          string         `json:"tier"`
	RequestedTier string         `json:"requested_tier,omitempty"`
	Candidate     int            `json:"candidate"`
	Of            int            `json:"of"`
	Launcher      string         `json:"launcher"`
	Model         string         `json:"model,omitempty"`
	Effort        string         `json:"effort,omitempty"`
	Speed         string         `json:"speed,omitempty"`
	ActualModel   string         `json:"actual_model,omitempty"`
	Reason        string         `json:"reason"`
	Args          map[string]any `json:"args,omitempty"`
	QuotaNote     string         `json:"quota_note,omitempty"`
	// Failed counts this candidate's failed starts in a row for the task (a continuation re-picks at three).
	Failed int `json:"failed,omitempty"`
}

// WriteReceiptNotes includes the recorded quota note and skipped launchers in the tool receipt.
func (d *TaskDispatch) WriteReceiptNotes(out *strings.Builder, title string) {
	if d == nil {
		return
	}
	if d.QuotaNote != "" {
		out.WriteString("\n" + title + ": " + d.QuotaNote)
	}
	if note, ok := d.Args["effort_routing_note"].(string); ok && note != "" {
		out.WriteString("\n" + title + ": " + note)
	}
	// Plans read back from storage decode argument arrays as []any.
	raw, _ := json.Marshal(d.Args["passed_over_reasons"])
	var reasons []string
	_ = json.Unmarshal(raw, &reasons)
	for _, reason := range reasons {
		out.WriteString("\n" + title + ": " + reason)
	}
}

// TaskDispatch applies the start-defaults marker and preserves consecutive failures on the same candidate.
func (p *TierPick) TaskDispatch(keep *TierKeep, startPreset bool) *TaskDispatch {
	if p == nil || (p.Bypass && p.Reason != TierReasonOverride) {
		return nil
	}
	if startPreset {
		if p.Args == nil {
			p.Args = map[string]any{}
		}
		p.Args[DispatchPresetArg] = true
	}
	d := p.Dispatch()
	if keep != nil && keep.Prev.Launcher == d.Launcher && keep.Prev.Model == d.Model {
		d.Failed = keep.Prev.Failed
	}
	return d
}

// Dispatch is the pick as a plan task records it.
func (p TierPick) Dispatch() *TaskDispatch {
	d := &TaskDispatch{Tier: p.Name, Candidate: p.Candidate, Of: p.Of, Launcher: p.Tier.Launcher, Model: p.Tier.Model,
		Effort: p.Tier.Effort, Speed: p.Tier.Speed, Reason: p.Reason, QuotaNote: p.QuotaNote}
	if p.Policy == CandidatePolicyOrdered {
		d.Args = map[string]any{dispatchPolicyArg: CandidatePolicyOrdered}
	}
	if p.Tier.Readonly {
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		d.Args["readonly_role"] = true
	}
	if p.Tier.Delegation() == assistantwire.DelegationModeAlways {
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		d.Args["delegation_mode"] = assistantwire.DelegationModeAlways
	}
	if p.Reason == TierReasonUnavailable || p.Reason == DispatchQuota {
		var passed []string
		for _, c := range p.Checks[:p.Candidate] {
			passed = append(passed, c.Launcher)
		}
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		d.Args["passed_over"] = passed
	}
	var reasons []string
	for _, c := range p.Checks {
		if !c.Available && c.Reason != "" {
			reasons = append(reasons, c.Reason)
		}
	}
	if len(reasons) > 0 {
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		d.Args["passed_over_reasons"] = reasons
	}
	if len(p.Args) > 0 || len(p.Scores) > 0 && p.Reason != TierReasonFirst {
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		for k, v := range p.Args {
			d.Args[k] = v
		}
		if len(p.Scores) > 0 {
			d.Args["candidates"] = p.Scores
		}
	}
	return d
}

// ModelRoutingDetail is a model_routing row's detail: every candidate as the pick judged it.
type ModelRoutingDetail struct {
	Headroom   *modelCandidateHeadroom `json:"headroom,omitempty"`
	Machine    string                  `json:"machine,omitempty"`
	Policy     string                  `json:"policy,omitempty"`
	Candidates []TierCandidateCheck    `json:"candidates,omitempty"`
	// Scores is every candidate's score, headroom and efficiency when the scorer chose (#14701).
	Scores []candidateScore `json:"scores,omitempty"`
	// Args are the dispatch reason's arguments (kept, switched).
	Args map[string]any `json:"args,omitempty"`
	// Routing is quota routing's reading of the decision: each candidate's pool, state, routing score and total, and
	// the candidate it chose or, in shadow mode, would have chosen. Absent when quota routing is off or the tier was
	// not scored (one candidate, a kept candidate).
	Routing *tierRouting `json:"routing,omitempty"`
}

// ModelRoutingOf is one row of model_routing for pick: where the start went (todo, plan task, session) is the caller's.
func ModelRoutingOf(pick TierPick, machine string) db.ModelRoutingRow {
	policy := ""
	if pick.Policy == CandidatePolicyOrdered {
		policy = CandidatePolicyOrdered
	}
	raw, _ := json.Marshal(ModelRoutingDetail{Machine: machine, Headroom: pick.headroom, Policy: policy, Candidates: pick.Checks, Scores: pick.Scores, Args: pick.Args, Routing: pick.routing})
	return db.ModelRoutingRow{At: time.Now().UTC(), ProfileID: pick.Profile, Active: pick.Active, Tier: pick.Name,
		Candidate: pick.Candidate, Of: pick.Of, Launcher: pick.Tier.Launcher, Model: pick.Tier.Model, Effort: pick.Tier.Effort,
		Reason: pick.Reason, Detail: raw}
}

// RecordModelRouting writes one decision to model_routing, on its own time: a dispatch never fails for its record.
// For an active dispatch it then trials every inactive profile on its own goroutine and budget (#14702), so the
// dispatch never waits for the trial.
func (c *Component) RecordModelRouting(ctx context.Context, row db.ModelRoutingRow) {
	st := c.host.Store()
	if st == nil {
		return
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutModelRouting(write, row); err != nil {
		c.host.Logf("model routing %s/%s: %v", row.ProfileID, row.Tier, err)
	}
	if row.Active {
		StartTrial(func() {
			trial, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer done()
			c.RecordTrialRoutings(trial, row)
		})
	}
}
