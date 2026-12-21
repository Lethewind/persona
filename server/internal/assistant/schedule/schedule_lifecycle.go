package schedule

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Run history is newest first. Never feed an old reader a receipt as a green
// check, or an unfamiliar status it would draw as a failure. The complete list
// is necessary only while a row cannot be represented in the old vocabulary.
func historyResponse(runs []ScheduleRun) map[string]any {
	final := make([]ScheduleRun, 0, len(runs))
	for i := range runs {
		runs[i].Of, runs[i].WatchExtendedUntil = time.Time{}, time.Time{}
		runs[i].StreakDeferred = false
		if !runs[i].Phase.Unresolved() && !runs[i].DeliveryUnknown {
			final = append(final, runs[i])
		}
	}
	body := map[string]any{"runs": final}
	if len(final) != len(runs) {
		body["run_states"] = runs
	}
	return body
}

// The direct Run now and non-dispatch retry paths also need a restartable
// observation. This record is born claimed with its run ID, never sendable.
func (c *Component) keepRunWatch(t Task, run ScheduleRun, m assistantwire.Device, d *scheduledDispatchTracker) {
	w := NewScheduledDispatchWait(t, run.Due, run.Of, run.At)
	w.ID, w.Claim = "watch_"+run.ID, randomHex(16)
	w.Dispatch.SetWatching(run, m.Name, t.promptRunID, t.QuietOK, t.StateRunKey, t.StateNote.Rev())
	w.Dispatch.BaselineTurnErrorHash = d.baseline.PreviousTurnErrorHash()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.PersistScheduledDispatches(ctx, []DelayedWait{w}); err != nil {
		c.host.Logf("save scheduled watch %s: %v", run.ID, err)
		return
	}
	d.waitID, d.token = w.ID, w.Claim
}

// Only the exact injected input can settle an attempt. A later message or
// another scheduled turn in this same conversation is not that input.
func runInput(items []proto.Item) string {
	if len(items) == 0 {
		return ""
	}
	it := items[0]
	if it.Role != "user" || it.Kind != proto.KindText || it.Queued || it.From != "" || it.ClientMsgID != "" {
		return ""
	}
	src := prompts.ItemSource(it)
	if src == nil || (src.Kind != proto.SourcePatrol && src.Kind != proto.SourceFollowup) {
		return ""
	}
	for _, next := range items[1:] {
		if next.Role == "user" && (next.Kind == proto.KindText || next.Kind == proto.KindImage && !schedulewatch.IsToolResultMedia(next)) {
			return ""
		}
	}
	return src.ScheduleRunID
}

// A recurring prompt also carries its unique state key. Some older nodes
// return a source without a run ID even when the prompt kept that key.
func matchesRun(items []proto.Item, r ScheduleRun, key string) bool {
	if id := runInput(items); id != "" {
		return id == r.ID
	}
	if key == "" || len(items) == 0 || items[0].Queued || items[0].From != "" || items[0].ClientMsgID != "" {
		return false
	}
	src := prompts.ItemSource(items[0])
	return src != nil && src.ScheduleRunID == "" && runKeyIn(items[0]) == key && currentTaskStateRun(items, key)
}

func (c *Component) runSucceeded(ctx context.Context, run ScheduleRun, s proto.Session, key string) ([]proto.Item, bool) {
	items, ok := c.host.LastTurnItems(ctx, run.MachineID, run.SessionID)
	if !ok || s.TurnError != "" || turnAPIError(items) != "" || !closedRun(s, items) {
		return nil, false
	}
	native := matchesRun(items, run, key) && runOutput(items)
	mergedCurrent := key != "" && currentRunSuccessOutput(items, key)
	if !(native || mergedCurrent) || !c.stillEnded(ctx, run.MachineID, run.SessionID, items) {
		return nil, false
	}
	return items, true
}

func (c *Component) markRunWorking(ctx context.Context, run ScheduleRun, key string) bool {
	items, read := c.host.LastTurnItems(ctx, run.MachineID, run.SessionID)
	if !read || !matchesRun(items, run, key) {
		return false
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	i := slices.IndexFunc(sc.Runs, func(r ScheduleRun) bool { return r.ID == run.ID })
	if i < 0 || sc.Runs[i].Phase != assistantwire.ScheduleAccepted {
		sc.Mu.Unlock()
		return false
	}
	sc.Runs[i].Phase = assistantwire.ScheduleRunning
	if j := sc.IndexLocked(run.RefID); j >= 0 && sc.Tasks[j].StatusRun.Equal(run.Of) && sc.Tasks[j].LastPhase == assistantwire.ScheduleAccepted {
		sc.Tasks[j].LastPhase = assistantwire.ScheduleRunning
	}
	if err := c.saveRunStateLocked(sc); err != nil {
		c.host.Logf("save scheduled execution %s: %v", run.ID, err)
	}
	sc.Mu.Unlock()
	c.host.SnapshotOld()
	c.BroadcastSchedule()
	return true
}

func (c *Component) saveRunStateLocked(sc *Schedule) error {
	// The production store can publish a run and its task summary together.
	if cas, ok := c.host.Store().(settingBatchRevisionCAS); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return c.saveTasksAndRunsCASLocked(ctx, sc, cas, sc.Tasks, nil, true)
	}
	err := c.SaveLocked(sc, sc.Tasks)
	if c.host.Store() != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if e := c.saveRunsLocked(ctx, sc); e != nil && err == nil {
			err = e
		}
	}
	return err
}

// A watch may return for an input request, a stop or a short idle period.
// Require a closed turn and actual output, and never count a report file,
// narration, or the mere absence of an API error as success.
func closedRun(s proto.Session, items []proto.Item) bool {
	if s.Status == proto.StatusOffline || s.Status == proto.StatusInterrupted || s.State == proto.StateNeedsYou ||
		s.BackgroundWorking || schedulewatch.RunBackground(items, 0) > 0 || schedulewatch.ConcreteUserWait(s) || schedulewatch.SessionInProgress(s) {
		return false
	}
	if key, _ := transcript.LastTurnEndForSession(s, items); key == "" {
		return false
	}
	for _, it := range items {
		if it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice {
			return false
		}
	}
	return true
}

func runOutput(items []proto.Item) bool {
	return slices.ContainsFunc(items, func(it proto.Item) bool {
		if it.Role != "assistant" || it.Narration {
			return false
		}
		if it.Kind == proto.KindToolUse || it.Kind == proto.KindImage {
			return true
		}
		return it.Kind == proto.KindText && !it.IsError && it.ModelRefusal == nil &&
			strings.TrimSpace(it.Text) != "" && !(it.FullSize == 0 && transcript.ReplyPlaceholder(it.Text))
	})
}

// recoveredRunSuccess applies the same postconditions as the live watcher before a receipt-only recovery can mark
// success. Ordinary one-off receipts have no extra obligation; page and state-bearing runs must prove their writes.
func (c *Component) recoveredRunSuccess(ctx context.Context, run ScheduleRun, items []proto.Item) bool {
	key := ""
	for _, it := range items {
		if key = runKeyIn(it); key != "" {
			break
		}
	}
	c.sched.Mu.Lock()
	i := c.sched.IndexLocked(run.RefID)
	if i < 0 {
		c.sched.Mu.Unlock()
		// Upstream recovers ordinary one-off receipts even after their task left the list. A recurring/page run carries
		// a state key and cannot use that exception to bypass its missing postcondition evidence.
		return key == ""
	}
	task := c.sched.Tasks[i]
	c.sched.Mu.Unlock()
	task.StateRunKey = key
	if task.PageID != "" {
		lastLog := ""
		if c.pageRoutineRunEvidenceStatus(ctx, task, run, &lastLog) != "current" {
			return false
		}
	}
	if task.StateRunKey != "" {
		// A missing same-revision draft, a save error, or a newer staged snapshot leaves the run unconfirmed.
		// An externally advanced revision remains the existing explicit exception in FinishTaskState.
		if err := c.FinishTaskState(ctx, task, run); err != nil {
			return false
		}
	}
	return true
}

// ReconcileRun is driven by turn-end events, including an end first seen on
// reconnect. There is no timer and no dispatch, retry, grant or draft replay.
func (c *Component) ReconcileRun(ctx context.Context, machine, sid string) {
	sc := &c.sched
	sc.Mu.Lock()
	candidates := make([]ScheduleRun, 0)
	for _, r := range sc.Runs {
		if r.Phase != assistantwire.ScheduleUnconfirmed || r.ID == "" || sid == "" || machine == "" {
			continue
		}
		if r.DeliveryUnknown {
			// A recovered provider retry still refers to the earlier failed
			// attempt. Its transcript cannot confirm that the retry ran.
			if r.SessionID != "" {
				continue
			}
			r.MachineID, r.SessionID = r.OriginMachineID, r.OriginSessionID
		}
		if r.MachineID == machine && r.SessionID == sid {
			candidates = append(candidates, r)
		}
	}
	sc.Mu.Unlock()
	if len(candidates) == 0 {
		return
	}
	// Another input can already be busy or waiting when the original turn ends.
	// Only current results depend on the live session's state.
	var id string
	defer func() { c.reconcileReceiptHistory(ctx, candidates, id, false) }()
	s, ok := c.ownSession(ctx, machine, sid)
	if !ok {
		return
	}
	items, read := c.host.LastTurnItems(ctx, machine, sid)
	if !read || !closedRun(s, items) {
		return
	}
	id = runInput(items)
	for _, r := range candidates {
		if r.ID != id {
			continue
		}
		text := s.TurnError
		if text == "" {
			text = turnAPIError(items)
		}
		if !c.stillEnded(ctx, machine, sid, items) {
			return
		}
		r.DeliveryUnknown = false // the exact injected prompt and its end prove delivery
		switch {
		case text != "":
			r.Phase = assistantwire.ScheduleFailed
			c.UpdateRun(r, RunFailed, textfmt.Clip(textfmt.OneLine(text), 300), true)
		case runOutput(items):
			if !c.recoveredRunSuccess(ctx, r, items) {
				return
			}
			r.Phase = assistantwire.ScheduleSucceeded
			c.UpdateRun(r, RunOK, "", true)
		}
		return
	}
}
