package fleetinventory_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// toldManager is a manager with to-dos that are hidden when a run or a conversation of theirs, or of a to-do they are hidden
// with, is in the space "health". steps is what it did, in order: "tell <computer>: <to-dos>" and "judge <to-dos>".
type toldManager struct {
	book fleetinventory.ToldBook

	mu        sync.Mutex
	todos     map[string]*toldRecord
	space     map[string]string // of conversations, as the store has them
	feed      map[string][]string
	cards     map[string][]string
	archived  map[string][]string // the to-dos a computer's archived rows name
	asked     []string            // the to-dos evidence was asked of
	dirs      map[string][]string // the spaces of the directories a session ran in
	shown     map[string]bool     // the spaces that keep nothing from extensions
	unread    bool                // the spaces cannot be read
	told      map[string]string
	steps     []string
	untold    bool
	feedErr   error
	onJudging func()
	onCards   func() // the next time a computer's cards are asked for
	evidenced func() // once the next evidence was given
	onRules   func() // the next time the spaces are read
	waits     []toldWait
	run       context.Context // nil for one that is not stopped

	sending sync.Mutex // the manager's sentMu: a list, or a Retell, works out what to name and tells it under it
}

type toldWait struct {
	d time.Duration
	f func()
}

type toldRecord struct {
	origin string
	runs   [][3]string // computer, session, directory's space ("?" when it keeps no directory)
	kin    []string
}

// once runs what *hook holds, and it alone.
func (m *toldManager) once(hook *func()) {
	var f func()
	m.change(func() { f, *hook = *hook, nil })
	if f != nil {
		f()
	}
}

func (m *toldManager) ShownSpaces(ctx context.Context) (map[string]bool, bool) {
	m.once(&m.onRules)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ends := ctx.Deadline(); !ends {
		m.steps = append(m.steps, "reads the spaces however long it takes")
	}
	shown := map[string]bool{}
	maps.Copy(shown, m.shown)
	return shown, !m.unread
}

func (m *toldManager) Evidence(ids []string, e *fleetinventory.ToldEvidence) {
	defer m.once(&m.evidenced)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = append(m.asked, ids...)
	seen := map[string]bool{}
	for queue := slices.Clone(ids); len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		t := m.todos[id]
		if t == nil || seen[id] {
			continue
		}
		seen[id] = true
		e.Todo(id, true, []string{t.origin}, func(_ string, each func(string)) {
			for _, k := range t.kin {
				each(k)
			}
		})
		for _, r := range t.runs {
			e.Run(id, r[0], r[1], strings.TrimPrefix(r[2], "?"), r[2] != "?", true)
		}
		queue = append(queue, t.kin...)
	}
}

func (m *toldManager) Dirs(sessions map[string]bool) map[string][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := maps.Clone(m.dirs)
	maps.DeleteFunc(out, func(session string, _ []string) bool { return !sessions[session] })
	return out
}

func (m *toldManager) History(_ context.Context, ids []string) (map[string][]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]string{}
	for _, id := range ids {
		out[id] = slices.Clone(m.feed[id])
	}
	return out, m.feedErr
}

func (m *toldManager) Judge(_ context.Context, ids []string) map[string]bool {
	m.mu.Lock()
	m.steps = append(m.steps, "judge "+strings.Join(ids, " "))
	out := map[string]bool{}
	var hidden func(id string, seen map[string]bool) bool
	hidden = func(id string, seen map[string]bool) bool {
		t := m.todos[id]
		if t == nil || seen[id] {
			return false
		}
		seen[id] = true
		return m.space[t.origin] == "health" ||
			slices.ContainsFunc(m.feed[id], func(c string) bool { return m.space[c] == "health" }) ||
			slices.ContainsFunc(t.runs, func(r [3]string) bool { return r[2] == "health" || m.space[r[1]] == "health" }) ||
			slices.ContainsFunc(t.kin, func(k string) bool { return hidden(k, seen) })
	}
	for _, id := range ids {
		if !m.untold {
			out[id] = !hidden(id, map[string]bool{})
		}
	}
	during := m.onJudging
	m.onJudging = nil
	m.mu.Unlock()
	if during != nil {
		during()
	}
	return out
}

func (m *toldManager) Cards(machine string) []string {
	m.once(&m.onCards)
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.cards[machine])
}

func (m *toldManager) Retell(machine string) {
	m.sending.Lock()
	defer m.sending.Unlock()
	m.tell(machine, m.book.Again(m, machine))
}

func (m *toldManager) Context() context.Context {
	if m.run == nil {
		return context.Background()
	}
	return m.run
}

func (m *toldManager) Later(d time.Duration, f func()) {
	m.change(func() { m.waits = append(m.waits, toldWait{d, f}) })
}

// waited is how long the one thing that waits does; it is over now.
func (m *toldManager) waited(t *testing.T) time.Duration {
	t.Helper()
	var waits []toldWait
	m.change(func() { waits, m.waits = m.waits, nil })
	if len(waits) != 1 {
		t.Fatalf("%d things wait, want one", len(waits))
	}
	waits[0].f()
	return waits[0].d
}

func (m *toldManager) tell(machine string, ids []wireids.TodoID) {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = id.String()
	}
	now := strings.Join(names, " ")
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.told == nil {
		m.told = map[string]string{}
	}
	if m.told[machine] != now {
		m.told[machine] = now
		m.steps = append(m.steps, "tell "+machine+": "+now)
	}
}

// lists has machine list rows on todos, as a publication does.
func (m *toldManager) lists(machine string, todos ...string) {
	m.sending.Lock()
	defer m.sending.Unlock()
	m.tell(machine, m.book.Named(m, machine, todos, m.archived[machine]))
}

// did are the steps since the last call, once nothing is left to do.
func (m *toldManager) did() string {
	synctest.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	out := strings.Join(m.steps, "; ")
	m.steps = nil
	return out
}

func (m *toldManager) change(f func()) {
	m.mu.Lock()
	f()
	m.mu.Unlock()
}

func newToldManager(todos map[string]*toldRecord) *toldManager {
	return &toldManager{todos: todos, space: map[string]string{}, feed: map[string][]string{}, cards: map[string][]string{}}
}

func want(t *testing.T, m *toldManager, when, steps string) {
	t.Helper()
	if got := m.did(); got != steps {
		t.Fatalf("%s:\n got %q\nwant %q", when, got, steps)
	}
}

func TestToldBookNamesWhatWasJudged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}, "b": {origin: "private"}})
		m.space["private"] = "health"
		m.lists("box", "a", "b", "gone")
		want(t, m, "the first list names none until each is judged", "judge a b; tell box: a")
		m.lists("box", "a", "b", "gone")
		want(t, m, "the same list again", "")
		m.book.Changed(m)
		want(t, m, "a change of something else", "")
		m.lists("mini", "a")
		want(t, m, "a list of another computer", "tell mini: a")
	})
}

// What can no longer be told goes to the hub before anything is read for the new verdict, on each computer that names it.
func TestToldBookWithdrawsBeforeItJudges(t *testing.T) {
	for name, change := range map[string]func(m *toldManager){
		"a run in the space": func(m *toldManager) {
			m.change(func() { m.todos["a"].runs = [][3]string{{"box", "s1", "health"}} })
			m.book.Changed(m)
		},
		"a step in the space": func(m *toldManager) {
			m.change(func() { m.todos["a"].kin, m.todos["step"] = []string{"step"}, &toldRecord{origin: "private"} })
			m.book.Changed(m)
		},
		"a line written in the space": func(m *toldManager) {
			m.change(func() { m.feed["a"] = []string{"private"} })
			m.book.Wrote(m, timelinewire.FeedReport, "a", "private")
		},
		"the conversation it came from is noted in the space": func(m *toldManager) {
			m.change(func() { m.space["main"] = "health" })
			m.book.Noted(m, []db.ConversationSpace{{MachineID: "box", SessionID: "main", Space: "health"}})
		},
		"its run goes into the space": func(m *toldManager) {
			m.change(func() { m.space["s0"] = "health" })
			m.book.Listed(m, "far", []proto.Session{{SessionID: "s0", Space: "health"}})
		},
		"the agent that follows it up ran in the space": func(m *toldManager) {
			m.change(func() { m.space["box/lead"], m.dirs = "health", map[string][]string{"lead": {"health"}} })
			m.book.Changed(m)
		},
		"that agent is listed in the space": func(m *toldManager) {
			m.change(func() { m.space["box/lead"] = "health" })
			m.book.Listed(m, "box", []proto.Session{{SessionID: "lead", Space: "health"}})
		},
		"a conversation of its step's history is noted in the space": func(m *toldManager) {
			m.change(func() { m.space["years ago"] = "health" })
			m.book.Noted(m, []db.ConversationSpace{{MachineID: "box", SessionID: "years ago", Space: "health"}})
		},
		"its run that keeps no directory is listed no more": func(m *toldManager) {
			m.change(func() { m.untold = true })
			m.book.Listed(m, "far", nil)
		},
		"a line written where one computer says it is in the space": func(m *toldManager) {
			m.change(func() { m.feed["a"], m.space["twice"] = []string{"twice"}, "health" })
			m.book.Noted(m, []db.ConversationSpace{{MachineID: "far", SessionID: "twice", Space: "health"}, {MachineID: "box", SessionID: "twice"}})
			m.book.Wrote(m, timelinewire.FeedReport, "a", "twice")
		},
		"the space it came from keeps to-dos from extensions from now on": func(m *toldManager) {
			m.change(func() { m.space["main"], m.shown = "health", nil })
			m.book.RulesChanged(m)
		},
		"the agent that follows it up is listed no more": func(m *toldManager) {
			m.change(func() { m.untold = true })
			m.book.Listed(m, "box", nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newToldManager(map[string]*toldRecord{"a": {origin: "main", runs: [][3]string{{"far", "s0", ""}, {"far", "s9", "?"}}, kin: []string{"old step"}}, "old step": {origin: "main"}})
				m.space["private"], m.feed["a"], m.feed["old step"] = "health", []string{"box/lead"}, []string{"years ago"}
				m.shown = map[string]bool{"travel": true}
				m.book.Listed(m, "far", []proto.Session{{SessionID: "s9"}})
				m.book.Listed(m, "box", []proto.Session{{SessionID: "lead"}})
				m.book.Noted(m, []db.ConversationSpace{{MachineID: "box", SessionID: "main", Space: "travel"}})
				m.lists("box", "a")
				m.lists("mini", "a")
				m.did()
				// A list made before the verdict may have been told after it. With nothing left to judge, list once more.
				m.lists("box", "a")
				m.lists("mini", "a")
				m.did()
				change(m)
				want(t, m, name, "tell box: ; tell mini: ; judge a")
			})
		})
	}
}

// What cannot hide a to-do does not take it from the extensions for a moment.
func TestToldBookKeepsWhatNothingSpeaksAgainst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main", runs: [][3]string{{"box", "s1", ""}}}})
		m.shown = map[string]bool{"travel": true}
		m.book.Noted(m, []db.ConversationSpace{{SessionID: "chat"}})
		m.lists("box", "a")
		m.did()
		m.change(func() { m.feed["a"] = []string{"chat"} })
		m.book.Wrote(m, timelinewire.FeedReport, "a", "chat")
		m.book.Noted(m, []db.ConversationSpace{{SessionID: "other", Space: "health"}})
		m.book.Listed(m, "box", []proto.Session{{SessionID: "s1"}, {SessionID: "s2", Space: "health"}})
		want(t, m, "a line in a conversation of no space, and sessions of others", "")
		m.change(func() { m.todos["a"].runs = append(m.todos["a"].runs, [3]string{"mini", "s3", ""}) })
		m.book.Changed(m)
		m.change(func() { m.todos["a"].runs = nil })
		m.book.Changed(m)
		want(t, m, "a run outside every space starts, and all are gone", "")
		m.change(func() { m.todos["a"].runs = [][3]string{{"box", "s1", "travel"}, {"box", "s4", ""}} })
		m.book.Listed(m, "box", []proto.Session{{SessionID: "s1", Space: "travel"}, {SessionID: "s4", Space: "travel"}})
		m.book.Noted(m, []db.ConversationSpace{{SessionID: "chat", Space: "travel"}})
		m.book.Listed(m, "box", nil)
		want(t, m, "runs and a conversation in a space that keeps nothing from extensions", "")
		m.change(func() { m.feed["a"], m.dirs = []string{"chat", "box/lead"}, map[string][]string{"lead": {}} })
		m.book.Wrote(m, timelinewire.FeedReport, "a", "box/lead")
		m.did()
		m.book.Listed(m, "box", []proto.Session{{SessionID: "lead"}})
		want(t, m, "the agent that follows it up, which ran outside every space, is listed", "")
		m.book.Listed(m, "box", nil)
		want(t, m, "and no more", "")
		m.change(func() { m.shown = map[string]bool{"travel": true, "work": true} })
		m.book.RulesChanged(m)
		want(t, m, "a change of the rules that says nothing of it", "")
		// The conversation of that line counts from when it is noted in a space.
		m.change(func() { m.space["chat"] = "health" })
		m.book.Noted(m, []db.ConversationSpace{{SessionID: "chat", Space: "health"}})
		want(t, m, "the conversation of the line goes into the space", "tell box: ; judge a")
	})
}

// A conversation of the to-do's history, read when it was judged, counts as well as one written since.
func TestToldBookKnowsTheHistoryItJudgedBy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}})
		m.feed["a"] = []string{"old"}
		m.lists("box", "a")
		want(t, m, "judged once", "judge a; tell box: a")
		m.change(func() { m.space["old"] = "health" })
		m.book.Noted(m, []db.ConversationSpace{{SessionID: "old", Space: "health"}})
		want(t, m, "an old conversation of it is noted in the space", "tell box: ; judge a")
	})
}

func TestToldBookGivesBackWhatIsShownAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main", kin: []string{"step"}}, "step": {origin: "private"}})
		m.space["private"] = "health"
		m.lists("box", "a")
		want(t, m, "hidden with its step", "judge a")
		m.change(func() { m.todos["a"].kin = nil })
		m.book.Changed(m)
		want(t, m, "the step is no longer its own", "judge a; tell box: a")
	})
}

// A list that brings new evidence with it does not name the to-do on the old verdict.
func TestToldBookListGoesByWhatIsKnownNow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}})
		m.lists("box", "a")
		m.did()
		m.change(func() { m.todos["a"].runs = [][3]string{{"box", "s1", "health"}} })
		if got := m.book.Named(m, "box", []string{"a"}, nil); len(got) != 0 {
			t.Fatalf("a list that comes with a run in the space names %v", got)
		}
	})
}

// Evidence that changes while a to-do is judged may or may not have been read: the verdict is not kept.
func TestToldBookJudgesAgainWhatChangedMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}})
		m.onJudging = func() {
			m.change(func() { m.todos["a"].runs = [][3]string{{"box", "s1", "health"}} })
		}
		m.lists("box", "a")
		want(t, m, "a run in the space comes while it is judged", "judge a; judge a")
		if got := m.book.Again(m, "box"); len(got) != 0 {
			t.Fatalf("named on evidence that was not read: %v", got)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}})
		m.space["main"] = "health" // as the spaces read just then have it
		m.onJudging = func() {
			m.change(func() { m.space["main"] = "" })
			m.book.RulesChanged(m)
		}
		m.lists("box", "a")
		want(t, m, "the spaces change while it is judged", "judge a; judge a; tell box: a")
	})
}

func TestToldBookTriesAgainWhatCannotBeTold(t *testing.T) {
	for name, fail := range map[string]func(m *toldManager, on bool){
		"no verdict": func(m *toldManager, on bool) { m.untold = on },
		"its history cannot be read": func(m *toldManager, on bool) {
			if m.feedErr = nil; on {
				m.feedErr = errors.New("the store does not answer")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}})
				fail(m, true)
				m.lists("box", "a")
				if steps := m.did(); strings.Contains(steps, "tell") {
					t.Fatalf("named without a verdict: %s", steps)
				}
				first := m.waited(t)
				if steps := m.did(); strings.Contains(steps, "tell") { // tried again, in vain
					t.Fatalf("named without a verdict: %s", steps)
				}
				m.change(func() { fail(m, false) })
				if second := m.waited(t); first <= 0 || second <= first {
					t.Errorf("it waits %v, then %v: want longer each time", first, second)
				}
				want(t, m, "once it can be told", "judge a; tell box: a")
				if len(m.waits) != 0 {
					t.Errorf("%d tries wait when all is told", len(m.waits))
				}
			})
		})
	}
}

// With the manager the book stops: what it is judging then is not told, no try waits, one that did does nothing, and a change
// starts nothing.
func TestToldBookStopsWithTheManager(t *testing.T) {
	stopped := func(t *testing.T, before func(m *toldManager, stop func())) {
		synctest.Test(t, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}})
			m.run = ctx
			before(m, stop)
			m.book.RulesChanged(m)
			m.book.Wrote(m, timelinewire.FeedReport, "a", "other")
			want(t, m, "after it stopped", "")
			if len(m.waits) != 0 {
				t.Errorf("%d tries wait on a manager that stopped", len(m.waits))
			}
		})
	}
	t.Run("while it judges", func(t *testing.T) {
		stopped(t, func(m *toldManager, stop func()) {
			m.onJudging = stop
			m.lists("box", "a")
			want(t, m, "stopped while it judged", "judge a")
		})
	})
	t.Run("while it judges in vain", func(t *testing.T) {
		stopped(t, func(m *toldManager, stop func()) {
			m.untold, m.onJudging = true, stop
			m.lists("box", "a")
			want(t, m, "stopped while it judged", "judge a")
		})
	})
	t.Run("while a try waits", func(t *testing.T) {
		stopped(t, func(m *toldManager, stop func()) {
			m.untold = true
			m.lists("box", "a")
			want(t, m, "no verdict", "judge a")
			stop()
			m.waited(t)
		})
	})
}

// Spaces that cannot be read keep everything from extensions, until they can be.
func TestToldBookWhileTheSpacesCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {runs: [][3]string{{"box", "s1", "travel"}}}, "b": {}})
		m.shown = map[string]bool{"travel": true}
		m.lists("box", "a", "b")
		want(t, m, "both named", "judge a b; tell box: a b")
		m.change(func() { m.unread, m.untold = true, true })
		m.book.RulesChanged(m)
		want(t, m, "the one in a space is taken back", "tell box: b; judge a")
		m.book.Changed(m)
		m.change(func() {
			m.waits = slices.DeleteFunc(m.waits, func(w toldWait) bool { return w.d != 10*time.Second })
		})
		m.waited(t) // of itself, and once however often something changes
		want(t, m, "read again, in vain", "")
		m.change(func() { m.unread, m.untold = false, false })
		m.waited(t)
		want(t, m, "they can be read", "judge a; tell box: a b")
	})
}

// What a computer lists while the book is at work is not missed: the to-do that is being judged, one that was on no row when the
// work began, and archived rows that came since.
func TestToldBookSeesWhatIsListedMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}, "new": {origin: "main"}})
		m.book.Listed(m, "box", nil)
		m.onJudging = func() { m.lists("mini", "a") }
		m.lists("box", "a")
		want(t, m, "another computer lists it while it is judged", "judge a; tell box: a; tell mini: a")
		m.lists("mini")
		m.lists("box")
		want(t, m, "on no row", "tell mini: ; tell box: ")
		m.change(func() { m.onCards = func() { m.lists("box", "a") } })
		m.book.Changed(m)
		want(t, m, "it is back on one meanwhile", "tell box: a")
		m.book.Changed(m)
		want(t, m, "and stays named at the next change", "")
		m.change(func() { m.todos["a"].runs = [][3]string{{"box", "s1", "health"}} })
		m.book.Changed(m)
		want(t, m, "and goes into the space", "tell box: ; judge a")
		m.change(func() {
			m.onCards = func() {
				m.change(func() { m.archived = map[string][]string{"box": {"new"}} })
				m.lists("box", "a")
			}
		})
		m.book.Changed(m)
		want(t, m, "archived rows come meanwhile", "judge new; tell box: new")
		m.change(func() {
			m.todos["newer"] = &toldRecord{origin: "main"}
			m.archived["box"] = []string{"new", "newer"}
			m.evidenced = func() { // the pass has seen what each computer lists, and is not done when a list is halfway
				m.change(func() { m.onCards = func() { <-time.After(2 * time.Millisecond) } })
				go m.lists("box", "a")
				<-time.After(time.Millisecond)
			}
		})
		m.book.Changed(m)
		<-time.After(time.Second)
		want(t, m, "and halfway through a list", "judge newer; tell box: new newer")
	})
}

// So is what a card names that comes meanwhile, and what archived rows name is not taken for known by spaces that are read just then.
func TestToldBookSeesACardAndTheSpacesMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}, "b": {origin: "main"}, "old": {runs: [][3]string{{"box", "s1", "travel"}}}})
		m.shown = map[string]bool{"travel": true}
		m.lists("box", "a", "b")
		m.did()
		m.lists("box", "b")
		m.did()
		m.change(func() {
			m.evidenced = func() {
				m.change(func() { m.cards["box"] = []string{"a"} })
				m.book.Card(m, "box", []string{"a"})
				<-time.After(time.Millisecond)
			}
		})
		m.book.Changed(m)
		<-time.After(time.Second)
		want(t, m, "a card about one that was on a row before", "tell box: a b")
		m.book.Changed(m)
		want(t, m, "and it stays named at the next change", "")

		m.change(func() { m.archived, m.cards = map[string][]string{"mini": {"old"}}, map[string][]string{} })
		m.lists("box", "b")
		m.lists("mini")
		want(t, m, "an archived row about one in a space", "tell box: b; judge old; tell mini: old")
		m.change(func() { m.shown, m.untold, m.onRules = nil, true, func() { m.Retell("mini") } })
		m.book.RulesChanged(m)
		want(t, m, "the space keeps its to-dos from now on", "tell mini: ; judge old")
	})
}

// A list that goes out just as something changes may still name what it named. That is taken back right after.
func TestToldBookTakesBackWhatAListNamedTooLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}, "old": {origin: "main"}})
		m.lists("box", "a", "old")
		m.did()
		comes := func() {
			m.change(func() { m.todos["a"].runs = [][3]string{{"box", "s1", "health"}} })
			m.sending.Unlock() // the list is still being made: let what the pass retells in between
			m.book.Changed(m)
			synctest.Wait()
			m.sending.Lock()
		}
		m.change(func() {
			m.archived = map[string][]string{"mini": {"old"}}
			m.evidenced = func() { m.change(func() { m.evidenced = comes }) } // its rows are gone through, and its archived ones are next
		})
		m.lists("mini", "a")
		want(t, m, "a run in the space comes while the list is made", "tell box: old; tell mini: old; judge a; tell mini: a old; tell mini: old")
	})
}

// One that was named and cannot be told any more is taken back once, and tried again later each time, however often its computer
// is listed meanwhile.
func TestToldBookTakesBackWhatCannotBeToldAnyMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}, "b": {origin: "main"}})
		m.lists("box", "a", "b")
		want(t, m, "both named", "judge a b; tell box: a b")
		m.change(func() { m.untold, m.todos["a"].runs = true, [][3]string{{"box", "s1", "travel"}} })
		m.book.Changed(m)
		want(t, m, "a run in another space, and no verdict", "tell box: b; judge a")
		for range 3 {
			m.lists("box", "a", "b")
			m.book.Changed(m)
		}
		want(t, m, "lists and changes before it is tried again", "")
		if first := m.waited(t); first != 2*time.Second {
			t.Errorf("tried again after %v", first)
		}
		want(t, m, "tried again in vain", "judge a")
		m.change(func() { m.untold = false })
		if second := m.waited(t); second != 4*time.Second {
			t.Errorf("tried once more after %v", second)
		}
		want(t, m, "it can be told", "judge a; tell box: a b")
	})
}

// What archived rows name goes by the same rule, and is not worked out again for a list while nothing changed.
func TestToldBookArchivedRows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}, "old": {origin: "main"}, "older": {origin: "private"}})
		m.space["private"], m.archived = "health", map[string][]string{"box": {"old", "older"}}
		m.lists("box", "a")
		want(t, m, "the first list", "judge a old older; tell box: a old")
		m.book.Changed(m)
		want(t, m, "a change of something else", "")
		m.change(func() { m.asked = nil })
		for range 3 {
			m.lists("box", "a")
		}
		want(t, m, "lists with nothing new", "")
		if m.change(func() {}); slices.Contains(m.asked, "old") || !slices.Contains(m.asked, "a") {
			t.Errorf("for three lists evidence was asked of %v", m.asked)
		}
		// A list right after a change does not work them out either: the pass that is on its way does, and takes back what it must.
		m.change(func() { m.todos["old"].origin, m.asked = "private", nil })
		m.book.Changed(m)
		m.lists("box", "a")
		want(t, m, "it goes into the space", "tell box: a; judge old")
		m.change(func() { m.todos["older"].origin, m.archived = "main", map[string][]string{"box": {"older"}} })
		m.lists("box", "a")
		want(t, m, "other archived rows, one of them shown now", "judge older; tell box: a older")
		m.change(func() { m.archived = nil })
		m.lists("box")
		want(t, m, "none is left", "tell box: ")
	})
}

// To-dos hidden with one another are judged by the same evidence, and a step does not go by what its to-do does.
func TestToldBookJudgesKinTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main", kin: []string{"b", "c", "step"}}, "b": {origin: "main", kin: []string{"a", "c"}},
			"c": {origin: "main", kin: []string{"a", "b"}}, "step": {origin: "main"}, "other": {origin: "main"}})
		m.space["private"] = "health"
		m.lists("box", "a", "b", "c", "other", "step")
		want(t, m, "all named", "judge a b c other step; tell box: a b c other step")
		m.change(func() { m.todos["c"].origin = "private" })
		m.book.Changed(m)
		want(t, m, "one of the brief comes from the space", "tell box: other step; judge a b c")
		m.change(func() { m.todos["c"].origin, m.todos["step"].origin = "main", "private" })
		m.book.Changed(m)
		want(t, m, "a step does instead", "tell box: other; judge a b c step")
	})
}

// What a card names is judged when the card goes to the hub, whatever rows its computer has. The card does not wait for it, and
// nothing is told of what the hub knows.
func TestToldBookCard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newToldManager(map[string]*toldRecord{"a": {origin: "main"}, "b": {origin: "private"}, "slow": {origin: "main"}, "row": {origin: "main"}})
		m.space["private"] = "health"
		m.lists("box", "row")
		want(t, m, "the list", "judge row; tell box: row")
		card := func(ids ...string) {
			t.Helper()
			m.change(func() { m.cards["box"] = append(m.cards["box"], ids...) })
			start := time.Now()
			if m.book.Card(m, "box", ids); time.Since(start) != 0 {
				t.Errorf("a card about %v waited %v", ids, time.Since(start))
			}
		}
		m.book.Listed(m, "box", nil)
		card("a")
		want(t, m, "a card about a new to-do", "judge a; tell box: a row")
		card("b", "row")
		want(t, m, "about a hidden one", "judge b")
		card("row", "a")
		card()
		want(t, m, "about known ones and none", "")
		m.change(func() { m.onJudging = func() { <-time.After(time.Second) } })
		card("slow")
		<-time.After(2 * time.Second)
		want(t, m, "one that is judged slowly", "judge slow; tell box: a row slow")
		m.change(func() { m.cards = map[string][]string{} })
		m.Retell("box")
		want(t, m, "the cards are over", "tell box: row")
		m.change(func() { m.cards["box"] = []string{"a"} })
		m.book.Card(m, "box", []string{"a"})
		want(t, m, "again about one that was judged before", "tell box: a row")
	})
}

// A step that is gone counts for a request that is gone too, and for none that is kept or that it was not a step of.
func TestStepsOfThoseKeptAndGone(t *testing.T) {
	same := func(of string) string { return of }
	got := fleetinventory.Steps(map[string]string{"kept": "", "step": "kept", "left": "gone", "again": "kept"},
		map[string]string{"gone": "", "step2": "gone", "step3": "kept", "alone": "", "again": "gone"}, same, same)
	for _, ids := range got {
		slices.Sort(ids)
	}
	if want := map[string][]string{"kept": {"again", "step"}, "gone": {"left", "step2"}}; !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("steps %v, want %v", got, want)
	}
}

// What waits to be judged again stays a step of a request that is gone with it, and of none that outlived it.
func TestHoldGoneIsAStepOfWhatIsGoneWithIt(t *testing.T) {
	at := func(of *string) *string { return of }
	gone := map[string]string{"request": "", "step": "request", "left": "kept"}
	var held map[string]string
	for _, id := range []string{"request", "step", "left"} {
		held = fleetinventory.HoldGone(held, gone, id, at)
	}
	if want := map[string]string{"request": "", "step": "request", "left": ""}; !maps.Equal(held, want) || gone["left"] != "kept" {
		t.Errorf("held %v, want %v, of %v", held, want, gone)
	}
}

func TestRowTodosAndWithKin(t *testing.T) {
	done := proto.Session{SessionID: "s2"}
	done.SetCompletedTodo(&proto.TodoRef{ID: "b"})
	got := fleetinventory.RowTodos([]proto.Session{{SessionID: "s1", Todo: &proto.TodoRef{ID: "c"}}, done, {SessionID: "s3"}},
		[]proto.Session{{SessionID: "s4", Todo: &proto.TodoRef{ID: "c"}}})
	if !slices.Equal(got, []string{"b", "c"}) {
		t.Fatalf("the rows' to-dos: %v", got)
	}
	kin := map[string][]string{"a": {"b"}, "b": {"c"}, "d": {"a"}}
	all := fleetinventory.WithKin([]string{"a", "b", "c", "d", "e"}, map[string]int{"a": 0, "b": 0, "c": 2, "d": 1},
		func(id string, each func(string)) {
			for _, k := range kin[id] {
				each(k)
			}
		})
	if want := map[string]int{"a": 2, "b": 2, "c": 2, "d": 2}; !maps.Equal(all, want) {
		t.Fatalf("each with its kin: %v, want %v", all, want)
	}
}
