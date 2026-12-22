package models

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// A continuation keeps its candidate (docs/assistant/model-profiles.md "Continuations keep the candidate"): the
// next Agent of a task (task_plan continues, task_retry, the card's Retry, a queued or restarted start read back)
// starts on the launcher + model the previous Agent ran on, so it reuses that Agent's context and cache, while the
// candidate is still listed in the tier, present on the computer and healthy. Only a clear problem re-picks:
//
//   - quota: the candidate has no headroom and none recovers within keepQuotaWait;
//   - rework: the to-do has been sent back for rework keepReworkRounds times;
//   - failed starts: keepFailStreak starts in a row failed.
//
// Explicit caller fields still win field by field.

const (
	keepQuotaWait            = 2 * time.Hour
	keepHighWatermarkPercent = 90.0
	KeepReworkRounds         = 2
	KeepFailStreak           = 3
)

// Why a continuation re-picks (dispatch args "rule").
const (
	SwitchQuota   = "quota"
	SwitchRework  = "rework"
	SwitchFailing = "failed_starts"
)

// keepFacts is what the re-pick rule reads about the kept candidate and the to-do.
type keepFacts struct {
	Headroom     candidateHeadroom
	ReworkRounds int
	FailStreak   int
}

// keepSwitch is the §6.2 rule: "" keeps the candidate, otherwise the rule that re-picks and its arguments. Pure.
func keepSwitch(f keepFacts, now time.Time) (string, map[string]any) {
	if f.ReworkRounds >= KeepReworkRounds {
		return SwitchRework, map[string]any{"rule": SwitchRework, "rework_rounds": f.ReworkRounds}
	}
	if f.FailStreak >= KeepFailStreak {
		return SwitchFailing, map[string]any{"rule": SwitchFailing, "failed_starts": f.FailStreak}
	}
	h := f.Headroom
	highWatermark := h.limit.ok && h.limit.used >= keepHighWatermarkPercent
	if h.Known && h.H <= 0 && (h.RecoversAt == nil || h.RecoversAt.Sub(now) > keepQuotaWait || highWatermark) {
		args := map[string]any{"rule": SwitchQuota, "headroom": roundScore(h.Percent)}
		if h.RecoversAt != nil {
			args["recovers_at"] = h.RecoversAt.UTC().Format(time.RFC3339)
		}
		if highWatermark {
			args["used_percent"] = roundScore(h.limit.used)
			args["high_watermark"] = true
		}
		return SwitchQuota, args
	}
	return "", nil
}

// DispatchPresetArg marks a dispatch whose tier a start-defaults preset chose (dispatch args, model_routing detail):
// the policy decides that tier again on every start, so it is never kept.
const DispatchPresetArg = "preset"

// PresetDispatch is whether args mark a preset's dispatch.
func PresetDispatch(args map[string]any) bool {
	v, _ := args[DispatchPresetArg].(bool)
	return v
}

// TierKeep is the previous Agent's dispatch of the same task, with what the re-pick rule reads of the to-do.
type TierKeep struct {
	Prev   TaskDispatch
	Rework int // the to-do's rework rounds
}

// keepIndex is the candidate of list the previous dispatch ran on (its launcher and model, the same position first);
// -1 when it is no longer listed.
func keepIndex(list []TierCandidate, prev TaskDispatch) int {
	same := func(c TierCandidate) bool {
		if c.Launcher != prev.Launcher {
			return false
		}
		// A dispatch records the launcher's resolved spelling; the tier keeps the configured alias/echo. Compare
		// through the launcher's own model identity, but keep an exact empty-model match.
		return c.Model == prev.Model ||
			(c.Model != "" && prev.Model != "" && proto.SameLauncherModel(c.Model, prev.Model))
	}
	if prev.Candidate >= 0 && prev.Candidate < len(list) && same(list[prev.Candidate]) {
		return prev.Candidate
	}
	for i, c := range list {
		if same(c) {
			return i
		}
	}
	return -1
}

// keepTierCandidate decides a start that has a previous Agent's dispatch on this tier: it keeps that candidate (reason
// kept) while it is listed, present and healthy and no §6.2 rule holds, and answers true; when a rule holds it re-picks
// among the others (reason switched, with the rule) and answers true too. False leaves the pick to the usual choice: no
// previous dispatch, another tier, the candidate gone from the list or unusable here.
func (s *Component) keepTierCandidate(ctx context.Context, p *ModelProfile, avail *launcherAvailability, keep *TierKeep, pick *TierPick, list []TierCandidate) bool {
	if keep == nil {
		return false
	}
	if name, ok := p.LookupTier(keep.Prev.Tier); !ok || name != pick.Name {
		return false
	}
	i := keepIndex(list, keep.Prev)
	if i < 0 || !pick.matchesExecution(i) {
		return false
	}
	c := list[i]
	if _, unlisted := s.unlistedTierCandidate(ctx, avail.machine, c); unlisted {
		return false
	}
	var status launcherAvailabilityResult
	if len(list) > 1 {
		status = avail.CheckQuota(ctx, c.Launcher, c.Model)
		if !status.Available {
			return false
		}
		if strings.TrimSpace(c.Model) != "" {
			resolved, offered := s.ResolveCandidateModel(ctx, avail.machine, c.Launcher, c.Model)
			if !offered {
				return false
			}
			if !strings.EqualFold(resolved, strings.TrimSpace(c.Model)) {
				status = avail.CheckQuota(ctx, c.Launcher, resolved)
				if !status.Available {
					return false
				}
			}
			c.Model = resolved
			list[i] = c
		}
	}
	if len(list) > 1 {
		reading := s.guardrailFor(ctx, pick.snaps, avail.machine, c.Launcher, c.Model, pick.workload, avail.now)
		if reading.blocked() {
			return false // re-pick among the other candidates instead of keeping a paused one
		}
	}
	if len(pick.excludeFamilies) > 0 {
		// A candidate of a model family this start must not run on is not kept, whatever it ran before: the usual
		// choice passes it over.
		agent := status.agent
		if agent == "" {
			agent = avail.CheckQuota(ctx, c.Launcher, c.Model).agent
		}
		if family := CandidateFamily(agent, c.Model); family != "" && slices.Contains(pick.excludeFamilies, family) {
			return false
		}
	}
	headroom := avail.headroom(ctx, c, status, pick.Policy)
	if avail.taskDispatch && headroom.exhaustedUntil.After(avail.now) {
		return false
	}
	facts := keepFacts{ReworkRounds: keep.Rework, FailStreak: keep.Prev.Failed,
		Headroom: headroom}
	rule, args := keepSwitch(facts, avail.now)
	if rule == "" || len(list) == 1 {
		pick.Candidate, pick.Reason = i, DispatchKept
		pick.Args = map[string]any{"from": keep.Prev.Candidate}
		if rule != "" {
			pick.Args["rule"] = rule // nothing else is listed: the one candidate is kept despite the rule
		}
		return true
	}
	if !s.chooseTierCandidate(ctx, avail, pick, list, i) {
		pick.Candidate, pick.Reason = i, DispatchKept
		pick.Args = args
		pick.Args["from"] = i
		pick.Args["no_alternative"] = true
		return true
	}
	args["from"] = i
	pick.Reason, pick.Args = DispatchSwitched, args
	return true
}

// ModelRoutingLatest reads a to-do's latest dispatch of the profile in use (internal/db model_routing_samples.go).
type ModelRoutingLatest interface {
	LatestModelRouting(ctx context.Context, todoID string) (*db.ModelRoutingRow, error)
}

var _ ModelRoutingLatest = (*db.DB)(nil)

// KeepsTier is whether a start whose params name launcher, model and tier as they are now (after a start-defaults
// preset) may keep prev's candidate: the start names no launcher or model of its own, and either no tier or prev's.
func KeepsTier(p *ModelProfile, params map[string]any, prev TaskDispatch) bool {
	launcher, _ := params["launcher"].(string)
	model, _ := params["model"].(string)
	tier, _ := params["tier"].(string)
	if strings.TrimSpace(launcher) != "" || strings.TrimSpace(model) != "" {
		return false
	}
	if strings.TrimSpace(tier) == "" {
		return true
	}
	if p == nil {
		return tier == prev.Tier
	}
	a, okA := p.LookupTier(tier)
	b, okB := p.LookupTier(prev.Tier)
	return okA && okB && a == b
}
