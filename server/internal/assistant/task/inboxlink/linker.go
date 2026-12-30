package inboxlink

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const kindBot = "bot" // a bot or app chat

// Linker keeps which task each item of the Inbox belongs to.
type Linker struct {
	book  *ledger.Book
	rules source.SourceRulesFunc
	cache taskapp.InboxTaskLinkCache // parsed item references for task routing: read and changed in a step only
}

// NewLinker is a linker on book; rules are the sources' own Inbox rules.
func NewLinker(book *ledger.Book, rules source.SourceRulesFunc) *Linker {
	return &Linker{book: book, rules: rules}
}

// Subject is what of an item says which task it is about, with its source's rules on what of the context is new. A
// source without rules has no mark of where its newest message begins, and it is not guessed from the text: a wrong
// guess loses a link.
func (l *Linker) Subject(it *record.InboxItem) Subject {
	s := subjectOf(it)
	rules, ok := l.rules(it.Source)
	if !ok {
		return s
	}
	s.ruled, s.newest = true, rules.InboxCurrentMessages(it.Context, it.UpdatedAt)
	if it.Group == nil && len(it.MergedFrom) == 0 { // a group's or a merge's context holds several events
		s.current = rules.InboxCurrentContext(it.Context)
	}
	return s
}

// Sight is which items the user's visibility settings leave in sight: providers says which sources may be read at all,
// nil for every one.
type Sight struct {
	cfg       *assistantwire.InboxVisibilityConfig
	providers map[string]bool
}

func NewSight(cfg *assistantwire.InboxVisibilityConfig, providers map[string]bool) Sight {
	return Sight{cfg: cfg, providers: providers}
}

func (v Sight) hides(b *ledger.Step, it *record.InboxItem) bool {
	return v.providers != nil && !v.providers[it.Source] || b.Excluded(it, v.cfg)
}

func taskOf(it *record.InboxItem) string {
	if it.Agent == nil {
		return ""
	}
	return it.Agent.TodoID
}

// link names the item's task as confirmed, not only judged.
func link(it *record.InboxItem, todo string) {
	if it.Agent == nil {
		it.Agent = &record.InboxAgent{State: record.AgentSkipped}
	}
	it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = todo, "", false
}

// TaskOf is the task the object r names is linked to now, "" for none.
func (l *Linker) TaskOf(r ledger.Ref) (todo string) {
	l.book.Step(func(b *ledger.Step) { todo = taskOf(b.Of(r)) })
	return todo
}

// KindOf returns the current item's kind, "" when the item is gone.
func (l *Linker) KindOf(id string) string {
	var kind string
	l.book.Step(func(b *ledger.Step) {
		if it := b.Item(id); it != nil {
			kind = it.Kind
		}
	})
	return kind
}

// PRsNow is the PRs the item id is about now or, once it left the Inbox, the ones carried (else its url).
func (l *Linker) PRsNow(id, url string, carried ...string) (prs []string) {
	l.book.Step(func(b *ledger.Step) {
		if it := b.Item(id); it != nil {
			prs, _ = PRs(it)
		} else if carried != nil {
			prs = carried
		} else {
			prs = []string{url}
		}
	})
	return prs
}

func (l *Linker) closes(b *ledger.Step, hidden func(*record.InboxItem) bool) map[string][]uint64 {
	out := map[string][]uint64{}
	b.Kept(func(it *record.InboxItem) {
		if strings.Contains(URL(it), "/pull/") && !hidden(it) {
			l.cache.Lookup(it.ID, inputs(it)).AddClosingIssues(out)
		}
	})
	return out
}

// Matching is what a task is matched to the item by: the item's own references, and the issues the pull requests in
// the Inbox close.
func (l *Linker) Matching(it *record.InboxItem) (item taskapp.MatchItem, closes map[string][]uint64) {
	l.book.Step(func(b *ledger.Step) {
		closes, item = l.closes(b, func(x *record.InboxItem) bool { return x.VisibilityExcluded }), inputs(it).MatchItem()
	})
	return item, closes
}

// URLPass is one pass of the exact task links over the items: those linked, those done with a task, and what changed.
type URLPass struct {
	found        []taskapp.URLCandidate
	items        map[string]ledger.Ref // of found, by id
	linked, done []ledger.Ref
	unlinked     []string
	writes       []*ledger.Write
}

func (p *URLPass) Found() []taskapp.URLCandidate { return p.found }
func (p *URLPass) Linked() []ledger.Ref          { return p.linked }
func (p *URLPass) Done() []ledger.Ref            { return p.done }
func (p *URLPass) Unlinked() []string            { return p.unlinked }
func (p *URLPass) Writes() []*ledger.Write       { return p.writes }

// URLs looks at every item a task may have. outside says that the item no longer fits the task it is linked to: its
// link is dropped. match is the one task an item with none is about, by its references, what the pull requests here
// close and its own open pull request. Both know the tasks; they run while the items are held.
func (l *Linker) URLs(v Sight, outside func(Linked) bool,
	match func(entry *taskapp.InboxTaskLinkEntry, closes map[string][]uint64, openPR string) string) *URLPass {
	p := &URLPass{items: map[string]ledger.Ref{}}
	l.book.Step(func(b *ledger.Step) {
		var closes map[string][]uint64
		l.cache.Prune(func(id string) bool { return b.Item(id) != nil })
		b.Kept(func(it *record.InboxItem) {
			r := b.Ref(it)
			if v.hides(b, it) || it.ExternallyRouted() || !it.TaskLinkEligible() {
				return
			}
			todo := taskOf(it)
			if !it.Open() {
				if todo != "" {
					p.done = append(p.done, r)
				}
				return
			}
			if todo != "" { // what was forwarded to the task stays, a PR's while it still waits on it
				if outside(linkedOf(it, todo)) {
					w := ledger.BeginWrite(it)
					p.unlinked, it.Agent.TodoID = append(p.unlinked, it.ID+" from "+todo), ""
					b.Settle(w)
					p.writes = append(p.writes, w)
					return
				}
				p.linked = append(p.linked, r)
				return
			}
			if closes == nil {
				closes = l.closes(b, func(x *record.InboxItem) bool { return v.hides(b, x) })
			}
			if id := match(l.cache.Lookup(it.ID, inputs(it)), closes, OpenPR(it)); id != "" {
				src, title, url, provider := RefOf(it).Parts()
				p.found, p.items[it.ID] = append(p.found, taskapp.NewURLCandidate(it.ID, id, src, title, url, provider)), r
			}
		})
	})
	return p
}

// Admit links the items of the pass whose links were stored, those that moved or got a task meanwhile excepted, and
// returns the ones it linked.
func (l *Linker) Admit(p *URLPass, stored []taskapp.URLCandidate, v Sight) map[ledger.Ref]bool {
	linked := map[ledger.Ref]bool{}
	if len(stored) == 0 {
		return linked
	}
	l.book.Step(func(b *ledger.Step) {
		for _, c := range stored {
			r := p.items[c.ItemID()]
			it := b.Of(r)
			if b.Item(c.ItemID()) != it || !it.Open() || v.hides(b, it) || it.ExternallyRouted() || !it.TaskLinkEligible() || taskOf(it) != "" {
				continue
			}
			w := ledger.BeginWrite(it)
			link(it, c.TodoID())
			b.Settle(w)
			p.writes, linked[r] = append(p.writes, w), true
			if !slices.Contains(p.linked, r) {
				p.linked = append(p.linked, r)
			}
		}
	})
	return linked
}

// Rebind takes the task clear off the item and gives it set, for a link the user changed. It returns the write to save,
// or what to tell when the item itself did not change (its row lists other links).
func (l *Linker) Rebind(id, clear, set string, now time.Time) (w *ledger.Write, told []assistantwire.InboxChangedItem) {
	l.book.Step(func(b *ledger.Step) {
		it := b.Item(id)
		if it == nil {
			return
		}
		b.Relist(it.ID)
		begin := func() {
			if w == nil {
				w = ledger.BeginWrite(it)
			}
		}
		if clear != "" {
			if taskOf(it) == clear {
				begin()
				it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = "", "", false
			}
			if it.TodoForward != nil && it.TodoForward.TodoID == clear {
				begin()
				it.TodoForward = nil
			}
			if it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask && string(it.Follow.TaskID) == clear {
				begin()
				it.Follow = nil
				if it.Handling != nil && it.Handling.State == record.HandlingWaiting {
					it.SetHandling(record.HandlingDone, "", now)
				}
			}
		}
		if set != "" && it.Agent != nil && (it.Agent.TodoID == "" || it.Agent.TodoID == set) &&
			(it.Agent.TodoID != set || it.Agent.TaskMatchOf != "" || it.Agent.TaskMatchHigh) {
			begin()
			link(it, set)
		}
		if w != nil {
			b.Settle(w)
			return
		}
		told = []assistantwire.InboxChangedItem{changedItem(it)}
	})
	return w, told
}

func changedItem(it *record.InboxItem) assistantwire.InboxChangedItem {
	return assistantwire.InboxChangedItem{ID: it.ID, Source: it.Source, Kind: it.Kind, Title: it.Title}
}

// Carried is an item linked to a task, on its way to the task that carries that one on.
type Carried struct {
	ledger    ledger.Ref
	todo, now string
	sourceRef Ref
}

func (c Carried) Item() string           { return c.ledger.ID() }
func (c Carried) Task() string           { return c.todo }
func (c Carried) Now() string            { return c.now }
func (c Carried) Ref() Ref               { return c.sourceRef }
func (c Carried) To(todo string) Carried { c.now = todo; return c }

// Tasks are the links of those of items that have a task and may keep one.
func (l *Linker) Tasks(items []ledger.Ref) (out []Carried) {
	l.book.Step(func(b *ledger.Step) {
		seen := map[ledger.Ref]bool{}
		for _, r := range items {
			it := b.Of(r)
			if it == nil || seen[r] || it.VisibilityExcluded || taskOf(it) == "" || !it.TaskLinkEligible() {
				continue
			}
			seen[r] = true
			out = append(out, Carried{ledger: r, todo: it.Agent.TodoID, sourceRef: RefOf(it)})
		}
	})
	return out
}

// Carry links the items to the tasks they go on in, those moved or relinked meanwhile excepted. moved are the ones it
// did, each with its write.
func (l *Linker) Carry(links []Carried) (moved []Carried, writes []*ledger.Write) {
	l.book.Step(func(b *ledger.Step) {
		for _, c := range links {
			it := b.Of(c.ledger)
			if it == nil || b.Item(c.ledger.ID()) != it || it.VisibilityExcluded || taskOf(it) != c.todo || !it.TaskLinkEligible() {
				continue
			}
			w := ledger.BeginWrite(it)
			it.Agent.TodoID = c.now
			b.Settle(w)
			moved, writes = append(moved, c), append(writes, w)
		}
	})
	return moved, writes
}
