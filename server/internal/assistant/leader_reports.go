package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionidle"
	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// What the leaders report up (docs/design/proposals/owner-at-a-glance.md "Leaders report up", #3485): for each task a
// leader supervises, the hub tells the extensions granted leaders.read (leader.report) when it
//
//   - reached its goal: its latest review accepted it;
//   - needs the owner's decision: its latest review says needs_user;
//   - needs the owner's decision on a plan: a plan the leader handed out, or the main conversation handed to it
//     (task_plan supervisor), waits for the owner's Start (#3608; told once per plan, with its id and no to-do);
//   - is stuck: by the To-dos SOP (todo_triage.go) it sits in Waiting on you, or stopped unfinished (PR to merge, Other
//     open, Shelved), and nothing of it moved for the task estimate × 1.5 (at least 2 hours).
//
// They are read off the ledger (reviews, the to-dos, their agents' sessions), never asked of a model, and progress is
// never reported. Each is told once: what was told is kept in the assistant's store (assistant.leader_reports), saved
// before the report is queued, so a restart or a replay of the same ledger tells nothing again. A review is told by its
// time; a stuck task at most once per leaderStuckRepeat. Only tasks of a current leader are reported: once a direction
// ended, its tasks' signals are the main conversation's again, as before.

const leaderReportsKey = "assistant.leader_reports"

const (
	// leaderStuckRepeat limits repeat notifications independently of the estimate-based detection threshold.
	leaderStuckRepeat = 24 * time.Hour
	// leaderReportsEvery: how often the ledger is read for stuck tasks besides after each change.
	leaderReportsEvery = 10 * time.Minute
	// leaderReportsKeep: how long a told review is remembered (a review older than this is never told again either).
	leaderReportsKeep = 30 * 24 * time.Hour
)

// leaderReportBook is what was told: review reports by key (kind, to-do, review time), and each to-do's last stuck
// report. A key the book has is never told again.
type leaderReportBook struct {
	mu     sync.Mutex
	loaded bool
	told   leaderReportsTold
	run    sync.Mutex // one sync at a time
	// plansDue: a leader's plan was just made; the next sync reads the waiting plans even when it is not the loop's.
	plansDue atomic.Bool
}

type leaderReportsTold struct {
	Progress map[string]leaderProgress `json:"space_progress,omitempty"`
	Reviews  map[string]time.Time      `json:"reviews"`
	Stuck    map[string]time.Time      `json:"stuck"`
	// Since: when reports started on this hub; a review from before it is history, not news.
	Since time.Time `json:"since"`
}

func (s *Service) leaderReportsLocked(ctx context.Context) bool {
	b := &s.lreports
	if b.loaded {
		return true
	}
	var told leaderReportsTold
	found := false
	if st := s.store(); st != nil {
		var err error
		if found, err = st.Setting(ctx, leaderReportsKey, &told); err != nil {
			s.logf("load leader reports: %v", err)
			return false
		}
	}
	fresh := !found || told.Since.IsZero()
	if fresh {
		told.Since = time.Now().UTC()
	}
	if told.Reviews == nil {
		told.Reviews = map[string]time.Time{}
	}
	if told.Stuck == nil {
		told.Stuck = map[string]time.Time{}
	}
	b.told, b.loaded = told, true
	if fresh { // kept at once: from now on is news, whatever happens before the first report
		if err := s.saveLeaderReportsLocked(ctx); err != nil {
			s.logf("save leader reports: %v", err)
		}
	}
	return true
}

func (s *Service) saveLeaderReportsLocked(ctx context.Context) error {
	st := s.store()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return st.PutSetting(ctx, leaderReportsKey, s.lreports.told)
}

// leaderReportsLoop reads the ledger every leaderReportsEvery for tasks that got stuck meanwhile (the changes of the
// to-dos are read as they come: directionsSync runs it).
func (s *Service) leaderReportsLoop(ctx context.Context) {
	t := time.NewTicker(leaderReportsEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.leaderReportsSync(ctx, time.Now(), true)
			s.directionTreeSoon() // a task of the tree may be stuck now with nothing else changing (direction_tree.go)
		}
	}
}

// leaderReportsSync tells what the leaders' tasks reached or need since the ledger was last read, and with stuckToo
// which are stuck (that asks the agents' machines for their sessions: the loop's, not each change's).
func (s *Service) leaderReportsSync(ctx context.Context, now time.Time, stuckToo bool) {
	if !s.todosLoaded() {
		return
	}
	b := &s.lreports
	b.run.Lock()
	defer b.run.Unlock()
	// #33595 B: direction-level idle sweep, serialized by b.run so its own settings-key book
	// read-modify-write needs no mutex. Placed before the task/plan empty early return so a
	// direction with no task or plan is still checked.
	s.directionIdleSync(ctx, now)
	b.mu.Lock()
	ok := s.leaderReportsLocked(ctx) // read (and started) before anything else, so Since is the first read's
	b.mu.Unlock()
	if !ok {
		return
	}
	cfg := s.settings(ctx)
	seats, _ := s.supervisors(ctx).ActiveSupervisors(ctx)
	var leads []string
	spaces := map[string]string{}
	for _, v := range seats {
		leads = append(leads, v.ID)
		spaces[v.ID] = v.Space
	}
	if len(leads) == 0 {
		return
	}
	s.todos.mu.RLock()
	var tasks []Todo
	for _, t := range s.todos.todos {
		if t.Supervision != nil && slices.Contains(leads, t.Supervision.Supervisor) {
			tasks = append(tasks, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	var plans []leaderPlan
	if stuckToo || s.lreports.plansDue.Swap(false) { // a plan waits rarely: the loop's, or right after task_plan made one
		plans = s.leaderPlans(ctx, cfg.Main, leads, now)
	}
	if len(tasks) == 0 && len(plans) == 0 {
		return
	}
	slices.SortFunc(tasks, func(a, b Todo) int { return a.CreatedAt.Compare(b.CreatedAt) })
	var reached map[string]bool
	var projByID map[string]todoTriage
	l := s.lang(ctx)
	if stuckToo && len(tasks) > 0 {
		asks := s.todoAsks(ctx)
		lists, reachedTasks := s.agentSessionLists(ctx, tasks)
		reached = reachedTasks
		look := func(machine, id string) (proto.Session, bool) {
			for _, c := range lists[machine] {
				if c.SessionID == id {
					return c, true
				}
			}
			return proto.Session{}, false
		}
		loc := s.location(ctx)
		listed := make([]listedTodo, len(tasks))
		sessions := map[[2]string]proto.Session{}
		for machine, list := range lists {
			for _, c := range list {
				c.MachineID = machine
				sessions[[2]string{machine, c.SessionID}] = c
			}
		}
		wantCards := map[string]map[string]bool{}
		for i, t := range tasks {
			listed[i] = listedTodo{Todo: t}
			if a, ok := asks[t.ID]; ok {
				listed[i].Ask = &a
			}
			if t.DoneAt == nil || t.StartError != "" {
				linked := hasParkInteractionLink(t.Supervision)
				for _, a := range t.Agents {
					if a.ReleasedAt != nil && !linked || a.DismissedAt != nil {
						continue
					}
					m := s.canonical(a.MachineID)
					if wantCards[m] == nil {
						wantCards[m] = map[string]bool{}
					}
					wantCards[m][a.SessionID] = true
				}
			}
		}
		if err := s.listDecisionReviews(ctx, listed); err != nil {
			s.logf("leader reports decision reviews: %v", err)
		}
		s.populateTodoActiveBlockers(ctx, listed)
		cards := s.todoRunCards(wantCards)
		facts := make([]projection.Facts, len(listed))
		for i := range listed {
			f := projectionFacts(listed[i], sessions, loc)
			applyTodoProjectionSettings(&f, cfg)
			if listed[i].DoneAt == nil || listed[i].StartError != "" {
				f.Unreached = !reached[listed[i].ID]
				linked := hasParkInteractionLink(listed[i].Supervision)
				for _, a := range listed[i].Agents {
					if a.ReleasedAt != nil && !linked || a.DismissedAt != nil {
						continue
					}
					f.Interactions = append(f.Interactions, cards[[2]string{s.canonical(a.MachineID), a.SessionID}]...)
				}
			}
			facts[i] = f
		}
		views := projection.Views(facts, now)
		projByID = make(map[string]todoTriage, len(listed))
		for i := range listed {
			projByID[listed[i].ID] = todoTriageFromProjectionView(listed[i], views[i], look)
		}
	}
	names := s.leaderNames(ctx, leads) // before the book's lock: it reads the titles and the knowledge base

	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.leaderReportsLocked(ctx) {
		return
	}
	told := &b.told
	var out []assistantwire.LeaderReportEvent
	var stuckSigs []superviseSignal // the main conversation's one line for each (sigLeaderStuck)
	for _, t := range tasks {
		lead := t.Supervision.Supervisor
		if r := triageLatestReview(t.Supervision); r != nil && !r.At.Before(told.Since) && now.Sub(r.At) < leaderReportsKeep {
			kind := ""
			switch {
			case r.Verdict == reviewAccepted && t.Supervision.State == reviewAccepted:
				kind = assistantwire.LeaderReached
			case r.Verdict == reviewNeedsUser && t.Supervision.State == reviewNeedsUser && t.DoneAt == nil:
				kind = assistantwire.LeaderDecision
			}
			key := kind + "|" + t.ID + "|" + r.At.UTC().Format(time.RFC3339Nano)
			if _, done := told.Reviews[key]; kind != "" && !done {
				told.Reviews[key] = now
				out = append(out, leaderReport(key, lead, kind, t, leaderReportText(l, kind, t, r.Note, ""), r.At))
			}
		}
		if !reached[t.ID] {
			continue // an agent's machine could not be asked: it may be running, not stuck
		}
		tr := projByID[t.ID]
		stuck := taskStuck(t, tr, true, now)
		if last, ok := told.Stuck[t.ID]; stuck && (!ok || now.Sub(last) >= leaderStuckRepeat) {
			told.Stuck[t.ID] = now
			key := "stuck|" + t.ID + "|" + now.UTC().Format(time.RFC3339Nano)
			text := leaderReportText(l, assistantwire.LeaderStuck, t, "", tr.Section)
			out = append(out, leaderReport(key, lead, assistantwire.LeaderStuck, t, text, now))
			if s.privateSupervisor(ctx, spaces[lead]) {
				text = sigLeaderStuck
			}
			stuckSigs = append(stuckSigs, superviseSignal{To: cfg.Main, RaisedBy: lead, SpaceSlug: spaces[lead], Todo: t.ID, Kind: sigLeaderStuck, Key: key,
				Detail: clip(names[lead]+" · "+oneLine(text), 200)})
		}
	}
	for _, lp := range plans {
		p := lp.plan
		key := "plan|" + p.ID
		if _, done := told.Reviews[key]; done || p.CreatedAt.Before(told.Since) {
			continue
		}
		told.Reviews[key] = now
		titles := make([]string, 0, len(p.Tasks))
		for _, t := range p.Tasks {
			titles = append(titles, clip(oneLine(t.Title), 60))
		}
		sum := sha256.Sum256([]byte(key))
		out = append(out, assistantwire.LeaderReportEvent{ID: "lrep_" + hex.EncodeToString(sum[:8]), Leader: lp.lead,
			Kind: assistantwire.LeaderDecision, Plan: p.ID, At: p.CreatedAt.UTC(), Text: clip(i18n.T(l, "assistant-reports.leader_plan_waiting",
				i18n.Args{"tasks": strings.Join(titles, i18n.T(l, "assistant-tasks.list_sep"))}), assistantwire.LeaderReportTextMost)})
	}
	// Forget what can no longer be told again: reviews past keeping, stuck marks of to-dos gone or no longer stuck long.
	for k, at := range told.Reviews {
		if now.Sub(at) > leaderReportsKeep {
			delete(told.Reviews, k)
		}
	}
	for id, at := range told.Stuck {
		if now.Sub(at) > leaderReportsKeep {
			delete(told.Stuck, id)
		}
	}
	if len(out) == 0 {
		return
	}
	if err := s.saveLeaderReportsLocked(ctx); err != nil {
		s.logf("save leader reports: %v (not told: they would be told again)", err)
		b.loaded = false // read the book again next time, as it is in the store
		return
	}
	for _, r := range out {
		if !s.todoEventsOn() {
			break
		}
		if slug := spaces[r.Leader]; slug != "" {
			r.Scope, r.SpaceSlug = "space", slug
			if s.privateSupervisor(ctx, slug) {
				r.Text, r.Link = r.Kind, ""
			}
		}
		r.Level = s.leaderReportLevel(ctx, r.Kind)
		if r.Plan != "" && r.Level == assistantwire.LevelP0 {
			r.Level = assistantwire.LevelP1 // a plan waiting for Start is P1, as its own push (tasks_plan.go)
		}
		s.todoQueue(todoNotice{assistantwire.EventLeaderReport, r})
	}
	if len(stuckSigs) > 0 {
		go func() { // not under the book's lock
			for _, g := range stuckSigs {
				s.signal(g)
			}
		}()
	}
}

// leaderPlan is a plan waiting for the owner's Start and the leader it is of.
type leaderPlan struct {
	plan *TaskPlan
	lead string
}

// leaderPlans are the plans of the last 7 days still waiting for the owner's Start that are a current leader's: made in
// a leader's own conversation, or in the main conversation with a leader as their tasks' supervisor (task_plan
// supervisor). Read from the plans themselves, not the feed (which pages from its oldest item). A conversation whose
// plans cannot be read is left out this time.
func (s *Service) leaderPlans(ctx context.Context, main string, leads []string, now time.Time) []leaderPlan {
	var out []leaderPlan
	for _, conv := range append(slices.Clone(leads), main) {
		if conv == "" {
			continue
		}
		for _, p := range s.openPlans(ctx, conv, now.Add(-7*24*time.Hour)) {
			lead := conv
			if conv == main {
				lead = p.Tasks[0].Supervisor
			}
			if slices.Contains(leads, lead) {
				out = append(out, leaderPlan{plan: p, lead: lead})
			}
		}
	}
	return out
}

// openPlans are conversation's plans made since then that still wait for Start and have tasks, oldest first.
func (s *Service) openPlans(ctx context.Context, conversation string, since time.Time) []*TaskPlan {
	var all []*TaskPlan
	if st := s.store(); st == nil {
		s.tasks.mu.Lock()
		for _, p := range s.tasks.plans {
			if p.Conversation == conversation {
				cp := *p
				cp.Tasks = slices.Clone(p.Tasks)
				all = append(all, &cp)
			}
		}
		s.tasks.mu.Unlock()
	} else {
		rows, err := st.TaskPlans(ctx, conversation)
		if err != nil {
			return nil
		}
		for _, r := range rows {
			all = append(all, planFromRow(r))
		}
	}
	var out []*TaskPlan
	for _, p := range all {
		if p.State == planOpen && len(p.Tasks) > 0 && p.CreatedAt.After(since) {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b *TaskPlan) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// taskStuck is the one stuck rule (#3485, #4352): by the To-dos SOP it sits in Waiting on you, or stopped unfinished
// (PR to merge, Other open, Shelved), and nothing moved for the task estimate × 1.5 (at least 2 hours).
// reached: every machine its agents are on answered (one that did not may be running it).
// leader.report kind stuck and the direction tree's stuck both read it.
// A to-do no agent has worked on yet (notStarted) is stuck only in Waiting on you: elsewhere it has not started, it is
// not stopped (#5846).
func taskStuck(t Todo, tr todoTriage, reached bool, now time.Time) bool {
	if notStarted(t) && tr.Section != triageWaiting {
		return false
	}
	if t.Supervision != nil && t.Supervision.state(t) == reviewUserCheck {
		// The supervisor accepted and handed the final check to the owner: this wait is the owner's, not stalled work
		// a leader report or sigLeaderStuck should nag about.
		return false
	}
	if t.Supervision != nil && t.Supervision.state(t) == reviewParked {
		// Parked until a time still ahead: that explicit external wait owns its own wake-up (parkedDueSignal raises
		// parked_due at Until), so before its deadline it is the recorded plan, not stalled work. Exempt only inside
		// the window: a legacy park with no Until, and a park whose time came (its parked_due can go unanswered, and
		// hand-off parks carry no parked_due at all), stay on this rule so a wait nobody returns from is still told.
		if r := t.Supervision.parking(); r != nil && !r.Until.IsZero() && now.Before(r.Until) {
			return false
		}
	}
	return reached && t.DoneAt == nil && !tr.Last.IsZero() && now.Sub(tr.Last) >= leaderTaskStuckAfter(t) &&
		slices.Contains([]string{triageWaiting, triagePR, triageOther, triageShelved}, tr.Section)
}

// leaderTaskStuckAfter reuses the task's existing estimate and the supervision silence rule.
// Tasks without supervision or an estimate use the same two-hour minimum.
func leaderTaskStuckAfter(t Todo) time.Duration {
	expect := 0
	if t.Supervision != nil {
		expect = t.Supervision.ExpectMinutes
	}
	return silentAfter(expect)
}

// notStarted: no agent has ever worked on to-do t (none linked, not even one let go since), no external responsible
// party owns it (#12712), and it is not a concern (#5846): a piece of a direction a leader recorded with todo_create
// and has not handed out, a Lark topic's to-do, a to-do the user made. The direction tree shows it as planned, and it
// is stuck only while it waits on the owner (taskStuck). A concern waits for the main conversation's answer
// (concerns.go) and keeps the rules it had.
func notStarted(t Todo) bool {
	return len(t.Agents) == 0 && t.Responsible == nil && !t.isConcern()
}

// agentSessionLists are the session lists, by machine, of the machines the tasks' active agents are on, each asked
// once; reached says, by to-do id, whether every machine its agents are on answered.
func (s *Service) agentSessionLists(ctx context.Context, tasks []Todo) (map[string][]proto.Session, map[string]bool) {
	lists := map[string][]proto.Session{}
	failed := map[string]bool{}
	reached := map[string]bool{}
	for _, t := range tasks {
		ok := true
		for _, a := range t.Agents {
			if a.ReleasedAt != nil || a.DismissedAt != nil {
				continue
			}
			if _, asked := lists[a.MachineID]; !asked && !failed[a.MachineID] {
				list, err := s.sessions(ctx, a.MachineID)
				if err != nil {
					failed[a.MachineID] = true
				} else {
					lists[a.MachineID] = list
				}
			}
			ok = ok && !failed[a.MachineID]
		}
		reached[t.ID] = ok
	}
	return lists, reached
}

// leaderReport is one report, named by its key.
func leaderReport(key, lead, kind string, t Todo, text string, at time.Time) assistantwire.LeaderReportEvent {
	sum := sha256.Sum256([]byte(key))
	return assistantwire.LeaderReportEvent{ID: "lrep_" + hex.EncodeToString(sum[:8]), Leader: lead, Kind: kind, Todo: t.ID,
		Text: clip(text, assistantwire.LeaderReportTextMost), Link: t.PRURL, At: at.UTC()}
}

// leaderReportText is a report's line in the owner's language: the task, and why (the review's note for a decision;
// where it is stuck).
func leaderReportText(l i18n.Lang, kind string, t Todo, note, section string) string {
	task := clip(oneLine(t.Title), 120)
	switch kind {
	case assistantwire.LeaderReached:
		return i18n.T(l, "assistant-reports.leader_reached", i18n.Args{"task": task})
	case assistantwire.LeaderDecision:
		if note = clip(oneLine(note), 160); note != "" {
			return i18n.T(l, "assistant-reports.leader_decision_why", i18n.Args{"task": task, "why": note})
		}
		return i18n.T(l, "assistant-reports.leader_decision", i18n.Args{"task": task})
	}
	if section == triageWaiting {
		return i18n.T(l, "assistant-reports.leader_stuck_waiting", i18n.Args{"task": task})
	}
	return i18n.T(l, "assistant-reports.leader_stuck_stopped", i18n.Args{"task": task})
}

// directionIdleSync runs the #33595 B sweep through directionidle; the dedup book lives in that
// component's own settings key and the sweep is serialized by leaderReports' run lock.
func (s *Service) directionIdleSync(ctx context.Context, now time.Time) {
	cfg := s.settings(ctx)
	_, quiet := autopullInQuietHours(cfg, now)
	h := &directionIdleHost{Base: s, s: s, names: map[string]string{}}
	if leads, ok := s.directionLeadIDs(ctx); ok {
		h.names = s.leaderNames(ctx, leads)
	}
	directionidle.Run(ctx, now, directionidle.NewConfig(cfg.DirectionIdleHours, quiet,
		cfg.Main, cfg.BackgroundSupervisor), h)
}

type directionIdleHost struct {
	platform.Base
	s     *Service
	names map[string]string
}

func (h *directionIdleHost) Leads(ctx context.Context) ([]string, bool) {
	return h.s.directionLeadIDs(ctx)
}

// Closed merges the archived-conversation and ended-direction checks. An unreadable archive set
// or direction record returns ok=false, so that lead is skipped fail closed.
func (h *directionIdleHost) Closed(ctx context.Context, lead string) (bool, bool) {
	archived, err := h.s.archiveSnapshot(ctx)
	if err != nil {
		h.Logf("direction idle: archive snapshot: %v", err)
		return false, false
	}
	if archived[lead] != nil {
		return true, true
	}
	d, _, loaded := h.s.directionSnapshot(ctx, lead)
	if !loaded {
		return false, false
	}
	return d.EndedAt != nil, true
}

func (h *directionIdleHost) Wake(ctx context.Context, lead string, now time.Time) (directionwake.State, bool) {
	return h.s.directionWakeCheck(ctx, lead, "", now)
}

// LastTurnEnd reads the live session's triaged work-turn time, else its update time.
func (h *directionIdleHost) LastTurnEnd(ctx context.Context, lead string) (time.Time, bool) {
	machine := h.s.directionMachine(ctx, h.s.settings(ctx), lead)
	if machine == "" {
		return time.Time{}, false
	}
	sess, ok := h.s.session(ctx, machine, lead)
	if !ok {
		return time.Time{}, false
	}
	return fleetstate.EndedAt(sess), true // the root endedAt helper moved into fleetstate (#34556)
}

func (h *directionIdleHost) Seat(ctx context.Context, lead string) (string, string) {
	seat, _ := h.s.activeSupervisor(ctx, lead)
	space := seat.Space
	if !seat.IsSpace() {
		// A direction seat carries no space_slug (assistant_supervisors CHECK); its space is the conversation's own,
		// resolved the same way the tools resolve a caller's space (#33595 privacy).
		space = h.s.agentCallerSpace(ctx, h.s.directionMachine(ctx, h.s.settings(ctx), lead), lead)
	}
	return h.names[lead], space
}

func (h *directionIdleHost) Raise(lead, space, key, detail string) {
	h.s.signal(superviseSignal{To: h.s.settings(context.Background()).Main, RaisedBy: lead,
		SpaceSlug: space, Kind: sigDirectionIdle, Key: key, Detail: detail})
}
