package tray

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// rowsMost is how many rows an entry lists, rows and shelved each; the rest are its more.
const rowsMost = 200

// Sort sorts one conversation's tray from its inputs at in.Now: each entry's rows in order, the top-level row each
// folds under, and its number (docs/assistant/unified-entry.md "Needs you and In progress", #25810). loc is the
// owner's zone, where a due date ends. Needs you is not sorted here yet (#25810 phase 4).
func Sort(in assistantwire.TrayInput, loc *time.Location) assistantwire.ConversationTrayEntries {
	return SortWith(in, pointers(in.Sessions), loc)
}

// SortWith is Sort with the sessions given as pointers into the caller's own lists (in.Sessions is not read), so a
// live round sorts every conversation without copying a row: the tray only reads them.
func SortWith(in assistantwire.TrayInput, sessions []*proto.Session, loc *time.Location) assistantwire.ConversationTrayEntries {
	return sortWithAnalysis(in, sessions, loc, nil)
}

// SortWithAnalysis is SortWith with the list-wide analysis already computed for this round. Every conversation in a
// round has the same to-dos and moment, so the teller computes it once and shares it; a nil analysis computes it here.
func SortWithAnalysis(in assistantwire.TrayInput, sessions []*proto.Session, loc *time.Location, analysis *Analysis) assistantwire.ConversationTrayEntries {
	return sortWithAnalysis(in, sessions, loc, analysis)
}

func sortWithAnalysis(in assistantwire.TrayInput, sessions []*proto.Session, loc *time.Location, analysis *Analysis) assistantwire.ConversationTrayEntries {
	if analysis == nil {
		analysis = Analyze(in.Todos, in.Now)
	}
	b := newBook(sessions, in.Interactions, in.Now, in.SideFold)
	return b.sortWithAnalysis(in, loc, analysis)
}

func (b *book) sortWithAnalysis(in assistantwire.TrayInput, loc *time.Location, analysis *Analysis) assistantwire.ConversationTrayEntries {
	if loc == nil {
		loc = time.UTC
	}
	if analysis == nil {
		analysis = Analyze(in.Todos, in.Now)
	}
	e := b.splitAnalysis(&in, loc, analysis)
	var byID map[wireids.TodoID]*todo
	if analysis.matches(in.Todos) {
		byID = analysis.byID
	} else {
		byID = make(map[wireids.TodoID]*todo, len(in.Todos))
		for i := range in.Todos {
			byID[in.Todos[i].ID] = &in.Todos[i]
		}
	}

	running := &assistantwire.ConversationTrayEntry{N: e.runningCount}
	if len(e.running) > 0 {
		running.Rows = make([]assistantwire.ConversationTrayRow, 0, len(e.running))
	}
	for _, r := range e.running {
		w := rooted(r, e.runningRoots)
		if r.task != nil && !(r.countsOpen && !notStartedTask(r, byID, in.Plans)) {
			w.Uncounted = true
		}
		running.Rows = append(running.Rows, w)
	}
	if len(e.shelved) > 0 {
		running.Shelved = make([]assistantwire.ConversationTrayRow, 0, len(e.shelved))
	}
	for _, r := range e.shelved {
		running.Shelved = append(running.Shelved, rooted(r, e.runningRoots))
	}

	verify := &assistantwire.ConversationTrayEntry{N: len(e.verify)}
	if len(e.verify) > 0 {
		verify.Rows = make([]assistantwire.ConversationTrayRow, 0, len(e.verify))
	}
	for _, r := range e.verify {
		verify.Rows = append(verify.Rows, assistantwire.ConversationTrayRow{Key: assistantwire.ConversationTrayRowKey(r.key)})
	}

	parkedRoots := taskRootsByID(e.parked, nil, byID)
	var parkedN int
	if len(parkedRoots) <= 1 {
		parkedN = len(parkedRoots)
	} else {
		groups := make(map[wireids.TodoID]bool, len(parkedRoots))
		for _, root := range parkedRoots {
			groups[root] = true
		}
		parkedN = len(groups)
	}
	parked := &assistantwire.ConversationTrayEntry{N: parkedN}
	if len(e.parked) > 0 {
		parked.Rows = make([]assistantwire.ConversationTrayRow, 0, len(e.parked))
	}
	for _, r := range e.parked {
		parked.Rows = append(parked.Rows, rooted(r, parkedRoots))
	}

	review := &assistantwire.ConversationTrayEntry{}
	if len(e.review) > 0 {
		review.Rows = make([]assistantwire.ConversationTrayRow, 0, len(e.review))
	}
	for _, r := range e.review {
		w := assistantwire.ConversationTrayRow{Key: assistantwire.ConversationTrayRowKey(r.key)}
		if r.task != nil && !r.countsOpen {
			w.Uncounted = true
		} else {
			review.N++
		}
		review.Rows = append(review.Rows, w)
	}

	finished := &assistantwire.ConversationTrayEntry{}
	if len(e.finished) > 0 {
		finished.Rows = make([]assistantwire.ConversationTrayRow, 0, len(e.finished))
	}
	for _, r := range e.finished {
		w := assistantwire.ConversationTrayRow{Key: assistantwire.ConversationTrayRowKey(r.key), Fresh: r.fresh}
		if r.fresh {
			finished.N++
		}
		finished.Rows = append(finished.Rows, w)
	}

	out := assistantwire.ConversationTrayEntries{Running: running, Verify: verify, Parked: parked, Review: review, Finished: finished}
	for _, entry := range []*assistantwire.ConversationTrayEntry{running, verify, parked, review, finished} {
		bound(entry)
	}
	return out
}

// pointers is each session of list, in order.
func pointers(list []proto.Session) []*proto.Session {
	out := make([]*proto.Session, len(list))
	for i := range list {
		out[i] = &list[i]
	}
	return out
}

// rooted is a row as the wire writes it, with the top-level task row it folds under.
func rooted(r *row, roots map[wireids.TodoID]wireids.TodoID) assistantwire.ConversationTrayRow {
	w := assistantwire.ConversationTrayRow{Key: assistantwire.ConversationTrayRowKey(r.key)}
	if r.task != nil {
		if root, ok := roots[r.task.ID]; ok && root != r.task.ID {
			w.Root = assistantwire.ConversationTrayRowKey("task:" + string(root))
		}
	}
	return w
}

// bound keeps an entry's rows and shelved rows to rowsMost each; the rows left out are its more, and n still counts
// them.
func bound(e *assistantwire.ConversationTrayEntry) {
	if len(e.Rows) > rowsMost {
		e.More += len(e.Rows) - rowsMost
		e.Rows = e.Rows[:rowsMost]
	}
	if len(e.Shelved) > rowsMost {
		e.More += len(e.Shelved) - rowsMost
		e.Shelved = e.Shelved[:rowsMost]
	}
}
