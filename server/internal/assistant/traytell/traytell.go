// Package traytell keeps what the manager told the apps of each conversation's tray (#25810, docs/protocol/protocol.md
// "Conversation tray"): this run's epoch, each conversation's rev and its last entries. Each live round it sorts the
// trays of the conversations that have tasks (assistant/tray) from the to-dos as the list last read them, the round's
// sessions and pending cards, and the plans the to-dos name, and answers the trays whose entries changed, for the
// manager to send. The feed answer reads a conversation's last tray from it.
//
//persona:layer application
package traytell

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/tray"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// kept is a conversation's last tray and whether it was empty. A conversation stays kept for the run, so its rev only
// goes up.
type kept struct {
	tray  assistantwire.ConversationTray
	empty bool
}

// Teller keeps this run's trays. The zero Teller is ready: it draws its epoch at its first round.
type Teller struct {
	mu            sync.Mutex
	epoch         assistantwire.ConversationTrayEpoch
	known         bool // a round has sorted the trays since the manager started
	gen           uint64
	todos         []assistantwire.TrayTodo
	plans         map[string]assistantwire.TrayPlan
	analysis      *tray.Analysis
	stamp         *tray.RoundStamp
	stampBuf      []byte
	liveConvReady bool
	liveConvAt    time.Time
	liveConvTodos []*assistantwire.TrayTodo
	trays         map[wireids.ConversationID]*kept

	// rowSums are each of todos' list row's SHA-256, in order, and planSums each of plans' JSON's: a new list decodes
	// only the rows and plans whose bytes changed (#34657), and a list whose rows are all the same keeps its analysis.
	rowSums  [][sha256.Size]byte
	planSums map[string][sha256.Size]byte

	planMu    sync.Mutex          // PlanJSON's own: Round holds mu while its plans loader runs
	planRows  map[string]planKept // PlanJSON's plans of the last read, by id
	planUntil time.Time           // first closing window to recheck even without a new list
}

// Round sorts this round's trays and answers those whose entries changed, each a rev up, as the messages that tell
// them. gen is the to-do list the rows were read from, rows lazily encodes the complete list rows (nil before the
// manager first read its list: the round sorts nothing); rows is called only for a new generation. plans loads the
// plans the to-dos name, by id, as JSON, and is called only for a new list. in carries the round's main conversation,
// background supervisor, cards and moment (its conversation, to-dos and plans are the teller's); sessions are the
// round's agents, pointers into its own lists, only read; zone is the owner's.
func (t *Teller) Round(gen uint64, rows func() []byte, plans func([]string) []byte, in assistantwire.TrayInput, sessions []*proto.Session, zone *time.Location) []assistantwire.ConversationTrayEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	if rows == nil {
		return nil
	}
	// Cached conversation membership must follow wall time on rollback, never the monotonic reading used by Before/Sub.
	in.Now = in.Now.Round(0)
	if t.trays == nil {
		t.epoch, t.trays = assistantwire.ConversationTrayEpoch(rand.Text()), map[wireids.ConversationID]*kept{}
	}
	if !t.known || gen != t.gen {
		todos, sums, ok := t.decodeRows(rows())
		if !ok {
			return nil // a list this build cannot read: keep the trays told
		}
		if !slices.Equal(sums, t.rowSums) || t.rowSums == nil {
			t.todos, t.rowSums, t.analysis = todos, sums, nil
		}
		t.gen = gen
		t.plans = t.loadPlans(in.Now, plans)
		t.stamp = nil
		t.liveConvReady = false
		t.liveConvTodos = nil
	} else if !t.planUntil.IsZero() && in.Now.After(t.planUntil) {
		t.livePlans(in.Now) // age out the decoded plans and their encodings without another store read
		t.stamp = nil
	}
	t.known = true
	in.SideFold, in.Todos, in.Plans = true, t.todos, t.plans
	if !t.analysis.ValidAt(in.Now) {
		t.analysis = tray.Analyze(t.todos, in.Now)
		t.stamp = nil
	}
	if t.stamp.ValidAt(in.Now) {
		var matched bool
		matched, t.stampBuf = t.stamp.Matches(t.stampBuf, in, sessions, zone)
		if matched {
			return nil
		}
	}
	if !t.liveConvReady {
		t.buildLiveConvTodos(in.Now)
	}
	round := tray.NewRound(sessions, in.Interactions, in.Now, in.SideFold, t.analysis)
	var out []assistantwire.ConversationTrayEvent
	for _, c := range t.conversations(in.Main, in.Now) {
		in.Conversation = c
		entries := round.Sort(in, zone)
		k := t.trays[c]
		if k != nil && entriesEqual(k.tray.Entries, entries) {
			continue
		}
		if k == nil {
			k = &kept{}
			t.trays[c] = k
		}
		k.tray = assistantwire.ConversationTray{Epoch: t.epoch, Rev: k.tray.Rev + 1, AsOf: in.Now.UnixMilli(), Entries: entries}
		k.empty = emptyEntries(entries)
		out = append(out, assistantwire.ConversationTrayEvent{Type: assistantwire.ConversationTrayChanged, Conversation: c, Tray: k.tray})
	}
	t.stamp, t.stampBuf = round.Stamp(t.stampBuf, in, sessions, zone)
	return out
}

// Of is the conversation's last tray; false before a round sorted the trays. A conversation no round sorted has no
// task in it: its tray is empty, at rev 0.
func (t *Teller) Of(conversation wireids.ConversationID) (assistantwire.ConversationTray, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.known {
		return assistantwire.ConversationTray{}, false
	}
	if k := t.trays[conversation]; k != nil {
		return k.tray, true
	}
	empty := tray.Sort(assistantwire.TrayInput{Conversation: conversation}, time.UTC)
	return assistantwire.ConversationTray{Epoch: t.epoch, Entries: empty}, true
}

// RunningOf returns conversation's last sorted In progress tray entry, or nil when conversation is empty or before a
// round has sorted the trays (#23240, #25810 D6).
func (t *Teller) RunningOf(conversation string) *assistantwire.ConversationTrayEntry {
	if conversation == "" {
		return nil
	}
	tr, ok := t.Of(wireids.ConversationID(conversation))
	if !ok {
		return nil
	}
	return tr.Entries.Running
}

// liveFor is how long after it closed a to-do still keeps its conversation's tray sorted: Finished lists it for a day.
const liveFor = 25 * time.Hour

func live(doneAt, now time.Time) bool {
	return doneAt.IsZero() || now.Sub(doneAt) <= liveFor
}

// buildLiveConvTodos records the subset of t.todos that may still contribute a conversation at or after now.
func (t *Teller) buildLiveConvTodos(now time.Time) {
	t.liveConvTodos = t.liveConvTodos[:0]
	for i := range t.todos {
		td := &t.todos[i]
		if !td.DoneAt.IsZero() && now.Sub(td.DoneAt) > liveFor {
			continue
		}
		if td.Origin == "" && (td.Supervision == nil || td.Supervision.Supervisor == "") {
			continue
		}
		t.liveConvTodos = append(t.liveConvTodos, td)
	}
	t.liveConvAt = now
	t.liveConvReady = true
}

// conversations are the ones whose trays the round sorts, in a stable order: the main conversation, every
// conversation an open or lately closed to-do came from or is supervised by, and every one whose last tray had rows
// (its tasks may have gone).
func (t *Teller) conversations(main wireids.ConversationID, now time.Time) []wireids.ConversationID {
	seen := map[wireids.ConversationID]bool{}
	add := func(c wireids.ConversationID) {
		if c != "" {
			seen[c] = true
		}
	}
	add(main)
	if t.liveConvReady && !now.Before(t.liveConvAt) {
		for _, td := range t.liveConvTodos {
			if !td.DoneAt.IsZero() && now.Sub(td.DoneAt) > liveFor {
				continue
			}
			add(wireids.ConversationID(td.Origin))
			if s := td.Supervision; s != nil {
				add(wireids.ConversationID(s.Supervisor))
			}
		}
	} else {
		for i := range t.todos {
			td := &t.todos[i]
			if !td.DoneAt.IsZero() && now.Sub(td.DoneAt) > liveFor {
				continue
			}
			add(wireids.ConversationID(td.Origin))
			if s := td.Supervision; s != nil {
				add(wireids.ConversationID(s.Supervisor))
			}
		}
	}
	for c, k := range t.trays {
		if !k.empty {
			add(c)
		}
	}
	out := make([]wireids.ConversationID, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	slices.Sort(out)
	return out
}

// entriesEqual reports whether two sorted tray entries serialize to the same wire JSON.
func entriesEqual(a, b assistantwire.ConversationTrayEntries) bool {
	return entryEqual(a.Running, b.Running) &&
		entryEqual(a.Verify, b.Verify) &&
		entryEqual(a.Parked, b.Parked) &&
		entryEqual(a.Review, b.Review) &&
		entryEqual(a.Finished, b.Finished)
}

func entryEqual(a, b *assistantwire.ConversationTrayEntry) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.N == b.N &&
		a.More == b.More &&
		slices.Equal(a.Rows, b.Rows) &&
		slices.Equal(a.Shelved, b.Shelved)
}

// emptyEntries says no entry lists a row or draws a number.
func emptyEntries(e assistantwire.ConversationTrayEntries) bool {
	for _, x := range []*assistantwire.ConversationTrayEntry{e.Running, e.Verify, e.Parked, e.Review, e.Finished} {
		if x != nil && (x.N > 0 || len(x.Rows) > 0 || len(x.Shelved) > 0) {
			return false
		}
	}
	return true
}

// decodeRows reads the list rows raw, a JSON array, with each row's SHA-256: a row whose bytes the last list had is
// that list's decoded row, and only the others are decoded. False when the list or a row is what this build cannot
// read.
func (t *Teller) decodeRows(raw []byte) ([]assistantwire.TrayTodo, [][sha256.Size]byte, bool) {
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, nil, false
	}
	if rows == nil {
		return nil, nil, true // null: no list rows, as a decode into the rows' slice answers
	}
	was := make(map[[sha256.Size]byte]int, len(t.rowSums))
	for i, sum := range t.rowSums {
		was[sum] = i
	}
	todos, sums := make([]assistantwire.TrayTodo, len(rows)), make([][sha256.Size]byte, len(rows))
	for i, row := range rows {
		sums[i] = sha256.Sum256(row)
		if j, ok := was[sums[i]]; ok {
			todos[i] = t.todos[j]
			continue
		}
		if err := json.Unmarshal(row, &todos[i]); err != nil {
			return nil, nil, false
		}
	}
	return todos, sums, true
}

// livePlans keeps a shared plan while any to-do still needs it. Prune before loading
// so even an empty list or a failed read releases expired encodings.
func (t *Teller) livePlans(now time.Time) ([]string, map[string]bool) {
	t.planUntil = time.Time{}
	var ids []string
	named := map[string]bool{} // a set, not a scan of ids: thousands of to-dos name plans (#34657)
	for i := range t.todos {
		td := &t.todos[i]
		id := string(td.PlanID)
		if id == "" || !live(td.DoneAt, now) {
			continue
		}
		if !named[id] {
			named[id] = true
			ids = append(ids, id)
		}
		if !td.DoneAt.IsZero() {
			if until := td.DoneAt.Add(liveFor); t.planUntil.IsZero() || until.Before(t.planUntil) {
				t.planUntil = until
			}
		}
	}
	for id := range t.plans {
		if !named[id] {
			delete(t.plans, id)
			delete(t.planSums, id)
		}
	}
	t.planMu.Lock()
	for id := range t.planRows {
		if !named[id] {
			delete(t.planRows, id)
		}
	}
	t.planMu.Unlock()
	return ids, named
}

// loadPlans loads the plans the live to-dos name; none when the loader is absent or answers what this build cannot read. A
// plan whose JSON is what the last load answered for it is the plan decoded then.
func (t *Teller) loadPlans(now time.Time, load func([]string) []byte) map[string]assistantwire.TrayPlan {
	plans := map[string]assistantwire.TrayPlan{}
	ids, named := t.livePlans(now)
	if len(ids) == 0 || load == nil {
		t.planSums = nil
		return plans
	}
	var raws map[string]json.RawMessage
	if err := json.Unmarshal(load(ids), &raws); err != nil {
		t.planSums = nil
		return map[string]assistantwire.TrayPlan{}
	}
	sums := make(map[string][sha256.Size]byte, len(ids))
	for id, raw := range raws {
		if !named[id] {
			continue
		}
		sum := sha256.Sum256(raw)
		if was, ok := t.planSums[id]; ok && was == sum {
			if p, ok := t.plans[id]; ok {
				plans[id], sums[id] = p, sum
				continue
			}
		}
		var p assistantwire.TrayPlan
		if err := json.Unmarshal(raw, &p); err != nil {
			t.planSums = nil
			return map[string]assistantwire.TrayPlan{}
		}
		plans[id], sums[id] = p, sum
	}
	t.planSums = sums
	return plans
}
