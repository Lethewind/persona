package models

import (
	"context"
	"math"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// BuildProfileQuotaWarning is the quota warning model_profiles_list and model_profile_get show for a tier candidate
// whose known, fresh headroom h under policy is at or below zero; ok is false when there is nothing to warn about.
// The observed use comes from the account that recovers first (the same one as recovers_at), and only from a usage
// window: the gateway inventory and capacity fallbacks report capacity without inventing a use.
func BuildProfileQuotaWarning(launcher, model, policy string, h candidateHeadroom, now time.Time) (assistantwire.ProfileQuotaWarning, bool) {
	if !h.Known || h.Stale || h.H > 0 {
		return assistantwire.ProfileQuotaWarning{}, false
	}
	w := assistantwire.ProfileQuotaWarning{Launcher: launcher, Model: model, Percent: h.Percent, Basis: assistantwire.QuotaWarningBasisCapacity}
	if h.RecoversAt != nil && h.RecoversAt.After(now) {
		w.RecoversAt = h.RecoversAt.UTC().Format(time.RFC3339Nano)
	}
	if !h.limit.ok {
		return w, true
	}
	used, remaining := roundTenth(h.limit.used), roundTenth(max(0, 100-h.limit.used))
	w.UsedPercent, w.RemainingPercent = &used, &remaining
	if policy == CandidatePolicyOrdered {
		w.Basis = assistantwire.QuotaWarningBasisReserve
		return w, true
	}
	deficit := roundTenth(h.limit.deficit())
	w.Basis, w.PaceDeficitPP = assistantwire.QuotaWarningBasisPace, &deficit
	return w, true
}

// roundTenth rounds a percentage to one decimal place.
func roundTenth(v float64) float64 { return math.Round(v*10) / 10 }

// ProfileQuotaWarnings groups the planning tools' warnings by tier. A guardrail alone has no
// measured headroom, so it must not invent a zero percent or an account recovery time.
type ProfileQuotaWarnings map[string][]profileQuotaWarning

type profileQuotaWarning struct {
	Launcher string `json:"launcher"`
	Model    string `json:"model,omitempty"`
	*assistantwire.ProfileQuotaWarning
	guardrailNotice
}

type guardrailNotice struct {
	GuardrailLevel   string `json:"guardrail_level,omitempty"`
	GuardrailWarning bool   `json:"guardrail_warning,omitempty"`
}

func (c *Component) previewGuardrail(ctx context.Context, snaps []quotaSnapshot, machine, launcher, model string, now time.Time) guardrailNotice {
	r := c.readGuardrail(ctx, snaps, machine, launcher, model, quotaroute.WorkloadInteractiveMain, now, false)
	if r.level == quotaroute.GuardrailLevelNormal && !r.warning() {
		return guardrailNotice{}
	}
	return guardrailNotice{GuardrailLevel: r.level, GuardrailWarning: r.warning()}
}

// ProfileWarnings reads the quota documents once per tool call, including when usage accounts are absent.
func (c *Component) ProfileWarnings(ctx context.Context, machine string, accounts []proto.UsageAccount, now time.Time, profiles []ModelProfileView) []ProfileQuotaWarnings {
	snaps := c.quotaSnapshots(now)
	var out []ProfileQuotaWarnings
	for i, p := range profiles {
		for name, tier := range p.Tiers {
			policy := tier.Policy()
			for _, candidate := range tier.List() {
				launcher, model := candidate.Launcher, candidate.Model
				h := c.CandidateHeadroomAtFor(ctx, accounts, machine, launcher, model, now, policy)
				warning, ok := BuildProfileQuotaWarning(launcher, model, policy, h, now)
				notice := c.previewGuardrail(ctx, snaps, machine, launcher, model, now)
				if !ok && notice.GuardrailLevel == "" {
					continue
				}
				row := profileQuotaWarning{Launcher: launcher, Model: model, guardrailNotice: notice}
				if ok {
					row.ProfileQuotaWarning = &warning
				}
				if out == nil {
					out = make([]ProfileQuotaWarnings, len(profiles))
				}
				if out[i] == nil {
					out[i] = make(ProfileQuotaWarnings)
				}
				out[i][name] = append(out[i][name], row)
			}
		}
	}
	return out
}
