package assistant

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ---- the turns a task's completion was handled for (#5718) ----
//
// Completion handling (the receipt, the judgment, the supervision message: tasks_follow.go, done.go,
// supervise_events.go) used to start only where a session list said working and a later one done or idle. A node
// whose inventory never says working for a runtime (idle, done or unknown through the whole turn), a manager that was
// down or disconnected while the turn ended, and a list that arrives out of order all left a finished turn with
// nothing, or handled it twice.
//
// Here completion is reconciled by session and turn instead. The runtime closes a turn in its transcript (turnEndOf),
// and that end names the turn. The ledger below, kept in the database, says for each open task which turn of which
// session was taken up, the judgment written for it and whether its supervision signal was told:
//
//   - the receipt of (task, machine, session, turn) has one feed id (receiptID): written once, whoever writes it;
//   - a turn taken up again (the same end told twice, a stale working row before it, a manager started again) gets
//     no second judgment: the one on the ledger is put back, or made now when there is none yet (turnAgain);
//   - its signal is told once: the ledger keeps what was told, and a manager started again tells what was not;
//   - the supervision sweep reads the transcript of a supervised task whose agents look stopped and whose rows moved
//     since it last looked, and takes up a closed turn the ledger does not have (watchTurn, recoverTurn), through the
//     end's own handler (settleTurn, tasks_follow.go): nothing of the task is changed for an end that handler refuses
//     or puts off, and a look that cannot finish is tried again ever later, or not at all where looking cannot help.
//
// A turn the runtime did not close in its transcript (an older runtime, a transcript that cannot be read) has no
// name: it is handled as before, from the working → stopped edge alone, and the sweep does not take it up. When its
// end record shows later (the node can say stopped before the runtime wrote it), the turn the ledger has is
// recognised as that one and gets its name (sameUnnamed): it is not a new turn.

// taskTurnsKey is the setting the ledger is kept in, with the stages and the supervision deduplication (no migration).
const taskTurnsKey = "assistant.task_turns"

var (
	// turnRecoverMost is how many transcripts the supervision sweep reads at one time looking for a turn that ended
	// unheard: the rest wait for the next tick.
	turnRecoverMost = 4
	// turnJudgeTries is how often the sweep has a turn judged whose judgment did not land; when the last one does not
	// land either, the turn is told unjudged.
	turnJudgeTries = 3
	// receiptRetryAfter is how long after a look that could not ask the task's agents again the turn end is looked at
	// once more (taskTurnSettled).
	receiptRetryAfter = 30 * time.Second
	// turnRetryBase and turnRetryMost space the sweep's looks at a row that stays as it is while a look at it could not
	// finish (the node did not answer the read, the judgment did not land): the next tick, then turnRetryBase doubled
	// each time, turnRetryMost at most. A row that moved is looked at on the next tick whatever came before.
	turnRetryBase = time.Minute
	turnRetryMost = 10 * time.Minute
)

// What a turn on the ledger got: a done receipt (and then a judgment), an interrupted one (nothing to judge), or
// nothing (turnBefore): it ended before the ledger began, before its agent was the task's or before the task was
// opened again, or its end was refused as the task stood (cancelled, a meeting's turn). The sweep makes nothing of
// such a turn again; an end that is told for it is handled as any first one.
const (
	turnDone        = "done"
	turnLoopNoop    = "loop_noop"
	turnPlaceholder = "placeholder"
	turnInterrupted = "interrupted"
	turnBefore      = "before"
)

type turnClose struct {
	Key       string
	At        time.Time
	recovered bool
}

func turnEndOf(items []proto.Item) (turnClose, bool) {
	key, at := transcript.LastTurnEnd(items)
	return turnClose{Key: key, At: at}, key != ""
}

func turnEndForSession(row proto.Session, items []proto.Item) (turnClose, bool) {
	key, at := transcript.LastTurnEndForSession(row, items)
	return turnClose{Key: key, At: at}, key != ""
}

// taskTurn is the latest turn of a task that completion handling took up: which session's, the turn's end (Key; ""
// when its transcript named none), the item that opens it (Open: the prompt, when the transcript was read), the
// session's row then (Rev: the transcript's size; Seen: the row's time, which is its node's word for when the
// transcript was last written to), what it got (State), the stretch of work it closed (Work, as the judgment and the
// signals name it), the judgment written for it and the signal it raised. Receipt: a turn with no Key has its done
// receipt in the feed (a named one's receipt is found there by its id).
type taskTurn struct {
	LoopNoop       *nativeLoopNoopStreak `json:"loop_noop,omitempty"`
	Machine        string                `json:"machine"`
	Session        string                `json:"session"`
	Key            string                `json:"key,omitempty"`
	Open           string                `json:"open,omitempty"`
	Rev            int64                 `json:"rev,omitempty"`
	Seen           time.Time             `json:"seen,omitzero"`
	RecoveredEndAt time.Time             `json:"recovered_end_at,omitzero"` // transcript end when the manager recovered a missed start
	State          string                `json:"state"`
	Work           time.Time             `json:"work"`
	At             time.Time             `json:"at"`
	Receipt        bool                  `json:"receipt,omitempty"`
	// JudgeFailures counts failed judgment passes while Judged is still nil; JudgeError keeps the latest service or
	// parse failure for diagnostics. Both survive a manager restart and reset when a new stretch of work starts.
	JudgeFailures int         `json:"judge_failures,omitempty"`
	JudgeError    string      `json:"judge_error,omitempty"`
	Judged        *turnJudged `json:"judged,omitempty"`
	// Set only when loading a judgment interrupted before its supervisor signal was recorded.
	restoreUnlinked bool
	Signal          *turnSignal `json:"signal,omitempty"`
	// Silent: the turn, taken up as interrupted, had no output at all (proto.TurnErrorNoOutput, or
	// proto.TurnErrorStopped when Persona's Stop interrupted it): what the Agent's row says of it (silent_turns.go).
	Silent string `json:"silent,omitempty"`
	// Placeholder: the streak of consecutive placeholder-only turns this one continues (supervise_placeholder_resume.go).
	Placeholder *placeholderStreak `json:"placeholder,omitempty"`
}

// turnJudged is the judgment written for a turn: the judge's check, the error when it could not say (the supervisor
// was told unjudged), or why the hub does not judge the task at all (Skip, autoDoneSkip).
type turnJudged struct {
	RetryAt   time.Time           `json:"retry_at,omitzero"`
	Deferred  *deferredTaskAction `json:"deferred,omitempty"`
	Check     taskDoneCheck       `json:"check"`
	Run       *db.TodoRun         `json:"run,omitempty"`
	ReasonKey string              `json:"reason_key,omitempty"`
	Unlinked  []unlinkedPane      `json:"agy_unlinked,omitempty"`
	Err       string              `json:"err,omitempty"`
	Skip      string              `json:"skip,omitempty"`
	At        time.Time           `json:"at"`
}

func (e taskTurn) judgmentRetryDue(now time.Time) bool {
	return e.Judged != nil && taskapp.JudgmentRetryDue(e.Judged.RetryAt, e.Judged.At, e.Judged.Err, e.Signal != nil && e.Signal.JudgeDown, taskDoneRecoveryInterval, now)
}

// turnSignal is the supervision signal a turn's outcome raised, and when a supervision message carried it (nil: not yet).
type turnSignal struct {
	Kind      string     `json:"kind"`
	Key       string     `json:"key"`
	Machine   string     `json:"machine,omitempty"`
	Recipient string     `json:"recipient,omitempty"`
	Detail    string     `json:"detail,omitempty"`
	Handoff   bool       `json:"handoff,omitempty"`
	Told      *time.Time `json:"told,omitempty"`
	// JudgeDown: superviseSignal.JudgeDown, so a replay after a restart is batched as the first telling was.
	JudgeDown  bool `json:"judge_down,omitempty"`
	Unfinished bool `json:"unfinished,omitempty"` // ordinary not_done judgment, never a decision or delivery failure
	Unlinked   bool `json:"agy_unlinked,omitempty"`
}

func (sig *turnSignal) matches(g superviseSignal) bool {
	return sig != nil && taskapp.TurnSignalMatches(sig.Kind, sig.Key, sig.Recipient, g.Kind, g.Key, g.Recipient, g.To)
}

// replayTurnSignal queues only the still-current, untold ledger signal. Recovery can wait on Inbox I/O while
// another turn is taken or judged: replay must never use signal's normal path to replace that newer ledger entry.
func (s *Service) replayTurnSignal(todo string, expected taskTurn) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	current, ok := b.doc.Turns[todo]
	if !b.loaded || !ok || current.Machine != expected.Machine || current.Session != expected.Session ||
		current.Key != expected.Key || current.Open != expected.Open || !current.Seen.Equal(expected.Seen) {
		return
	}
	sig := current.Signal
	if sig == nil || expected.Signal == nil || sig.Told != nil || *sig != *expected.Signal {
		return
	}
	if s.outageHoldCoversTurn(todo, sig.Kind, sig.Key) {
		return // already folded into an active outage hold; do not replay separately
	}
	// Keep the ledger lock until queued, so an obsolete replay cannot replace a newer pending signal.
	// The digest releases its mutex before consulting or marking the turn ledger.
	g := superviseSignal{Todo: todo, Kind: sig.Kind, Key: sig.Key, Machine: sig.Machine, Recipient: sig.Recipient, Detail: sig.Detail, Handoff: sig.Handoff,
		JudgeDown: sig.JudgeDown, Unfinished: sig.Unfinished}
	if d := current.deferredAction(); d != nil && d.ResultID != "" && sig.Kind == sigReview && sig.Key == taskapp.ResultSignalKey(d) {
		if d.Outcome != "" {
			return
		}
		g.TaskResultID, g.To = string(d.ResultID), d.Parent
	}
	if sig.Unlinked && current.Judged != nil {
		g.Unlinked = current.Judged.Unlinked
	}
	s.queueSignal(g)
}

// settled: nothing is left to do for the turn: it is judged (or has nothing to judge) and what it raised was told.
func (e taskTurn) settled() bool {
	d := e.deferredAction()
	return roundbind.TurnSettled(e.State == turnDone, e.Judged != nil, d != nil, d != nil && d.Outcome != "", e.Signal != nil, e.Signal != nil && e.Signal.Told != nil)
}

// of: e is the turn that ended at end in session c.
func (e taskTurn) of(c proto.Session, end turnClose) bool {
	return end.Key != "" && e.Key == end.Key && e.Machine == c.MachineID && proto.SessionNamesID(c, e.Session)
}

func (e taskTurn) stands(c proto.Session, items []proto.Item) bool {
	return taskapp.AnswerStands(e.Machine, e.Session, e.Seen, c, items)
}

func turnOpen(items []proto.Item) string { return taskapp.TurnOpenItemID(items) }

func (e taskTurn) sameUnnamed(c proto.Session, items []proto.Item, end turnClose) bool {
	return taskapp.SameUnnamedTurn(e.Key, e.State, e.Machine, e.Session, e.Open, e.Rev, e.Seen, c, items, end.Key, end.At)
}

func (e taskTurn) sameRow(c proto.Session) bool {
	return e.State != turnBefore && e.Rev != 0 && e.Rev == c.Rev && e.Machine == c.MachineID && e.Session == c.SessionID
}

func receiptID(todo string, e taskTurn) string {
	return taskapp.TurnReceiptID(todo, e.Machine, e.Session, e.Key)
}

// taskTurnsDoc is the ledger as it is kept: the turns by todo, and since when it is kept (a turn that ended before
// was handled, or not, by a manager that kept none: it is not taken up again).
type taskTurnsDoc struct {
	Since            time.Time                 `json:"since"`
	Turns            map[string]taskTurn       `json:"turns"`
	InboxEvents      map[string]taskInboxEvent `json:"inbox_events,omitempty"`
	CloseDeclines    map[string]time.Time      `json:"close_declines,omitempty"`
	ResumedRecovered map[string]time.Time      `json:"resumed_recovered,omitempty"`
	UnconfirmedStart map[string]string         `json:"unconfirmed_start,omitempty"`
	// RoundsClosed is, by open task, when a judgment last closed its round (turnJudged, roundClosed): kept with the
	// judgment, it outlives the turn, a restart and a round record that cannot be read (roundLink).
	RoundsClosed map[string]time.Time `json:"rounds_closed,omitempty"`
	// Started is, by open task, when its first round was heard to start, for the resumed mark it gets none of (roundStarted).
	Started map[string]time.Time `json:"started,omitempty"`
}

// turnLook is the row of a task's last agent as the sweep last looked at it: it looks again when the row moved. A row
// moved when its status changed or its transcript was written to. Rev says the latter (the transcript's size, or the
// runtime's own revision: proto.Session.Rev changes whenever the transcript does), so the row's time is left out
// where there is one: a node's lists can carry a later UpdatedAt for a transcript that did not change (its metadata
// is read up to a few seconds late, and a list that only says sizes moved leaves the time as it was). A row with no
// Rev has only its time to go by.
type turnLook struct {
	Machine, Session, Status string
	Rev                      int64
	UpdatedAt                time.Time
}

type turnRecoveryKey struct {
	Todo, Machine, Session string
}

func lookOf(c proto.Session) turnLook {
	look := turnLook{Machine: c.MachineID, Session: c.SessionID, Status: c.Status, Rev: c.Rev}
	if c.Rev == 0 {
		look.UpdatedAt = c.UpdatedAt
	}
	return look
}

// turnsState is the ledger and what this manager remembers about it; the maps are by todo unless said otherwise.
//
// Lock order: mu (the ledger, held across its database reads and writes) and the task lock s.tasks.mu are never held
// at the same time, in either order; jmu (the judging marks) is a leaf, taken under either of them or alone, and
// nothing is locked and no I/O is done while it is held.
//
// So a ledger write that does not come back keeps the ledger's own callers waiting, and nobody who holds the task
// lock: that one is taken all over the package (starting tasks, routing messages, cards, stages).
type turnsState struct {
	mu     sync.Mutex
	loaded bool
	doc    taskTurnsDoc
	rev    int64 // the ledger's revision as read or written here last (roundbind.Judging.WriteWhole): none is written over another
	// again: the judgment on the ledger is being put back (turnAgain): the signal it raises is the one told already.
	again map[string]bool
	// looked and retry are per task/recipient: one unreadable transcript must not hold up a peer.
	// recovering serializes a task's reads; tries counts its unfinished judgments.
	looked     map[turnRecoveryKey]turnLook
	recovering map[string]bool
	tries      map[string]int
	retry      map[turnRecoveryKey]turnRetry
	// judging: the task's turn ends being handled, from a receipt's reservation to its judgment (drainInflight waits
	// for them). Set and read under the task lock (settleTurn, turnStartHeard), it never waits for the ledger; the
	// ledger's looks read it with mu held (settling), so what they read of the ledger and the marks is one moment's.
	judging roundbind.Judging
	rounds  roundbind.RoundBases // where each open task's round starts on its links (markRound)
	jmu     sync.Mutex
	// out: a done judgment of the task is being made (autoFinishTask), under jmu. A look that takes the same turn up
	// again does not ask the model alongside it: it leaves a follow-up that judges the turn when that judgment ends
	// without landing (turnAgain, #13711). The mark is gone once the judgment lands, fails or times out, so a turn is
	// never left marked as being judged, and no look waits on it.
	out map[string]*judgmentOut
	// proofs binds transcript proof caches (closed / aborted / openRow / resumedLooked) to the node connection generation.
	proofs roundbind.ProofCache
	// placeholderFails counts consecutive transient send failures for one placeholder turn (supervise_placeholder_resume.go).
	placeholderFails map[placeholderFailKey]int
	recover          roundbind.RecoverGate
}

// judgmentOut counts the done judgments of a task being made, and what runs once the last one has ended.
type judgmentOut struct {
	n     int
	after []func()
}

// judgingTurn marks a done judgment of todo as being made and answers what ends the mark (autoFinishTask). The
// follow-ups left meanwhile (afterJudgment) run once the last judgment of todo being made has ended, in a goroutine of
// their own.
func (s *Service) judgingTurn(todo string) (end func()) {
	b := &s.tasks.turns
	b.jmu.Lock()
	defer b.jmu.Unlock()
	o := b.out[todo]
	if o == nil {
		o = &judgmentOut{}
		roundbind.SetMapEntry(&b.out, todo, o)
	}
	o.n++
	return func() {
		b.jmu.Lock()
		o.n--
		var after []func()
		if o.n == 0 {
			after, o.after = o.after, nil
			if b.out[todo] == o {
				delete(b.out, todo)
			}
		}
		b.jmu.Unlock()
		if len(after) > 0 { // counted for the drain, and none run once stopped for good (stopTasks)
			b.judging.Go(context.Background(), todo, func(context.Context) {
				for _, f := range after {
					f()
				}
			})
		}
	}
}

// afterJudgment leaves f to run once the done judgments of todo being made now have ended, and says whether one was;
// false: none is, f is not kept.
func (s *Service) afterJudgment(todo string, f func()) bool {
	b := &s.tasks.turns
	b.jmu.Lock()
	defer b.jmu.Unlock()
	o := b.out[todo]
	if o == nil {
		return false
	}
	o.after = append(o.after, f)
	return true
}

// startRow is the row of a session that showed its turn starting: its transcript's size and its time (Rev and
// UpdatedAt of proto.Session). Zero: not known (the hub's own turn start).
type startRow struct {
	Rev        int64
	At         time.Time
	NativeLoop bool
	GoalTurn   bool // Codex goal continuation, not an external wake; keeps a supervisor's park
	FromList   bool
}

// startBeforeTakenTurn: the start row of session machine/session is older than the row the ledger took todo's turn up
// at, both by its transcript's size and by its time. The list told that start before that turn ended, and the handling
// of the list came after the end was taken up (a sweep can read a session before its queued list events are handled):
// it is the start of the turn taken up, not a new one (#13711). Rev is the transcript's size, which only a rewrite of
// the transcript makes smaller; a newer time then still shows a real new start. Anything not known answers false.
func (s *Service) startBeforeTakenTurn(todo, machine, session string, row startRow) bool {
	if row.Rev == 0 || row.At.IsZero() {
		return false
	}
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.doc.Turns[todo]
	return ok && e.State != turnBefore && e.Machine == machine && e.Session == session && e.Rev != 0 && !e.Seen.IsZero() &&
		row.Rev < e.Rev && !row.At.After(e.Seen)
}

// settling: the end of a turn of todo is being handled right now (judging). Callable with the task lock or the
// ledger's mutex held, or neither (its lock is a leaf).
func (b *turnsState) settling(todo string) bool {
	return b.judging.Has(todo)
}

// turnRetry: n looks at row look, over the node's connection that began at conn, could not finish; the next is due
// at at. A row that moved or a node that connected again is looked at on the next tick.
type turnRetry struct {
	look turnLook
	conn time.Time
	n    int
	at   time.Time
}

// turnsLocked reads the ledger once; b.mu is held. False when the database could not be read: nothing is taken from
// the ledger then, and completion goes on as it does without one. A fresh ledger records its starting time immediately.
func (s *Service) turnsLocked(ctx context.Context) bool {
	return s.turnsLoadLocked(ctx, true)
}

// turnsReadLocked loads the ledger for a read-only decision without writing an empty fresh ledger. A later matching
// state change still saves through saveTurnsLocked; no match means no unnecessary write.
func (s *Service) turnsReadLocked(ctx context.Context) bool {
	return s.turnsLoadLocked(ctx, false)
}

func (s *Service) turnsLoadLocked(ctx context.Context, persistFresh bool) bool {
	b := &s.tasks.turns
	if b.loaded {
		return true
	}
	doc, fresh, rev := taskTurnsDoc{}, true, int64(0)
	st := s.store()
	if st != nil {
		found, err := false, error(nil)
		if rev, found, err = roundbind.ReadWhole(ctx, st, taskTurnsKey, &doc); err != nil {
			s.logf("task turns: %v", err)
			return false
		}
		fresh = !found
	}
	if doc.Turns == nil {
		doc.Turns = map[string]taskTurn{}
	}
	if doc.Since.IsZero() {
		doc.Since = time.Now().UTC()
	}
	for id, e := range doc.Turns {
		if e.State == turnDone && e.Signal == nil && e.Judged != nil && len(e.Judged.Unlinked) > 0 && e.Judged.Err == "" && e.Judged.Skip == "" {
			e.restoreUnlinked = true
			doc.Turns[id] = e
		}
	}
	b.doc, b.loaded, b.rev = doc, true, rev
	s.restoreQuietTurns(doc.Turns)
	if fresh && persistFresh && st != nil { // since when it is kept must outlive this manager
		_ = s.saveTurnsLocked(ctx)
	}
	return b.loaded
}

// saveTurnsLocked writes the ledger, unless it was not read again since a write of it failed; b.mu is held. A write
// that fails leaves it unread (the store may have another ledger now, or this one: storeTurnsLocked).
func (s *Service) saveTurnsLocked(ctx context.Context) error {
	if !s.tasks.turns.loaded {
		return errors.New("task turns: not read again since a write failed")
	}
	err := writeTurnsLocked(ctx, s)
	if err != nil {
		s.tasks.turns.loaded = false
		s.logf("task turns: %v", err)
	}
	return err
}

// writeTurnsLocked writes the ledger whole, so never over another service's (roundbind.Judging.WriteWhole), and none
// once stopped for good (the next service may have read the store); b.mu is held.
func writeTurnsLocked(ctx context.Context, s *Service) error {
	if st := s.store(); st != nil {
		return s.tasks.turns.judging.WriteWhole(ctx, st, taskTurnsKey, &s.tasks.turns.rev, s.tasks.turns.doc)
	}
	return nil
}

// pruneTurns takes the turns of todos closed or gone off the ledger (the sweep, each tick; a write only when there is
// one to take off): the ledger holds one turn for each open task that had one, no more. A closed task that is opened
// again starts from what ends after that (recoverTurn), and a turn's receipt keeps its one id in the feed.
func (s *Service) pruneTurns(ctx context.Context) {
	// The verdicts and Stops kept past their time (silent_turns.go); the apps are told the rows that lose one.
	for m := range s.pruneQuiet(time.Now(), "", nil) {
		s.tasks.turns.judging.Go(ctx, "", func(context.Context) { s.publishSessions(m) }) // drained with judging
	}
	if s.todosLoaded() { // the starts of the rounds of tasks no longer open (markRound)
		s.tasks.turns.rounds.Keep(ctx, s.tasks.turns.judging.Gated(s.store()), func(id string) bool { t, ok := s.todoNow(id); return ok && t.DoneAt == nil })
	}
	b := &s.tasks.turns
	b.mu.Lock()
	if !s.turnsLocked(ctx) || len(b.doc.Turns)+len(b.doc.InboxEvents)+len(b.doc.CloseDeclines)+len(b.doc.ResumedRecovered)+len(b.doc.UnconfirmedStart)+len(b.doc.RoundsClosed)+len(b.doc.Started) == 0 && !b.proofs.HasRows() {
		b.mu.Unlock()
		return
	}
	ids := taskapp.AppendMapKeys(make([]string, 0, len(b.doc.Turns)+len(b.doc.ResumedRecovered)), b.doc.Turns)
	for _, e := range b.doc.InboxEvents {
		ids = append(ids, e.Todo)
	}
	ids = taskapp.AppendMapKeys(taskapp.AppendMapKeys(taskapp.AppendMapKeys(taskapp.AppendMapKeys(taskapp.AppendMapKeys(ids, b.doc.CloseDeclines), b.doc.ResumedRecovered), b.doc.UnconfirmedStart), b.doc.RoundsClosed), b.doc.Started)
	hasRowCache := b.proofs.HasRows()
	b.mu.Unlock()
	var gone []string
	var activeRefs map[[2]string]bool
	asked := time.Now() // a close after this is of the task opened again: it stays
	s.todos.mu.RLock()
	if s.todos.loaded {
		for _, id := range ids {
			if t := s.todos.todos[id]; t == nil || t.DoneAt != nil {
				gone = append(gone, id)
			}
		}
		if hasRowCache {
			activeRefs = map[[2]string]bool{}
			for _, t := range s.todos.todos {
				if t == nil || t.DoneAt != nil {
					continue
				}
				for _, a := range t.Agents {
					if a.active() {
						activeRefs[[2]string{a.MachineID, a.SessionID}] = true
					}
				}
			}
		}
	}
	s.todos.mu.RUnlock()
	if len(gone) == 0 && activeRefs == nil {
		return
	}
	b.mu.Lock()
	b.proofs.Prune(activeRefs)
	if len(gone) == 0 {
		b.mu.Unlock()
		return
	}
	for _, id := range gone {
		if e, ok := b.doc.Turns[id]; ok {
			b.proofs.ClearRef(e.Machine, e.Session)
		}
		delete(b.doc.Turns, id)
		delete(b.doc.CloseDeclines, id)
		delete(b.doc.ResumedRecovered, id)
		delete(b.doc.UnconfirmedStart, id)
		delete(b.doc.Started, id)
		taskapp.DeleteMatching(b.doc.RoundsClosed, func(k string, at time.Time) bool { return k == id && !at.After(asked) })
		b.proofs.DeleteTodo(id)
		delete(b.tries, id)
		taskapp.DeleteMatching(b.placeholderFails, func(k placeholderFailKey, _ int) bool { return k.Todo == id })
		dropRec := func(k turnRecoveryKey) bool {
			if k.Todo != id {
				return false
			}
			b.proofs.ClearClosed(k.Machine, k.Session)
			return true
		}
		taskapp.DeleteMatching(b.looked, func(k turnRecoveryKey, _ turnLook) bool { return dropRec(k) })
		taskapp.DeleteMatching(b.retry, func(k turnRecoveryKey, _ turnRetry) bool { return dropRec(k) })
		taskapp.DeleteMatching(b.doc.InboxEvents, func(_ string, e taskInboxEvent) bool { return e.Todo == id })
	}
	s.saveTurnsLocked(ctx)
	b.mu.Unlock()
}

// turnOf is the turn the ledger has for todo.
func (s *Service) turnOf(ctx context.Context, todo string) (taskTurn, bool) {
	e, ok, _ := s.turnLookup(ctx, todo)
	return e, ok
}
func (s *Service) turnLookup(ctx context.Context, todo string) (taskTurn, bool, bool) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.turnsLocked(ctx) {
		return taskTurn{}, false, false
	}
	e, ok := b.doc.Turns[todo]
	return e, ok, true
}

// takeTurn puts on the ledger that task t's stretch of work since since ended with the turn that closed at end in
// its agent last (items: that turn as read, none when the read failed; named: it had an end), and got state. again:
// the ledger has that very turn already, so it was taken up before, by this manager or one before it; the turn as
// the ledger has it is answered then. The ledger's turn is this one when it has the same end; when it was taken with
// no end yet and this is that turn (sameUnnamed: it gets its name now); or when no end is known now either and
// nothing was written to the transcript since (sameRow).
func (s *Service) takeTurn(ctx context.Context, t Todo, last proto.Session, items []proto.Item, end turnClose, named bool, since time.Time, state string) (e taskTurn, again bool) {
	return s.takeTurnAs(ctx, t, last, items, end, named, since, state, "", "")
}

// takeTurnAs is takeTurn for an interrupted turn with no output (silent: its kind, silent_turns.go), kept on the ledger
// in the same write that takes the turn up: a manager that stops between the two never has the turn without it. A
// turn taken before without it (an older manager) gets it now.
func (s *Service) takeTurnAs(ctx context.Context, t Todo, last proto.Session, items []proto.Item, end turnClose, named bool, since time.Time, state, silent, loopEvidence string) (e taskTurn, again bool) {
	if !named {
		end = turnClose{}
	}
	fresh := taskTurn{Machine: last.MachineID, Session: last.SessionID, Key: end.Key, Open: turnOpen(items), Rev: last.Rev,
		Seen: last.UpdatedAt.UTC(), State: state, Work: since.UTC(), At: time.Now().UTC(), Silent: silent}
	if end.recovered {
		fresh.RecoveredEndAt = end.At
	}
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.turnsLocked(ctx) {
		return fresh, false
	}
	// A turn the sweep kept as seen (turnBefore) is not one taken up: that only says the sweep makes nothing of it. An
	// end that is told for it is handled as any first one.
	cur, ok := b.doc.Turns[t.ID]
	stands := state == turnDone && cur.stands(last, items)
	if ok && cur.State != turnBefore && (cur.of(last, end) || cur.sameUnnamed(last, items, end) || !named && cur.sameRow(last) || stands) {
		workChanged := !cur.Work.Equal(since)
		changed := workChanged || cur.Rev != last.Rev
		if stands && cur.Key != end.Key {
			cur.Key, cur.Open, cur.Receipt, changed = end.Key, fresh.Open, true, true // its receipt is out under the end before
		} else if named && cur.Key == "" {
			cur.Key, cur.Open, changed = end.Key, fresh.Open, true // its name, now that the transcript has it
		}
		if cur.RecoveredEndAt.IsZero() && end.recovered {
			cur.RecoveredEndAt, changed = end.At, true
		}
		if workChanged && !end.recovered {
			cur.RecoveredEndAt = time.Time{}
		}
		if silent != "" && cur.State == turnInterrupted && cur.Silent == "" {
			cur.Silent, changed = silent, true
		}
		if changed {
			if workChanged && cur.deferredAction() != nil {
				cur.Judged, cur.Signal = nil, nil
			}
			if workChanged && cur.Judged == nil {
				cur.JudgeFailures, cur.JudgeError = 0, "" // judge the latest stretch with a fresh retry budget
			}
			cur.Work, cur.Rev, cur.Seen = since.UTC(), last.Rev, last.UpdatedAt.UTC() // the stretch it closes now, as the judgment and the signals name it
			b.doc.Turns[t.ID] = cur
			s.saveTurnsLocked(ctx)
		}
		if named {
			s.projectReviewTurn(ctx, t, last, end, cur.State)
		}
		return cur, true
	}
	if named {
		s.projectReviewTurn(ctx, t, last, end, state)
	}
	if state == turnLoopNoop {
		fresh.LoopNoop = nextNativeLoopNoop(t, b.doc.Turns[t.ID], last, nativeLoopStart(items), end.At, loopEvidence)
	}
	b.doc.Turns[t.ID] = fresh
	delete(b.tries, t.ID)
	for key := range b.placeholderFails {
		if key.Todo == t.ID {
			delete(b.placeholderFails, key)
		}
	}
	s.saveTurnsLocked(ctx)
	return fresh, false
}

// turnReceipted keeps on the ledger that todo's turn, taken up with no end to name it, has its done receipt in the
// feed: found under its name later (sameUnnamed), it gets no second one.
func (s *Service) turnReceipted(ctx context.Context, todo string) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		return
	}
	if e, ok := b.doc.Turns[todo]; ok && (e.State == turnDone || e.State == turnInterrupted) && !e.Receipt {
		e.Receipt = true
		b.doc.Turns[todo] = e
		s.saveTurnsLocked(ctx)
	}
}

// turnSeen keeps on the ledger that the turn closed at end in task todo's agent last is one the sweep makes nothing
// of (turnBefore). A superseded entry may be replaced only while it still matches the unjudged stretch.
// looked false: the ledger does not have it, and the turn is looked at again.
func (s *Service) turnSeen(ctx context.Context, todo string, last proto.Session, end turnClose, superseded *taskTurn) (looked bool) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.turnsLocked(ctx) {
		return false
	}
	if cur, ok := b.doc.Turns[todo]; superseded != nil {
		if !ok || b.settling(todo) || !cur.of(last, end) || cur.State != turnDone || cur.Judged != nil || !cur.Work.Equal(superseded.Work) {
			return false
		}
	} else if ok && !cur.settled() {
		return true // the turn the ledger has is still owed its judgment or its telling: it stays (the row is not read again as it is)
	}
	b.doc.Turns[todo] = taskTurn{Machine: last.MachineID, Session: last.SessionID, Key: end.Key, Rev: last.Rev, State: turnBefore, At: time.Now().UTC()}
	return s.saveTurnsLocked(ctx) == nil // else looked at again, once the ledger is read again
}

// turnStartHeard: a start of task id's work was heard that no receipt closed yet (heard), and whether a look is
// handling an end of it right now (settling). Both are read under the task lock, under which settleTurn sets the
// reservation and the mark together: there is no moment at which this sees the one without the other. The ledger
// is not asked (turnsState's lock order).
func (s *Service) turnStartHeard(id string) (heard, settling bool) {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	work, started := s.tasks.working[id]
	receipt, receipted := s.tasks.receipted[id]
	return started && !(receipted && !receipt.Before(work)), s.tasks.turns.settling(id)
}

// turnJudged keeps todo's judgment on the ledger (c; err: the judge could not say; skip: not judged; one turnAgain puts
// back is there already) and, unless it closes the task (WouldClose), its round's close in the same write (closed; for
// a Re-check with no turn, the close alone). stored: the store has it; only then may what it causes follow.
func (s *Service) turnJudged(ctx context.Context, todo string, c taskDoneCheck, err error, skip string) (closed time.Time, stored bool) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.again[todo] || !s.turnsLocked(ctx) {
		return closed, b.again[todo]
	}
	at, closes := time.Now().UTC(), err == nil && skip == "" && !c.WouldClose
	if e, ok := b.doc.Turns[todo]; ok && e.State == turnDone {
		j := &turnJudged{Check: c, Run: c.run, ReasonKey: c.reasonKey, Unlinked: c.unlinked, Skip: skip, At: at}
		if err != nil {
			j.Err = clip(oneLine(err.Error()), 300) // only that it failed is used again; a model service's error can be a page
			if c.Verdict != verdictNeedsUser && skip == "" {
				j.RetryAt = j.At.Add(taskDoneRecoveryInterval)
			}
		}
		e.Judged, e.restoreUnlinked = j, false
		b.doc.Turns[todo] = e
	} else if !closes {
		return closed, true
	}
	if closes {
		closed = at
		roundbind.CloseRound(&b.doc.RoundsClosed, todo, at)
		delete(b.doc.Started, todo) // the next start opens the next stretch (roundStarted)
	}
	if !storeTurnsLocked(ctx, s, func(doc taskTurnsDoc) bool {
		j := doc.Turns[todo].Judged
		return j != nil && j.At.Equal(at) || doc.RoundsClosed[todo].Equal(at)
	}) {
		return time.Time{}, false
	}
	if skip == "" {
		models.MarkJudgeSaved(ctx)
	}
	return closed, true
}

// storeTurnsLocked writes the ledger, a failed write tried twice more, and says whether the store has it (kept): one
// still failing may be stored all the same (an error after its commit), so the ledger is read again from the store,
// and nothing is written over it until it is (saveTurnsLocked); b.mu is held.
func storeTurnsLocked(ctx context.Context, s *Service, kept func(taskTurnsDoc) bool) bool {
	for range 2 {
		if s.tasks.turns.loaded && writeTurnsLocked(ctx, s) == nil {
			return true
		}
	}
	return s.saveTurnsLocked(ctx) == nil || s.turnsReadLocked(ctx) && kept(s.tasks.turns.doc)
}

// markClosed marks task id's round as closed at *closed once its caller returns (zero: none closed; markRound).
func markClosed(ctx context.Context, s *Service, id string, closed *time.Time) {
	if !closed.IsZero() {
		s.markRound(ctx, id, *closed)
	}
}

// roundClosed is when the ledger says a judgment of task todo last closed its round (ok false: it cannot be read). A
// later close at at, as a deferred review's once released, is stored first: ok false as well if the store lacks it.
func roundClosed(ctx context.Context, s *Service, todo string, at time.Time) (closed time.Time, ok bool) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if ok = s.turnsLocked(ctx); ok && at.After(b.doc.RoundsClosed[todo]) {
		roundbind.CloseRound(&b.doc.RoundsClosed, todo, at)
		ok = storeTurnsLocked(ctx, s, func(doc taskTurnsDoc) bool { return !doc.RoundsClosed[todo].Before(at) })
	}
	return b.doc.RoundsClosed[todo], ok
}

// discardTurnJudgment invalidates a verdict of work superseded by new work or a
// changed runtime. Other judgments keep their existing replay behavior.
func (s *Service) discardTurnJudgment(ctx context.Context, todo string, work time.Time, deferredOnly bool) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.turnsLocked(ctx) {
		return
	}
	if e, ok := b.doc.Turns[todo]; ok && e.State == turnDone &&
		(!deferredOnly && e.Work.Equal(work) || deferredOnly && e.deferredAction() != nil) {
		e.Judged = nil
		if e.Signal != nil && e.Signal.Kind == sigReview {
			e.Signal = nil
		}
		b.doc.Turns[todo] = e
		key := turnRecoveryKey{Todo: todo, Machine: e.Machine, Session: e.Session}
		delete(b.looked, key)
		delete(b.retry, key)
		delete(b.tries, todo)
		s.saveTurnsLocked(ctx)
	}
}

// turnSignalKind: a signal that says how a turn ended, kept on its turn.
func turnSignalKind(g superviseSignal) bool {
	return !g.supervisorFollowUp() && !g.externalPRReview() && (g.Kind == sigReview || g.Kind == sigIdle || g.Kind == sigUnjudged || g.Kind == sigInterrupted)
}

// turnSignalled keeps on the ledger that todo's turn raised g, before it is told. told: a supervision message
// carried it already (this manager's, or one before a restart), so it is not told again; while the turn's judgment
// is put back, the signal that judgment raised before is this one under a new key.
func (s *Service) turnSignalled(g superviseSignal) (told bool) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		return false
	}
	e, ok := b.doc.Turns[g.Todo]
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sig := e.Signal
	match := sig.matches(g)
	sameHandover := sig != nil && sig.Kind == g.Kind && g.Recipient == "" && sig.Recipient != "" && sig.Key == g.Key
	if sig != nil && sig.Kind == g.Kind && sig.Told != nil && (match || sameHandover || b.again[g.Todo] && g.Recipient == "") {
		if !match && !sameHandover {
			next := *sig // a turn handed out keeps the signal it was read with
			next.Key = g.Key
			e.Signal = &next
			b.doc.Turns[g.Todo] = e
			s.saveTurnsLocked(ctx)
		}
		return true
	}
	if !sameHandover && (!match || sig.Handoff != g.Handoff || sig.Unlinked != (len(g.Unlinked) > 0)) {
		e.Signal = &turnSignal{Kind: g.Kind, Key: g.Key, Machine: g.Machine, Recipient: g.Recipient, Detail: g.Detail, Handoff: g.Handoff,
			JudgeDown: g.JudgeDown, Unfinished: g.Unfinished, Unlinked: len(g.Unlinked) > 0}
		b.doc.Turns[g.Todo] = e
		s.saveTurnsLocked(ctx)
	}
	return false
}

// retargetTurnSignalRecipient updates an in-flight handed-over sigReview receipt in the turn ledger when an explicit
// transfer moves the task to a new supervisor before the earlier handover has been delivered.
func (s *Service) retargetTurnSignalRecipient(ctx context.Context, todoID, recipient string) {
	if todoID == "" || recipient == "" {
		return
	}
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		return
	}
	e, ok := b.doc.Turns[todoID]
	if !ok || e.Signal == nil || e.Signal.Kind != sigReview || e.Signal.Told != nil || e.Signal.Recipient == "" || e.Signal.Recipient == recipient {
		return
	}
	next := *e.Signal
	next.Recipient = recipient
	e.Signal = &next
	b.doc.Turns[todoID] = e
	s.saveTurnsLocked(ctx)
}

// turnsTold keeps on the ledger that the turn signals in list need no telling any more: a supervision message carried
// them (sent, or queued where a restart keeps it), said the same within the deduplication window, or they no longer
// hold. A manager started again does not tell them a second time; until then it tells them from the ledger. An ordinary
// receipt does not load an untouched ledger; recovery loads it through its ordinary read path.
func (s *Service) turnsTold(ctx context.Context, list []superviseSignal) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.loaded {
		s.turnsToldLocked(ctx, list)
	}
}

// turnsToldDurably is the strict form used before a confirmed start or a resumed stretch discards its durable signals.
// False leaves every form available for retry: neither an unreadable ledger nor a failed told-mark write may make the
// only remaining copy disappear.
func (s *Service) turnsToldDurably(ctx context.Context, list []superviseSignal) bool {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.turnsReadLocked(ctx) {
		return false
	}
	return s.turnsToldLocked(ctx, list)
}

func visitTurnSignals(list []superviseSignal, fn func(superviseSignal)) {
	for _, g := range list {
		if g.Kind == sigOutageRecovery && g.Outage != nil {
			for _, tk := range g.Outage.TurnKeys {
				fn(superviseSignal{Todo: g.Todo, Kind: tk.Kind, Key: tk.Key})
			}
		} else if turnSignalKind(g) {
			fn(g)
		}
	}
}

// turnsToldLocked writes matching receipts and rolls their in-memory marks back when persistence fails; b.mu is held.
func (s *Service) turnsToldLocked(ctx context.Context, list []superviseSignal) bool {
	b, changed, previous := &s.tasks.turns, false, map[string]*turnSignal{}
	visitTurnSignals(list, func(g superviseSignal) {
		if e, ok := b.doc.Turns[g.Todo]; ok && e.Signal.matches(g) && e.Signal.Told == nil {
			if _, saved := previous[g.Todo]; !saved {
				old := *e.Signal
				previous[g.Todo] = &old
			}
			next, now := *e.Signal, time.Now().UTC()
			next.Told, e.Signal, changed = &now, &next, true
			b.doc.Turns[g.Todo] = e
		}
	})
	if !changed || s.saveTurnsLocked(ctx) == nil {
		return true
	}
	for id, sig := range previous {
		e := b.doc.Turns[id]
		e.Signal = sig // the write did not land: a later confirmation or watch must retry the told-mark
		b.doc.Turns[id] = e
	}
	return false
}

// turnsUntold releases the ledger reservation for a signal whose durable queued copy was removed before delivery.
// Matching kind and key prevents an old queued copy from clearing a newer turn's receipt.
func (s *Service) turnsUntold(ctx context.Context, list []superviseSignal) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		return
	}
	changed := false
	visitTurnSignals(list, func(g superviseSignal) {
		if e, ok := b.doc.Turns[g.Todo]; ok && e.Signal.matches(g) && e.Signal.Told != nil {
			next := *e.Signal
			next.Told, e.Signal, changed = nil, &next, true
			b.doc.Turns[g.Todo] = e
		}
	})
	if changed {
		s.saveTurnsLocked(ctx)
	}
}

// turnAgain: task t's stretch of work since since ended with turn e, which was taken up before. It gets no second
// receipt, notice or report. A judgment it never got (the manager stopped between the receipt and the judgment) is
// made now. One it has is put back, without asking the model again, when a start was heard since (a stale working row
// that came after the turn's end): that start took the check off the todo and the review wait off the ledger, and no
// turn followed it. What the supervisor decided since the judgment stands.
func (s *Service) turnAgain(ctx context.Context, t Todo, e taskTurn, last proto.Session, text string, replyAt, since time.Time, worked bool) {
	current, ok := s.todoNow(t.ID)
	if !ok || s.tasks.turns.judging.Stopped() { // stopped for good: the next service takes it up
		return
	}
	progKind, progAt, _ := supervisionTimes(current.Supervision)
	if e.State != turnDone {
		if progKind == upReportDone && progAt.After(e.At) && autoDoneSkip(current, since, worked) == "" {
			s.autoFinishTaskMode(ctx, current, since, worked, true, nil)
		} else if e.State != turnInterrupted {
			clearSupervisionResumed(ctx, s, current.ID, since, nil)
		}
		return
	}
	if e.deferredAction() != nil {
		s.resumeDeferredTaskAction(ctx, current, e)
		return
	}
	j := e.Judged
	if j == nil {
		judge := func(failures int) { s.autoFinishTaskMode(ctx, current, since, worked, failures == 0, nil) }
		// A judgment of this task is being made already: not a second one alongside it, and no wait on it here. It may
		// land for this turn; or not (its stretch moved on, the judge failed or ran out of time), and then the turn is
		// judged once it has ended, so it is never left unjudged (#13711).
		if s.afterJudgment(t.ID, func() {
			cur, ok := s.turnOf(context.Background(), t.ID)
			if ok && (cur.Machine != e.Machine || cur.Session != e.Session || cur.Key != e.Key || cur.Judged != nil) {
				return // it landed (the turn has its one judgment), or another turn since (its own end judges it)
			}
			s.logf("task %s: the judgment being made did not land for turn %s: judged now", t.ID, clip(e.Key, 40))
			judge(cur.JudgeFailures)
		}) {
			s.logf("task %s: its agent's turn %s is being judged: judged after that if it does not land", t.ID, clip(e.Key, 40))
			return
		}
		judge(e.JudgeFailures)
		return
	}
	runCurrent := s.judgmentRunCurrent(ctx, t.ID, j.Run)
	if roundbind.ShouldRejudgeTurn(j.At, j.Skip, runCurrent, progKind, progAt) && autoDoneSkip(current, since, worked) == "" {
		s.discardTurnJudgment(ctx, t.ID, e.Work, false)
		s.autoFinishTaskMode(ctx, current, since, worked, true, nil)
		return
	}
	if !worked || !since.After(j.At) || j.Skip != "" || !runCurrent {
		return // no start since: the todo and the ledger are as the judgment left them
	}
	s.logf("task %s: its agent's turn %s was handled already: its judgment stands", t.ID, clip(e.Key, 40))
	s.advanceTaskReplyAt(ctx, current, last.MachineID, last.SessionID, text, replyAt) // its stage, as its reply left it
	if current, ok = s.todoNow(t.ID); !ok {
		return
	}
	c := j.Check
	c.run, c.reasonKey, c.unlinked = j.Run, j.ReasonKey, j.Unlinked
	var err error
	if j.Err != "" {
		err = errors.New(j.Err)
	}
	if v := current.Supervision; v != nil && slices.ContainsFunc(v.Reviews, func(r TaskReview) bool { return r.At.After(j.At) }) {
		// reviewed since: only the check goes back, the ledger is the supervisor's
		if err == nil {
			s.keepTaskCheck(ctx, current, since, c)
		}
		clearSupervisionResumed(ctx, s, current.ID, since, j.Run)
		return
	}
	b := &s.tasks.turns
	roundbind.RunLocked(&b.mu, func() { b.again[t.ID] = true })
	defer roundbind.RunLocked(&b.mu, func() { delete(b.again, t.ID) })
	s.applyTaskDone(ctx, current, since, worked, c, err)
}

func (s *Service) judgmentRunCurrent(ctx context.Context, id string, expected *db.TodoRun) bool {
	if expected == nil {
		return true // A judgment saved before run tracking is still identified by its turn and work time.
	}
	current, err := s.readTodoRun(ctx, id)
	if err != nil {
		s.logf("task %s: read the judged run: %v", id, err)
		return false
	}
	return current != nil && *current == *expected
}

func (s *Service) machineProofEpochLocked(machine string) (uint64, time.Time) {
	var conn time.Time
	if s.devs != nil && machine != "" {
		conn = s.devs.ConnectedAt(machine)
	}
	return s.tasks.turns.proofs.Gen(machine), conn
}

func (s *Service) machineProofEpoch(machine string) (gen uint64, conn time.Time) {
	roundbind.RunLocked(&s.tasks.turns.mu, func() { gen, conn = s.machineProofEpochLocked(machine) })
	return gen, conn
}

func withProofEpoch(s *Service, machine, session string, conn time.Time, gen uint64, fn func(*roundbind.ProofCache)) {
	if machine != "" && session != "" {
		roundbind.RunLocked(&s.tasks.turns.mu, func() {
			if curGen, curConn := s.machineProofEpochLocked(machine); curGen == gen && curConn.Equal(conn) {
				fn(&s.tasks.turns.proofs)
			}
		})
	}
}

func (s *Service) noteProofRowAt(c proto.Session, conn time.Time, gen uint64, aborted bool, end string) {
	withProofEpoch(s, c.MachineID, c.SessionID, conn, gen, func(p *roundbind.ProofCache) { p.NoteProof(c, conn, gen, aborted, end) })
}

// roundProofs is what the proofs cached on their computers' current connections say of t's agents for its round.
func (s *Service) roundProofs(ctx context.Context, t Todo, agents []proto.Session) roundbind.RoundProofs {
	link, b := s.roundLink(ctx, t), &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	return roundbind.NewRoundProofs(agents, link, func(c proto.Session) (bool, bool, string) {
		if !s.machineFresh(c.MachineID) {
			return false, false, ""
		}
		gen, conn := s.machineProofEpochLocked(c.MachineID)
		return b.proofs.RowStatus(c, conn, gen)
	})
}

// roundOpens lists times of creation, reopening, explicit reviews and owner waits, excluding automatic system reviews.
// A judgment's check or review request opens no round. Storing the judgment in the ledger closes its round (roundClosed).
// Re-asking for a review without a judgment opens no round, as when a park's wait ends without new agent work.
func roundOpens(t Todo, excludeWaitForWork ...time.Time) []*time.Time {
	opens := []*time.Time{&t.CreatedAt, t.ReopenedAt}
	if v := t.Supervision; v != nil {
		for i := range v.Reviews {
			opens = roundbind.AppendRoundOpen(opens, &v.Reviews[i].At, v.Reviews[i].Verdict, v.Reviews[i].By, v.Reviews[i].Note, v.Reviews[i].OutwardPreviousState, v.Reviews[i].Automatic != nil)
		}
		if v.Waits != nil && (len(excludeWaitForWork) == 0 || !v.Waits.Work.Equal(excludeWaitForWork[0])) {
			opens = append(opens, &v.Waits.At)
		}
	}
	return opens
}

// roundLink is t's roundbind.RoundLink: its round opened at the latest of roundOpens and the round its last judgment
// closed (roundClosed; a ledger that cannot be read: now, so no end counts), or at a session's link, and starts on it
// where roundbind.RoundBases says (markRound).
func (s *Service) roundLink(ctx context.Context, t Todo) roundbind.RoundLink {
	closed, base := s.tasks.turns.rounds.Of(ctx, s.store(), t.ID)
	judged, ok := roundClosed(ctx, s, t.ID, time.Time{})
	if !ok {
		judged = time.Now()
	}
	return roundbind.NewRoundLink(append(roundOpens(t), &closed, &judged), func(c proto.Session) (bool, time.Time, bool) {
		for _, a := range t.Agents {
			if a.active() && a.MachineID == c.MachineID && proto.SessionNamesID(c, a.SessionID) {
				return true, a.LinkedAt, a.Source == sourceSpawned
			}
		}
		return false, time.Time{}, false
	}, base)
}

// markRound is the one way where task id's round starts is recorded (roundbind.RoundBases.Mark): after a link of it is
// written (RoundBases.Linked), its round opens (a review, a wait, a reopening) or is closed by a judgment the ledger
// stored at closed (zero: none), and for a held child. Once stopped for good it reads and writes nothing: the starts
// are written whole, through the gate of task supervision's writes, on a context the stop ends (no node read after it).
func (s *Service) markRound(ctx context.Context, id string, closed time.Time) {
	ctx, leave, ok := s.tasks.turns.judging.Track(ctx, "")
	if !ok {
		return
	}
	defer leave()
	s.tasks.turns.rounds.Mark(ctx, s.tasks.turns.judging.Gated(s.store()), id, closed, func() (time.Time, map[[2]string]time.Time, bool) {
		t, ok := s.todoNow(id) // read by Mark once no other Mark of it is going: the task as it is then
		judged, read := roundClosed(ctx, s, id, time.Time{})
		if !ok || !read || t.DoneAt != nil {
			return time.Time{}, nil, false
		}
		linked := map[[2]string]time.Time{}
		for _, a := range t.Agents {
			if a.active() {
				linked[[2]string{a.MachineID, a.SessionID}] = a.LinkedAt
			}
		}
		return roundbind.RoundOpened(append(roundOpens(t), &judged)), linked, true
	}, s.machineFresh, func(c proto.Session) (string, bool) {
		items, ok := s.lastTurnItems(ctx, c.MachineID, c.SessionID)
		return roundbind.RoundEnd(items), ok
	})
}

func (s *Service) noteOpenRowEpoch(c proto.Session, conn time.Time, gen uint64) {
	withProofEpoch(s, c.MachineID, c.SessionID, conn, gen, func(p *roundbind.ProofCache) { p.NoteOpen(c, conn, gen, s.taskActivityNow()) })
}
func (s *Service) noteOpenRowAt(c proto.Session) {
	gen, conn := s.machineProofEpoch(c.MachineID)
	s.noteOpenRowEpoch(c, conn, gen)
}

func (s *Service) invalidateMachineProofs(machine string) {
	if machine != "" {
		roundbind.RunLocked(&s.tasks.turns.mu, func() { s.tasks.turns.proofs.InvalidateMachine(machine) })
	}
}

// proveStoppedAgents is proveStoppedRound's rows.
func (s *Service) proveStoppedAgents(ctx context.Context, t Todo, listed []proto.Session) []proto.Session {
	rows, _ := s.proveStoppedRound(ctx, t, listed)
	return rows
}

// proveStoppedRound settles the rows of task t its proofs prove (RoundProofs.SettledRows): those cached, and those of
// any other node-proven stopped, history-only, or archived row verified against its transcript (a native turn end on
// the current reachable connection, kept on record; an aborted read-only stopped child settles as non-representative
// once another link stands for the round). The proofs it settles them by come with them, for the one whose turn stands
// for the round (RoundProofs.Rank): a proof on record a reconnection drops later changes neither.
func (s *Service) proveStoppedRound(ctx context.Context, t Todo, listed []proto.Session) ([]proto.Session, roundbind.RoundProofs) {
	p, now, held := s.roundProofs(ctx, t, listed), s.taskActivityNow(), false
	b := &s.tasks.turns
	for _, c := range p.SettledRows(listed) {
		if !taskapp.ProvenStoppedRow(c) || !s.machineFresh(c.MachineID) {
			continue
		}
		gen, conn := s.machineProofEpoch(c.MachineID)
		b.mu.Lock()
		cachedOpen := b.proofs.OpenCached(c, conn, gen, now)
		b.mu.Unlock()
		if held = held || p.Aborted(c); cachedOpen || p.Aborted(c) {
			continue // an interrupted end on record (abortedStopped) holds until a peer's clean end stands for it
		}
		items, read := s.lastTurnItems(ctx, c.MachineID, c.SessionID)
		if !read {
			continue
		}
		_, closed := turnEndForSession(c, items)
		interrupted, end := closed && taskapp.TurnEndInterrupted(items), roundbind.RoundEnd(items)
		if !closed || interrupted && !p.Releasable(c) {
			s.noteOpenRowEpoch(c, conn, gen)
			continue
		}
		s.noteProofRowAt(c, conn, gen, interrupted, end)
		held = p.Saw(c, interrupted, end) || held
	}
	if held { // a held child: where the round starts on links not read since it opened
		s.markRound(ctx, t.ID, time.Time{})
		p = p.Relink(s.roundLink(ctx, t))
	}
	return p.SettledRows(listed), p
}

// watchTurn looks for a supervised task's unheard turn, or retries an unsupervised task's pending judgment. It
// costs no call to a node unless the task's agents all look stopped and the last one's row moved since the sweep last
// looked (once after a start of the manager); then one transcript read, at most turnRecoverMost going at a time. A
// look that could not finish (the node did not answer, the judgment did not land) is tried again on the next tick and
// then ever later while the row stays as it is (taskapp.TurnRetryBackoff). A usage limit that is waited out is not looked at until
// the wait is over (its turn goes on then), nor an agent whose computer is not connected. An unchanged revision lets
// the sweep replay a previous manager's untold signal from the ledger alone. Recorded recipients are recovered
// independently of a working peer or another recipient's failed read. Reads remain serial within a task and bounded
// by turnRecoverMost across tasks.
func (s *Service) watchTurn(ctx context.Context, t Todo, agents []proto.Session) {
	gone := supersededAgents(t, agents)
	agents = currentTaskAgents(agents, gone)
	// A deferred, already-receipted turn can outlive its inventory row.
	// This is only a read address: recoverTurn must still verify the same closed turn.
	pending, missing := s.missingPendingTurnAgent(ctx, t, agents)
	if missing {
		agents = append(slices.Clone(agents), pending)
	}
	now, actNow, allFresh, p := time.Now(), s.taskActivityNow(), true, s.roundProofs(ctx, t, agents)
	b := &s.tasks.turns
	b.mu.Lock()
	if !s.turnsLocked(ctx) {
		b.mu.Unlock()
		return
	}
	probe, waiting := make([]proto.Session, len(agents)), false
	for i, c := range agents {
		probe[i] = c
		fresh := s.machineFresh(c.MachineID)
		allFresh = allFresh && fresh
		gen, conn := s.machineProofEpochLocked(c.MachineID)
		if fresh && (c.Status == proto.StatusUnknown ||
			taskapp.ProvenStoppedRow(c) && (!b.proofs.OpenCached(c, conn, gen, actNow) || p.Releasable(c) && b.proofs.Aborted(c, conn, gen))) {
			probe[i].Status = proto.StatusIdle // the transcript says whether it stopped, or a peer's whether its end stands for it
		}
		waiting = waiting || limitTakenUp(c, now) // another Agent's wait must not hide a recorded event recipient
	}
	last, _ := roundbind.SelectRankedSession(agents, p.Rank)
	if missing {
		last = pending
	}
	var candidates []proto.Session
	for i, c := range agents {
		retry, retrying := b.retry[turnRecoveryKey{Todo: t.ID, Machine: c.MachineID, Session: c.SessionID}]
		// A closed row can still need its settlement read retried.
		if p.Proven(c) && (!retrying || retry.look != lookOf(c)) || !s.taskAgentSettledIn(t, probe, probe[i]) || limitTakenUp(c, now) {
			continue
		}
		for _, e := range b.doc.InboxEvents {
			if e.Todo == t.ID && e.Machine == c.MachineID && e.Session == c.SessionID {
				candidates = append(candidates, c)
				break
			}
		}
	}
	e, known := b.doc.Turns[t.ID]
	var tell *taskTurn
	if known && e.Signal != nil && e.Signal.Told == nil && slices.ContainsFunc(agents, func(row proto.Session) bool {
		return e.Machine == row.MachineID && e.Session == row.SessionID && e.Rev == row.Rev && s.machineFresh(row.MachineID)
	}) {
		tell = &e
	}
	confirmed := known && e.Signal != nil && e.Signal.Told != nil || slices.ContainsFunc(agents, func(c proto.Session) bool { return c.Status != proto.StatusOffline && c.CreationID() == t.ID })
	startUnknown := known && e.Signal != nil && e.Signal.Kind == sigUnjudged && e.Signal.Key == "start-unknown@"+t.ID && confirmed
	fallback := len(candidates) == 0 // the representative, picked before a stopped row's last turn was read
	if fallback {
		if waiting || !s.taskAgentsSettledCurrent(t, probe, gone) {
			b.mu.Unlock()
			flushWatchTurnSignals(ctx, s, t, startUnknown, tell)
			return // one works, waits, or is not listed: its end comes later
		}
		candidates = append(candidates, last)
	}
	if tell == nil && known && e.Signal != nil && e.Signal.Told == nil && slices.ContainsFunc(candidates, func(row proto.Session) bool {
		return e.Machine == row.MachineID && e.Session == row.SessionID && e.Rev == row.Rev
	}) {
		tell = &e
	}
	needsWork := known && e.judgmentRetryDue(now) && s.taskAgentsSettledCurrent(t, probe, gone) || e.restoreUnlinked || slices.ContainsFunc(candidates, func(row proto.Session) bool {
		if !s.machineFresh(row.MachineID) {
			return false
		}
		_, conn := s.machineProofEpochLocked(row.MachineID)
		return !s.candidateSkipLocked(t.ID, row, e, known, conn, now, actNow, false, false)
	})
	if !needsWork {
		_, unconf := b.doc.UnconfirmedStart[t.ID]
		resumedAt := roundResumed(t, b.doc.Started, s.born)
		gen, conn := s.machineProofEpochLocked(last.MachineID)
		r, waits := b.retry[turnRecoveryKey{Todo: t.ID, Machine: last.MachineID, Session: last.SessionID}]
		// Review states (a watch wake enters pending_review with resumed_at set) must not skip reconciliation.
		needsWork = roundbind.WatchNeedsResumedOrUnconfirmed(allFresh, last.SessionID != "", b.settling(t.ID), unconf, !resumedAt.IsZero(),
			b.doc.ResumedRecovered[t.ID].Equal(resumedAt), waits && r.look == lookOf(last) && r.conn.Equal(conn) && now.Before(r.at),
			b.proofs.ResumedSeen(t.ID, resumedAt, last, conn, gen), known && e.JudgeFailures > 0, known && e.deferredAction() != nil)
	}
	busy := !needsWork || b.recovering[t.ID] || len(b.recovering) >= turnRecoverMost || !b.recover.Enter()
	if !busy {
		b.recovering[t.ID] = true
	}
	b.mu.Unlock()
	release := func() { b.mu.Lock(); delete(b.recovering, t.ID); b.mu.Unlock(); b.recover.Done() }
	if !flushWatchTurnSignals(ctx, s, t, startUnknown, tell) || busy {
		if !busy {
			release()
		}
		return
	}
	go func() {
		defer release()
		recoveryCtx, releaseCtx := b.judging.Ctx(context.WithoutCancel(ctx)) // ended by the stop (stopTasks): no write after it
		defer releaseCtx()
		if known && e.judgmentRetryDue(now) && s.taskAgentsSettledCurrent(t, probe, gone) {
			if i := slices.IndexFunc(probe, func(row proto.Session) bool { return e.Machine == row.MachineID && e.Session == row.SessionID }); i >= 0 {
				s.retryFailedTaskJudgment(recoveryCtx, t, e, probe[i])
			}
		}
		if e.restoreUnlinked && slices.ContainsFunc(agents, func(row proto.Session) bool {
			return row.MachineID == e.Machine && row.SessionID == e.Session && row.Rev == e.Rev && (row.Rev != 0 || row.UpdatedAt.Equal(e.Seen))
		}) {
			s.restoreUnlinkedJudgment(recoveryCtx, t, e)
		}
		for i := 0; i < len(candidates); i++ {
			row := candidates[i]
			key, look := turnRecoveryKey{Todo: t.ID, Machine: row.MachineID, Session: row.SessionID}, lookOf(row)
			_, conn := s.machineProofEpoch(row.MachineID)
			b.mu.Lock()
			e, known := b.doc.Turns[t.ID]
			_, unconf := b.doc.UnconfirmedStart[t.ID]
			skip := s.candidateSkipLocked(t.ID, row, e, known, conn, time.Now(), s.taskActivityNow(), true, unconf)
			b.mu.Unlock()
			if skip || !s.machineFresh(row.MachineID) {
				continue
			}
			looked := s.recoverTurn(recoveryCtx, t, row)
			if fallback && i == 0 && known && e.State == turnDone && !e.settled() && (e.Machine != row.MachineID || e.Session != row.SessionID) && s.roundProofs(recoveryCtx, t, agents).Aborted(row) {
				// An aborted child stands for nothing: the agent whose turn the ledger has unjudged is looked at instead.
				if j := slices.IndexFunc(agents, func(c proto.Session) bool { return c.MachineID == e.Machine && c.SessionID == e.Session }); j >= 0 {
					candidates = append(candidates, agents[j])
				}
			}
			b.mu.Lock()
			if looked {
				b.looked[key] = look
				delete(b.retry, key)
			} else {
				s.recordTurnRetryLocked(key, look, conn)
			}
			b.mu.Unlock()
		}
		s.recoverUnjudgedResumed(recoveryCtx, t, agents, gone, false) // a round with no resumed mark is left as it is
	}()
}

func (s *Service) candidateSkipLocked(todoID string, row proto.Session, e taskTurn, known bool, conn, now, actNow time.Time, pruneStaleRetry, ignoreLooked bool) bool {
	b, key, look := &s.tasks.turns, turnRecoveryKey{Todo: todoID, Machine: row.MachineID, Session: row.SessionID}, lookOf(row)
	same, d := known && e.Machine == row.MachineID && e.Session == row.SessionID && e.Rev == row.Rev, e.deferredAction()
	r, waits := b.retry[key]
	skip, recordLooked, pruneRetry := roundbind.CandidateSkip(same && e.Signal == nil && d != nil && !d.Released && actNow.Before(d.DeferUntil), ignoreLooked, b.looked[key] == look,
		same && row.Rev != 0 && e.settled() && !(e.State == turnInterrupted && e.Silent == "" && !e.Receipt && e.Signal == nil), waits, r.look != look || !r.conn.Equal(conn), now.Before(r.at))
	if recordLooked {
		b.looked[key] = look
	}
	if pruneStaleRetry && pruneRetry {
		delete(b.retry, key)
	}
	return skip
}

func flushWatchTurnSignals(ctx context.Context, s *Service, t Todo, startUnknown bool, tell *taskTurn) bool {
	if startUnknown {
		return s.retractStartUnknown(ctx, t.ID)
	}
	if tell != nil && t.Supervision.state(t) == reviewParked {
		s.turnsTold(ctx, []superviseSignal{{Todo: t.ID, Kind: tell.Signal.Kind, Key: tell.Signal.Key, Machine: tell.Signal.Machine}})
	} else if tell != nil {
		s.replayTurnSignal(t.ID, *tell)
	}
	return true
}

func emitNativeInterruptedForTarget(ctx context.Context, s *Service, t Todo, target proto.Session, items []proto.Item) {
	name := target.MachineID
	if m, ok := s.device(ctx, name); ok {
		name = m.Name
	}
	s.emitNativeInterruptedTurn(ctx, t, target, name, items, true)
}
func (e taskTurn) judgedAt() time.Time {
	if e.Judged != nil {
		return e.Judged.At
	}
	return time.Time{}
}

// roundResumed is roundbind.RoundResumed of task t (zero: not supervised), with the first rounds' starts the turn
// ledger keeps (started: read under its lock) and when the service began (born).
func roundResumed(t Todo, started map[string]time.Time, born time.Time) time.Time {
	if v := t.Supervision; v != nil {
		return roundbind.RoundResumed(v.ResumedAt, !taskapp.ShouldMarkSupervisionResumed(v.State, len(v.Reviews), v.Waits != nil),
			started[t.ID], born)
	}
	return time.Time{}
}

// roundStarted keeps when supervised task t's first round was heard to start (Started), and a later start once a
// recovery took that one up: a restart forgets the proofs of its links' ends, which only a recovery reads again.
func (s *Service) roundStarted(ctx context.Context, t Todo) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded := t.Supervision != nil && s.turnsLocked(ctx)
	if at, kept := b.doc.Started[t.ID]; loaded && (!kept || b.doc.ResumedRecovered[t.ID].Equal(at)) {
		roundbind.KeepLater(&b.doc.Started, t.ID, time.Now().UTC())
		s.saveTurnsLocked(ctx)
	}
}

func (s *Service) recordTurnRetryLocked(key turnRecoveryKey, look turnLook, conn time.Time) {
	b := &s.tasks.turns
	r := b.retry[key]
	if r.look != look || !r.conn.Equal(conn) {
		r = turnRetry{look: look, conn: conn}
	}
	r.n++
	r.at = time.Now().Add(taskapp.TurnRetryBackoff(r.n, turnRetryBase, turnRetryMost))
	b.retry[key] = r
}

// recoverUnjudgedResumed re-runs settleTurn once per unjudged supervision.resumed_at round when every linked agent is
// reachable and settled or proven stopped, while respecting settleTurn outcomes, JudgeFailures backoff, deferredAction
// holds, and durable dedup across restarts. It never bypasses settleTurn to call autoFinishTask on open/interrupted turns.
func (s *Service) recoverUnjudgedResumed(ctx context.Context, t Todo, curRaw []proto.Session, gone map[[2]string]bool, forAccept bool) {
	cur, ok := s.todoNow(t.ID)
	if !ok || cur.DoneAt != nil || cur.Cancelled() || cur.Supervision == nil || s.tasks.turns.judging.Stopped() ||
		cur.Supervision.AutoReview != nil && cur.Supervision.AutoReview.State == autoRunning || s.taskStartOnWay(cur.ID) {
		return
	}
	// No review-state gate: a watch wake can enter pending_review while retaining resumed_at; downstream checks stay fail-closed.
	b, resumedAt, pre, preWork := &s.tasks.turns, time.Time{}, roundbind.ResumedPrecheckProceed, time.Time{}
	roundbind.RunLocked(&b.mu, func() {
		resumedAt = roundResumed(cur, b.doc.Started, s.born)
		e, known := b.doc.Turns[cur.ID]
		pre, preWork = roundbind.ClassifyResumedPrecheck(s.turnsLocked(ctx), !resumedAt.IsZero(), forAccept, b.doc.ResumedRecovered[cur.ID].Equal(resumedAt), b.settling(cur.ID), known, e.JudgeFailures > 0, e.deferredAction() != nil, e.State == turnDone, e.Judged != nil, e.judgedAt(), resumedAt), e.Work
	})
	if pre == roundbind.ResumedPrecheckClearAlreadyJudged {
		clearSupervisionResumed(ctx, s, cur.ID, preWork, nil)
	}
	if pre != roundbind.ResumedPrecheckProceed || slices.ContainsFunc(curRaw, func(c proto.Session) bool { return !s.machineFresh(c.MachineID) }) {
		return
	}
	agents, proofs := s.proveStoppedRound(ctx, cur, curRaw)
	now := time.Now()
	target, ok := roundbind.SelectRankedSession(agents, proofs.Rank)
	if !ok || !s.taskAgentsSettledCurrent(cur, agents, gone) || slices.ContainsFunc(agents, func(c proto.Session) bool { return sessionBlocksResumed(ctx, s, c, now) }) {
		return
	}
	gen, conn := s.machineProofEpoch(target.MachineID)
	key, look, skip := turnRecoveryKey{Todo: cur.ID, Machine: target.MachineID, Session: target.SessionID}, lookOf(target), false
	roundbind.RunLocked(&b.mu, func() {
		r, waits := b.retry[key]
		skip = !forAccept && (b.proofs.ResumedSeen(cur.ID, resumedAt, target, conn, gen) || waits && r.look == look && r.conn.Equal(conn) && time.Now().Before(r.at))
	})
	if skip {
		return
	}
	items, read := s.lastTurnItems(ctx, target.MachineID, target.SessionID)
	if b.judging.Stopped() {
		return // stopped for good while the transcript was read: the next service recovers the round (stopTasks)
	} else if !read {
		roundbind.RunLocked(&b.mu, func() { s.recordTurnRetryLocked(key, look, conn) })
		return
	}
	end, closed := turnEndForSession(target, items)
	checkCovers, checkAt := checkCoversTodo(cur, &resumedAt)
	e, known := s.turnOf(ctx, cur.ID)
	progKind, progAt, _ := supervisionTimes(cur.Supervision)
	checkWork, matches, checkCovered := maxTime(maxTime(taskWorkingSince(s, cur.ID), resumedAt), checkAt), known && e.of(target, end), checkCovers && (!closed || !end.At.After(checkAt)) && s.taskWorkCurrent(cur.ID, checkAt)
	if forAccept && (len(agents) > 1 && (matches || checkCovered) && roundbind.RecoveredPeersBlockClear(agents, target, resumedAt, checkCovers, checkAt, s.roundLink(ctx, cur), func(peer proto.Session) ([]proto.Item, bool, string, time.Time, bool, bool, bool) {
		return readResumedTurn(ctx, s, peer)
	}) || matches && !checkCovered && s.resumedRoundStop(ctx, cur, resumedAt).Refuses()) {
		return
	}
	settleSID := roundbind.LinkedSessionID(target, len(cur.Agents), func(i int) (string, string, bool) {
		return cur.Agents[i].MachineID, cur.Agents[i].SessionID, cur.Agents[i].active()
	})
	markLooked := func() {
		roundbind.RunLocked(&b.mu, func() { b.proofs.SaveResumed(cur.ID, resumedAt, target, conn, gen) })
	}
	markRec := func() {
		roundbind.SaveTimeFlag(&b.mu, &b.doc.ResumedRecovered, cur.ID, resumedAt, func() bool { return s.turnsLocked(ctx) }, func() { s.saveTurnsLocked(ctx) })
	}
	resumeOrSeen := func(todo Todo, turn taskTurn) {
		roundbind.ResumeOrSupersede(roundbind.TurnPredatesRound(end.At, roundOpens(todo, turn.Work)...), func() bool { return s.turnSeen(ctx, todo.ID, target, end, &turn) }, markLooked, func() { s.resumeTurn(ctx, todo, turn) })
	}
	roundbind.DispatchRecoveredTurn(forAccept, closed, taskTurnAwaitingAnswer(items), closed && taskapp.TurnEndInterrupted(items), taskapp.ProvenStoppedRow(target),
		matches, matches && e.State == turnInterrupted, matches && e.Silent == "" && !e.Receipt && e.Signal == nil, checkCovered, items,
		func() { finishStoppedResumedAccept(ctx, s, cur, resumedAt, checkWork, progKind, progAt, checkCovers) }, markLooked, markRec,
		func() { emitNativeInterruptedForTarget(ctx, s, cur, target, items) }, func() { _ = s.settleTurn(ctx, target.MachineID, settleSID, cur.ID) },
		func() {
			workAt, jSkip, runCur := maxTime(e.Work, resumedAt), "", false
			if e.Judged != nil {
				jSkip, runCur = e.Judged.Skip, s.judgmentRunCurrent(ctx, cur.ID, e.Judged.Run)
			}
			roundbind.HandleMatchedRecoveredTurn(e.State == turnDone, e.State == turnInterrupted, e.deferredAction() != nil, e.JudgeFailures > 0, e.Judged != nil, e.judgedAt(), jSkip, runCur, e.At, progKind, progAt, autoDoneSkip(cur, workAt, true) == "",
				markLooked, markRec, func() { clearSupervisionResumed(ctx, s, cur.ID, workAt, nil) }, func() { s.autoFinishTaskMode(ctx, cur, workAt, true, true, nil) },
				func() { s.discardTurnJudgment(ctx, cur.ID, e.Work, false); e.Judged = nil }, func() { resumeOrSeen(cur, e) })
		},
		func() int {
			if res := s.settleTurn(ctx, target.MachineID, settleSID, cur.ID); res != settleLater || !forAccept || len(activeUnsupersededAgents(cur, supersededAgents(cur, curRaw))) <= len(agents) {
				return int(res)
			}
			_, _ = s.takeTurn(ctx, cur, target, items, end, true, maxTime(checkWork, end.At), turnDone)
			return roundbind.RecoveredSettleTaken
		}, func() { clearSupervisionResumed(ctx, s, cur.ID, maxTime(resumedAt, checkAt), nil) },
		func() { roundbind.RunLocked(&b.mu, func() { s.recordTurnRetryLocked(key, look, conn) }) },
		func() {
			after, _ := s.todoNow(cur.ID)
			e, known := s.turnOf(ctx, cur.ID)
			roundbind.HandleRecoveredSettleTaken(sameResumedTodo(s, cur.ID, resumedAt), known && e.of(target, end) && e.State == turnDone && e.Judged == nil && e.JudgeFailures == 0 && e.deferredAction() == nil && !b.settling(cur.ID), forAccept,
				func() { resumeOrSeen(after, e) }, func() { finishStoppedResumedAccept(ctx, s, after, resumedAt, checkWork, progKind, progAt, checkCovers) })
		})
}
func sameResumedTodo(s *Service, id string, resumedAt time.Time) bool {
	c, ok := s.todoNow(id)
	return ok && c.DoneAt == nil && c.Supervision != nil && c.Supervision.ResumedAt != nil && c.Supervision.ResumedAt.Equal(resumedAt)
}
func finishStoppedResumedAccept(ctx context.Context, s *Service, cur Todo, resumedAt, checkWork time.Time, progKind string, progAt time.Time, checkCovers bool) {
	roundbind.FinishStoppedResumed(resumedAt, progKind, progAt, autoDoneSkip(cur, checkWork, true) == "", checkCovers, func() bool { return s.tasks.turns.settling(cur.ID) }, func() bool { return sameResumedTodo(s, cur.ID, resumedAt) }, func() bool {
		e, ok := s.turnOf(ctx, cur.ID)
		_, unconf := unconfirmedStart(ctx, s, cur.ID, "", false, false)
		return !unconf && (!ok || e.JudgeFailures == 0 && e.deferredAction() == nil) && s.taskWorkCurrent(cur.ID, checkWork)
	}, func() { s.autoFinishTaskMode(ctx, cur, checkWork, true, true, nil) }, func() { clearSupervisionResumed(ctx, s, cur.ID, checkWork, nil) })
}
func checkCoversTodo(t Todo, resumedAt *time.Time) (bool, time.Time) {
	if t.Check == nil {
		return false, time.Time{}
	}
	if resumedAt == nil && t.Supervision != nil {
		resumedAt = t.Supervision.ResumedAt
	}
	// Allow zero d.At (legacy delivery rows without a merge timestamp) so a pre-merge not_done cannot deadlock accept.
	return roundbind.CheckCoversAt(resumedAt, true, t.Check.Verdict, t.Check.At, t.Check.WorkSince, t.Delivery != nil && t.Delivery.State == deliveryMerged && (t.Delivery.At.IsZero() || t.Check.At.Before(t.Delivery.At)))
}
func deferUnconfirmedListStart(ctx context.Context, s *Service, t Todo, mid, sid string, row startRow, shouldCheck bool) bool {
	deferAt, cur, ok := time.Now(), Todo{}, false
	return roundbind.DeferUnconfirmedListStart(row.FromList, t.Supervision != nil, func() bool { h, _ := s.turnStartHeard(t.ID); return h }, func() (bool, bool, bool, bool, string, string, time.Time) {
		e, known := s.turnOf(ctx, t.ID)
		_, progAt, lastRev := supervisionTimes(t.Supervision)
		return known, e.Machine == mid && e.Session == sid, e.State != turnBefore && e.Judged != nil,
			roundbind.PromptSentAfterSettled(s.lastProgressAt(s.canonical(mid), sid), e.At, e.judgedAt(), lastRev, progAt), e.Key, e.State, e.At
	}, shouldCheck, row.At, deferAt, func(k string) { unconfirmedStart(ctx, s, t.ID, k, true, true) }, &s.tasks.turns.recover, &s.tasks.turns.judging, ctx,
		func(pctx context.Context) ([]proto.Item, bool) { return s.lastTurnItems(pctx, mid, sid) }, func(fn func()) { roundbind.RunLocked(&s.tasks.completionMu, fn) },
		func(pctx context.Context) (bool, bool, bool, string, string, time.Time) {
			cur, ok = s.taskOf(pctx, mid, sid)
			_, still := unconfirmedStart(pctx, s, t.ID, "", false, false)
			e, known := s.turnOf(pctx, t.ID)
			return ok && cur.ID == t.ID && still, known, e.Machine == mid && e.Session == sid, e.Key, e.State, e.At
		}, func(pctx context.Context, tailKey string) { unconfirmedStart(pctx, s, t.ID, tailKey, true, true) },
		func() (bool, bool, string, time.Time) {
			heard, _ := s.turnStartHeard(t.ID)
			_, endedAt, _, hasTimer := s.tasks.settle.Lookup(SessionRef{MachineID: s.canonical(mid), SessionID: sid})
			k, at, _ := supervisionTimes(cur.Supervision)
			return heard || s.startBeforeTakenTurn(t.ID, mid, sid, row), hasTimer && !endedAt.Before(deferAt), k, at
		}, func() { s.cancelTaskSettleTimer(mid, sid) }, func(pctx context.Context) { s.clearDoneProgress(pctx, cur.ID) }, func(pctx context.Context) {
			s.taskWorks(codereview.WithTurnStartSource(pctx, mid, sid), cur, row.NativeLoop || row.GoalTurn, false, time.Time{})
		})
}
func sessionBlocksResumed(ctx context.Context, s *Service, c proto.Session, now time.Time) bool {
	return taskapp.SessionBlocksResumedRecovery(c, logicalrow.HasPendingInput(&c) || s.queuedFor(c.SessionID) > 0, limitTakenUp(c, now), transientRateLimited(c), s.endHeld(ctx, c.MachineID, c.SessionID))
}
func readUnconfirmedTurn(ctx context.Context, s *Service, id string, c proto.Session) (string, bool, bool, bool, bool, bool, bool, []proto.Item) {
	_, items, err := fetchLastTurns(ctx, s, c.MachineID, c.SessionID, 1)
	if err != nil {
		return "", false, false, false, false, false, sessionNotFound(err), nil
	}
	end, closed := turnEndForSession(c, items)
	e, known := s.turnOf(ctx, id)
	return end.Key, closed, taskTurnAwaitingAnswer(items), known && e.State != turnBefore && (e.of(c, end) || e.sameUnnamed(c, items, end)), taskapp.TurnEndInterrupted(items) && taskapp.IsLateNativeAbortAfterTurnEnd(items), true, false, items
}
func unconfirmedStart(ctx context.Context, s *Service, id, key string, write, on bool) (string, bool) {
	s.tasks.turns.mu.Lock()
	defer s.tasks.turns.mu.Unlock()
	return roundbind.AccessStringFlag(s.turnsLocked(ctx), write, &s.tasks.turns.doc.UnconfirmedStart, id, key, on, func() { s.saveTurnsLocked(ctx) })
}
func confirmUnconfirmedIdle(ctx context.Context, s *Service, tp *Todo, suppressedKey string, allowReconcile bool) bool {
	t := *tp
	raw, reached := s.taskAgentsReached(ctx, t)
	gone, now := supersededAgents(t, raw), time.Now()
	active, listed := activeUnsupersededAgents(t, gone), s.proveStoppedAgents(ctx, t, currentTaskAgents(raw, gone))
	unlisted := roundbind.UnlistedIndices(len(active), func(i int) (string, string) { return active[i].MachineID, active[i].SessionID }, listed)
	return roundbind.ConfirmUnconfirmedIdleTracked(suppressedKey, reached, len(active), s.tasks.turns.settling(t.ID), &s.tasks.turns.recover, &s.tasks.turns.judging, ctx,
		listed, func(c proto.Session) bool { return sessionBlocksResumed(ctx, s, c, now) },
		func(c proto.Session) (string, bool, bool, bool, bool, bool, bool, []proto.Item) {
			return readUnconfirmedTurn(ctx, s, t.ID, c)
		},
		func(gctx context.Context, c proto.Session) {
			_ = s.settleTurn(gctx, c.MachineID, roundbind.LinkedSessionID(c, len(t.Agents), func(i int) (string, string, bool) {
				return t.Agents[i].MachineID, t.Agents[i].SessionID, t.Agents[i].active()
			}), t.ID)
		},
		func() (bool, func(context.Context)) {
			var chosen func(context.Context)
			return roundbind.PickUnlistedResumed(len(unlisted), s.tasks.turns.judging.Stopped, func(i int) (bool, bool, bool, time.Time, bool, bool, []proto.Item, bool, bool, bool, bool, func()) {
				return inspectUnlistedAgent(ctx, s, t, active[unlisted[i]], func(row proto.Session, items []proto.Item, end turnClose, e taskTurn, match bool) {
					chosen = func(gctx context.Context) {
						judgeUnlistedTurn(gctx, s, t, row, items, end, e, match, taskWorkingSince(s, t.ID), true)
					}
				})
			}, &chosen)
		}, func() {
			roundbind.PromoteUnconfirmedStart(allowReconcile, s.tasks.turns.judging.Stopped(), &s.tasks.completionMu, func() {
				if cur, ok := s.todoNow(t.ID); ok && cur.DoneAt == nil {
					if _, still := unconfirmedStart(ctx, s, t.ID, "", false, false); still {
						s.taskWorks(ctx, cur, false, false, time.Time{})
						*tp, _ = s.todoNow(t.ID)
					}
				}
			})
		}, func() { unconfirmedStart(ctx, s, t.ID, "", true, false) })
}
func resumedSendAndTimerState(s *Service, t Todo) (extra []time.Time, timer bool) {
	roundbind.RunLocked(&s.tasks.agentSendWaits.mu, func() {
		for k, wb := range s.tasks.agentSendWaits.batches {
			for _, tgt := range wb.targets {
				if k.TodoID == t.ID && !tgt.settled {
					extra = append(extra, tgt.sentAt)
				}
			}
		}
	})
	roundbind.RunLocked(&s.tasks.mu, func() {
		for _, a := range activeUnsupersededAgents(t, nil) {
			canon := s.canonical(a.MachineID)
			_, _, _, has := s.tasks.settle.Lookup(SessionRef{MachineID: canon, SessionID: a.SessionID})
			timer = timer || has
			if o := s.tasks.sendsOut[[2]string{canon, a.SessionID}]; o != nil {
				for _, n := range o.notes {
					extra = append(extra, n.at)
				}
			}
		}
	})
	return
}
func readResumedTurn(ctx context.Context, s *Service, c proto.Session) ([]proto.Item, bool, string, time.Time, bool, bool, bool) {
	items, ok := s.lastTurnItems(ctx, c.MachineID, c.SessionID)
	if !ok {
		return nil, false, "", time.Time{}, false, false, false
	}
	end, closed := turnEndForSession(c, items)
	return items, true, end.Key, end.At, closed, taskTurnAwaitingAnswer(items), closed && taskapp.TurnEndInterrupted(items)
}
func resumedNoNewWork(ctx context.Context, s *Service, t Todo) (func() bool, bool) {
	if cur, ok := s.todoNow(t.ID); ok {
		t = cur
	}
	if t.Supervision == nil || t.DoneAt != nil || t.Cancelled() || t.Supervision.ResumedAt == nil {
		return nil, true
	}
	at, active, mark := *t.Supervision.ResumedAt, activeUnsupersededAgents(t, nil), s.archiveMark()
	e, known := s.turnOf(ctx, t.ID)
	_, unconf := unconfirmedStart(ctx, s, t.ID, "", false, false)
	heard, settling := s.turnStartHeard(t.ID)
	extra, hasTimer := resumedSendAndTimerState(s, t)
	_, _, lastRev := supervisionTimes(t.Supervision)
	roundClosedAt, _ := roundClosed(ctx, s, t.ID, time.Time{})
	checkCovers, checkAt := checkCoversTodo(t, &at)
	return roundbind.ReviewNoNewWork(ctx, at, t.ReopenedAt, roundClosedAt, len(t.Supervision.Reviews), func(i int) (time.Time, bool, bool) {
		r, recBy := t.Supervision.Reviews[i], ""
		if r.Evidence != nil {
			recBy = r.Evidence.RecordedBy
		}
		return r.At, roundbind.IsSupervisorReviewBoundary(r.By, r.Verdict, r.WhyOwner, r.WaitingOn, r.OutwardPreviousState, r.Note, recBy, r.Automatic != nil, r.AgentWait != nil, r.Handoff != nil), r.Verdict == reviewRework
	}, t.Supervision.FollowedUpAt, lastRev, extra, checkCovers && s.taskWorkCurrent(t.ID, checkAt), checkAt,
		s.taskStartInFlight(t.ID) || settling || heard || hasTimer || unconf || t.Supervision.AutoReview != nil && t.Supervision.AutoReview.State == autoRunning,
		known, e.State == turnBefore, e.State == turnDone, e.Judged != nil && e.Judged.Err == "" && e.Judged.Skip == "" && e.JudgeFailures == 0 && e.deferredAction() == nil,
		e.Machine, e.Session, e.Key, e.Work, e.At, e.judgedAt(), e.JudgeFailures, e.deferredAction() != nil,
		len(active), func(i int) (string, string, time.Time) {
			return active[i].MachineID, active[i].SessionID, active[i].LinkedAt
		},
		s.sessionsMutedWithCompleteness, s.readNodeSession, s.machineFresh, s.machineProofEpoch, s.queuedFor,
		func(c proto.Session) bool {
			return limitTakenUp(c, time.Now()) || transientRateLimited(c) || s.endHeld(ctx, c.MachineID, c.SessionID)
		},
		func(c proto.Session) bool { return limitTakenUp(c, time.Now()) || transientRateLimited(c) },
		func(all []proto.Session, c proto.Session) bool { return s.taskAgentSettledIn(t, all, c) },
		func(c proto.Session) ([]proto.Item, bool, string, time.Time, bool, bool, bool, bool) {
			items, ok, key, endAt, closed, awaiting, interrupted := readResumedTurn(ctx, s, c)
			return items, ok, key, endAt, closed, awaiting, interrupted, ok && e.sameUnnamed(c, items, turnClose{Key: key, At: endAt})
		}, s.lastTurnItems, func(read func(context.Context, string, string) ([]proto.Item, bool)) bool {
			return resumedRoundStopRead(ctx, s, t, at, read).Refuses()
		}, s.roundLink(ctx, t), func() bool { return resumedReviewStillCurrent(s, t.ID, at, active, mark, true) })
}
func reconcileStoppedResumedForAccept(ctx context.Context, s *Service, t Todo, readOnlyFallback bool) Todo {
	roundbind.RunRecovering(&s.tasks.turns.mu, &s.tasks.turns.recovering, t.ID, func() bool { return s.tasks.turns.settling(t.ID) }, s.tasks.turns.recover.Enter, s.tasks.turns.recover.Done, func() {
		if readOnlyFallback {
			if raw, ok := s.taskAgentsReached(ctx, t); ok {
				s.recoverUnjudgedResumed(ctx, t, currentTaskAgents(raw, supersededAgents(t, raw)), supersededAgents(t, raw), false)
			}
			return
		}
		resumedAt := *t.Supervision.ResumedAt
		progKind, progAt, lastRev := supervisionTimes(t.Supervision)
		extra, timer := resumedSendAndTimerState(s, t)
		e, known := s.turnOf(ctx, t.ID)
		heard, settling := s.turnStartHeard(t.ID)
		checkCovers, checkAt := checkCoversTodo(t, &resumedAt)
		var listed []proto.Session
		var active []TodoAgent
		var unlisted []int
		var gone map[[2]string]bool
		checkWork := maxTime(maxTime(taskWorkingSince(s, t.ID), resumedAt), checkAt)
		roundbind.ReconcileStoppedResumed(resumedAt, progKind, progAt, known, e.State == turnDone, e.State == turnInterrupted, e.At, heard, settling, timer,
			slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.active() && s.queuedFor(a.SessionID) > 0 }), s.taskStartOnWay(t.ID), checkCovers, checkAt, t.Supervision.FollowedUpAt, lastRev, extra,
			func() (bool, bool, bool) {
				raw, ok := s.taskAgentsReached(ctx, t)
				gone = supersededAgents(t, raw)
				listed, active = currentTaskAgents(raw, gone), activeUnsupersededAgents(t, gone)
				unlisted = roundbind.UnlistedIndices(len(active), func(i int) (string, string) { return active[i].MachineID, active[i].SessionID }, listed)
				return len(active) > 0, ok, len(unlisted) > 0
			}, func() {
				if !s.resumedRoundStop(ctx, t, resumedAt).Refuses() {
					finishStoppedResumedAccept(ctx, s, t, resumedAt, checkWork, progKind, progAt, checkCovers)
				}
			}, func() {
				roundbind.ReconcileResumedWithUnlisted(len(listed) > 0, len(unlisted), checkCovers, checkAt, s.taskWorkCurrent(t.ID, checkAt), s.tasks.turns.judging.Stopped, func(i int) (bool, bool, bool, time.Time, bool, bool, []proto.Item, bool, bool, bool, bool, func()) {
					return inspectUnlistedAgent(ctx, s, t, active[unlisted[i]], func(row proto.Session, items []proto.Item, end turnClose, e taskTurn, match bool) {
						judgeUnlistedTurn(ctx, s, t, row, items, end, e, match, checkWork, false)
					})
				}, func() bool {
					agents, _ := s.proveStoppedRound(ctx, t, listed)
					now := time.Now()
					return roundbind.AllListedSessionsSettled(agents, func(c proto.Session) bool {
						return s.machineFresh(c.MachineID) && !sessionBlocksResumed(ctx, s, c, now) && s.taskAgentSettledIn(t, agents, c)
					}, func(c proto.Session) ([]proto.Item, bool) { return s.lastTurnItems(ctx, c.MachineID, c.SessionID) }, taskTurnAwaitingAnswer)
				}, func() {
					s.recoverUnjudgedResumed(ctx, t, listed, roundbind.MarkAllGone(gone, len(unlisted), func(i int) [2]string { return [2]string{active[unlisted[i]].MachineID, active[unlisted[i]].SessionID} }), true)
				},
					func() { finishStoppedResumedAccept(ctx, s, t, resumedAt, checkWork, progKind, progAt, checkCovers) })
			})
	})
	cur, _ := s.todoNow(t.ID)
	return cur
}
func inspectUnlistedAgent(ctx context.Context, s *Service, t Todo, a TodoAgent, onJudge func(proto.Session, []proto.Item, turnClose, taskTurn, bool)) (bool, bool, bool, time.Time, bool, bool, []proto.Item, bool, bool, bool, bool, func()) {
	row := roundbind.UnlistedRow(a.MachineID, a.SessionID, a.Agent)
	_, items, err := fetchLastTurns(ctx, s, row.MachineID, row.SessionID, 1)
	if err != nil {
		return false, sessionNotFound(err), false, time.Time{}, false, false, nil, false, false, false, false, nil
	}
	end, closed := turnEndForSession(row, items)
	e, known := s.turnOf(ctx, t.ID)
	match := closed && known && e.of(row, end)
	blocked := match && (e.JudgeFailures > 0 || e.deferredAction() != nil || e.Judged != nil && !s.judgmentRunCurrent(ctx, t.ID, e.Judged.Run))
	return true, false, closed, end.At, taskTurnAwaitingAnswer(items), closed && taskapp.TurnEndInterrupted(items), items, match, match && e.State == turnDone, match && e.Judged != nil, blocked, func() { onJudge(row, items, end, e, match) }
}
func judgeUnlistedTurn(ctx context.Context, s *Service, t Todo, row proto.Session, items []proto.Item, end turnClose, e taskTurn, match bool, workAt time.Time, clearUnconf bool) {
	roundbind.JudgeUnlisted(match, clearUnconf, func() { e, _ = s.takeTurn(ctx, t, row, items, end, true, maxTime(workAt, end.At), turnDone) }, func() { s.resumeTurn(ctx, t, e) }, func() bool { now, ok := s.turnOf(ctx, t.ID); return ok && now.Key == e.Key && now.Judged != nil }, func() { unconfirmedStart(ctx, s, t.ID, "", true, false) })
}
func (s *Service) restoreUnlistedPendingAgents(ctx context.Context, t Todo, cur []proto.Session, gone map[[2]string]bool) []proto.Session {
	e, ok := s.turnOf(ctx, t.ID)
	if !ok || e.State != turnDone || e.Key == "" || e.Judged != nil && (e.deferredAction() == nil || e.settled()) || autoDoneSkip(t, e.Work, true, e) != "" {
		return cur
	}
	checkCovers, checkAt := checkCoversTodo(t, nil)
	active := activeUnsupersededAgents(t, gone)
	return roundbind.RestoreUnlistedPending(cur, len(active), func(i int) (string, string, string, time.Time, bool) {
		return active[i].MachineID, active[i].SessionID, active[i].Agent, active[i].LinkedAt, s.queuedFor(active[i].SessionID) > 0
	}, e.Machine, e.Session, e.At, e.Seen, e.Rev, checkCovers, checkAt, func(m, sid string) ([]proto.Item, bool) { return s.lastTurnItems(ctx, m, sid) }, func(c proto.Session, items []proto.Item) bool {
		end, closed := turnEndOf(items)
		return closed && !taskTurnAwaitingAnswer(items) && !transcript.HasOpenTurn(items) && e.of(c, end)
	}, func(c proto.Session, items []proto.Item) (bool, time.Time, bool, bool) {
		end, closed := turnEndForSession(c, items)
		return closed, end.At, taskTurnAwaitingAnswer(items), closed && taskapp.TurnEndInterrupted(items)
	})
}

// A placeholder has no native turn end to rediscover. If the previous manager saved the
// judgment but stopped before registering its signal, reapply only that notification.
func (s *Service) restoreUnlinkedJudgment(ctx context.Context, t Todo, e taskTurn) {
	// Check the nodes outside the completion lock, then exclude a new start while registering the signal.
	if !s.taskCompletionCurrent(ctx, t, e.Work) || !s.judgmentRunCurrent(ctx, t.ID, e.Judged.Run) {
		return
	}
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	current, ok := s.todoNow(t.ID)
	if !ok || current.Supervision == nil || current.Check == nil || current.Check.Verdict != verdictUnsure ||
		!current.Check.WorkSince.Equal(e.Work) || current.Check.At.After(e.Judged.At) ||
		autoDoneSkip(current, e.Work, true) != "" || !s.taskWorkCurrent(t.ID, e.Work) || s.tasks.turns.judging.Stopped() ||
		slices.ContainsFunc(current.Supervision.Reviews, func(r TaskReview) bool { return r.At.After(e.Judged.At) }) {
		return // ... or stopped for good while the nodes were asked: the next service restores it
	}
	b := &s.tasks.turns
	b.mu.Lock()
	entry := b.doc.Turns[t.ID]
	if !entry.restoreUnlinked || entry.Signal != nil || entry.Judged != e.Judged || !entry.Work.Equal(e.Work) {
		b.mu.Unlock()
		return
	}
	entry.restoreUnlinked = false
	b.doc.Turns[t.ID] = entry
	b.mu.Unlock()
	check := e.Judged.Check
	check.run, check.reasonKey, check.unlinked = e.Judged.Run, e.Judged.ReasonKey, e.Judged.Unlinked
	s.superviseJudged(ctx, current, e.Work, check, nil)
}

func (s *Service) missingPendingTurnAgent(ctx context.Context, t Todo, agents []proto.Session) (proto.Session, bool) {
	e, ok := s.turnOf(ctx, t.ID)
	if !ok || e.State != turnDone || e.Key == "" ||
		e.Judged != nil && (e.deferredAction() == nil || e.settled()) ||
		autoDoneSkip(t, e.Work, true, e) != "" {
		return proto.Session{}, false
	}
	if slices.ContainsFunc(agents, func(c proto.Session) bool { return c.MachineID == e.Machine && proto.SessionNamesID(c, e.Session) }) {
		return proto.Session{}, false // a current runtime row always outranks the ledger
	}
	if slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
		return a.MachineID == e.Machine && a.SessionID == e.Session && a.active() && !a.LinkedAt.After(e.At)
	}) {
		return proto.Session{MachineID: e.Machine, SessionID: e.Session, Rev: e.Rev, UpdatedAt: e.Seen, Status: proto.StatusDone}, true
	}
	return proto.Session{}, false
}

// recoverTurn reads the transcript of supervised task t's selected agent and takes up a closed turn the ledger does not
// have, through settleTurn: the end's own checks first, then the start nobody heard, then the receipt, the judgment
// and the signal. A turn the ledger has but that is not judged yet is judged (resumeTurn); one it has with no name
// gets its name (sameUnnamed). looked: the row needs no second look while it stays as it is; false has the sweep try
// again, later each time (the node did not answer, the task's agents did not all stop, the judgment did not land).
func (s *Service) recoverTurn(ctx context.Context, t Todo, last proto.Session) (looked bool) {
	gen, conn := s.machineProofEpoch(last.MachineID)
	items, read := s.lastTurnItems(ctx, last.MachineID, last.SessionID)
	if !read || s.tasks.turns.judging.Stopped() { // stopped for good while it was read: the next service looks
		return false
	}
	end, closed := turnEndForSession(last, items)
	interrupted := closed && taskapp.TurnEndInterrupted(items)
	if interrupted && s.roundProofs(ctx, t, []proto.Session{last}).Releasable(last) {
		s.noteProofRowAt(last, conn, gen, true, roundbind.RoundEnd(items)) // ranks it after a peer whose clean end can stand for the round
	}
	b := &s.tasks.turns
	b.mu.Lock()
	if !closed || interrupted && taskapp.ProvenStoppedRow(last) {
		b.proofs.ClearClosed(last.MachineID, last.SessionID)
		if t.Supervision != nil && t.Supervision.ResumedAt != nil {
			b.proofs.SaveResumed(t.ID, *t.Supervision.ResumedAt, last, conn, gen)
		}
		e, known := b.doc.Turns[t.ID]
		_, unconf := b.doc.UnconfirmedStart[t.ID]
		b.mu.Unlock()
		if !interrupted && known && e.State == turnDone && !e.settled() && e.Key == "" &&
			(e.JudgeFailures > 0 || last.Status == proto.StatusDone || last.Status == proto.StatusIdle) &&
			e.Machine == last.MachineID && e.Session == last.SessionID && e.sameRow(last) {
			// This unnamed turn's receipt already proved that its agents stopped. Its unfinished judgment is resumed here
			// even when an older runtime never writes a native end; taskCompletionCurrent still rejects any newer work.
			return s.resumeTurn(ctx, t, e)
		}
		return !unconf // open, interrupted stopped row, or nothing to go by: looked at again when its row moves (or after backoff if unconfirmed)
	}
	if !interrupted {
		if curGen, curConn := s.machineProofEpochLocked(last.MachineID); curGen == gen && curConn.Equal(conn) {
			b.proofs.NoteProof(last, conn, gen, false, roundbind.RoundEnd(items))
		}
	} else {
		b.proofs.ClearClosed(last.MachineID, last.SessionID)
	}
	e, known := b.doc.Turns[t.ID]
	if known && e.sameUnnamed(last, items, end) {
		// The end that was handled before the transcript named it (the read failed then, or the runtime wrote its end
		// record later): this is that turn, with its name now. Not a new one.
		e.Key, e.Open, e.Rev = end.Key, turnOpen(items), last.Rev
		b.doc.Turns[t.ID] = e
		s.saveTurnsLocked(ctx)
	}
	if uKey, hasUnconf := b.doc.UnconfirmedStart[t.ID]; hasUnconf &&
		roundbind.ClassifyUnconfirmedEnd(uKey, end.Key, true, taskTurnAwaitingAnswer(items), known && e.State != turnBefore && (e.of(last, end) || e.sameUnnamed(last, items, end)), items) == roundbind.UnconfirmedIdleCompaction {
		delete(b.doc.UnconfirmedStart, t.ID)
		s.saveTurnsLocked(ctx)
	}
	since, settling := b.doc.Since, b.settling(t.ID) // with the ledger's mutex held: the turn on the ledger and the mark are one moment's
	b.mu.Unlock()
	current, ok := s.todoNow(t.ID)
	if !ok || current.DoneAt != nil {
		return true
	}
	if s.taskInboxRecipient(ctx, t.ID, last.MachineID, last.SessionID) {
		if current.AgentAborted(last.MachineID, last.SessionID) || s.meetingHooks().TurnNow(last.MachineID, last.SessionID) {
			return true
		}
		if s.endHeld(ctx, last.MachineID, last.SessionID) {
			return false
		}
	}
	if known && e.of(last, end) {
		s.taskInboxTurnEnded(ctx, current, last, items, turnread.Silent(items))
		if e.State == turnInterrupted && e.Silent == "" && !e.Receipt && e.Signal == nil && interrupted {
			emitNativeInterruptedForTarget(ctx, s, current, last, items)
			return true
		}
		if e.settled() {
			return true
		}
		if e.State == turnDone && e.Judged == nil && current.Supervision != nil && roundbind.TurnPredatesRound(end.At, roundOpens(current, e.Work)...) {
			return s.turnSeen(ctx, t.ID, last, end, &e)
		}
		// A bookkeeping entry can change the revision after the turn ends. Once its native end
		// identifies the same turn, replay its outstanding signal even if the revision keeps moving.
		s.replayTurnSignal(t.ID, e)
		return s.resumeTurn(ctx, current, e)
	}
	if current.Supervision == nil {
		if _, reporting := s.reporterOf(ctx, current.Origin); !reporting {
			return true // non-reporting unsupervised tasks retry only a turn already pending on the ledger
		}
	}
	if settling {
		return false // its end is being handled right now (settleTurn): looked at again
	}
	// Turns that ended before the ledger, the link or the round (roundOpens: a reopening, a review such as a park, an
	// owner wait), or that closed a judged round already, are recorded as seen and skipped.
	var linkedAt time.Time
	for _, a := range current.Agents {
		if a.MachineID == last.MachineID && a.SessionID == last.SessionID && a.LinkedAt.After(linkedAt) {
			linkedAt = a.LinkedAt
		}
	}
	if roundbind.TurnPredatesRound(end.At, append(roundOpens(current), &since, &linkedAt)...) || turnClosedEarlier(ctx, s, current, last, end) {
		return s.turnSeen(ctx, t.ID, last, end, nil)
	}
	settled := s.settleTurn(ctx, last.MachineID, last.SessionID, t.ID)
	switch settled {
	case settleRefused:
		// Its end is refused as the task stands (cancelled, its agent let go, a meeting's turn), and nothing was
		// changed for it. Kept as seen: not read again, and not taken up when the task changes later.
		return s.turnSeen(ctx, t.ID, last, end, nil)
	case settleHeld:
		return true // nothing until its transcript is written to again: its row moves then
	}
	now, ok := s.turnOf(ctx, t.ID)
	if !ok || !now.of(last, end) {
		// A recipient may settle its event while a peer still works, without closing the task's stretch.
		return settled == settleTaken && s.taskInboxTurnEnded(ctx, current, last, items, turnread.Silent(items))
	}
	return now.State != turnDone || now.Judged != nil && now.deferredAction() == nil // resume pending actions even when the verdict landed
}

// resumeTurn finishes what a manager before this one, or a look that failed, left of task t's turn e: its judgment.
// The sweep replays its untold signal after matching the revision or the native end. Failed judgment calls use their
// own durable bounded retry budget. When the last of turnJudgeTries judgments whose result did not land is lost too,
// the turn is told unjudged at once, so that the supervisor hears of the stop in any case.
// looked: nothing more to try now (a telling the ledger does not store is looked at again).
func (s *Service) resumeTurn(ctx context.Context, t Todo, e taskTurn) (looked bool) {
	if e.deferredAction() != nil {
		return s.resumeDeferredTaskAction(ctx, t, e)
	}
	if e.State != turnDone || e.Judged != nil {
		return true // judged: only the telling is left
	}
	b, serviceRetry := &s.tasks.turns, e.JudgeFailures > 0
	b.mu.Lock()
	judging := b.settling(t.ID)
	if !judging && !serviceRetry {
		b.tries[t.ID]++
	}
	tries := b.tries[t.ID]
	b.mu.Unlock()
	if judging {
		return false // this manager is at it
	}
	// stretch is the stretch of work the turn closes, as the manager has it now. A start heard since the receipt, while
	// the transcript just read ends with this very turn and the agents are stopped, opened no turn (a list that arrived
	// late, a start told twice): the stretch it opened is closed by this turn too, and the judgment is made for it.
	stretch := func() time.Time {
		s.tasks.mu.Lock()
		work, started := s.tasks.working[t.ID]
		if !started {
			work = e.Work // the stretch the receipt closed, as the manager before knew it
			s.tasks.working[t.ID] = work
		}
		s.tasks.mu.Unlock()
		if work.After(e.Work) {
			b.mu.Lock()
			if cur, ok := b.doc.Turns[t.ID]; ok && cur.Key == e.Key && cur.Session == e.Session && !cur.Work.Equal(work) {
				cur.Work, cur.RecoveredEndAt = work.UTC(), time.Time{}
				cur.JudgeFailures, cur.JudgeError = 0, "" // a new stretch gets the full service-failure retry budget
				b.doc.Turns[t.ID] = cur
				s.saveTurnsLocked(ctx)
			}
			b.mu.Unlock()
		}
		return work
	}
	if serviceRetry {
		s.autoFinishTaskMode(ctx, t, stretch(), true, false, nil)
		now, ok := s.turnOf(ctx, t.ID)
		return ok && now.Judged != nil && (now.deferredAction() == nil || now.Signal != nil) // a failed judgment call is retried by the sweep, later each time
	}
	if tries <= turnJudgeTries {
		s.autoFinishTaskMode(ctx, t, stretch(), true, true, nil)
		if now, ok := s.turnOf(ctx, t.ID); ok && now.Judged != nil {
			return now.deferredAction() == nil || now.Signal != nil
		}
		if tries < turnJudgeTries {
			return false // asked again, later each time (watchTurn)
		}
	}
	if b.judging.Stopped() {
		return false // stopped for good: the judgment was not made, which is no failed one (stopTasks)
	}
	s.logf("task %s: the judgment of its agent's turn did not land %d times: told unjudged", t.ID, turnJudgeTries)
	return !s.applyTaskDone(ctx, t, stretch(), true, taskDoneCheck{}, errors.New("the judgment did not land")) // for the stretch as it is now
}

func turnClosedEarlier(ctx context.Context, s *Service, t Todo, last proto.Session, end turnClose) bool {
	if end.Key == "" || t.Supervision == nil {
		return false
	}
	closed, ok := roundClosed(ctx, s, t.ID, time.Time{})
	_, rs := s.roundLink(ctx, t)(last, end.Key)
	return ok && roundbind.ClosedEarlier(closed, t.Supervision.ResumedAt != nil, roundOpens(t), rs)
}

func (s *Service) taskStartMissed(ctx context.Context, id string, nativeLoop bool, items []proto.Item, source proto.Session) bool {
	_, _, ok := startMissedTurn(ctx, s, id, nativeLoop, items, source, time.Time{})
	return ok
}

func startMissedTurn(ctx context.Context, s *Service, id string, nativeLoop bool, items []proto.Item, source proto.Session, reserved time.Time) (time.Time, Todo, bool) {
	end, closed := turnEndForSession(source, items)
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	t, ok := s.todoNow(id)
	resumedAt, recoveredEndAt := (*time.Time)(nil), time.Time{}
	if t.Supervision != nil {
		resumedAt = t.Supervision.ResumedAt
	}
	if !ok || t.DoneAt != nil || closed && (roundbind.MissedTurnPredatesRound(end.At, resumedAt, roundOpens(t)...) || turnClosedEarlier(ctx, s, t, source, end)) {
		return time.Time{}, Todo{}, false
	}
	keepWait := t.waitReportedInTurn(items)
	if b := t.currentRuntimeBlock(); b != nil && b.Closeout {
		keepWait = b.Agent.MachineID == source.MachineID && b.Agent.SessionID == source.SessionID && b.Since.Equal(source.UpdatedAt)
	}
	if closed && t.automaticReviewFollowsTurn(end.At) {
		recoveredEndAt = end.At
	}
	s.taskWorks(codereview.WithTurnStartSource(ctx, source.MachineID, source.SessionID), t, nativeLoop, keepWait, recoveredEndAt, reserved)
	t, _ = s.todoNow(id)
	return taskWorkAt(s, id), t, true
}

func (t Todo) automaticReviewFollowsTurn(endAt time.Time, excludeWaitForWork ...time.Time) bool {
	v := t.Supervision
	if v == nil || roundbind.TurnPredatesRound(endAt, roundOpens(t, excludeWaitForWork...)...) {
		return false
	}
	state := v.state(t)
	if closing := roundbind.TimeoutIntentFollowsTurn(state, endAt, v.UpdatedAt); closing || len(v.Reviews) == 0 {
		return closing
	}
	r := v.Reviews[len(v.Reviews)-1]
	return roundbind.AutomaticReviewFollowsTurn(state, endAt, r.At, r.Verdict, r.By, r.Note, r.OutwardPreviousState, r.Automatic != nil)
}
