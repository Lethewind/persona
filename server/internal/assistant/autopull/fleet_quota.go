package autopull

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func FleetQuota(ctx context.Context, mc *models.Component, canonical func(string) string, now time.Time, sessionsByMachine map[string]map[string]proto.Session) *QuotaSnapshot {
	snap := NewQuotaSnapshot(now, canonical)
	info := func(machine, launcher, agent string) (string, proto.ChannelKind, bool) {
		return snap.CachedChannel(machine, launcher, agent, func() (string, proto.ChannelKind, bool) {
			ch, kind := mc.ResolveHealthChannel(ctx, machine, launcher)
			return ch, kind, mc.IsMultiModelQuotaLauncher(ctx, machine, launcher, agent)
		})
	}
	recs, limits := mc.QuotaLimitSnapshot(ctx)
	recsByMachine := make(map[string][]models.LauncherHealth, len(recs))
	for _, r := range recs {
		ch, kind, mm := info(r.Machine, r.Launcher, r.Agent)
		cm := canonical(r.Machine)
		recsByMachine[cm] = append(recsByMachine[cm], r)
		snap.AddHealth(r.Machine, r.Launcher, cmp.Or(ch, r.Channel), cmp.Or(r.ChannelKind, kind), r.Agent, r.State, r.Kind, r.Model, r.QuotaScope, r.Error, r.LimitFamilies(), r.ResetsAt, r.LimitResets, r.CheckedAt, mm)
	}
	for canonMachine, sessions := range sessionsByMachine {
		mRecs := recsByMachine[canonMachine]
		for _, sess := range sessions {
			if sess.Archived || sess.IsDeleted() || sess.Status == proto.StatusWorking || sess.TurnErrorKind != proto.TurnErrorUsageLimit {
				continue
			}
			ch, _, mm := info(cmp.Or(sess.MachineID, canonMachine), sess.Launcher, sess.Agent)
			if slices.ContainsFunc(mRecs, func(r models.LauncherHealth) bool { return mc.QuotaRecoveredForSession(ctx, r, sess, mm) }) {
				continue
			}
			snap.AddSession(canonMachine, sess, ch, mm)
		}
	}
	for _, lim := range limits {
		l := cmp.Or(lim.Launcher, lim.FallbackLauncher)
		ch, _, mm := info(lim.Machine, l, "")
		rec := slices.ContainsFunc(recsByMachine[canonical(lim.Machine)], func(r models.LauncherHealth) bool { return mc.QuotaRecoveredFor(ctx, r, lim) })
		snap.AddAccountLimit(lim.Machine, lim.Launcher, lim.FallbackLauncher, ch, lim.Scope, lim.Model, lim.Error, mm, lim.Reset, lim.At, rec)
	}
	return snap
}

func (qSnap *QuotaSnapshot) Target(ctx context.Context, mc *models.Component, machine, launcher, model, agent, fallbackScope string) QuotaTarget {
	launcher = strings.TrimSpace(launcher)
	if qSnap.Empty() || launcher == "" {
		return QuotaTarget{}
	}

	ch, _, mm := qSnap.CachedChannel(machine, launcher, agent, func() (string, proto.ChannelKind, bool) {
		c, k := mc.ResolveHealthChannel(ctx, machine, launcher)
		return c, k, mc.IsMultiModelQuotaLauncher(ctx, machine, launcher, agent)
	})
	scope, defModel := qSnap.CachedTarget(machine, launcher, func() (string, string) {
		return mc.LauncherQuotaScope(ctx, machine, launcher), mc.DefaultLauncherModel(ctx, machine, launcher)
	})
	model = cmp.Or(strings.TrimSpace(model), defModel)
	aliases := qSnap.CachedAliases(machine, launcher, model, func() []string { return mc.LauncherModelAliases(ctx, machine, launcher, model) })
	return NewQuotaTarget(machine, launcher, ch, cmp.Or(scope, fallbackScope), model, aliases, mm)
}

func (qSnap *QuotaSnapshot) LeaderTarget(ctx context.Context, mc *models.Component, fallback string, machine string, dirPick models.ModelPick, leader proto.Session) QuotaTarget {
	if qSnap.Empty() {
		return QuotaTarget{}
	}
	launcher := strings.TrimSpace(cmp.Or(dirPick.Launcher, leader.Launcher, fallback))
	model, agent, scope := dirPick.Model, dirPick.Runtime, ""
	if launcher == strings.TrimSpace(leader.Launcher) {
		model, agent, scope = cmp.Or(model, SessionModel(leader)), cmp.Or(agent, leader.Agent), leader.QuotaScope()
	}
	return qSnap.Target(ctx, mc, machine, launcher, model, agent, scope)
}

func (qSnap *QuotaSnapshot) CheckTask(ctx context.Context, mc *models.Component, machine, launcher, tier, model, runtime string, dirPick models.ModelPick, targetLauncher string) (bool, *assistantwire.SelfCheckAutopullQuotaLimitDetail) {
	// Autopull starts background routines. A declared guardrail is checked even when the health snapshot is empty;
	// this is the same source-bound decision the dispatcher uses, not a second quota policy.
	ctx = models.WithGuardrailWorkload(ctx, quotaroute.WorkloadBackgroundRoutine)
	if launcher == "" && strings.TrimSpace(tier) != "" {
		if cands := mc.TierCandidatesFor(ctx, tier); len(cands) > 0 {
			var earliest *assistantwire.SelfCheckAutopullQuotaLimitDetail
			targets := make([]QuotaTarget, 0, len(cands))
			for _, c := range cands {
				effective := cmp.Or(model, c.Model)
				if detail := autopullGuardrailBlock(ctx, mc, machine, c.Launcher, effective); detail != nil {
					earliest = PickEarliestQuotaDetail(earliest, detail)
					continue
				}
				if qSnap.Empty() {
					return false, nil
				}
				targets = append(targets, qSnap.Target(ctx, mc, machine, c.Launcher, effective, c.Runtime, ""))
			}
			if len(targets) == 0 {
				return true, earliest
			}
			if blocked, detail := qSnap.CheckCandidates(targets); blocked {
				return true, PickEarliestQuotaDetail(earliest, detail)
			}
			return false, nil
		}
	}

	if model == "" && (launcher == "" || launcher == dirPick.Launcher) {
		model = dirPick.Model
	}
	if target := cmp.Or(targetLauncher, launcher); target != "" {
		if detail := autopullGuardrailBlock(ctx, mc, machine, target, model); detail != nil {
			return true, detail
		}
	}
	if qSnap.Empty() {
		return false, nil
	}
	return qSnap.Check(qSnap.Target(ctx, mc, machine, cmp.Or(targetLauncher, launcher), model, runtime, ""))
}

// autopullGuardrailBlock reuses TaskGuardrailBlock and maps it to the existing silent quota-limit self-check
// detail. It never records a launcher health failure or pushes a notification card.
func autopullGuardrailBlock(ctx context.Context, mc *models.Component, machine, launcher, model string) *assistantwire.SelfCheckAutopullQuotaLimitDetail {
	pick := mc.TaskGuardrailBlock(ctx, machine, launcher, model)
	if pick == nil {
		return nil
	}
	return &assistantwire.SelfCheckAutopullQuotaLimitDetail{Launcher: launcher, Model: model, ResetAt: pick.GuardrailRetryAt()}
}
