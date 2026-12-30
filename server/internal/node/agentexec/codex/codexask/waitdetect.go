package codexask

import (
	"fmt"
	"strings"
	"time"
)

// Waiting-row thread detection (#33387 W9-A5b). The node owns process,
// rollout and screen scanning; the rules that choose which thread a waiting
// row attaches to are pure here so their matching and ambiguity invariants are
// property-tested.

// HeldThread is one rollout a Codex process holds open.
type HeldThread struct {
	home string
	id   string
	path string
}

// NewHeldThread builds one held rollout.
func NewHeldThread(home, id, path string) HeldThread {
	return HeldThread{home: home, id: id, path: path}
}

// ID is the public thread id.
func (h HeldThread) ID() string { return h.id }

// Path is the rollout path.
func (h HeldThread) Path() string { return h.path }

// HeldThreads is what the Codex processes hold open now: byPane lists the
// threads each pane's own process writes, and Owner maps a public thread id to
// the pane that owns it.
type HeldThreads struct {
	byPane map[string][]HeldThread
	owner  map[string]string
	ok     bool // every process could be read
}

// NewHeldThreads builds the held-thread snapshot.
func NewHeldThreads(byPane map[string][]HeldThread, owner map[string]string, ok bool) HeldThreads {
	return HeldThreads{byPane: byPane, owner: owner, ok: ok}
}

// ChooseHeldThread applies rules 1 and 2: exactly one rollout held by the
// row's pane wins; a herdr- or title-named thread wins when no other pane owns
// it. The returned how is the human-readable reason used in logs; an empty
// thread with a non-empty how means the candidate is ambiguous and the row is
// noted but not attached.
func ChooseHeldThread(held HeldThreads, pane, named, titled string) (thread, how string) {
	if ts := held.byPane[pane]; len(ts) == 1 {
		return ts[0].id, "its codex process holds the rollout"
	} else if len(ts) > 1 {
		return "", fmt.Sprintf("its codex process holds %d rollouts", len(ts))
	}
	if named != "" {
		if owner, ok := held.owner[named]; !ok || owner == pane {
			return named, "herdr names the thread"
		}
		return "", "herdr names thread " + named + ", which another pane's codex writes"
	}
	if titled != "" {
		if owner, ok := held.owner[titled]; !ok || owner == pane {
			return titled, "its title names the thread"
		}
		return "", "its title names thread " + titled + ", which another pane's codex writes"
	}
	return "", ""
}

// ThreadCandidate is one rollout the scanner found in a waiting row's home.
type ThreadCandidate struct {
	id    string // public thread id
	cwd   string // rollout cwd
	mtime time.Time
	sub   bool
	began time.Time // thread start parsed from the rollout
	first string    // first user message
}

// NewThreadCandidate builds one scanned rollout candidate.
func NewThreadCandidate(id, cwd string, mtime time.Time, sub bool, began time.Time, first string) ThreadCandidate {
	return ThreadCandidate{id: id, cwd: cwd, mtime: mtime, sub: sub, began: began, first: first}
}

// ThreadFilter constrains SelectNewThreads.
type ThreadFilter struct {
	pane        string
	waitCwd     string
	resolvedCwd string
	began       time.Time
	// ownerPane is held.Owner (public thread id -> owning pane).
	ownerPane map[string]string
	// agentPane reports the pane of a live agent for a public thread id.
	agentPane func(id string) (string, bool)
	// sameDir reports whether two cwd values identify the same directory.
	sameDir func(left, right string) bool
}

// NewThreadFilter builds the selection filter.
func NewThreadFilter(pane, waitCwd, resolvedCwd string, began time.Time, ownerPane map[string]string, agentPane func(id string) (string, bool), sameDir func(left, right string) bool) ThreadFilter {
	return ThreadFilter{
		pane:        pane,
		waitCwd:     waitCwd,
		resolvedCwd: resolvedCwd,
		began:       began,
		ownerPane:   ownerPane,
		agentPane:   agentPane,
		sameDir:     sameDir,
	}
}

// MetaAccepts is the completed-index gate that runs before a rollout is
// opened/parsed or its public id is registered. Subagent rollouts and files
// older than the wait's start window are rejected before directory identity
// lookup. Fresh cwd candidates use the raw, symlink-resolved or injected
// equivalent directory identity port.
func (f ThreadFilter) MetaAccepts(sub bool, cwd string, mtime time.Time) bool {
	return !sub && !mtime.Before(f.began.Add(-time.Second)) && f.cwdMatches(cwd)
}

func (f ThreadFilter) cwdMatches(cwd string) bool {
	if cwd == f.waitCwd || cwd == f.resolvedCwd {
		return true
	}
	return f.sameDir != nil && (f.sameDir(cwd, f.waitCwd) || f.sameDir(cwd, f.resolvedCwd))
}

// SelectNewThreads applies rule 3's filters in the original order: subagent
// rollouts, directory match (raw, symlink-resolved or equivalent), freshness of the file
// and of the parsed thread start, blank first message, dedup by public id,
// ownership by another pane's process and a live agent in another pane.
func SelectNewThreads(candidates []ThreadCandidate, f ThreadFilter) []Thread {
	var out []Thread
	seen := map[string]bool{}
	for _, r := range candidates {
		if !f.MetaAccepts(r.sub, r.cwd, r.mtime) {
			continue
		}
		if r.began.Before(f.began.Add(-2*time.Second)) || strings.TrimSpace(r.first) == "" {
			continue
		}
		id := r.id
		if seen[id] {
			continue
		}
		seen[id] = true
		if owner, ok := f.ownerPane[id]; ok && owner != f.pane {
			continue // another pane's codex writes it
		}
		if f.agentPane != nil {
			if pane, live := f.agentPane(id); live && pane != f.pane {
				continue
			}
		}
		out = append(out, NewThread(id, r.first, r.began))
	}
	return out
}

// LazyThread is one completed rollout's cheap index metadata plus the two
// expensive operations the scanner defers until the metadata gate accepts it:
// ReadStart opens/parses the rollout (start time and first message), and
// PublicID resolves/registers its public thread id.
type LazyThread struct {
	cwd       string
	mtime     time.Time
	sub       bool
	readStart func() (time.Time, string)
	publicID  func() string
}

// NewLazyThread builds a lazy rollout entry from cheap index metadata and the
// deferred read/registration operations.
func NewLazyThread(cwd string, mtime time.Time, sub bool, readStart func() (time.Time, string), publicID func() string) LazyThread {
	return LazyThread{cwd: cwd, mtime: mtime, sub: sub, readStart: readStart, publicID: publicID}
}

// StartedWith is the thread's public id, "" unless a start in a directory that here accepts, at began, made it with
// prompt as its whole first message. A thread resumed in the same directory began earlier. Only a rollout that passes
// each test is read or registered.
func (l LazyThread) StartedWith(prompt string, began time.Time, here func(cwd string) bool) string {
	if l.mtime.Before(began.Add(-time.Second)) || !here(l.cwd) {
		return ""
	}
	at, first := l.readStart()
	if at.Before(began.Add(-2*time.Second)) || strings.TrimSpace(first) != strings.TrimSpace(prompt) {
		return ""
	}
	return l.publicID()
}

// SelectNewLazyThreads restores the pre-extraction order: the cheap metadata
// gate runs before either expensive operation. ReadStart (disk parse) runs only
// for metadata survivors; the parsed-content gate then runs; PublicID (registry
// write) runs only after that, matching the node scan's original order. Dedup
// and pane ownership are the same rules as SelectNewThreads.
func SelectNewLazyThreads(lazy []LazyThread, f ThreadFilter) []Thread {
	loaded := make([]ThreadCandidate, 0, len(lazy))
	for _, l := range lazy {
		if !f.MetaAccepts(l.sub, l.cwd, l.mtime) {
			continue
		}
		began, first := l.readStart()
		if began.Before(f.began.Add(-2*time.Second)) || strings.TrimSpace(first) == "" {
			continue
		}
		loaded = append(loaded, NewThreadCandidate(l.publicID(), l.cwd, l.mtime, l.sub, began, first))
	}
	return SelectNewThreads(loaded, f)
}

// Thread is a thread begun since a waiting row, with its first message.
type Thread struct {
	id    string
	first string
	began time.Time
}

// NewThread builds a detected thread.
func NewThread(id, first string, began time.Time) Thread {
	return Thread{id: id, first: first, began: began}
}

// ID is the public thread id.
func (t Thread) ID() string { return t.id }

// First is the first user message.
func (t Thread) First() string { return t.first }

// Began is the parsed thread start.
func (t Thread) Began() time.Time { return t.began }

// MatchFirstMessage returns the ids of new threads whose first message equals
// text once wrapping/indentation is removed and that began within two seconds
// before sent. Rule 3 for sendFirstCodex.
func MatchFirstMessage(threads []Thread, text string, sent time.Time) []string {
	var match []string
	for _, t := range threads {
		if SameText(t.first, text) && !t.began.Before(sent.Add(-2*time.Second)) {
			match = append(match, t.id)
		}
	}
	return match
}

// Rule4Decision is the rule-4 outcome for one candidate thread.
type Rule4Decision struct {
	attach bool
	note   string
}

// Attach reports whether the row should attach to the thread.
func (d Rule4Decision) Attach() bool { return d.attach }

// Note is the log note when the thread is not attached.
func (d Rule4Decision) Note() string { return d.note }

// ScreenRule decides rule 4 from the waiting panes whose screen shows the
// thread's first message. A thread attaches only when exactly one pane shows
// it and that pane is the row's own. A thread younger than two seconds is left
// for rule 1 (the process would hold it by then) and yields no note.
func ScreenRule(thread Thread, showingPanes []string, thisPane string, now time.Time) Rule4Decision {
	if now.Sub(thread.began) < 2*time.Second {
		return Rule4Decision{}
	}
	switch {
	case len(showingPanes) == 1 && showingPanes[0] == thisPane:
		return Rule4Decision{attach: true}
	case len(showingPanes) == 0:
		return Rule4Decision{note: "thread " + thread.id + ": its first message shows on no waiting pane"}
	default:
		return Rule4Decision{note: fmt.Sprintf("thread %s: its first message shows on %d waiting panes", thread.id, len(showingPanes))}
	}
}

// JudgeBelow reports whether a thread that was not attached has been judged
// fewer than limit looks (it still warrants a full process scan).
func JudgeBelow(judged map[string]int, id string, limit int) bool {
	return judged[id] < limit
}

// Judge increments the judged-look count for a thread.
func Judge(judged map[string]int, id string) { judged[id]++ }
