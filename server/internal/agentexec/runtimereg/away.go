package runtimereg

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// AwayOf is what a runtime that left still lists: its rows whose conversation
// is a transcript here, as not-running rows, the transcript of each by session
// id, the sessions each ran in before it (earlier_transcripts), and when its
// last connection left.
type awayOf struct {
	// CodexThreads only vetoes stop probes. These IDs must not become away
	// display rows or addresses for the Claude transcript reader.
	CodexThreads map[string]bool
	Rows         []proto.Session
	Transcripts  map[string]string
	Earlier      map[string][]string
	Gone         time.Time
}

// Away is the node kernel's retained away-runtime record.
type Away = awayOf

// AwayRow turns a row of a runtime that left into the not-running row the node
// keeps listing: no work the runtime said it ran, no takeover under way, and
// only read/send controls.
func AwayRow(s proto.Session) proto.Session {
	s.Status, s.Queued, s.Background = proto.StatusOffline, nil, nil
	if s.Hierarchy != nil && len(s.Hierarchy.QueuedUnconfirmed) > 0 {
		h := *s.Hierarchy
		h.QueuedUnconfirmed = nil
		s.Hierarchy = &h
	}
	s.Starting, s.StartError = false, ""
	if p := s.AskingParentSessionID(); p != "" {
		s.SetAskingParentSessionID("")
		s.IsSubagent, s.ParentSessionID = true, p
	}
	if c := s.Capabilities; c != nil {
		cp := *c
		cp.SupervisionPolicy = false
		cp.Fork = false
		cp.Interrupt, cp.Close, cp.Rename, cp.Modes, cp.Model = false, proto.CanModes(false), proto.CanModes(false), proto.CanModes(false), proto.CanModes(false)
		cp.Rewind, cp.RewindCode = proto.CanModes(false), proto.CanModes(false)
		cp.EditInPlace = false
		cp.QueueEdit, cp.QueueSendNow = cp.Close, cp.Close
		s.Capabilities = &cp
	}
	return s
}

// BuildAway collects h's transcript-backed rows into an Away record. daemon
// runtimes have no transcripts on this machine, so they produce nothing.
func BuildAway(daemon string, sessions []proto.Session, transcripts map[string]string, earlier map[string][]string, now time.Time) (Away, bool) {
	var a Away
	if daemon != "" {
		return a, false
	}
	for _, s := range sessions {
		t := transcripts[s.SessionID]
		if t == "" {
			continue
		}
		if a.Transcripts == nil {
			a.Transcripts = map[string]string{}
		}
		a.Rows = append(a.Rows, AwayRow(s))
		a.Transcripts[s.SessionID] = t
		if e := earlier[s.SessionID]; e != nil {
			if a.Earlier == nil {
				a.Earlier = map[string][]string{}
			}
			a.Earlier[s.SessionID] = e
		}
	}
	if len(a.Rows) == 0 {
		return a, false
	}
	a.Gone = now
	return a, true
}

// AwayIDs returns the runtimes that left within keep, id-sorted, and drops
// those past the window.
func AwayIDs(away map[string]Away, now time.Time, keep time.Duration) []string {
	ids := make([]string, 0, len(away))
	for id, a := range away {
		if now.Sub(a.Gone) > keep {
			delete(away, id)
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// AwayEarlier returns the earlier sessions of id when it is a transcript row
// of a runtime that left within keep.
func AwayEarlier(away map[string]Away, id string, now time.Time, keep time.Duration) []string {
	for _, a := range away {
		if a.Transcripts[id] != "" && now.Sub(a.Gone) <= keep {
			return a.Earlier[id]
		}
	}
	return nil
}

// AwayTranscript returns the transcript of id when it is a row of a runtime
// that left within keep, "" otherwise.
func AwayTranscript(away map[string]Away, id string, now time.Time, keep time.Duration) string {
	for _, a := range away { // rarely more than one: order matters only for an id two runtimes listed
		if t := a.Transcripts[id]; t != "" && now.Sub(a.Gone) <= keep {
			return t
		}
	}
	return ""
}

// RetainCodexThreads remembers local ownership across a runtime disconnect
// until the runtime republishes its inventory or the normal away window ends.
func RetainCodexThreads(a Away, daemon string, threads map[string]string, now time.Time) Away {
	if daemon == "" && len(threads) > 0 {
		a.CodexThreads = make(map[string]bool, len(threads))
		for _, id := range threads {
			a.CodexThreads[id] = true
		}
		a.Gone = now
	}
	return a
}

// NamesNativeThread checks the reverse mapping, including claims shared by
// multiple runtime rows. Picking a single display owner can hide a live claim.
func NamesNativeThread(id, thread string, claims, transcripts map[string]string) bool {
	for _, raw := range claims {
		if raw == thread {
			return true
		}
	}
	for _, raw := range transcripts {
		if raw == id || raw == thread {
			return true
		}
	}
	return false
}

// AwayHoldsThread includes a disconnected runtime until its retention window expires.
func AwayHoldsThread(away map[string]Away, id, thread string, now time.Time, keep time.Duration) bool {
	for _, a := range away {
		if now.Sub(a.Gone) <= keep && (a.CodexThreads[thread] || NamesNativeThread(id, thread, nil, a.Transcripts)) {
			return true
		}
	}
	return false
}
