package models

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/db"
)

// Dry-run trial of inactive model profiles at every dispatch, and per-candidate status for a profile (#14702,
// docs/assistant/model-profiles.md).

const modelProfileTrialDays = 7

// StartTrial runs a dispatch's trial off the dispatch path. Tests make it synchronous.
var StartTrial = func(f func()) { go f() }

// ModelProfileTrial is the last 7 days' dry-run summary shown on each inactive profile in GET /api/v1/model-profiles.
type ModelProfileTrial struct {
	Days        int `json:"days"`
	Dispatches  int `json:"dispatches"`
	WouldSwitch int `json:"would_switch"`
}

// ModelProfileCandidatesView is GET /api/v1/model-profiles/{id}/candidates.
type ModelProfileCandidatesView struct {
	Days  int                               `json:"days"`
	Tiers map[string][]modelCandidateStatus `json:"tiers"`
}

// modelCandidateStatus is one candidate's current quota headroom and 14-day measured efficiency.
type modelCandidateStatus struct {
	guardrailNotice
	Score     *float64               `json:"score,omitempty"`
	Skip      string                 `json:"skip,omitempty"`
	WouldPick bool                   `json:"would_pick,omitempty"`
	Index     int                    `json:"index"`
	Launcher  string                 `json:"launcher"`
	Model     string                 `json:"model,omitempty"`
	Headroom  modelCandidateHeadroom `json:"headroom"`
	Stats     modelCandidateStats    `json:"stats"`
	// Routing is quota routing's reading of the candidate; absent while quota routing is off.
	Routing *modelCandidateRouting `json:"routing,omitempty"`
}

// modelCandidateRouting is a candidate's quota routing as the candidates view shows it: the pool it draws on with
// its state, routing score and reasons, each account bucket's state, score and remaining allowance, and whether quota
// routing would pick it. Mode says whether that pick decides (on) or is only recorded (shadow).
type modelCandidateRouting struct {
	candidateRouting
	Mode      string `json:"mode"`
	Class     string `json:"class"`
	WouldPick bool   `json:"would_pick,omitempty"`
}

// modelCandidateStats is a candidate's last 14 days: minutes_p50 and first_pass are present exactly when n > 0, so a
// measured 0 is still sent.
type modelCandidateStats struct {
	N          int      `json:"n"`
	MinutesP50 *float64 `json:"minutes_p50,omitempty"`
	FirstPass  *float64 `json:"first_pass,omitempty"`
}

func candidateStatsView(c CandidateStats) modelCandidateStats {
	v := modelCandidateStats{N: c.N}
	if c.N > 0 {
		minutes, firstPass := c.MinutesP50, c.FirstPass
		v.MinutesP50, v.FirstPass = &minutes, &firstPass
	}
	return v
}

// modelCandidateHeadroom is the contract shape for a candidate's headroom on GET /api/v1/model-profiles/{id}/candidates.
type modelCandidateHeadroom struct {
	Known      bool       `json:"known"`
	Percent    float64    `json:"percent"`
	Stale      bool       `json:"stale"`
	RecoversAt *time.Time `json:"recovers_at,omitempty"`
}

// modelRoutingTrialStore reads per-profile trial summaries (internal/db model_routing_trial.go).
type modelRoutingTrialStore interface {
	ModelRoutingTrialSummaries(ctx context.Context, since time.Time) ([]db.ModelRoutingTrialSummary, error)
}

var _ modelRoutingTrialStore = (*db.DB)(nil)

// RecordTrialRoutings evaluates every inactive profile (at most maxModelProfiles, in stable ID order) for the same
// tier as activeRow, without starting anything, and writes one active=false model_routing row per profile that has the
// tier: by its name or one of the active tier's aliases, each matched against the profile's names and aliases. It runs
// within its own bounded context and logs any error or panic so a trial can never fail or alter the real dispatch.
func (c *Component) RecordTrialRoutings(ctx context.Context, activeRow db.ModelRoutingRow) {
	defer func() {
		if r := recover(); r != nil {
			c.host.Logf("model routing trial panic (%s): %v", activeRow.Tier, r)
		}
	}()
	if ctx.Err() != nil || activeRow.Tier == "" {
		return
	}
	st := c.host.Store()
	if st == nil {
		return
	}
	ps, ok, err := c.ReadModelProfiles(ctx)
	if err != nil {
		c.host.Logf("model routing trial profiles: %v", err)
		return
	}
	if !ok || len(ps.Profiles) == 0 {
		return
	}
	var detail ModelRoutingDetail
	if len(activeRow.Detail) > 0 {
		_ = json.Unmarshal(activeRow.Detail, &detail)
	}
	machine := detail.Machine
	names := []string{activeRow.Tier}
	inactive := make([]ModelProfile, 0, len(ps.Profiles))
	for _, p := range ps.Profiles {
		if p.ID == activeRow.ProfileID {
			if t, ok := p.Tiers[activeRow.Tier]; ok {
				names = append(names, t.Aliases...)
			}
			continue
		}
		if p.ID == "" {
			continue
		}
		inactive = append(inactive, p)
	}
	slices.SortFunc(inactive, func(a, b ModelProfile) int { return cmp.Compare(a.ID, b.ID) })
	if len(inactive) > maxModelProfiles {
		inactive = inactive[:maxModelProfiles]
	}
	for i := range inactive {
		if ctx.Err() != nil {
			return
		}
		prof := inactive[i]
		tier := ""
		for _, name := range names {
			if own, found := prof.LookupTier(name); found {
				tier = own
				break
			}
		}
		if tier == "" {
			continue
		}
		pick, err := c.pickTierCandidateIn(ctx, &prof, false, tier, machine)
		if err != nil {
			c.host.Logf("model routing trial %s/%s: %v", prof.ID, tier, err)
			continue
		}
		trial := ModelRoutingOf(pick, machine)
		trial.At = activeRow.At
		trial.TodoID = activeRow.TodoID
		trial.PlanID = activeRow.PlanID
		trial.TaskIndex = activeRow.TaskIndex
		trial.SessionID = activeRow.SessionID
		trial.Active = false
		if err := st.PutModelRouting(ctx, trial); err != nil {
			c.host.Logf("model routing trial write %s/%s: %v", trial.ProfileID, trial.Tier, err)
		}
	}
}

// ModelProfileTrialSummaries returns the last 7 days' trial counts by profile id, and false when the store cannot say
// (then no profile shows a trial rather than a wrong 0).
func (c *Component) ModelProfileTrialSummaries(ctx context.Context, now time.Time) (map[string]db.ModelRoutingTrialSummary, bool) {
	store, ok := c.host.Store().(modelRoutingTrialStore)
	if !ok {
		return nil, false
	}
	rows, err := store.ModelRoutingTrialSummaries(ctx, now.AddDate(0, 0, -modelProfileTrialDays))
	if err != nil {
		c.host.Logf("model routing trial summaries: %v", err)
		return nil, false
	}
	out := make(map[string]db.ModelRoutingTrialSummary, len(rows))
	for _, r := range rows {
		out[r.ProfileID] = r
	}
	return out, true
}

func headroomView(h candidateHeadroom) modelCandidateHeadroom {
	return modelCandidateHeadroom{Known: h.Known, Percent: roundScore(h.Percent), Stale: h.Stale, RecoversAt: h.RecoversAt}
}

// ModelProfileCandidates builds GET /api/v1/model-profiles/{id}/candidates: per tier, per candidate in 0-based order,
// current pace-based headroom and 14-day measured efficiency. Returns errModelProfileNotFound for an unknown id.
func (s *Component) ModelProfileCandidates(ctx context.Context, id string, machines ...string) (ModelProfileCandidatesView, error) {
	s.models.Mu.Lock()
	ps, err := s.ModelProfilesLocked(ctx)
	s.models.Mu.Unlock()
	if err != nil {
		return ModelProfileCandidatesView{}, err
	}
	idx := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == id })
	if idx < 0 {
		return ModelProfileCandidatesView{}, ErrModelProfileNotFound
	}
	tiersCopy := maps.Clone(ps.Profiles[idx].Tiers)
	var machine string
	if len(machines) > 0 {
		machine = strings.TrimSpace(machines[0])
	}
	if machine == "" {
		machine = s.host.Settings(ctx).machineID
	}
	avail := s.dispatchAvailability(ctx, machine, false)
	seen, _ := s.ZshrcLaunchersLastSeen(ctx)
	view := ModelProfileCandidatesView{
		Days:  candidateStatsDays,
		Tiers: make(map[string][]modelCandidateStatus, len(tiersCopy)),
	}
	cfg := s.quotaRoutingConfig(ctx)
	snaps := s.quotaSnapshots(avail.now)
	for _, tierName := range slices.Sorted(maps.Keys(tiersCopy)) {
		t := tiersCopy[tierName]
		list := slices.Clone(t.List())
		// With quota routing on, an execution tier's list is followed by the unlimited pools' launchers a dispatch
		// would add (routing.auto says which rows they are).
		auto := map[int]string{}
		if cfg.Mode() == quotaroute.ModeOn {
			for _, a := range s.autoQuotaCandidates(ctx, cfg, t.QuotaClassFor(tierName), t.Policy(), machine, quotaroute.WorkloadInteractiveMain, list, avail.now) {
				auto[len(list)] = a.pool
				list = append(list, TierCandidate{Launcher: a.launcher})
			}
		}
		// Use cached inventory and health only. A preview must never probe a node or record a quota event.
		checks := make([]TierCandidateCheck, len(list))
		for i, c := range list {
			target, here := launcherInSnapshot(seen, machine, c.Launcher)
			agent := cmp.Or(target.Agent, s.LauncherProvider(ctx, machine, c.Launcher))
			health, known := s.LauncherHealth(ctx, machine, c.Launcher)
			multiModel := s.IsMultiModelQuotaLauncher(ctx, machine, c.Launcher, agent)
			effModel := c.Model
			if effModel == "" && multiModel {
				effModel = s.DefaultLauncherModel(ctx, machine, c.Launcher)
			}
			aliases := s.LauncherModelAliases(ctx, machine, c.Launcher, effModel)
			obsOpt := s.recoveryOptForHealth(ctx, health, c.Launcher, effModel)
			bad := known && health.Unusable() && !health.AgyQuota() && !multiModelUsageIgnored(multiModel, health, effModel, aliases) // known=false: a missing record is not a confirmed sign-out
			limited := !s.cachedQuota(ctx, machine, c.Launcher, target.QuotaScope, effModel, aliases, multiModel, health, obsOpt, avail.now).Reset.IsZero()
			if health.AgyQuota() {
				_, limited = s.agyModelQuotaUnavailable(ctx, machine, c.Launcher, c.Model, health)
			}
			_, cooling := s.ModelCapacityCooldown(ctx, machine, c.Launcher, target.QuotaScope, c.Model, avail.now)
			checks[i] = TierCandidateCheck{
				Available: !bad && !limited && !cooling && s.LauncherScopeErr(ctx, machine, c.Launcher) == nil && (here || auto[i] == ""),
				agent:     agent,
				target:    target,
				headroom:  avail.headroom(ctx, c, launcherAvailabilityResult{agent: agent, target: target}, t.Policy()),
			}
		}
		choice := s.scoreTier(ctx, TierRankInput{
			Tier: tierName, Description: t.Description, Policy: t.Policy(),
			Balanced: t.Balanced && t.Policy() == CandidatePolicyPace, List: list, Checks: checks,
			Machine: machine, QuotaClass: t.QuotaClassFor(tierName), auto: auto, preview: true,
		})
		items := make([]modelCandidateStatus, len(list))
		for i, line := range choice.Scores {
			items[i] = modelCandidateStatus{
				guardrailNotice: s.previewGuardrail(ctx, snaps, machine, line.Launcher, line.Model, avail.now),
				Index:           i, Launcher: line.Launcher, Model: line.Model,
				Headroom: headroomView(line.Headroom), Stats: candidateStatsView(line.Stats),
				Score: line.Score, Skip: line.Skip, WouldPick: i == choice.Index,
			}
			if r := choice.routing; r != nil && i < len(r.Candidates) {
				items[i].Routing = &modelCandidateRouting{candidateRouting: r.Candidates[i], Mode: r.Mode, Class: r.Class, WouldPick: i == r.Index}
			}
		}
		view.Tiers[tierName] = items
	}
	return view, nil
}
