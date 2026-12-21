package schedule

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	conclusionRelayMax = scheduledrun.ConclusionRelayMax
	cardRoutineDone    = scheduledrun.CardRoutineDone
)

// ConclusionRelayHost reads schedule conclusion relay settings and builds conversation links beyond Host.
type ConclusionRelayHost interface {
	ScheduleConclusionRelay(ctx context.Context) (policy string, stored *bool)
	ConversationLink(ctx context.Context, machine, sid string) (label, web string)
	KeepConclusionLater(to, src, title, text, onceID string) (int, bool)
}

// MainBackgroundDetachHost reports whether assistant.main_background_to_notifications is enabled (default false).
type MainBackgroundDetachHost interface {
	MainBackgroundToNotifications(ctx context.Context) bool
}

func (c *Component) relayConclusion(ctx context.Context, t Task, run ScheduleRun, machine string, sess proto.Session, failure string) bool {
	return c.relayConclusionVerified(ctx, t, run, machine, sess, failure, nil, true, false)
}

const (
	persistedRunMissing = iota
	persistedRunMatch
	persistedRunSuperseded
)

func (c *Component) persistedRunOutcome(ctx context.Context, run ScheduleRun, wantQuiet bool) int {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return persistedRunMissing
	}
	defer sc.Mu.Unlock()
	src := sc.persistedRuns
	if c.host.Store() == nil {
		src = sc.Runs
	}
	idx := slices.IndexFunc(src, func(x ScheduleRun) bool { return x.ID == run.ID })
	if idx < 0 {
		return persistedRunMissing
	}
	x := src[idx]
	if x.Status == RunOK && x.Phase == assistantwire.ScheduleSucceeded && x.Quiet == wantQuiet {
		return persistedRunMatch
	}
	// An unresolved row is not a competing terminal outcome; keep the watch retryable (R9-08).
	if x.Phase.Unresolved() {
		return persistedRunMissing
	}
	return persistedRunSuperseded
}

func (c *Component) exclusiveRun(items []proto.Item, run ScheduleRun, key string) bool {
	return scheduledrun.ExclusiveRunProvenance(items, run.ID, key, func(it []proto.Item) bool { return matchesRun(it, run, key) }, schedulewatch.IsToolResultMedia)
}

func (c *Component) evaluateDetachedConclusion(ctx context.Context, t Task, run ScheduleRun, machine string, sess proto.Session, verifiedItems []proto.Item, main string, known bool) scheduledrun.DetachedEval {
	items, itemsOK := verifiedItems, len(verifiedItems) > 0
	if !itemsOK {
		items, itemsOK = c.host.LastTurnItems(ctx, machine, run.SessionID)
	}
	var cur proto.Session
	var curOK bool
	if itemsOK && quietRunSession(sess) {
		cur, curOK = c.host.Session(ctx, machine, run.SessionID)
	}
	targetsMain := !known || main == "" || t.SessionID == main || run.SessionID == main ||
		(run.NoticeOriginSet && run.NoticeOrigin.SessionID == main) || run.OriginSessionID == main
	hasVeto := scheduledrun.HasDetachedConclusionVeto(items, turnAPIError(items) != "", personaTool, LaunchedIn, schedulewatch.IsToolResultMedia)
	return scheduledrun.EvaluateDetachedConclusion(
		items, itemsOK, itemsOK && scheduledrun.SessionFresh(sess, cur, curOK, quietRunSession), c.exclusiveRun(items, run, t.StateRunKey), hasVeto,
		run.Push == PushAsked && t.Push == PushAsked, t.Facts || t.Report || run.Briefing, run.Manual, targetsMain,
		TurnDurationKind, schedulewatch.IsToolResultMedia,
	)
}

func (c *Component) prepareDetachedConclusionSummary(ctx context.Context, t Task, run ScheduleRun, machine string, sess proto.Session, verifiedItems []proto.Item) (string, bool) {
	dh, ok := c.host.(MainBackgroundDetachHost)
	if t.PageID != "" || run.ID == "" || run.SessionID == "" || c.host.Store() == nil || !ok || !dh.MainBackgroundToNotifications(ctx) {
		return "", false
	}
	main, known := c.host.KnownMain(ctx)
	ev := c.evaluateDetachedConclusion(ctx, t, run, machine, sess, verifiedItems, main, known)
	return ev.Clipped(), ev.Eligible()
}

func (c *Component) relayConclusionVerified(ctx context.Context, t Task, run ScheduleRun, machine string, sess proto.Session, failure string, verifiedItems []proto.Item, settlementPersisted, requireProvenance bool, failureCovered ...bool) bool {
	if t.PageID != "" || run.ID == "" || (run.SessionID == "" && failure == "") {
		return true
	}
	dh, hasDH := c.host.(MainBackgroundDetachHost)
	detached := hasDH && dh.MainBackgroundToNotifications(ctx)
	h, hasRelayHost := c.host.(ConclusionRelayHost)
	relayEnabled := false
	if hasRelayHost {
		policy, stored := h.ScheduleConclusionRelay(ctx)
		relayEnabled = autonomy.ScheduleConclusionRelaySetting(policy, stored)
	}
	if !relayEnabled && !(detached && failure == "") {
		return true
	}
	main, known := c.host.KnownMain(ctx)
	if failure == "" && known && main != "" && run.SessionID != "" && run.SessionID == main {
		return true
	}
	var rawConclusion string
	if failure == "" {
		if detached {
			ev := c.evaluateDetachedConclusion(ctx, t, run, machine, sess, verifiedItems, main, known)
			summaryPersisted := settlementPersisted && ev.Eligible() && !c.conclusions.Seen(run.ID) &&
				c.recordRunConclusionSummary(ctx, run, ev.Verified())
			if !relayEnabled {
				return !ev.Eligible() || !settlementPersisted || summaryPersisted
			}
			if ev.ShouldOmit(summaryPersisted) {
				c.conclusions.First(run.ID)
				return true
			}
			rawConclusion = ev.FallbackBody()
		} else if len(verifiedItems) > 0 {
			if c.exclusiveRun(verifiedItems, run, t.StateRunKey) {
				rawConclusion = scheduledrun.ConclusionText(verifiedItems, true, "")
			}
		} else {
			items, itemsOK := c.host.LastTurnItems(ctx, machine, run.SessionID)
			if requireProvenance {
				if itemsOK && c.exclusiveRun(items, run, t.StateRunKey) {
					rawConclusion = scheduledrun.ConclusionText(items, true, "")
				}
			} else {
				rawConclusion = scheduledrun.ConclusionText(items, itemsOK, sess.LastText)
			}
		}
	}
	if !hasRelayHost || !relayEnabled {
		return true
	}
	if !known {
		return false
	}
	if main == "" || run.SessionID == main {
		return true
	}
	if failure != "" {
		if slices.Contains(failureCovered, true) {
			if to, ok := c.host.ScheduleFailureTarget(ctx, t); ok && to == main {
				if c.host.Store() != nil {
					_ = c.syncRunConclusionRelayed(ctx, run, true)
				}
				return true
			}
		}
	}
	if run.ConclusionRelayed || c.syncRunConclusionRelayed(ctx, run, false) {
		return true
	}
	if !c.conclusions.First(run.ID) {
		if c.host.Store() != nil {
			return settlementPersisted && c.syncRunConclusionRelayed(ctx, run, true)
		}
		return true
	}
	l := c.host.Lang(ctx)
	var web string
	if run.SessionID != "" {
		_, web = h.ConversationLink(ctx, machine, run.SessionID)
	}
	title, src, text := scheduledrun.FormatConclusionRelay(l, t.LabelIn(l), t.ID, run.ID, failure, rawConclusion, machine, run.SessionID, web, cardScheduleFailed)
	if _, kept := h.KeepConclusionLater(main, src, title, text, src+":conclusion:"+run.ID); !kept {
		c.conclusions.Forget(run.ID)
		c.host.Logf("task %s run %s: its conclusion could not be kept for the main conversation", t.ID, run.ID)
		return false
	}
	markerSaved := true
	if c.host.Store() != nil {
		markerSaved = settlementPersisted && c.syncRunConclusionRelayed(ctx, run, true)
	}
	c.host.Publish(ctx)
	return markerSaved
}

// MarkConclusionRelayed durably marks a settled run's conclusion relayed after consumption from Later[main].
func (c *Component) MarkConclusionRelayed(ctx context.Context, runID string) bool {
	return runID == "" || c.host.Store() == nil || c.syncRunConclusionRelayed(ctx, ScheduleRun{ID: runID}, true)
}

func (c *Component) retryIncompleteWatch(
	ctx context.Context, t Task, run ScheduleRun, machine string, sess proto.Session,
	verifiedQuiet bool, quiet quietRunCall, verifiedItems []proto.Item,
	needSave, delivered bool, finishWatch func(),
) {
	done := scheduledrun.RetryBounded(ctx, cmp.Or(c.turnPoll, 2*time.Second), 30*time.Second, 5, func() bool {
		if needSave {
			if _, err := c.UpdateRunResultMissing(run, RunOK, "", true); err == nil {
				switch c.persistedRunOutcome(ctx, run, verifiedQuiet) {
				case persistedRunSuperseded:
					finishWatch()
					return true
				case persistedRunMatch:
					needSave = false
					c.applySavedRunSuccess(ctx, t, run, machine, sess, verifiedQuiet, quiet)
				}
			}
		}
		if !delivered && !verifiedQuiet {
			delivered = c.relayConclusionVerified(ctx, t, run, machine, sess, "", verifiedItems, !needSave, len(verifiedItems) == 0)
		}
		if !needSave && delivered {
			finishWatch()
			return true
		}
		return false
	})
	if !done && ctx.Err() == nil {
		c.host.Logf("schedule run %s retry exhausted (needSave=%v delivered=%v); durable watch retained", run.ID, needSave, delivered)
	}
}

func (c *Component) retryIncompleteFailureRelay(ctx context.Context, t Task, run ScheduleRun, machine string, sess proto.Session, failure string, finishWatch func()) {
	if scheduledrun.RetryBounded(ctx, cmp.Or(c.turnPoll, 2*time.Second), 30*time.Second, 5, func() bool {
		if c.relayConclusionVerified(ctx, t, run, machine, sess, failure, nil, true, false) {
			finishWatch()
			return true
		}
		return false
	}) {
		return
	}
	if ctx.Err() == nil {
		c.host.Logf("schedule failed run %s conclusion retry exhausted; durable watch retained", run.ID)
	}
}

func (c *Component) applySavedRunSuccess(ctx context.Context, t Task, run ScheduleRun, machine string, sess proto.Session, verifiedQuiet bool, quiet quietRunCall) {
	if t.PageID != "" {
		c.pageStatusChanged(t.PageID)
	}
	if t.Facts && c.briefing != nil {
		c.briefing.Reached(run.SessionID)
	}
	c.FinishScheduledTodo(ctx, t, run)
	if verifiedQuiet {
		c.RecordQuietRun(run, quiet, machine, sess)
	}
	if failureNoticeTracked(t, run) {
		if sess.SessionID != "" && sess.State != proto.StateNeedsYou {
			c.SettleFailureNoticeSuccess(ctx, t, run)
		} else {
			c.SettleFailureNoticeNeutral(t, run)
		}
	}
}

func runMatchesTerminal(x, run ScheduleRun) bool {
	terminal := isSettledSuccessRun(x) || (x.Status == RunFailed && (x.Phase == assistantwire.ScheduleFailed || x.Phase == ""))
	return x.ID == run.ID && terminal &&
		(run.RefID == "" || x.RefID == run.RefID) && (run.SessionID == "" || x.SessionID == run.SessionID)
}

func (c *Component) syncRunConclusionRelayed(ctx context.Context, run ScheduleRun, mark bool) bool {
	if c.host.Store() == nil {
		return false
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	defer sc.Mu.Unlock()
	match := func(x ScheduleRun) bool { return runMatchesTerminal(x, run) }
	p := slices.IndexFunc(sc.persistedRuns, match)
	if !mark || p < 0 || sc.persistedRuns[p].ConclusionRelayed {
		if mark && p >= 0 && sc.persistedRuns[p].ConclusionRelayed {
			if i := slices.IndexFunc(sc.Runs, match); i >= 0 {
				sc.Runs[i].ConclusionRelayed = true
			}
		}
		return p >= 0 && sc.persistedRuns[p].ConclusionRelayed
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.saveSingleRunPatchLocked(wctx, sc, match, func(r *ScheduleRun) { r.ConclusionRelayed = true }) == nil
}

func (c *Component) recordRunConclusionSummary(ctx context.Context, run ScheduleRun, raw string) bool {
	clipped := scheduledrun.ClipConclusionSummary(raw)
	if clipped == "" || c.host.Store() == nil {
		return false
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	match := func(x ScheduleRun) bool { return isSettledSuccessRun(x) && runMatchesTerminal(x, run) }
	verified := func() bool {
		defer sc.Mu.Unlock()
		p := slices.IndexFunc(sc.persistedRuns, match)
		if p < 0 {
			return false
		}
		if strings.TrimSpace(sc.persistedRuns[p].Summary) != "" && !sc.persistedRuns[p].CompletedAt.IsZero() {
			return sc.persistedRuns[p].Summary == clipped
		}
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = c.saveSingleRunPatchWithRunsLocked(wctx, sc, match, func(r *ScheduleRun, all []ScheduleRun) {
			if strings.TrimSpace(r.Summary) == "" {
				r.Summary = clipped
				// Advance CompletedAt monotonically on first summary publication so a late summary
				// added after a bare success never stays permanently behind routines_seen_at (R9-09).
				r.CompletedAt = scheduledrun.NextMonotonicTime(c.scheduleNow().UTC(), maxRunCompletedAt(all))
			} else if r.CompletedAt.IsZero() {
				r.CompletedAt = scheduledrun.NextMonotonicTime(c.scheduleNow().UTC(), maxRunCompletedAt(all))
			}
		})
		cancel()
		if err != nil {
			c.host.Logf("save schedule run conclusion summary: %v", err)
			return false
		}
		idx := slices.IndexFunc(sc.persistedRuns, match)
		return idx >= 0 && sc.persistedRuns[idx].Summary == clipped && !sc.persistedRuns[idx].CompletedAt.IsZero()
	}()
	if verified {
		c.BroadcastSchedule()
	}
	return verified
}
