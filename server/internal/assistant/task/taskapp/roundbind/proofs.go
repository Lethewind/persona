package roundbind

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// RoundProofs is what the transcript proofs say of a task's sessions as listed, for the round the task is on: whether a
// main session or a sub-agent is live, whether one's last turn was proven to close cleanly within the round, and which
// are stopped children proven stopped only through an interrupted last turn.
//
// Such a child stops holding the round once another link stands for it (Released): for a sub-agent, a live link or one
// whose last turn was proven to close cleanly within the round (a parent that ended its turn and then exited); for a
// main session, only a live main session. A sub-agent never stands for an interrupted main session, and an end the hub
// cannot tell closed within the round stands for nothing in it (RoundStart).
type RoundProofs struct {
	liveMain, liveSub, clean bool
	link                     RoundLink
	listed                   []proto.Session
	proofs                   map[[2]string]rowProof // what was proven of each session's last turn
	aborted                  map[[2]string]string   // such children; a sub-agent's label, for the receipt
	rank                     map[[2]string]int
}

// rowProof is what was proven of a session's last turn on its computer's current connection: that it closed cleanly,
// or with an interruption, and the native end it closed with.
type rowProof struct {
	clean, interrupted bool
	end                string
}

// RoundStart is where a session's part of its task's round starts (NewRoundLink, RoundBases), for end, the key of the
// native end its last turn closed with ("" when it has none): base, the end its last turn had closed with ("" when
// none) when the hub read it on its computer's current connection after the round opened, and known, that the hub has
// read it since and since the session's link (opened: since the round opened, whatever the link); linked, that the
// session is linked to the task.
type RoundStart struct {
	end, base             string
	known, opened, linked bool
}

// Counts reports whether end counts for the round: a native end that is not where the round starts on the session. As
// a transcript only grows, an end that differs from the one the hub read after the round opened closed after that read:
// an earlier round's ends (the one a judgment read included), and another task's from before the link, never do. No
// clock of a transcript is read.
func (r RoundStart) Counts() bool { return r.known && r.end != "" && r.end != r.base }

// Earlier reports whether end is known to close an earlier round's turn: it is where the round starts on the session.
func (r RoundStart) Earlier() bool { return r.known && r.end != "" && r.end == r.base }

// RoundLink says whether a session is a sub-agent of the task, and where the task's round starts on it, for end.
type RoundLink func(c proto.Session, end string) (sub bool, round RoundStart)

// RoundOpened is when a task's round opened: the latest of opens (nil entries: none).
func RoundOpened(opens []*time.Time) time.Time {
	var opened time.Time
	for _, at := range opens {
		if at != nil && at.After(opened) {
			opened = *at
		}
	}
	return opened
}

// NewRoundLink is the RoundLink of a task whose round opened at the latest of opens (RoundOpened), or at a session's
// link if that is later. link says of a session whether it is linked to the task, since when and whether the link says
// it was spawned; base, the end recorded where the round starts on it and when the hub read it (ok false: none:
// RoundBases.Of).
func NewRoundLink(opens []*time.Time, link func(proto.Session) (linked bool, at time.Time, spawned bool),
	base func(proto.Session) (end string, read time.Time, ok bool)) RoundLink {
	opened := RoundOpened(opens)
	return func(c proto.Session, end string) (bool, RoundStart) {
		linked, at, spawned := link(c)
		key, read, ok := base(c)
		since := ok && !read.Before(opened)
		return c.IsSubagent || linked && spawned, RoundStart{end: end, base: key, known: since && !read.Before(at), opened: since, linked: linked}
	}
}

// RoundEnd is the key of the native end items' last turn closed with ("" when none): where a round starts on a session,
// and what of its last turn may count for one (RoundStart).
func RoundEnd(items []proto.Item) string {
	key, _ := transcript.LastTurnEnd(items)
	return key
}

// NewRoundProofs reads, for each session of listed, whether its last turn was proven on its computer's current
// connection to close cleanly, or to close with an interruption, and the key of the native end it closed with
// (RoundEnd). What it read stays with it: a later change of the proofs on record does not change it (Saw, Relink).
func NewRoundProofs(listed []proto.Session, link RoundLink, proven func(proto.Session) (clean, interrupted bool, end string)) RoundProofs {
	p := RoundProofs{listed: slices.Clone(listed), proofs: map[[2]string]rowProof{}}
	for _, c := range listed {
		clean, interrupted, end := proven(c)
		p.proofs[[2]string{c.MachineID, c.SessionID}] = rowProof{clean: clean, interrupted: interrupted, end: end}
	}
	return p.Relink(link)
}

// Relink is p with where its task's round starts read again (link): the same proofs, for the round as it is now.
func (p RoundProofs) Relink(link RoundLink) RoundProofs {
	out := RoundProofs{link: link, listed: p.listed, proofs: p.proofs, aborted: map[[2]string]string{}, rank: map[[2]string]int{}}
	for _, c := range p.listed {
		key := [2]string{c.MachineID, c.SessionID}
		proof := p.proofs[key]
		sub, round := link(c, proof.end)
		stopped := taskapp.ProvenStoppedRow(c)
		out.liveMain, out.liveSub = out.liveMain || !stopped && !sub, out.liveSub || !stopped && sub
		out.clean = out.clean || proof.clean && round.Counts()
		switch {
		case !stopped:
		case proof.interrupted && taskapp.NonRunnableStoppedChild(c):
			out.aborted[key], out.rank[key] = "", 4
			if sub {
				out.aborted[key] = c.MachineID + " / " + cmp.Or(strings.TrimSpace(c.Title), c.SessionID[:min(8, len(c.SessionID))])
			}
		case proof.clean && round.Earlier():
			out.rank[key] = 2
		case proof.clean:
			out.rank[key] = 1
		default:
			out.rank[key] = 3 // stopped, with nothing proven of its last turn: never as good as a proven clean end
		}
	}
	return out
}

// proofsTaken runs, when set, as a settlement has taken its proofs and before it picks the round's representative.
var proofsTaken atomic.Pointer[func(todo string)]

// SetProofsTaken has f run as each settlement of a task has taken its proofs and before it picks the round's
// representative (ProofsTaken), and answers what puts it back: for the hub's end-to-end tests, which move what is on
// record (a computer that connects again) at that moment.
func SetProofsTaken(f func(todo string)) (restore func()) {
	old := proofsTaken.Swap(&f)
	return func() { proofsTaken.Store(old) }
}

// ProofsTaken runs the function SetProofsTaken set, if any, for task todo.
func ProofsTaken(todo string) {
	if f := proofsTaken.Load(); f != nil {
		(*f)(todo)
	}
}

// Releasable reports whether c's interrupted last turn would stop holding the round once another link's last turn is
// proven to close cleanly within it.
func (p RoundProofs) Releasable(c proto.Session) bool { return p.released(c, true) }

// Released reports whether c's interrupted last turn no longer holds the round.
func (p RoundProofs) Released(c proto.Session) bool { return p.released(c, p.clean) }

func (p RoundProofs) released(c proto.Session, clean bool) bool {
	sub, _ := p.link(c, "")
	return taskapp.NonRunnableStoppedChild(c) && (p.liveMain || sub && (p.liveSub || clean))
}

// Aborted reports whether c is a stopped child proven stopped only through an interrupted last turn.
func (p RoundProofs) Aborted(c proto.Session) bool {
	_, aborted := p.aborted[[2]string{c.MachineID, c.SessionID}]
	return aborted
}

// Proven reports whether c's last turn was proven to end its part of the round: it closed cleanly, or with an
// interruption that no longer holds the round (Released).
func (p RoundProofs) Proven(c proto.Session) bool {
	return p.proofs[[2]string{c.MachineID, c.SessionID}].clean || p.Aborted(c) && p.Released(c)
}

// Saw records a transcript read after p was made and kept on record: c's last turn closed with end, cleanly unless
// interrupted. A clean end that counts for the round may stand for the children p holds (Clean). Saw reports whether
// c, interrupted, still holds the round.
func (p *RoundProofs) Saw(c proto.Session, interrupted bool, end string) (holds bool) {
	proofs := maps.Clone(p.proofs)
	proofs[[2]string{c.MachineID, c.SessionID}] = rowProof{clean: !interrupted, interrupted: interrupted, end: end}
	p.proofs = proofs
	*p = p.Relink(p.link)
	return interrupted && !p.Released(c)
}

// Holds reports whether a session of listed is a stopped child that still holds the round (Aborted, not Released).
func (p RoundProofs) Holds(listed []proto.Session) bool {
	return slices.ContainsFunc(listed, func(c proto.Session) bool { return p.Aborted(c) && !p.Released(c) })
}

// WithRows is rows, then each session of listed that rows does not have.
func WithRows(rows, listed []proto.Session) []proto.Session {
	out := slices.Clone(rows)
	for _, c := range listed {
		if !slices.ContainsFunc(rows, func(r proto.Session) bool { return r.MachineID == c.MachineID && r.SessionID == c.SessionID }) {
			out = append(out, c)
		}
	}
	return out
}

// ProvenSet is the sessions of listed whose last turn was proven to end their part of the round (Proven); nil when none.
func (p RoundProofs) ProvenSet(listed []proto.Session) map[[2]string]bool {
	var out map[[2]string]bool
	for _, c := range listed {
		if p.Proven(c) {
			if out == nil {
				out = map[[2]string]bool{}
			}
			out[[2]string{c.MachineID, c.SessionID}] = true
		}
	}
	return out
}

// Owners is the tasks c belongs to (links[i] are task i's linked sessions, by machine and session): none unless c, its
// parent or its root session is linked; else those c is linked to, or else those its nearest linked ancestor is, up its
// parent sessions through listed and then its root. A session linked to a task, and every session under it, is that
// task's and never one's further up: the worker a leader spawned for another task is that task's.
func Owners(c proto.Session, listed []proto.Session, links []map[[2]string]bool) []int {
	linked := func(session string) []int {
		var to []int
		for i, l := range links {
			if session != "" && l[[2]string{c.MachineID, session}] {
				to = append(to, i)
			}
		}
		return to
	}
	root := linked(c.RootSessionID)
	if to := linked(c.SessionID); len(to) > 0 || len(root) == 0 && len(linked(c.ParentSessionID)) == 0 {
		return to
	}
	for seen, at := map[string]bool{c.SessionID: true}, c.ParentSessionID; at != "" && !seen[at]; {
		if to := linked(at); len(to) > 0 {
			return to
		}
		seen[at] = true
		i := slices.IndexFunc(listed, func(r proto.Session) bool { return r.MachineID == c.MachineID && r.SessionID == at })
		if i < 0 {
			break
		}
		at = listed[i].ParentSessionID
	}
	return root
}

// ProvenByTask is the sessions of listed proven for every task they belong to (Owners; links[i] are task i's linked
// sessions), each task's by its own proofs over its own sessions (proofs): one task's clean end never stands for another
// task's child.
func ProvenByTask(listed []proto.Session, links []map[[2]string]bool, proofs func(task int, own []proto.Session) RoundProofs) map[[2]string]bool {
	owners, own := make([][]int, len(listed)), make([][]proto.Session, len(links))
	for n, c := range listed {
		owners[n] = Owners(c, listed, links)
		for _, i := range owners[n] {
			own[i] = append(own[i], c)
		}
	}
	by := make([]RoundProofs, len(links))
	for i := range own {
		if len(own[i]) > 0 {
			by[i] = proofs(i, own[i])
		}
	}
	out := map[[2]string]bool{}
	for n, c := range listed {
		if len(owners[n]) > 0 && !slices.ContainsFunc(owners[n], func(i int) bool { return !by[i].Proven(c) }) {
			out[[2]string{c.MachineID, c.SessionID}] = true
		}
	}
	return out
}

// SettledRows is listed with each proven session (Proven) whose row says it stopped, or not what it does, read as idle;
// listed itself when there is none.
func (p RoundProofs) SettledRows(listed []proto.Session) []proto.Session {
	var out []proto.Session
	for i, c := range listed {
		if c.Status != proto.StatusUnknown && !taskapp.ProvenStoppedRow(c) || !p.Proven(c) {
			continue
		}
		if out == nil {
			out = slices.Clone(listed)
		}
		out[i].Status = proto.StatusIdle
	}
	if out == nil {
		return listed
	}
	return out
}

// Clean reports whether a link's last turn was proven to close cleanly within the round.
func (p RoundProofs) Clean() bool { return p.clean }

// Rank orders a task's sessions for the one whose turn stands for the round, lowest first (SelectRankedSession): one
// not proven stopped; one whose last turn was proven to close cleanly; one whose last turn closed in an earlier round
// (RoundStart.Earlier); a stopped one with nothing proven of its last turn; a stopped child proven only through an
// interrupted last turn.
func (p RoundProofs) Rank(c proto.Session) int { return p.rank[[2]string{c.MachineID, c.SessionID}] }

// AbortedLabels names the stopped sub-agents proven only through an interrupted last turn, other than rep.
func (p RoundProofs) AbortedLabels(rep proto.Session) []string {
	var out []string
	for key, label := range p.aborted {
		if label != "" && key != [2]string{rep.MachineID, rep.SessionID} {
			out = append(out, label)
		}
	}
	return out
}

// SelectRankedSession picks the most recently updated session among those of sessions with the lowest rank (the first
// listed on a tie).
func SelectRankedSession(sessions []proto.Session, rank func(proto.Session) int) (proto.Session, bool) {
	if len(sessions) == 0 {
		return proto.Session{}, false
	}
	low := rank(slices.MinFunc(sessions, func(a, b proto.Session) int { return cmp.Compare(rank(a), rank(b)) }))
	return taskapp.SelectRepresentativeSession(sessions, func(c proto.Session) bool { return rank(c) == low })
}
