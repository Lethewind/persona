package schedule

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Launcher fallback for scheduled runs (#30414, assistant.schedule_launcher_fallback, off by default and on under
// autonomous). A run that hit its launcher's usage limit, or that failed before it started, is run again once, at
// once, on the next launcher of its role: the task's tier, else the default collaboration role, in the role's order,
// leaving out the launcher that failed and any whose health says it cannot start now. The rerun goes into a new
// conversation for that round only: the task keeps its own conversation, launcher and grant for its next runs, so a
// task bound to a conversation on the failed launcher moves too, for one round. A rerun is a retry: it never falls
// back again and does not count toward the failure streak.
//
// When that rerun fails as well, or a task's runs fail twice in a row, the failure is escalated: the main
// conversation gets one quiet message (the kept relay, wake: false) and the Inbox a row. The failure notice the run
// already sent (its supervisor or lead conversation, schedule_failure_notices.go) still goes; the escalation is for
// the case where that conversation is the one that cannot answer, as a launcher out of quota cannot.
//
// A usage limit the conversation resumes from by itself (TurnErrorResumes) is left to it: a rerun elsewhere would
// do the round twice. Manual runs, briefings, dashboard routines and outcomes that are not confirmed are left out.

const (
	fallbackEscalatedKeep = 512
	fallbackErrorMax      = 600
)

// LauncherFallbackHost is what the fallback needs from the root. It is optional: a host without it never falls back.
type LauncherFallbackHost interface {
	// ScheduleLauncherFallback is the tier and the stored switch, for autonomy.ScheduleLauncherFallbackSetting.
	ScheduleLauncherFallback(ctx context.Context) (policy string, stored *bool)
	// FallbackLaunchers lists what tier ("" for the default collaboration role) can start on machine for a scheduled
	// conversation, in the role's order, without the launchers whose health says they cannot start now.
	FallbackLaunchers(ctx context.Context, tier, machine string) []assistantwire.ModelBinding
	// EscalateScheduleFailure adds the Inbox row for an escalated failure of the run in machine/session.
	EscalateScheduleFailure(ctx context.Context, machine, session, title, text string)
}

// fallbackBook remembers the runs already escalated, so each is escalated once, bounded like conclusionRelayBook.
type fallbackBook struct {
	mu    sync.Mutex
	sent  map[string]bool
	order []string
}

func (b *fallbackBook) first(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sent[id] {
		return false
	}
	if b.sent == nil {
		b.sent = map[string]bool{}
	}
	b.sent[id] = true
	b.order = append(b.order, id)
	if len(b.order) > fallbackEscalatedKeep {
		delete(b.sent, b.order[0])
		b.order = b.order[1:]
	}
	return true
}

// launcherFallbackHost is the host when the switch is in effect.
func (c *Component) launcherFallbackHost(ctx context.Context) (LauncherFallbackHost, bool) {
	h, ok := c.host.(LauncherFallbackHost)
	if !ok || !autonomy.ScheduleLauncherFallbackSetting(h.ScheduleLauncherFallback(ctx)) {
		return nil, false
	}
	return h, true
}

// fallBackOrEscalate handles a failed run of t on machine once its own failure path has recorded and told it.
// limited: the turn hit a usage limit its conversation does not resume from; a run that failed before it started
// passes true as well (failTaskRun). It reruns t on the next launcher when that applies (reran: the caller skips its
// own retry), else escalates a failed rerun or a second failure in a row (escalated). Either way the main conversation
// hears about this run from here, so the caller does not relay its conclusion as well (#30415).
func (c *Component) fallBackOrEscalate(ctx context.Context, t Task, run ScheduleRun, machine, text string, limited bool) (reran, escalated bool) {
	h, ok := c.launcherFallbackHost(ctx)
	if !ok || run.ID == "" || run.Manual || t.PageID != "" || t.PreparedBriefing || run.DeliveryUnknown {
		return false, false
	}
	if run.fallbackFrom != "" {
		c.escalateFailure(ctx, h, t, run, machine, text)
		return false, true
	}
	if limited && !run.Retried && c.fallbackRerun(ctx, h, t, run, machine) {
		return true, false
	}
	if !run.Retried && c.failuresInRow(ctx, t.ID, run.ID) == 2 {
		c.escalateFailure(ctx, h, t, run, machine, text)
		return false, true
	}
	return false, false
}

// fallbackRerun runs t again now on the next launcher of its role, in a new conversation for this round.
func (c *Component) fallbackRerun(ctx context.Context, h LauncherFallbackHost, t Task, run ScheduleRun, machine string) bool {
	if run.Execution == nil || run.Execution.Launcher == "" {
		return false
	}
	machine = cmp.Or(machine, run.Execution.MachineID) // a run refused before it started has no machine of its own
	if machine == "" {
		return false
	}
	failed := run.Execution.Launcher
	list := h.FallbackLaunchers(ctx, t.Tier, machine)
	i := slices.IndexFunc(list, func(b assistantwire.ModelBinding) bool {
		return strings.TrimPrefix(b.Provider, "launcher.") != failed
	})
	if i < 0 {
		c.host.Logf("task %s run %s: no other launcher of its role to fall back to from %s", t.ID, run.ID, failed)
		return false
	}
	rctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	cur, ok := c.RetryStillDue(rctx, t.ID, run)
	cancel()
	if !ok || c.host.IsStopping() {
		return true // the owner acted on the task meanwhile: nothing more runs for this failure
	}
	next := list[i]
	cur.fallback, cur.fallbackFrom = &next, failed
	c.host.Logf("task %s run %s failed on %s: running it once more on %s", t.ID, run.ID, failed, strings.TrimPrefix(next.Provider, "launcher."))
	c.sched.startInflight()
	defer c.sched.endInflight()
	if _, err := c.runTaskTracked(cur, time.Now(), time.Now(), false, true, &scheduledDispatchTracker{ctx: c.host.RunCtx(), failed: &run}); err != nil {
		c.host.Logf("task %s launcher fallback: %v", t.ID, err)
	}
	return true
}

// failuresInRow is how many of the task's counted runs in a row did not go through, the run id among them.
func (c *Component) failuresInRow(ctx context.Context, ref, id string) int {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return 0
	}
	runs := slices.Clone(sc.Runs)
	sc.Mu.Unlock()
	n, _, _, in := RunStreak(runs, ref, id)
	if !in {
		return 0
	}
	return n
}

// escalateFailure keeps one quiet message for the main conversation and adds an Inbox row, once per run.
func (c *Component) escalateFailure(ctx context.Context, h LauncherFallbackHost, t Task, run ScheduleRun, machine, text string) {
	if !c.escalated.first(run.ID) {
		return
	}
	lang := c.host.Lang(ctx)
	title := i18n.T(lang, "assistant-schedule.fallback_escalated", i18n.Args{"name": t.Label()})
	why := i18n.T(lang, "assistant-schedule.fallback_twice")
	if run.fallbackFrom != "" {
		why = i18n.T(lang, "assistant-schedule.fallback_rerun_failed", i18n.Args{"launcher": run.fallbackFrom})
	}
	body := i18n.T(lang, "assistant-schedule.fallback_escalated_text", i18n.Args{"title": title, "task": t.ID, "run": run.ID,
		"why": why, "error": textfmt.Clip(strings.TrimSpace(text), fallbackErrorMax)})
	if main, known := c.host.KnownMain(ctx); known && main != "" {
		if _, kept := c.host.KeepNoticeLater(main, cardScheduleFailed, title, body); !kept {
			c.host.Logf("task %s run %s: escalation not kept for the main conversation", t.ID, run.ID)
		}
	}
	h.EscalateScheduleFailure(ctx, machine, run.SessionID, title, body)
}

// FallbackLaunchers is what tier ("" for the default collaboration role) can start on machine for a scheduled
// conversation, in the role's order: the candidates the task's own conversation may start on (TaskTierCandidates),
// without those whose health says they cannot start now. The root's LauncherFallbackHost hands it on.
func (c *Component) FallbackLaunchers(ctx context.Context, tier, machine string) []assistantwire.ModelBinding {
	m := c.host.Models()
	profile, err := m.ActiveTiers(ctx)
	if err != nil || profile == nil {
		return nil
	}
	name := tier
	if name == "" {
		name = models.EffectiveDefaultRole(profile.Tiers, string(profile.DefaultRole))
	}
	own, ok := profile.LookupTier(name)
	if !ok {
		return nil
	}
	list, err := c.TaskTierCandidates(models.WithLauncherPurpose(ctx, "assistant"), own, machine, profile.Tiers[own].List(), false)
	if err != nil {
		return nil
	}
	var out []assistantwire.ModelBinding
	for _, cand := range list {
		if health, known := m.LauncherHealth(ctx, machine, cand.Launcher); known && health.Unusable() {
			continue
		}
		if _, unlisted := m.UnlistedGatewayCandidate(ctx, machine, cand.Launcher, cand.Model); unlisted {
			continue
		}
		out = append(out, assistantwire.ModelBinding{Provider: models.LauncherProvider(cand.Launcher), Model: cand.Model,
			Effort: cand.Effort, PermissionMode: cand.PermissionMode})
	}
	return out
}
