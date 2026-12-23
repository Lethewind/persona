package briefingadapt

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/todohandoff"
	"github.com/nwverse/persona/server/internal/entityref"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// The fixed part of the morning and evening routines (docs/extensions/bots.md "Morning and evening briefings"): with a
// task's `facts` on, Persona works out what waits for the owner, what happened in the last Window and what is to be
// verified when the run starts, once. The Lark card, the push text and the facts the model is given all come from that
// one computation, so their numbers agree; the model only writes a sentence or two on top.

const (
	// Window is how far back "overnight" looks from the start of the run.
	Window = 12 * time.Hour
	// RowsMax is the most rows one section lists; the rest are counted ("and N more").
	RowsMax = 10
	// ModelRows is the most rows of a list the model is given (the counts still say how many there are).
	ModelRows = 30
	// ProgressMax is the most tasks "in progress" lists.
	ProgressMax = 8
	// FollowingMax is the most Inbox matters in each model-only follow-up list.
	FollowingMax = 5
	// Keep is how long after its start the facts of a run are still said: the turn of a routine takes minutes, and a
	// message the owner sends into its conversation hours later is no briefing.
	Keep = 3 * time.Hour
	// Grace is how long (minutes) after the morning briefing's time the acceptance reminders wait when that briefing
	// lists the tasks to verify itself: if it has not gone out by then they are sent one by one as before.
	Grace = 60

	// Inbox follow-up states (matching internal/assistant/inbox_follow.go).
	inboxNowWaiting     = "waiting"
	inboxNowCheckDue    = "check_due"
	inboxNowFollowUpAsk = "follow_up_ask"
)

// FleetWait is how many seconds a run waits for the pending cards to be read after a restart (FleetUp) before it works
// out its facts without them.
var FleetWait = 20

// setupTimeout bounds optional setup-suggestion computation so a slow lookup degrades
// to skipping setup suggestions instead of exhausting the briefing dispatch context.
var setupTimeout = 10 * time.Second

func (r *Runner) FactsAt(ctx context.Context, now time.Time, self string) *modapi.BriefSnapshot {
	facts, truncated := r.snapshotAt(ctx, now, self)
	if call := r.resolve(ctx); call != nil {
		if _, err := call.prepare(ctx, facts, false, truncated); err != nil {
			r.logf("briefing: preview: %v", err)
		}
	}
	return facts
}

func (r *Runner) snapshotAt(ctx context.Context, now time.Time, self string) (*modapi.BriefSnapshot, bool) {
	if r.source == nil {
		return &modapi.BriefSnapshot{At: now, Loc: time.UTC, Changed: map[string]string{}, Asks: map[string]modapi.BriefAsk{}}, false
	}
	read := r.source.read(ctx, now, self)
	facts := &read.snapshot
	if read.truncated {
		facts.SourceSync = append(slices.Clone(facts.SourceSync), incomplete(facts.Lang))
	}
	facts.InboxWaiting = modelFollows(read.waiting, facts.Lang)
	facts.InboxDue = modelFollows(read.due, facts.Lang)
	if self == "evening" {
		facts.Day = r.Day(ctx, now, facts.Loc)
	}
	return facts, read.truncated
}

func incomplete(lang string) string {
	return i18n.T(i18n.Lang(lang), "assistant-conversation_topics.incomplete")
}

func modelFollows(section factRows[modapi.BriefFollow], lang string) []modapi.BriefFollow {
	rows := section.rows
	if more := section.total - len(rows); more > 0 && len(rows) > 0 {
		rows = slices.Clone(rows)
		last := &rows[len(rows)-1]
		tail := "\n  " + i18n.T(i18n.Lang(lang), "assistant-feishu_cards.board_more", i18n.Args{"count": more})
		switch {
		case last.Next != "":
			last.Next += tail
		case last.Who != "":
			last.Who += tail
		default:
			last.Title += tail
		}
	}
	return rows
}

func (r *Runner) waitForFleet(ctx context.Context) {
	for remaining := FleetWait; r.source != nil && remaining > 0 && !r.source.fleetReady(); remaining-- {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (r *Runner) Prepare(ctx context.Context, task modapi.BriefTaskInfo, now time.Time, skip func() bool) (string, bool, bool) {
	call := r.resolve(ctx)
	if call == nil {
		return "", false, false
	}
	if task.Report && !task.Facts {
		text, prepared := r.startReport(ctx, call, task, now)
		return text, false, prepared
	}
	if run := r.ofTask(task.ID); run != nil && !run.FallbackOnly && run.Facts.At.Equal(now) {
		return r.ModelText(run.Facts), false, true
	}
	r.waitForFleet(ctx)
	f, truncated := r.snapshotAt(ctx, now, task.ID)
	run := &modapi.BriefRun{Facts: f, Label: task.Label, FallbackLabel: task.FallbackLabel}
	f.Contributions = task.Contributions
	if r.tasks != nil && ctx.Err() == nil {
		// The week's block is marked told when the run ends normally (Reached).
		setupCtx, cancel := context.WithTimeout(ctx, setupTimeout)
		setup := r.tasks.SetupFor(setupCtx, now, f.Loc, f.Lang, f.Web)
		if setupCtx.Err() != nil {
			r.logf("briefing: setup suggestions skipped: %v", setupCtx.Err())
			f.Setup = nil
		} else {
			f.Setup = setup
		}
		cancel()
	}
	decision, err := call.prepare(ctx, f, false, truncated)
	if err != nil {
		r.logf("briefing: prepare facts: %v", err)
		return "", false, false
	}
	if r.tasks != nil {
		if skip != nil && decision.Quiet && ctx.Err() == nil {
			open, done := r.tasks.TaskBriefDigest(ctx, now, f.Loc, false)
			if len(open) == 0 && len(done) == 0 && ctx.Err() == nil && skip() {
				return "", true, false
			}
		}
		// What the briefs say since the last briefing, told once: only a real run moves the mark, not a look at the facts.
		f.Briefs, f.BriefsDone = r.tasks.TaskBriefDigest(ctx, now, f.Loc, decision.Checkpoint && ctx.Err() == nil)
	}
	r.SetTaskRun(task.ID, run)
	return r.ModelText(f), false, true
}

// Sent: the run of task id went into conversation session; its facts are said when that conversation's turn ends, and
// are written into the conversation as a `brief` item at once (feed.go), whether or not a Lark card follows. The retry
// of a run that failed (retried) adds no item: the conversation has the first one, and the retry's facts are the card's
// and the model's.
func (r *Runner) Sent(scheduled modapi.BriefScheduleRun) {
	run := r.attach(scheduled)
	if run == nil {
		return
	}
	if !scheduled.Retried && !run.FallbackOnly {
		r.writeFeed(context.Background(), scheduled, run.Label, "", run.Facts, "feed_brief_run_")
	}
}

func (r *Runner) stripContext(s string) string {
	if r.prompts != nil {
		return r.prompts.StripContext(s)
	}
	return s
}

// Grace is the minutes remindAcceptance waits after briefingClock (start, in minutes of the day) on the day of local:
// Grace when the morning routine has facts on, is due that day and its card can go out (the Lark bot is on with its
// pushes), else none; never past the end of the day.
func (r *Runner) Grace(ctx context.Context, local time.Time, start int) int {
	if r.tasks == nil || r.schedule == nil || !r.tasks.FeishuPushesOn(ctx) {
		return 0
	}
	day := int(local.Weekday()) // the weekdays of a task are 1 = Monday … 7 = Sunday
	if day == 0 {
		day = 7
	}
	if !r.schedule.MorningFactsDue(ctx, day) {
		return 0
	}
	return max(0, min(Grace, 24*60-1-start))
}

// ModelText is the facts as the model is given them (prompts assistant/routine_facts): the card's rows plus the
// model-only follow-ups, briefs and optional day recap.
func (r *Runner) ModelText(f *modapi.BriefSnapshot) string {
	if f == nil || r.prompts == nil {
		return ""
	}
	b := modapi.BriefFacts{
		Language:       f.Lang,
		TopicProgress:  r.topicProgressLines(f.Lang, f.TopicProgress),
		Hours:          int(Window / time.Hour),
		WaitingTotal:   len(f.Waiting),
		DoneTotal:      f.DoneTotal,
		FailedTotal:    f.FailedTotal,
		AcceptTotal:    len(f.Accept),
		LaterTotal:     f.LaterTotal,
		WaitingUnknown: f.WaitingUnknown,
		Card:           f.Card,
	}
	for index, row := range first(f.Waiting, f.WaitingRows) {
		b.Waiting = append(b.Waiting, r.prompts.BoardRowPlain(f.Lang, index+1, row))
	}
	for _, d := range f.Done {
		b.Done = append(b.Done, clip(oneLine(d.Title), 60))
	}
	for _, x := range f.Failed {
		b.Failed = append(b.Failed, modapi.BriefFailed{Title: clip(oneLine(x.Title), 60), Why: x.Why, Run: x.Kind == "routine", Skipped: x.Skipped})
	}
	b.NorthStar = f.NorthStarLines
	b.ConfirmationSummary = r.confirmationSummary(f.Lang, f.Confirmations)
	b.Confirmations = f.ConfirmationLines
	b.ProgressTotal, b.Leaders = f.ProgressTotal, f.Leaders
	b.Directions, b.DisabledRoutines = f.Directions, f.DisabledRoutines
	b.InboxWaiting, b.InboxDue = f.InboxWaiting, f.InboxDue
	b.Briefs = r.projectBriefTasksForHuman(f.Briefs)
	b.BriefsDone = r.projectBriefTasksForHuman(f.BriefsDone)
	b.Day = f.Day
	b.Setup = f.Setup.Lines()
	b.Captures = f.Captures
	if len(f.DeferredSupervision) > 0 {
		b.DeferredSupervisionHeading = r.prompts.Translate(f.Lang, "assistant-briefing.supervision_deferred", nil)
		for _, row := range f.DeferredSupervision {
			b.DeferredSupervision = append(b.DeferredSupervision, row.Title+" — "+row.Reason)
		}
	}
	for _, p := range f.Progress {
		b.Progress = append(b.Progress, modapi.BriefProgress{Title: clip(oneLine(p.Title), 60), Stage: p.Stage})
	}
	for index, row := range first(f.Accept, f.AcceptRows) {
		b.Accept = append(b.Accept, modapi.BriefAccept{Line: r.prompts.BoardRowPlain(f.Lang, index+1, row), Changed: f.Changed[row.ID]})
	}
	text := r.prompts.RenderBriefFacts(b)
	if len(f.SourceSync) != 0 {
		text += "\n" + incomplete(f.Lang)
	}
	return text
}

// ProjectHandoffForHuman formats a sub-agent or stage report for human-facing briefings while
// keeping raw machine evidence/IDs out and logging anonymous internal-key leak counts when detected.
func (r *Runner) ProjectHandoffForHuman(summary string, evidence []string, refs []entityref.Ref) (string, int) {
	human, leaks := todohandoff.ProjectReportForHuman(summary, evidence, refs)
	if leaks > 0 && r != nil && r.logf != nil {
		r.logf("briefing: visiblewrite handoff internal_key_leaks=%d", leaks)
	}
	return human, leaks
}

func (r *Runner) projectBriefTasksForHuman(tasks []modapi.BriefTask) []modapi.BriefTask {
	if len(tasks) == 0 {
		return tasks
	}
	var out []modapi.BriefTask
	totalLeaks := 0
	for i, t := range tasks {
		words, wLeaks := todohandoff.ProjectBriefWordsForHuman(t.Words)
		nowText, nLeaks := todohandoff.ProjectBriefLineForHuman(t.Now)
		totalLeaks += wLeaks + nLeaks
		if words != t.Words || nowText != t.Now {
			if out == nil {
				out = slices.Clone(tasks)
			}
			out[i].Words = words
			out[i].Now = nowText
		}
	}
	if totalLeaks > 0 && r != nil && r.logf != nil {
		r.logf("briefing: visiblewrite handoff internal_key_leaks=%d", totalLeaks)
	}
	if out != nil {
		return out
	}
	return tasks
}

func (r *Runner) confirmationSummary(lang string, c modapi.BriefConfirmations) string {
	if r.prompts == nil {
		return c.Summary
	}
	if c.Unknown {
		return r.prompts.Translate(lang, "assistant-confirmations.unknown", nil)
	}
	return r.prompts.Translate(lang, "assistant-confirmations.summary", map[string]any{"user": c.UserNotified, "auto": c.AutoAuthorized})
}

// CountsIn is the counts the push and the chat list say, in lang: "waiting for you 3 · not through 1 · to verify 2".
func (r *Runner) CountsIn(f *modapi.BriefSnapshot, lang string) string {
	if f == nil || r.prompts == nil {
		return ""
	}
	var parts []string
	counts := map[string]int{"waiting": len(f.Waiting), "failed": f.FailedTotal, "done": f.DoneTotal,
		"accept": len(f.Accept), "later": f.LaterTotal, "topics": len(f.TopicProgress)}
	for _, section := range f.SummarySections {
		switch section {
		case "incomplete":
			parts = append(parts, incomplete(lang))
		case "waiting_unknown":
			parts = append(parts, r.prompts.Translate(lang, "assistant-briefing.waiting_unknown", nil))
		case "none":
			parts = append(parts, r.prompts.Translate(lang, "assistant-briefing.count_none", nil))
		default:
			if count := counts[section]; count > 0 {
				parts = append(parts, r.prompts.Translate(lang, "assistant-briefing.count_"+section, map[string]any{"n": count}))
			}
		}
	}
	return strings.Join(parts, r.prompts.Translate(lang, "assistant-briefing.count_sep", nil))
}

// ClaimPush reports the counts, the receipt for the hub callback and whether
// the caller must suppress even an ordinary completion push for this turn.
func (r *Runner) ClaimPush(session, lang string, report bool) (counts, receipt string, suppress bool) {
	if r == nil || !report {
		return "", "", false
	}
	run, duplicate := r.book.takePush(session)
	if run == nil {
		return "", "", duplicate
	}
	key := r.admit("push", run.occurrence)
	if key == "" {
		return "", "", true
	}
	if r.delivery.listed != nil {
		r.delivery.listed(run.Facts)
	}
	return r.CountsIn(run.Facts, lang), key, false
}

// Reached: the turn of the routine run that conversation session is on ended normally (watchScheduledRun). Its `brief`
// item, written when the run was sent, is in the conversation with the week's setup block, and the model was given the
// block's lines: the block is told (setupTold).
func (r *Runner) Reached(session string) {
	if run := r.of(session); run != nil && r.tasks != nil {
		r.tasks.SetupTold(run.Facts.Setup, run.Facts.At)
	}
}

// ---- pure text and calendar helpers (matching internal/textfmt and assistant/today.go) ----

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i] + "…"
		}
		count++
	}
	if utf8.RuneCountInString(s) > n {
		return string([]rune(s)[:n]) + "…"
	}
	return s
}

func dateStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	y, m, d := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if t.Year() != y || t.Month() != m || t.Day() != d {
		_, end := t.ZoneBounds()
		if !end.IsZero() {
			return end.In(loc)
		}
	}
	return t
}
