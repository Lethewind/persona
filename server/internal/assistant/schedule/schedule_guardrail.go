package schedule

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
)

// taskGuardrailBlock checks the resolved execution for this run. Scheduled work is a background routine unless a
// person pressed Run now; the interactive class keeps its soft exemption. Only a guardrail block is returned here,
// never an ordinary usage-window exhaustion, which the existing quota paths already handle.
func (c *Component) taskGuardrailBlock(ctx context.Context, t Task, model taskRunModel, manual bool) *models.TierPick {
	binding := model.effective
	launcher := strings.TrimPrefix(strings.TrimSpace(binding.Provider), "launcher.")
	if launcher == "" {
		return nil
	}
	workload := quotaroute.WorkloadBackgroundRoutine
	if manual {
		workload = quotaroute.WorkloadInteractiveMain
	}
	ctx = models.WithGuardrailWorkload(ctx, workload)
	return c.host.Models().TaskGuardrailBlock(ctx, c.TaskMachine(ctx, t), launcher, binding.Model)
}

// guardrailSkippedRun marks an intentional condition skip. ConditionSkipped keeps it out of failure streaks and
// failure alert cards; the run never reached a launcher, so there is no health effect to undo.
func guardrailSkippedRun(run ScheduleRun, note string) ScheduleRun {
	run.Status, run.Error, run.ConditionSkipped = RunSkipped, note, true
	return run
}

func (c *Component) skipGuardrailRun(run ScheduleRun, note string) {
	c.RecordRun(guardrailSkippedRun(run, note))
}

// rearmGuardrailOneOff restores a one-off that planDue disabled before dispatch. It reports whether t was the
// matching one-off.
func rearmGuardrailOneOff(t *Task, until time.Time) bool {
	if t.Repeat != RepeatOnce {
		return false
	}
	t.Enabled = true
	t.At = until.UTC()
	return true
}

// holdGuardrailOneOff re-arms a one-off follow-up at the bounded guardrail recheck time. planDue disables a one-off
// before dispatching it, so holding after the fact must restore Enabled and At in the same schedule write. The
// occurrence is not consumed as a failure or a skip.
func (c *Component) holdGuardrailOneOff(ctx context.Context, t Task, until time.Time) error {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return err
	}
	tasks := slices.Clone(sc.Tasks)
	found := false
	for i := range tasks {
		if tasks[i].ID != t.ID {
			continue
		}
		if !tasks[i].Enabled && tasks[i].At.Equal(t.At) && rearmGuardrailOneOff(&tasks[i], until) {
			found = true
		}
		break
	}
	if !found {
		sc.Mu.Unlock()
		return nil
	}
	err = c.SaveLocked(sc, tasks)
	sc.Mu.Unlock()
	if err == nil {
		c.host.Logf("task %s: quota guardrail held a one-off follow-up until %s", t.ID, until.UTC().Format(time.RFC3339))
		c.BroadcastSchedule()
	}
	return err
}
