package desktop

import (
	"context"
	"log"
	"time"
)

// Sending through the app: it is asked to open the session, and the claude it
// starts takes the message once it has an input. The node says what runs the
// session now and sends; the deadline, the grace for an inbox and the readiness
// decision are here.

// DesktopOpenProbe is the set of facts about the claude the app started for a
// session that the readiness decision needs. Unexported fields keep the type
// off the exported-record baseline.
type DesktopOpenProbe struct {
	live          bool
	pluginInput   bool
	peerKnown     bool
	peerReachable bool
	inboxExists   bool
}

// NewDesktopOpenProbe builds a probe from the node's peer/process view.
func NewDesktopOpenProbe(live, pluginInput, peerKnown, peerReachable, inboxExists bool) DesktopOpenProbe {
	return DesktopOpenProbe{
		live: live, pluginInput: pluginInput, peerKnown: peerKnown,
		peerReachable: peerReachable, inboxExists: inboxExists,
	}
}

// desktopOpenWait bounds the wait for the app to start the session's claude and
// its input route; desktopInboxGrace is how long a claude seen without an inbox
// is given to name one before it is taken for one that has none.
var (
	desktopOpenWait   = 30 * time.Second
	desktopInboxGrace = 3 * time.Second
)

// OverrideOpenWaitsForTest overrides the desktop open wait and inbox grace durations for tests.
func OverrideOpenWaitsForTest(open, grace time.Duration) func() {
	oldOpen, oldGrace := desktopOpenWait, desktopInboxGrace
	desktopOpenWait, desktopInboxGrace = open, grace
	return func() { desktopOpenWait, desktopInboxGrace = oldOpen, oldGrace }
}

// desktopOpenTranscript resolves the transcript the app's session local runs
// now by its entry; id when no entry names it.
func desktopOpenTranscript(index ClaudeDesktopIndex, local, id string) string {
	for t, a := range index.About {
		if a.Local == local {
			return t
		}
	}
	return id
}

// desktopOpenReadiness is the pure readiness/grace decision. It returns whether
// the opened claude is ready to send and the (possibly updated) no-inbox anchor.
//
// The app-started claude is ready when the owner's plugin input works; without
// that, a known peer with a reachable inbox is ready. A running claude with no
// peer at all is given InboxGrace once to name an inbox, after which it is
// treated as an older Claude Code and the message is sent (and refused below).
func desktopOpenReadiness(probe DesktopOpenProbe, owner, slash bool, anchor time.Time, now time.Time, grace time.Duration) (ready bool, nextAnchor time.Time) {
	if !probe.live {
		return false, anchor
	}
	ready = owner && probe.pluginInput
	if slash || ready {
		return ready, anchor
	}
	switch {
	case probe.peerKnown:
		return probe.peerReachable && probe.inboxExists, anchor
	case anchor.IsZero():
		return false, now
	case now.Sub(anchor) >= grace:
		return true, anchor
	default:
		return false, anchor
	}
}

// Opening is one session the app was asked to open for a message.
type Opening struct {
	home, id, local string
	owner, slash    bool
	deadline        time.Time
	noInbox         time.Time // when a claude without a peer was first seen
}

// Open asks the app to open session id, whose entry is local. owner says that
// the message is the owner's, slash that it is a command.
func Open(ctx context.Context, home, id, local string, owner, slash bool) (*Opening, error) {
	if err := OpenLink(ctx, sessionLink(local)); err != nil {
		log.Printf("send %s: could not ask the desktop app to open it: %v", id, err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, OpenTimedOut()
	}
	return &Opening{home: home, id: id, local: local, owner: owner, slash: slash, deadline: time.Now().Add(desktopOpenWait)}, nil
}

// Transcript is the one the opened session runs now: the app may go on in a new
// one as it opens the session.
func (o *Opening) Transcript() string {
	return desktopOpenTranscript(ReadIndex(o.home), o.local, o.id)
}

// Ready judges what runs the transcript now. When it is not ready to take the
// message Ready waits for the next look, or refuses once the app had its time.
func (o *Opening) Ready(ctx context.Context, probe DesktopOpenProbe) (ready bool, err error) {
	now := time.Now()
	if ready, o.noInbox = desktopOpenReadiness(probe, o.owner, o.slash, o.noInbox, now, desktopInboxGrace); ready {
		return true, nil
	}
	if now.After(o.deadline) {
		if o.slash && probe.live {
			return false, NoCommands()
		}
		log.Printf("send %s: the desktop app did not start it within %s", o.id, desktopOpenWait)
		return false, OpenTimedOut()
	}
	return false, pause(ctx, desktopOpenPoll)
}

// WentOnTranscript is the pure core of desktopWentOn: the transcript the
// desktop app's session runs now when that session went on from id and is
// unarchived. openElsewhere reports whether a claude already has id open.
func DesktopOpenWentOnTranscript(index ClaudeDesktopIndex, id string, alreadyWentOn bool, openElsewhere func(id string) bool) string {
	if alreadyWentOn {
		return ""
	}
	for _, s := range index.Earlier[id] {
		if !s.Archived {
			if openElsewhere(id) {
				return ""
			}
			return s.Transcript
		}
	}
	return ""
}
