package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// What a finished task came to (#2820, docs/assistant/todos.md "Record conclusions on completion"). When a task the main conversation opened (its todo
// has an origin) is done, closed by the judge (done.go) or by the user, its agents' last replies are read and a model
// pulls out a one-line outcome, its links, the decisions made and the pitfalls hit. They go in the todo's decisions
// (source "outcome", once per completion) and in the timelines of the projects the agents worked in («to-do · <title>», in Chinese),
// where the next agent started for the project finds them (projectContext). A review that accepted the task gives its
// note and evidence too, and a line that only leads into tool calls is no reply (#25023). Without a model the outcome
// is the receipt's text, without decisions or pitfalls, and nothing usable writes none.

const (
	outcomeReadTimeout  = time.Minute      // reading the agents' last replies
	outcomeModelTimeout = 90 * time.Second // the model's answer
	outcomeWriteTimeout = 45 * time.Second // the decisions and the timelines, on a context of their own
	outcomeKeep         = 6 * time.Hour    // how long a completion is remembered as recorded (the store has it after)
	outcomeReplyMax     = 3000             // runes of each agent's last reply the model reads
	outcomeTextMax      = 120              // runes of the outcome line
	outcomeItemsMost    = 5                // decisions, and pitfalls, kept of one completion
	outcomeLinksMost    = 3
	outcomeLogLinks     = 2   // links on the timeline line
	outcomeLogMax       = 200 // runes of a timeline line (kb's oneLine cuts there)
)

// taskOutcome is what the model pulls out of a finished task's last replies (todo/outcome).
type taskOutcome struct {
	Outcome   string   `json:"outcome"`
	Links     []string `json:"links"`
	Decisions []struct {
		Question string `json:"question"`
		Choice   string `json:"choice"`
		Reason   string `json:"reason"`
	} `json:"decisions"`
	Pitfalls []string `json:"pitfalls"`
}

func (*taskOutcome) JSONOutputSchema() *ai.Schema { return models.TodoOutcomeSchema() }

// outcomeAgent is one of the task's agents as its outcome is written: where it worked and what it said last.
type outcomeAgent struct {
	MachineID, Machine, SessionID, Cwd, Text string
}

// outcomeKey names one completion of a todo: the decisions it writes carry it (their source_message), so a
// completion is recorded once, and a later one (reopened, done again) gets its own.
func outcomeKey(todoID string, doneAt time.Time) string {
	return "outcome:" + todoID + ":" + doneAt.UTC().Format(time.RFC3339Nano)
}

// completionOfDecision recognizes only the rows written by outcomeDecisions, not manual or extension outcome notes.
func completionOfDecision(d db.TodoDecisionRow) (time.Time, bool) {
	return visual.CompletionOfDecision(d)
}

func earlierPhase(t Todo, d db.TodoDecisionRow) (time.Time, bool) {
	return visual.EarlierPhase(t.DoneAt, d)
}

func earlierOutcomeSummary(t Todo, d db.TodoDecisionRow) (time.Time, bool) {
	at, earlier := earlierPhase(t, d)
	return at, earlier && strings.HasSuffix(d.SourceMessage, "#o")
}

// recordTaskOutcome writes what task t came to; doneAt is when it was marked done. t is the todo as it was then, with
// its agents. Nothing for a todo that is not a task (no origin), or one already recorded for this completion.
func (s *Service) recordTaskOutcome(t Todo, doneAt time.Time) {
	if t.Origin == "" {
		return
	}
	key := outcomeKey(t.ID, doneAt)
	now := time.Now()
	s.tasks.mu.Lock()
	if s.tasks.outcomes == nil {
		s.tasks.outcomes = map[string]time.Time{}
	}
	for k, at := range s.tasks.outcomes {
		if now.Sub(at) > outcomeKeep {
			delete(s.tasks.outcomes, k)
		}
	}
	if _, ok := s.tasks.outcomes[key]; ok {
		s.tasks.mu.Unlock()
		return
	}
	s.tasks.outcomes[key] = now
	s.tasks.mu.Unlock()
	rctx, cancel := context.WithTimeout(context.Background(), outcomeReadTimeout)
	defer cancel()
	if s.outcomeRecorded(rctx, t.ID, key) {
		return // another assistant on the same store got there first
	}
	all, unlinked := s.taskOutcomeAgents(rctx, t, true)
	agents := repliedAgents(all)
	closing := s.outcomeClose(t, doneAt)
	if len(agents) == 0 && closing.empty() {
		if len(unlinked) > 0 {
			recipient := cmp.Or(supervisorOf(t), t.Origin)
			machine := s.conversationMachine(rctx, recipient, "")
			s.logf("task %s: outcome: no agent reply to read: agy_unlinked %s", t.ID, s.agyUnlinkedDetail(rctx, t, unlinked, machine, recipient))
			return
		}
		s.logf("task %s: outcome: no agent reply to read", t.ID)
		return
	}
	// Where the outcome came from and where it goes: the newest agent that replied, else the newest still linked; the
	// timelines of the projects those that replied worked in, else of all of them.
	by, located := outcomeAgent{}, agents
	if len(located) == 0 {
		located = all
	}
	if len(located) > 0 {
		by = located[0]
	}
	mctx, mcancel := context.WithTimeout(context.Background(), outcomeModelTimeout)
	defer mcancel()
	out, err := s.pullOutcome(mctx, t, agents, closing)
	why := ""
	switch {
	case ai.IsPaused(err):
		why = "the model is paused"
	case err != nil:
		why = err.Error()
	}
	if err != nil {
		out = taskOutcome{Links: replyLinks(agents)}
	}
	out = tidyOutcome(out)
	if out.Outcome == "" {
		// The fallback is logged every time, a paused model too, so a wrong conclusion can be traced to the model or to
		// it; nothing usable left writes no conclusion at all, rather than a wrong one (#25023).
		why = cmp.Or(why, "the model gave no outcome")
		text, from := fallbackOutcome(agents, closing)
		if text == "" {
			s.logf("task %s: outcome: %s, and nothing to fall back on: no conclusion recorded", t.ID, why)
			return
		}
		s.logf("task %s: outcome: %s (%s instead)", t.ID, why, from)
		out.Outcome = text
	}
	// The writes get a context of their own: a slow model must not leave even the fallback unwritten.
	ctx, wcancel := context.WithTimeout(context.Background(), outcomeWriteTimeout)
	defer wcancel()
	if !s.outcomeDecisions(ctx, t, key, by, out) {
		return // recorded by another assistant on the same store, or the todo is gone
	}
	s.outcomeLog(ctx, t, located, out, doneAt, closing.Accepted, by.SessionID)
}

// goRecordTaskOutcome records task t's outcome in the background (recordTaskOutcome), counted in tasks.outcomeRuns.
func (s *Service) goRecordTaskOutcome(t Todo, doneAt time.Time) {
	s.tasks.outcomeRuns.Add(1)
	go func() {
		defer s.tasks.outcomeRuns.Done()
		if t.Source != nil {
			s.sourceReportStep(t.ID, true) // a final answer need not wait for the model-written summary
		}
		s.recordTaskOutcome(t, doneAt)
		s.sourceReportNow(t.ID) // the outcome is as written as it will be: tell where the request came from (todo_source.go)
	}()
}

// outcomeRecorded: the store already has decisions of this completion.
func (s *Service) outcomeRecorded(ctx context.Context, todoID, key string) bool {
	st := s.todoDB()
	if st == nil {
		return false
	}
	list, err := st.ListTodoDecisions(ctx, todoID, true)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(d db.TodoDecisionRow) bool {
		return d.Source == db.DecisionOutcome && strings.HasPrefix(d.SourceMessage, key)
	})
}

// outcomeAgents are t's agents that said something last, the most recently linked first: their whole last reply
// from the transcript (the turn's last text, turnExchange's), else the session list's clipped last_text. The task's
// lessons read them so (task_lessons.go); only the outcome passes over lead-ins (recordTaskOutcome).
func (s *Service) outcomeAgents(ctx context.Context, t Todo) ([]outcomeAgent, []unlinkedPane) {
	all, unlinked := s.taskOutcomeAgents(ctx, t, false)
	return repliedAgents(all), unlinked
}

// repliedAgents are those of agents with a reply.
func repliedAgents(agents []outcomeAgent) []outcomeAgent {
	return slices.DeleteFunc(slices.Clone(agents), func(a outcomeAgent) bool { return a.Text == "" })
}

// taskOutcomeAgents are t's agents still linked, the most recently linked first, each with its last reply ("" when it
// has none to read): outcomeAgents' and, for where the work was done, those that said nothing usable too. skipLeadIn:
// the reply is the outcome's (outcomeTurnReply), else the turn's last text (turnExchange's).
func (s *Service) taskOutcomeAgents(ctx context.Context, t Todo, skipLeadIn bool) (out []outcomeAgent, unlinked []unlinkedPane) {
	awaitingAnswer := false
	for i := len(t.Agents) - 1; i >= 0; i-- {
		a := t.Agents[i]
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		name := a.MachineID
		if m, ok := s.device(ctx, a.MachineID); ok {
			name = m.Name
		}
		resolved, sid, listed := s.resolveTaskSession(ctx, a.MachineID, a.SessionID)
		items, _ := s.lastTurnItems(ctx, a.MachineID, sid)
		if listed && isUnlinkedAgyPane(resolved, items) {
			unlinked = append(unlinked, unlinkedPane{MachineID: a.MachineID, SessionID: a.SessionID, LinkedAt: a.LinkedAt})
			continue
		}
		awaitingAnswer = awaitingAnswer || taskTurnAwaitingAnswer(items)
		var text string
		leadIn := false
		if skipLeadIn {
			text, leadIn = outcomeTurnReply(items)
		} else {
			_, text = turnread.Exchange(items)
		}
		cwd := a.Cwd
		if listed {
			// The list's last_text is the same line a passed-over lead-in was, and one ending as a lead-in is none either.
			if last := strings.TrimSpace(resolved.LastText); text == "" && !leadIn && (!skipLeadIn || !leadsIn(last)) {
				text = last
			}
			if cwd == "" {
				cwd = resolved.Cwd
			}
		}
		if text = strings.TrimSpace(text); schedule.CutOff(text) {
			text = ""
		}
		out = append(out, outcomeAgent{MachineID: a.MachineID, Machine: name, SessionID: a.SessionID, Cwd: cwd, Text: text})
	}
	if awaitingAnswer {
		unlinked = nil // an unfinished turn also explains why the task has no outcome yet
	}
	return out, unlinked
}

// outcomeTurnReply is an agent's reply in its last turn's items as what the task came to reads it: turnExchange's answer,
// except that a text which only leads into the tool calls after it ("Let me check what's left before deleting it:")
// is no reply (#25023); an earlier text of the turn that is not one still is. leadIn: one was passed over. Only the
// outcome reads replies so: the other readers of taskReplyItem keep the turn's last text.
func outcomeTurnReply(items []proto.Item) (reply string, leadIn bool) {
	tools := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == proto.KindToolUse:
			tools = true
		case it.Kind == proto.KindText && it.Role == "assistant" && strings.TrimSpace(it.Text) != "":
			if tools && leadsIn(it.Text) {
				leadIn = true
				continue
			}
			return turnread.ReplyText(it.Text, it.FullSize > 0), leadIn
		}
	}
	return "", leadIn
}

// leadsIn: text ends as a line that introduces what comes next, with a colon (full-width too) or an ellipsis.
func leadsIn(text string) bool {
	text = strings.TrimRight(strings.TrimSpace(text), "*_` ")
	for _, end := range []string{":", "：", "…", "..."} { // i18n-ignore: the ends an Agent's lead-in line may have, matched, never shown
		if strings.HasSuffix(text, end) {
			return true
		}
	}
	return false
}

// outcomeClose is what the task's close says besides its agents' replies (#25023): the accepted review's note and
// each criterion's evidence, and the done report its agent sent its supervisor (report_to_supervisor): its one-line
// Text, as the supervision messages carry it, never its Detail.
type outcomeClose struct {
	Accepted bool
	Note     string
	Checks   []prompts.TodoOutcomeCheck
	Report   string
}

func (c outcomeClose) empty() bool { return c.Note == "" && len(c.Checks) == 0 && c.Report == "" }

// outcomeClose reads t's ledger, as the close at doneAt left it when it is still that close (t is the to-do as it was
// before: the accepting review is only in the ledger after), else as t had it. The review counts only when the latest
// is accepted, the report only when it is a done report; neither from before the to-do was last reopened.
func (s *Service) outcomeClose(t Todo, doneAt time.Time) outcomeClose {
	v := t.Supervision
	if cur, ok := s.todoNow(t.ID); ok && cur.Supervision != nil && cur.DoneAt != nil &&
		cur.DoneAt.Truncate(time.Microsecond).Equal(doneAt.Truncate(time.Microsecond)) {
		v = cur.Supervision
	}
	var out outcomeClose
	if v == nil {
		return out
	}
	current := func(at time.Time) bool { return t.ReopenedAt == nil || at.After(*t.ReopenedAt) }
	if p := v.Progress; p != nil && p.Kind == upReportDone && current(p.At) {
		out.Report = strings.TrimSpace(p.Text) // never Detail: it is the apps' only, no prompt reads it (TaskProgress, #3181)
	}
	if len(v.Reviews) == 0 {
		return out
	}
	r := v.Reviews[len(v.Reviews)-1]
	if r.Verdict != reviewAccepted || !current(r.At) {
		return out
	}
	out.Accepted = true
	out.Note = clipMiddle(strings.TrimSpace(r.Note), 1500)
	add := func(criterion, evidence string) {
		if evidence = clip(oneLine(evidence), 500); evidence != "" {
			out.Checks = append(out.Checks, prompts.TodoOutcomeCheck{Criterion: clip(oneLine(criterion), 200), Evidence: evidence})
		}
	}
	for _, c := range r.Checks {
		if c.Met {
			add(c.Criterion, c.Evidence)
		}
	}
	if len(r.Checks) == 0 {
		for _, c := range v.Criteria {
			if c.State == "met" {
				add(c.Criterion, c.Evidence)
			}
		}
	}
	return out
}

// pullOutcome asks the model what the task came to (the kb.project purpose: it writes the projects' timelines), from
// its agents' replies and what its close says.
func (s *Service) pullOutcome(ctx context.Context, t Todo, agents []outcomeAgent, closing outcomeClose) (taskOutcome, error) {
	language := answerLanguage(s.hello(ctx).Locale)
	in := prompts.TodoOutcomeInput{Language: language, Title: t.Title, Prompt: clipMiddle(strings.TrimSpace(t.Notes), 1500),
		Report: closing.Report}
	for _, a := range agents {
		in.Replies = append(in.Replies, prompts.TodoOutcomeReply{Machine: a.Machine, Cwd: a.Cwd, Text: clipMiddle(a.Text, outcomeReplyMax)})
	}
	if closing.Note != "" || len(closing.Checks) > 0 {
		in.Review = &prompts.TodoOutcomeReview{Note: closing.Note, Checks: closing.Checks}
	}
	if ask := s.tasks.outcomeAsk; ask != nil {
		return ask(ctx, in)
	}
	var out taskOutcome
	err := s.models().PurposeModel("kb.project").JSONMaxNoThinking(ctx, prompts.RenderTodoOutcome(prompts.TodoOutcome{Language: language, Owner: s.owner(ctx)}),
		prompts.RenderTodoOutcomeInput(in), 2048, &out)
	return out, err
}

// fallbackOutcome is the outcome without the model's, on one line, and what it was taken from: the newest reply's text
// as the receipt shows it, else the agent's done report, else the accepted review's note; "" when there is none.
func fallbackOutcome(agents []outcomeAgent, closing outcomeClose) (text, from string) {
	first := ""
	if len(agents) > 0 {
		first = agents[0].Text
	}
	for _, c := range []struct{ text, from string }{
		{first, "the latest reply"}, {closing.Report, "the done report"}, {closing.Note, "the review's note"},
	} {
		if text = clip(oneLine(clipMarkdown(c.text, 600)), outcomeTextMax); text != "" {
			return text, c.from
		}
	}
	return "", ""
}

// replyLinks are the pull requests the replies name, the newest last (as the receipt picks its PR).
func replyLinks(agents []outcomeAgent) []string {
	var out []string
	for i := len(agents) - 1; i >= 0; i-- {
		out = append(out, prLink.FindAllString(agents[i].Text, -1)...)
	}
	return out
}

// tidyOutcome trims what the model said: one-line texts within bounds, links that are links, no empty items, no
// repeats, at most outcomeItemsMost decisions and pitfalls.
func tidyOutcome(o taskOutcome) taskOutcome {
	out := taskOutcome{Outcome: clip(oneLine(o.Outcome), outcomeTextMax)}
	for _, l := range o.Links {
		l = strings.TrimSpace(l)
		if (strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://")) && !strings.ContainsAny(l, " \t\n") &&
			!slices.Contains(out.Links, l) && len(out.Links) < outcomeLinksMost {
			out.Links = append(out.Links, clip(l, 300))
		}
	}
	for _, d := range o.Decisions {
		q, c := decisionText(oneLine(d.Question)), decisionText(oneLine(d.Choice))
		if q == "" || c == "" || len(out.Decisions) >= outcomeItemsMost {
			continue
		}
		d.Question, d.Choice, d.Reason = clip(q, 200), clip(c, 300), clip(decisionText(oneLine(d.Reason)), 300)
		out.Decisions = append(out.Decisions, d)
	}
	for _, p := range o.Pitfalls {
		if p = clip(oneLine(p), 300); p != "" && !slices.Contains(out.Pitfalls, p) && len(out.Pitfalls) < outcomeItemsMost {
			out.Pitfalls = append(out.Pitfalls, p)
		}
	}
	return out
}

// outcomeDecisions writes the outcome, each decision and each pitfall as a decision of t (source "outcome"); a
// completion's rows share its key, each with its own suffix, so the store keeps them once. The outcome's row goes
// first and claims the completion: false when another assistant on the same store wrote it first, or the todo is gone
// (nothing else is written then). Without a store there is nothing to claim: true.
func (s *Service) outcomeDecisions(ctx context.Context, t Todo, key string, by outcomeAgent, o taskOutcome) bool {
	st := s.todoDB()
	if st == nil {
		return true
	}
	l := s.lang(ctx)
	type row struct{ q, c, r, id string }
	rows := []row{{q: i18n.T(l, "assistant-tasks.outcome_question"), c: strings.Join(append([]string{o.Outcome}, o.Links...), "\n"), id: "o"}}
	for i, d := range o.Decisions {
		rows = append(rows, row{q: d.Question, c: d.Choice, r: d.Reason, id: "d" + string(rune('1'+i))})
	}
	for i, p := range o.Pitfalls {
		rows = append(rows, row{q: i18n.T(l, "assistant-tasks.outcome_pitfall"), c: p, id: "p" + string(rune('1'+i))})
	}
	at := decisionNow()
	wrote, last := false, at
	for i, r := range rows {
		at := at.Add(time.Duration(i) * time.Microsecond) // listed in this order
		ok, err := s.insertDecision(ctx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: t.ID, Question: decisionText(r.q),
			Choice: decisionText(r.c), Reason: decisionText(r.r), Source: db.DecisionOutcome, SourceMachine: by.MachineID,
			SourceSession: by.SessionID, SourceMessage: key + "#" + r.id, CreatedAt: at})
		if err != nil {
			s.logf("task %s: outcome decisions: %v", t.ID, err)
			if i == 0 {
				return false
			}
			break
		}
		if i == 0 && !ok {
			return false // the completion is another's
		}
		if ok {
			wrote, last = true, at
		}
	}
	if wrote {
		s.decisionsChanged(ctx, t.ID, last)
	}
	return true
}

func (s *Service) outcomeAgentsStaticHidden(ctx context.Context, t Todo, agents []outcomeAgent) bool {
	if len(agents) == 0 {
		return s.workerOutcomeStaticHidden(ctx, t, "")
	}
	return slices.ContainsFunc(agents, func(a outcomeAgent) bool { return s.workerOutcomeStaticHidden(ctx, t, a.Cwd) })
}

func (s *Service) outcomeKBVerdict(ctx context.Context, t Todo, agents []outcomeAgent) todoVerdict {
	if s.outcomeAgentsStaticHidden(ctx, t, agents) {
		return todoHidden
	}
	return s.todoVerdictsFor(ctx, []string{t.ID}, map[string]Todo{t.ID: t}, nil, workerOutcomeBlocked)[t.ID]
}

// outcomeLog appends "Outcome: …" to the timeline of t's resolved project(s) and, on supervisor acceptance, settles
// project memory.jsonl. Fails closed for health/protected spaces and NoKBWrite/HideFromExtensions tracks.
func (s *Service) outcomeLog(ctx context.Context, t Todo, agents []outcomeAgent, o taskOutcome, doneAt time.Time, accepted bool, bySession string) {
	if !s.knowledge.Writable(ctx) {
		return
	}
	switch s.outcomeKBVerdict(ctx, t, agents) {
	case todoHidden:
		return
	case todoUntold:
		s.holdOutcomeLine(heldOutcomeLine{t: t, agents: agents, o: o, doneAt: doneAt, accepted: accepted, bySession: bySession})
		return
	}
	s.writeOutcomeLine(ctx, t, agents, o, doneAt, accepted, bySession)
}

// writeOutcomeLine is outcomeLog's write, its verdict told shown.
func (s *Service) writeOutcomeLine(ctx context.Context, t Todo, agents []outcomeAgent, o taskOutcome, doneAt time.Time, accepted bool, bySession string) {
	e, err := s.knowledge.Get(ctx)
	if errors.Is(err, knowledge.ErrKBNotOpen) {
		select { // it opens once the hub's hello came and the archive's zone is read: one more try
		case <-time.After(30 * time.Second):
		case <-ctx.Done():
		}
		e, err = s.knowledge.Get(ctx)
	}
	if err != nil || e == nil {
		return
	}
	line := outcomeLogLine(o)
	source := kb.TodoLogSource + kb.TodoLogTitle(t.Title)
	var settleIn kb.AcceptedProjectMemoryInput
	if accepted && !doneAt.IsZero() {
		settleIn = kb.NewAcceptedProjectMemoryInput(t.ID, bySession, doneAt, o.Outcome, o.Links, o.Pitfalls)
		for _, d := range o.Decisions {
			settleIn.AddDecision(d.Question, d.Choice, d.Reason)
		}
	}
	for _, p := range s.outcomeProjects(ctx, e, t, agents) {
		if _, err := e.Apply(kb.KindProject, p.Slug, kb.Update{Log: line, Source: source}); err != nil {
			s.logf("task %s: outcome log %s: %v", t.ID, p.Slug, err)
		}
		if accepted && !doneAt.IsZero() {
			if err := e.SettleAcceptedProjectMemory(p.Slug, settleIn); err != nil {
				s.logf("task %s: outcome memory %s: %v", t.ID, p.Slug, err)
			}
		}
	}
}

// outcomeLinesHeldKey persists outcome lines waiting for their to-do's verdict across manager restarts (#12216).
const outcomeLinesHeldKey = "assistant.outcome_lines_held"

// heldOutcomeLine is an outcome line whose to-do's verdict could not be told when its task closed: the to-do as it was
// then, its agents and what it came to.
type heldOutcomeLine struct {
	t         Todo
	agents    []outcomeAgent
	o         taskOutcome
	doneAt    time.Time
	accepted  bool
	bySession string
}

type savedOutcomeLine struct {
	Todo      Todo           `json:"todo"`
	Agents    []outcomeAgent `json:"agents,omitempty"`
	Outcome   taskOutcome    `json:"outcome"`
	DoneAt    time.Time      `json:"done_at,omitempty"`
	Accepted  bool           `json:"accepted,omitempty"`
	BySession string         `json:"by_session,omitempty"`
}

// outcomeLines are the outcome lines that wait for their to-do's verdict (holdOutcomeLine), in order; armed: a judgement
// again is scheduled, tries how many in a row found one still untold (todoRetryDelay). Persisted under
// outcomeLinesHeldKey so a manager restart does not lose what waits (#12216).
type outcomeLines struct {
	mu       sync.Mutex
	held     []heldOutcomeLine
	inFlight []heldOutcomeLine // batch currently being judged by retryOutcomeLines
	armed    bool
	tries    int
	loaded   bool
	after    func(d time.Duration, f func()) // tests replace the timer
	saveMu   sync.Mutex                      // serializes PutSetting writes to outcomeLinesHeldKey
}

// holdOutcomeLine keeps l, whose to-do's verdict could not be told, to be judged again after todoRetryDelay, as a held
// todo.decision is (todoHold): written once its verdict is told shown, dropped once hidden. Past todoEventLimit the
// oldest held is dropped.
func (s *Service) holdOutcomeLine(l heldOutcomeLine) {
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	s.loadHeldOutcomeLines(ctx)
	cancel()
	h := &s.outcomeLines
	h.mu.Lock()
	if len(h.held) >= todoEventLimit {
		h.held = h.held[1:]
		s.logf("task %s: %d outcome lines wait for their to-do's verdict: the oldest is dropped", l.t.ID, todoEventLimit)
	}
	h.held = append(h.held, l)
	arm := !h.armed
	h.armed = true
	delay := todoRetryDelay(h.tries)
	after := h.after
	h.mu.Unlock()
	s.saveHeldOutcomeLines()
	if !arm {
		return
	}
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	after(delay, s.retryOutcomeLines)
}

func (s *Service) saveHeldOutcomeLines() {
	st := s.store()
	if st == nil {
		return
	}
	h := &s.outcomeLines
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	h.mu.Lock()
	combined := make([]heldOutcomeLine, 0, len(h.inFlight)+len(h.held))
	combined = append(combined, h.inFlight...)
	combined = append(combined, h.held...)
	h.mu.Unlock()
	if len(combined) > todoEventLimit {
		combined = combined[len(combined)-todoEventLimit:]
	}
	snap := make([]savedOutcomeLine, len(combined))
	for i, l := range combined {
		snap[i] = savedOutcomeLine{Todo: l.t, Agents: l.agents, Outcome: l.o, DoneAt: l.doneAt, Accepted: l.accepted, BySession: l.bySession}
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	defer cancel()
	if err := st.PutSetting(ctx, outcomeLinesHeldKey, snap); err != nil {
		s.logf("todos: save held outcome lines: %v", err)
	}
}

func (s *Service) loadHeldOutcomeLines(ctx context.Context) bool {
	st := s.store()
	if st == nil {
		return false
	}
	h := &s.outcomeLines
	h.mu.Lock()
	if h.loaded {
		h.mu.Unlock()
		return false
	}
	h.mu.Unlock()

	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	h.mu.Lock()
	if h.loaded {
		h.mu.Unlock()
		return false
	}
	h.mu.Unlock()

	var saved []savedOutcomeLine
	ok, err := st.Setting(ctx, outcomeLinesHeldKey, &saved)
	if err != nil {
		s.logf("todos: load held outcome lines: %v", err)
		return false
	}
	var restored []heldOutcomeLine
	if ok && len(saved) > 0 {
		restored = make([]heldOutcomeLine, 0, len(saved))
		for _, sl := range saved {
			if sl.Todo.ID == "" {
				continue
			}
			restored = append(restored, heldOutcomeLine{t: sl.Todo, agents: sl.Agents, o: sl.Outcome, doneAt: sl.DoneAt, accepted: sl.Accepted, bySession: sl.BySession})
		}
	}
	h.mu.Lock()
	h.loaded = true
	if len(restored) > 0 {
		combined := append(restored, h.held...)
		if len(combined) > todoEventLimit {
			combined = combined[len(combined)-todoEventLimit:]
		}
		h.held = combined
	}
	hasHeld := len(h.held) > 0
	h.mu.Unlock()
	return hasHeld
}

func (s *Service) recoverHeldOutcomeLines(ctx context.Context) {
	if !s.loadHeldOutcomeLines(ctx) {
		return
	}
	h := &s.outcomeLines
	h.mu.Lock()
	arm := len(h.held) > 0 && !h.armed
	if arm {
		h.armed = true
	}
	delay := todoRetryDelay(h.tries)
	after := h.after
	h.mu.Unlock()
	if !arm {
		return
	}
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	after(delay, s.retryOutcomeLines)
}

// retryOutcomeLines judges the held outcome lines again, each to-do as it is kept now (as it was at its close once it is
// deleted): a line told shown is written, one hidden dropped, one still untold held again.
func (s *Service) retryOutcomeLines() {
	h := &s.outcomeLines
	h.mu.Lock()
	h.armed = false
	held := h.held
	h.held = nil
	h.inFlight = held
	h.mu.Unlock()
	if len(held) == 0 || s.runCtx().Err() != nil {
		h.mu.Lock()
		h.inFlight = nil
		h.mu.Unlock()
		return
	}
	ids := make([]string, 0, len(held))
	gone := make(map[string]Todo, len(held))
	for _, l := range held {
		ids = append(ids, l.t.ID)
		gone[l.t.ID] = l.t
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	loadErr := s.ensureTodosLoaded(ctx)
	var verdicts map[string]todoVerdict
	if loadErr == nil {
		verdicts = s.todoVerdictsFor(ctx, ids, gone, nil, workerOutcomeBlocked)
	}
	cancel()
	var again []heldOutcomeLine
	if loadErr != nil {
		again = held
	} else {
		for _, l := range held {
			v := verdicts[l.t.ID]
			if v != todoHidden && s.outcomeAgentsStaticHidden(s.runCtx(), l.t, l.agents) {
				v = todoHidden
			}
			switch v {
			case todoShown:
				wctx, wcancel := context.WithTimeout(s.runCtx(), outcomeWriteTimeout)
				if s.knowledge.Writable(wctx) {
					s.writeOutcomeLine(wctx, l.t, l.agents, l.o, l.doneAt, l.accepted, l.bySession)
				}
				wcancel()
			case todoUntold:
				again = append(again, l)
			}
		}
	}
	h.mu.Lock()
	if len(again) == 0 {
		h.tries = 0
	} else {
		h.tries++
	}
	combined := append(again, h.held...)
	if len(combined) > todoEventLimit {
		combined = combined[len(combined)-todoEventLimit:]
	}
	h.held = combined
	h.inFlight = nil
	arm := len(h.held) > 0 && !h.armed
	h.armed = h.armed || arm
	delay := todoRetryDelay(h.tries)
	after := h.after
	h.mu.Unlock()
	s.saveHeldOutcomeLines()
	if !arm {
		return
	}
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	after(delay, s.retryOutcomeLines)
}

// outcomeProjects resolves t's KB projects using the same ownership chain as projectsForTask: live todo.Project,
// then live project of t's unique direction, then each agent's working directory (deduplicated).
func (s *Service) outcomeProjects(ctx context.Context, e *kb.Engine, t Todo, agents []outcomeAgent) []*kb.Project {
	if p := ownProject(e, t); p != nil {
		return []*kb.Project{p}
	}
	if _, d, ok := s.directionForTodo(ctx, t); ok && d.Project != "" {
		if p := ownProject(e, Todo{Project: d.Project}); p != nil {
			return []*kb.Project{p}
		}
	}
	var out []*kb.Project
	done := map[string]bool{}
	for _, a := range agents {
		for _, p := range e.ProjectsForWork(a.MachineID, a.Cwd) {
			if !done[p.Slug] {
				done[p.Slug] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// outcomeLogLine is "Outcome: <outcome> <links>" (in Chinese) within a timeline line: the links whole (those that fit), the outcome
// clipped to the room they leave, so kb's cut at outcomeLogMax never breaks a link.
func outcomeLogLine(o taskOutcome) string {
	const prefix = kb.TodoOutcomePrefix
	var links []string
	room := outcomeLogMax - len([]rune(prefix)) - 20 // at least 20 runes of the outcome
	for _, l := range o.Links[:min(len(o.Links), outcomeLogLinks)] {
		if n := len([]rune(l)) + 1; n <= room {
			links, room = append(links, l), room-n
		}
	}
	text := o.Outcome
	if max := room + 20 - 1; len([]rune(text)) > max {
		text = clip(text, max-1) // clip adds "…"
	}
	if len(links) == 0 {
		return prefix + text
	}
	return prefix + text + " " + strings.Join(links, " ")
}

// projectOutcomesMost is how many finished outcomes a new agent for a project is handed; projectDecisionsMost and
// projectPitfallsMost bound its effective decisions and pitfalls. projectContextMost bounds the projects in one prompt.
const (
	projectOutcomesMost      = 5
	projectDecisionsMost     = 5
	projectPitfallsMost      = 3
	projectContextMost       = 2
	projectSummaryShortRunes = 1500
	projectSummaryLongRunes  = 2500
)

// projectContext is the <persona-context> a new agent working in dir on machine gets before its first prompt: each of
// its projects' one line and latest todo outcomes (todo/project); empty when the directory is no project's or the
// knowledge base is not open (the agent starts without it).
func (s *Service) projectContext(ctx context.Context, machine, dir string) string {
	c, _ := s.projectContextSlugs(ctx, machine, dir)
	return c
}

// projectContextSlugs is projectContext and the slugs of the projects dir belongs to.
func (s *Service) projectContextSlugs(ctx context.Context, machine, dir string) (string, []string) {
	if strings.TrimSpace(dir) == "" {
		return "", nil
	}
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil {
		return "", nil
	}
	projects := e.ProjectsForWork(machine, dir)
	return s.renderProjectContexts(ctx, e, projects)
}

// projectContextForTodoSlugs applies task ownership before directory inference. It is the read counterpart of the
// worker-memory writer, so a spawned worker whose cwd belongs to another project still sees its explicit direction.
func (s *Service) projectContextForTodoSlugs(ctx context.Context, machine, dir string, t Todo) (string, []string) {
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil {
		return "", nil
	}
	projects := s.projectsForTask(ctx, e, t, machine, dir)
	return s.renderProjectContexts(ctx, e, projects)
}

func (s *Service) renderProjectContexts(ctx context.Context, e *kb.Engine, projects []*kb.Project) (string, []string) {
	if len(projects) == 0 {
		return "", nil
	}
	var slugs []string
	for _, p := range projects {
		slugs = append(slugs, p.Slug)
	}
	fromExtensions := s.projectExtensionContext(ctx, slugs)
	language := answerLanguage(s.hello(ctx).Locale)
	var blocks []string
	for _, p := range projects {
		block := s.renderProjectMemory(ctx, e, p, language, fromExtensions[p.Slug])
		if block == "" {
			block = s.renderLegacyProject(e, p, language, fromExtensions[p.Slug])
		}
		// The lessons its accepted tasks taught (task_lessons.go): a block of their own after the project's, so either
		// rendering above stays as it was.
		if lessons := s.renderProjectLessons(ctx, e, p, language); lessons != "" {
			block = strings.TrimSpace(block + "\n\n" + lessons)
		}
		if block != "" {
			blocks = append(blocks, block)
		}
		if len(blocks) == projectContextMost {
			break
		}
	}
	return strings.Join(blocks, "\n\n"), slugs
}

func (s *Service) renderLegacyProject(e *kb.Engine, p *kb.Project, language string, extensions []prompts.ExtensionContext) string {
	d := prompts.TodoProject{Language: language, Name: contextText(oneLine(p.Name)),
		OneLine: contextText(oneLine(p.OneLine)), Extensions: extensions}
	for _, o := range e.Store.TodoOutcomes(p.Slug, projectOutcomesMost) {
		d.Outcomes = append(d.Outcomes, prompts.TodoProjectOutcome{When: o.When, Title: contextText(o.Title), Text: contextText(o.Text)})
	}
	return prompts.RenderTodoProject(d)
}

func (s *Service) renderProjectMemory(ctx context.Context, e *kb.Engine, p *kb.Project, language string, extensions []prompts.ExtensionContext) string {
	memory, ok := e.ProjectMemoryForDispatch(p.Slug, projectOutcomesMost, projectDecisionsMost, projectPitfallsMost)
	if !ok {
		return ""
	}
	d := prompts.TodoProjectMemory{Language: language, Name: contextText(oneLine(p.Name)), Owner: e.Owner,
		Summary: e.Store.ProjectSummary(p.Slug, projectSummaryRunes(p)), Extensions: extensions}
	if strings.TrimSpace(d.Summary) == "" {
		d.Summary = contextText(oneLine(p.OneLine))
	}
	for _, r := range memory.Outcomes {
		verification, unaccepted := memoryVerification(r)
		d.Outcomes = append(d.Outcomes, prompts.TodoProjectMemoryOutcome{
			Text: contextText(r.Conclusion), Links: r.Links, When: contextText(r.RecordedAt),
			Verification: contextText(verification), Unaccepted: unaccepted,
		})
	}
	for _, r := range memory.Decisions {
		verification, unaccepted := memoryVerification(r)
		d.Decisions = append(d.Decisions, prompts.TodoProjectMemoryDecision{
			ID: contextText(r.ID), Question: contextText(r.Question), Choice: contextText(r.Decision),
			Reason: contextText(r.Reason), When: contextText(r.RecordedAt),
			Verification: contextText(verification), Unaccepted: unaccepted,
		})
	}
	for _, r := range memory.Pitfalls {
		verification, unaccepted := memoryVerification(r)
		d.Pitfalls = append(d.Pitfalls, prompts.TodoProjectMemoryPitfall{
			Text: contextText(r.Conclusion), When: contextText(r.RecordedAt),
			Verification: contextText(verification), Unaccepted: unaccepted,
		})
	}
	return prompts.RenderTodoProjectMemory(d)
}

func projectSummaryRunes(p *kb.Project) int {
	if p != nil && p.Kind == "long" {
		return projectSummaryLongRunes
	}
	return projectSummaryShortRunes
}

func memoryVerification(r kb.ProjectMemoryRecord) (string, bool) {
	verification := r.Verification
	if verification == "" {
		verification = kb.ProjectMemoryAgentReported
	}
	return verification, verification == kb.ProjectMemoryAgentReported
}

// withProjectContext puts the project background of dir on machine before a new agent's first prompt, and the notes
// of the directions the work belongs to (lead: the leader conversation supervising or starting it, "" none;
// direction_notes.go) before that; the prompt as it is without any (or when it is empty: nothing to put it before).
func (s *Service) withProjectContext(ctx context.Context, machine, dir, lead, prompt string) string {
	return s.withProjectContextForTodo(ctx, machine, dir, lead, Todo{}, prompt)
}

func (s *Service) withProjectContextForTodo(ctx context.Context, machine, dir, lead string, t Todo, prompt string) string {
	return s.withProjectContextForTodoAgent(ctx, machine, dir, lead, t, "", prompt)
}

// withProjectContextForAgent is withProjectContext for a known agent kind. An agy workflow
// command keeps its body at byte 0 and receives the project context after it.
func (s *Service) withProjectContextForAgent(ctx context.Context, machine, dir, lead, agent, prompt string) string {
	return s.withProjectContextForTodoAgent(ctx, machine, dir, lead, Todo{}, agent, prompt)
}

func (s *Service) withProjectContextForTodoAgent(ctx context.Context, machine, dir, lead string, t Todo, agent, prompt string) string {
	if strings.TrimSpace(prompt) == "" {
		return prompt
	}
	return agentprompt.WithContext(agent, prompt, s.projectBackgroundForTodo(ctx, machine, dir, lead, t, prompt))
}

func (s *Service) projectBackgroundForTodo(ctx context.Context, machine, dir, lead string, t Todo, prompt string) string {
	background := s.projectHandoffContextForTodo(ctx, machine, dir, lead, t)
	// The memory extension's entries the work bears on (memory_extension_source.go); a planned task's carry them in
	// handOffMemory instead.
	if memory := s.agentStartMemory(ctx, machine, strings.TrimSpace(t.Title+"\n"+prompt)); memory != "" {
		background = strings.TrimSpace(background + "\n\n" + memory)
	}
	return background
}

func (s *Service) projectHandoffContext(ctx context.Context, machine, dir, lead string) string {
	return s.projectHandoffContextForTodo(ctx, machine, dir, lead, Todo{})
}

func (s *Service) projectHandoffContextForTodo(ctx context.Context, machine, dir, lead string, t Todo) string {
	if id, _, ok := s.directionForTodo(ctx, t); ok {
		lead = id
	}
	var parts []string
	var block string
	var slugs []string
	if t.ID != "" || t.Project != "" || t.Supervision != nil {
		block, slugs = s.projectContextForTodoSlugs(ctx, machine, dir, t)
	} else {
		block, slugs = s.projectContextSlugs(ctx, machine, dir)
	}
	if d := s.directionContext(ctx, lead, slugs); d != "" {
		parts = append(parts, d)
	}
	if block != "" {
		parts = append(parts, block)
	}
	return strings.Join(parts, "\n\n")
}

// todoForPlanContext carries an explicit project and supervision even before the PlanTask's todo lookup refreshes.
func (s *Service) todoForPlanContext(t *PlanTask) Todo {
	if t.TodoID != "" {
		if current, ok := s.todoNow(t.TodoID); ok {
			current.Project = firstNonEmpty(current.Project, t.Project)
			return current
		}
	}
	out := Todo{ID: t.TodoID, Project: t.Project}
	if supervisor := s.taskSupervisorOf(t); supervisor != "" {
		out.Supervision = &Supervision{Supervisor: supervisor}
	}
	return out
}
