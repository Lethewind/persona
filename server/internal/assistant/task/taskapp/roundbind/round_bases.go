// Package roundbind binds a supervision round to the session link that stands for it: it owns where each link's round
// starts (RoundBases), which clean end and session stand for the round next to an interrupted child (RoundProofs), and
// the turn ends being judged (Judging), and whether saved acceptance proof still belongs to the current round.
//
//persona:layer application
package roundbind

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// RoundBasesKey is the setting RoundBases keeps its starts in.
const RoundBasesKey = "assistant.task_rounds"

// RoundStore is where RoundBases keeps its starts: the assistant's settings (nil: in memory only).
type RoundStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// RoundBases is where each open task's round starts on each of its links (RoundStart, NewRoundLink): the native end the
// link's last turn had closed with when the hub read it, after the round opened, on its computer's current connection,
// and when; and when a judgment of the task last closed a round. It is kept in the database, so that a restart forgets
// none of it; a store that cannot be read leaves starts unknown, and an unknown start counts no end. A write that fails
// leaves it dirty, and the next Mark or Keep writes it again. A task's starts go once it is closed (Keep).
//
// Every write of a link records how it was written (Linked), and every change of a task's round goes through Mark, which
// records the starts its links lack in one write: a start is read as its round opens or its link is written, and never
// again while it stands; one task's Marks go one at a time (marking), so a start is read once. Keep forgets a closed
// task with its marking lock, so that the task, opened again, is another Mark's: a Mark that read it before that records
// nothing, and one that waited for the lock takes the new one. It forgets none of a task that a Mark began to read after
// Keep asked whether it is open (the task may be open again; no clock tells a reopening from the round before it), nor
// a link written after it asked. The saving lock is held across its database reads and writes and never while a
// caller's lock is taken; mu guards what is in memory and is held across nothing. The zero value is ready to use.
type RoundBases struct {
	saving, mu    sync.Mutex
	loaded, dirty bool
	tasks         map[string]roundTask
	linked        map[string]map[[2]string]roundLinked // links written that no Mark has seen yet
	written       uint64                               // how many writes of links Linked has recorded
	reads         uint64                               // how many reads of a task Mark has begun
	closing       map[string]time.Time                 // rounds judgments closed before the store could be read
	marking       map[string]*roundMarking
}

// roundMarking is a task's marking lock, and the read of the task the last Mark that took it began (the reads counted
// then).
type roundMarking struct {
	sync.Mutex
	read uint64
}

// roundTask is what RoundBases keeps of a task: when its last judgment closed a round, and its links' starts.
type roundTask struct {
	Closed time.Time   `json:"closed,omitzero"`
	Links  []roundBase `json:"links,omitempty"`
}

// roundBase is where a task's round starts on one link: End ("" when none) as read at At.
type roundBase struct {
	Machine string    `json:"machine"`
	Session string    `json:"session"`
	End     string    `json:"end,omitempty"`
	At      time.Time `json:"at"`
}

// roundLinked is how a link was last written, at at (the n-th write Linked recorded): linked without a break since
// since, and started for the task then.
type roundLinked struct {
	since, at time.Time
	n         uint64
	started   bool
}

// Linked records a write at at of a link of task todo, as the writer found it: was, since when it was linked already
// (zero: it was not, or was released); started, the session was started for the task by this write, so it has no turn
// before it. A link that stayed linked keeps where its round starts; one linked anew starts with no end when it was
// started for the task, or is read by the next Mark. It is in memory only and reads nothing: writers call it under
// the lock under which they write the link where Mark's caller reads the task, so a task read after it has the write.
func (b *RoundBases) Linked(todo string, c proto.Session, at, was time.Time, started bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := [2]string{c.MachineID, c.SessionID}
	if b.linked == nil {
		b.linked = map[string]map[[2]string]roundLinked{}
	}
	if b.linked[todo] == nil {
		b.linked[todo] = map[[2]string]roundLinked{}
	}
	b.written++
	w, kept := b.linked[todo][key]
	if !kept || was.IsZero() {
		w = roundLinked{since: cmp.Or(was, at), started: was.IsZero() && started}
	} // else linked without a break since the earlier write
	w.at, w.n = at, b.written
	b.linked[todo][key] = w
}

// CloseRound keeps in closed, by task, that a judgment closed task todo's round at at, unless it keeps a later one.
func CloseRound(closed *map[string]time.Time, todo string, at time.Time) {
	if at.After((*closed)[todo]) {
		if *closed == nil {
			*closed = map[string]time.Time{}
		}
		(*closed)[todo] = at
	}
}

// KeepLater keeps at in times, by task, for todo, unless it keeps a later one there (CloseRound's rule, for any time).
func KeepLater(times *map[string]time.Time, todo string, at time.Time) { CloseRound(times, todo, at) }

// RoundResumed is when a supervised task's round resumed: resumed (its resumed mark), or, in a first round (first: no
// review, owner wait or review state yet, so it gets no resumed mark), started (when a hub heard it start, as the turn
// ledger keeps it) if that was before born, when this service began: one it heard itself has its proofs in memory, and
// only a start kept by the service before it needs them read again. Zero: neither.
func RoundResumed(resumed *time.Time, first bool, started, born time.Time) time.Time {
	switch {
	case resumed != nil:
		return *resumed
	case first && !started.IsZero() && started.Before(born): // zero started: none kept
		return started
	}
	return time.Time{}
}

// ClosedEarlier reports whether rs names a turn end already recorded in RoundBases when a judgment closed the round at
// closed, with no newer round opened since (resumed or any timestamp in opens strictly after closed).
func ClosedEarlier(closed time.Time, resumed bool, opens []*time.Time, rs RoundStart) bool {
	if resumed || closed.IsZero() {
		return false
	}
	for _, at := range opens {
		if at != nil && at.After(closed) {
			return false
		}
	}
	return rs.Earlier()
}

// TurnPredatesRound reports whether a turn ending at endAt is zero or not strictly after any non-nil bound in bounds.
func TurnPredatesRound(endAt time.Time, bounds ...*time.Time) bool {
	if endAt.IsZero() {
		return true
	}
	for _, b := range bounds {
		if b != nil && !endAt.After(*b) {
			return true
		}
	}
	return false
}

// TurnSettled reports whether nothing remains to judge or tell for a turn ledger entry.
func TurnSettled(done, judged, hasDeferred, deferredDone, hasSignal, signalTold bool) bool {
	if done && !judged {
		return false
	}
	if hasDeferred {
		if deferredDone {
			return true
		}
		if !hasSignal {
			return false
		}
	}
	return !hasSignal || signalTold
}

// TaskHasNoOpenRound reports whether a task is missing/done or supervised in a resting review state other than rework.
func TaskHasNoOpenRound(found, done, hasSupervision, hasResumed bool, state string) bool {
	return !found || done || hasSupervision && !hasResumed && state != "" && state != "rework"
}

// RecoverGate tracks in-flight background recovery goroutines so shutdown can drain them without racing WaitGroup.Add.
type RecoverGate struct {
	mu      sync.Mutex
	stopped bool
	waiting int // Waits under way: none is admitted meanwhile
	wg      sync.WaitGroup
}

// Enter admits one recovery goroutine unless Stop has been called or a Wait is under way.
func (g *RecoverGate) Enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped || g.waiting > 0 {
		return false
	}
	g.wg.Add(1)
	return true
}

// Done releases one recovery goroutine admitted by Enter.
func (g *RecoverGate) Done() { g.wg.Done() }

// Stop prevents new admissions so Wait can safely drain admitted goroutines.
func (g *RecoverGate) Stop() {
	g.mu.Lock()
	g.stopped = true
	g.mu.Unlock()
}

// Wait admits none until the goroutines admitted before it finish, and returns then: the end of a run waits for its
// recoveries, stopped for good (Stop) or not.
func (g *RecoverGate) Wait() {
	g.mu.Lock()
	g.waiting++
	g.mu.Unlock()
	g.wg.Wait()
	g.mu.Lock()
	g.waiting--
	g.mu.Unlock()
}

// Load reads the starts from st once, and reports whether they are in memory.
func (b *RoundBases) Load(ctx context.Context, st RoundStore) bool {
	b.mu.Lock()
	loaded := b.loaded
	b.mu.Unlock()
	if loaded {
		return true
	}
	b.saving.Lock()
	defer b.saving.Unlock()
	return b.loadLocked(ctx, st)
}

// Of says when a judgment of task todo last closed a round, and where its round starts on a session as recorded now:
// the end and when it was read (ok false: none). It reads st first when that was not done yet (Load).
func (b *RoundBases) Of(ctx context.Context, st RoundStore, todo string) (closed time.Time, base func(proto.Session) (end string, at time.Time, ok bool)) {
	b.Load(ctx, st)
	b.mu.Lock()
	task := b.tasks[todo]
	bases := slices.Clone(task.Links)
	b.mu.Unlock()
	return task.Closed, func(c proto.Session) (string, time.Time, bool) {
		if i := slices.IndexFunc(bases, func(r roundBase) bool { return r.Machine == c.MachineID && r.Session == c.SessionID }); i >= 0 {
			return bases[i].End, bases[i].At, true
		}
		return "", time.Time{}, false
	}
}

// Mark records, in one write, where task todo's round starts on each of its active links that has no start in it. task
// reads the task as it is now, once no other Mark of it is going (ok false: it is no longer open, and nothing is
// recorded): when its round opened, and its active links, each linked since when. The round opened then, or when a
// judgment of it closed the last one (closed: now; zero: none; one closed before the store could be read is kept until
// it can be). A link starts where its last start, read in the round, stood when it stayed linked since (Linked); with
// no end when it was started for the task since; or else at the end read of it now on its computer's current connection
// (fresh says whether a computer is on one; read, ok false: it cannot be read now, and none of its ends counts for the
// round until a later Mark reads it). The starts of sessions no longer linked, and those read before the round or their
// link, go. Each write of a link is taken once the task as read has it, or no longer has it; a write after that read
// is left for the Mark that follows it.
func (b *RoundBases) Mark(ctx context.Context, st RoundStore, todo string, closed time.Time,
	task func() (opened time.Time, linked map[[2]string]time.Time, ok bool),
	fresh func(machine string) bool, read func(proto.Session) (end string, ok bool)) {
	var one *roundMarking
	var written uint64 // the writes of links the task read next has, at least
	for one == nil {
		b.mu.Lock()
		if b.marking == nil {
			b.marking = map[string]*roundMarking{}
		}
		m := b.marking[todo]
		if m == nil {
			m = &roundMarking{}
			b.marking[todo] = m
		}
		b.mu.Unlock()
		m.Lock()
		b.mu.Lock()
		if b.marking[todo] == m { // else Keep forgot it while this Mark waited, before it read anything: the next one
			b.reads++
			one, written, m.read = m, b.written, b.reads
		} else {
			m.Unlock()
		}
		b.mu.Unlock()
	}
	defer one.Unlock()
	opened, linked, ok := task()
	if !ok {
		return
	}
	b.saving.Lock()
	b.mu.Lock()
	if b.marking[todo] != one { // the task closed since it was read (Keep): what this Mark read is of a round that is over
		b.mu.Unlock()
		b.saving.Unlock()
		return
	}
	if closed.After(b.closing[todo]) {
		if b.closing == nil {
			b.closing = map[string]time.Time{}
		}
		b.closing[todo] = closed
	}
	b.mu.Unlock()
	if !b.loadLocked(ctx, st) {
		b.saving.Unlock()
		return
	}
	b.mu.Lock()
	t := b.tasks[todo]
	if t.Closed.After(opened) {
		opened = t.Closed
	}
	seen, writes := slices.Clone(t.Links), maps.Clone(b.linked[todo])
	for key, w := range b.linked[todo] {
		if w.n <= written {
			delete(b.linked[todo], key) // as the task was read: taken now, or undone or released since
		}
	}
	b.mu.Unlock()
	b.saving.Unlock()

	stands := func(e roundBase, at time.Time) bool { return !e.At.Before(opened) && !e.At.Before(at) }
	var marks, gone []roundBase
	for _, e := range seen {
		if at, ok := linked[[2]string{e.Machine, e.Session}]; !ok || !stands(e, at) {
			gone = append(gone, e) // released, or read before its round or its link: it stands for nothing now
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(linked), func(x, y [2]string) int { return cmp.Compare(x[0]+"/"+x[1], y[0]+"/"+y[1]) }) {
		at := linked[key]
		w, ok := writes[key]
		ok = ok && !w.since.After(at) // the link as read is one this write kept linked, or made
		i := slices.IndexFunc(seen, func(r roundBase) bool { return r.Machine == key[0] && r.Session == key[1] })
		switch {
		case i >= 0 && stands(seen[i], at):
		case ok && w.started && !w.since.Before(opened):
			marks = append(marks, roundBase{Machine: key[0], Session: key[1], At: at})
		case ok && i >= 0 && stands(seen[i], w.since):
			marks = append(marks, roundBase{Machine: key[0], Session: key[1], End: seen[i].End, At: at})
		case fresh(key[0]):
			now := time.Now().UTC() // before the read: what it reads closed by then, or later
			if end, read := read(proto.Session{MachineID: key[0], SessionID: key[1]}); read && fresh(key[0]) {
				marks = append(marks, roundBase{Machine: key[0], Session: key[1], End: end, At: now})
			}
		}
	}

	b.saving.Lock()
	defer b.saving.Unlock()
	b.mu.Lock()
	if b.marking[todo] != one { // closed while its ends were read (Keep), and maybe opened again: they are of no round now
		b.mu.Unlock()
		return
	}
	t = b.tasks[todo]
	bases := slices.DeleteFunc(slices.Clone(t.Links), func(r roundBase) bool { return slices.Contains(gone, r) })
	changed := len(bases) != len(t.Links)
	for _, m := range marks {
		if i := slices.IndexFunc(bases, func(r roundBase) bool { return r.Machine == m.Machine && r.Session == m.Session }); i < 0 {
			bases, changed = append(bases, m), true
		} else if bases[i].At.Before(m.At) {
			bases[i], changed = m, true
		}
	}
	if t.Links = bases; len(bases) == 0 && t.Closed.IsZero() {
		delete(b.tasks, todo)
	} else {
		b.tasks[todo] = t
	}
	if len(b.linked[todo]) == 0 {
		delete(b.linked, todo)
	}
	b.dirty = b.dirty || changed
	dirty := b.dirty
	b.mu.Unlock()
	if dirty {
		b.saveLocked(ctx, st)
	}
}

// Keep forgets what it has of each task that open says is no longer open, and writes what an earlier write could not.
// What it reads open for is forgotten only as it stood then: a Mark of the task that began to read it since keeps all
// of it (the task may have been opened again, its reopening stamped before open read it: the next Keep asks again),
// and a link written since stays. It compares counts, never a clock.
func (b *RoundBases) Keep(ctx context.Context, st RoundStore, open func(todo string) bool) {
	b.saving.Lock()
	defer b.saving.Unlock()
	if !b.loadLocked(ctx, st) {
		return
	}
	b.mu.Lock()
	todos := slices.AppendSeq(slices.AppendSeq(slices.Collect(maps.Keys(b.tasks)), maps.Keys(b.linked)), maps.Keys(b.marking))
	b.mu.Unlock()
	slices.Sort(todos)
	for _, todo := range slices.Compact(todos) {
		b.mu.Lock()
		reads, written := b.reads, b.written
		b.mu.Unlock()
		if open(todo) {
			continue
		}
		b.mu.Lock()
		if m := b.marking[todo]; m == nil || m.read <= reads {
			if _, kept := b.tasks[todo]; kept {
				b.dirty = true
			}
			delete(b.tasks, todo)
			delete(b.marking, todo)
			maps.DeleteFunc(b.linked[todo], func(_ [2]string, w roundLinked) bool { return w.n <= written })
			if len(b.linked[todo]) == 0 {
				delete(b.linked, todo)
			}
		}
		b.mu.Unlock()
	}
	b.mu.Lock()
	dirty := b.dirty
	b.mu.Unlock()
	if dirty {
		b.saveLocked(ctx, st)
	}
}

// loadLocked reads the starts once, and then takes in the rounds judgments closed meanwhile; b.saving is held.
func (b *RoundBases) loadLocked(ctx context.Context, st RoundStore) bool {
	b.mu.Lock()
	loaded := b.loaded
	b.mu.Unlock()
	if !loaded {
		tasks := map[string]roundTask{}
		if st != nil {
			if _, err := st.Setting(ctx, RoundBasesKey, &tasks); err != nil {
				return false
			}
		}
		b.mu.Lock()
		b.tasks, b.loaded = tasks, true
		b.mu.Unlock()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for todo, closed := range b.closing {
		if t := b.tasks[todo]; closed.After(t.Closed) {
			t.Closed, b.dirty = closed, true
			b.tasks[todo] = t
		}
	}
	clear(b.closing)
	return true
}

// saveLocked writes what is in memory, on the caller's ctx; b.saving is held, so the last write is of the latest
// starts. A write that fails, or that ctx ends, leaves b dirty.
func (b *RoundBases) saveLocked(ctx context.Context, st RoundStore) {
	b.mu.Lock()
	doc := make(map[string]roundTask, len(b.tasks))
	for todo, task := range b.tasks {
		doc[todo] = roundTask{Closed: task.Closed, Links: slices.Clone(task.Links)}
	}
	b.mu.Unlock()
	var err error
	if st != nil {
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = st.PutSetting(wctx, RoundBasesKey, doc)
		cancel()
	}
	b.mu.Lock()
	b.dirty = err != nil
	b.mu.Unlock()
}
