package node

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime that left keeps listing transcript-backed conversations as
// not-running rows. The row shaping and retention rules live in runtimereg;
// this file keeps the registry book and its root field types.

// awayOf is what a runtime that left still lists.
type awayOf struct {
	rows        []proto.Session
	transcripts map[string]string
	earlier     map[string][]string
	gone        time.Time
}

// leftRows keeps h's rows whose conversation is a Claude transcript here, as
// rows not running, once runtime id has no connection any more. Not for a
// daemon: its transcripts are not on this machine. Callers hold b.mu.
func (b *runtimeRegistry) leftRows(h *runtimeConn, id string) {
	if id == "" {
		return
	}
	for _, o := range b.conns {
		if o.id() == id {
			return // another connection of the same runtime (it reconnected before the old one was gone) lists them
		}
	}
	h.mu.Lock()
	a, ok := runtimereg.BuildAway(h.daemon, h.sessions, h.transcripts, h.earlier, time.Now())
	h.mu.Unlock()
	if !ok {
		delete(b.away, id)
		return
	}
	if b.away == nil {
		b.away = map[string]awayOf{}
	}
	b.away[id] = awayOf{rows: a.Rows, transcripts: a.Transcripts, earlier: a.Earlier, gone: a.Gone}
}

// awayRow is a row of a runtime that left as the node keeps listing it.
func awayRow(s proto.Session) proto.Session { return runtimereg.AwayRow(s) }

// backAgain drops what runtime id kept listing while it was away: its list, now
// that it is back, says what it has. Callers hold b.mu.
func (b *runtimeRegistry) backAgain(id string) {
	delete(b.away, id)
}

// awayNow is the runtimes that left within unlistedKeep, by id, in order; those
// that left longer ago are forgotten. Callers hold b.mu.
func (b *runtimeRegistry) awayNow() []string {
	ids := make([]string, 0, len(b.away))
	for id, a := range b.away {
		if time.Since(a.gone) > unlistedKeep {
			delete(b.away, id)
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// appendAway appends the rows of the runtimes that left (awayNow) that no
// connection lists, each id once. Callers hold b.mu.
func (b *runtimeRegistry) appendAway(dst []proto.Session) []proto.Session {
	if len(b.away) == 0 {
		return dst
	}
	var seen map[string]bool
	for _, id := range b.awayNow() {
		for i := range b.away[id].rows {
			sid := b.away[id].rows[i].SessionID
			if b.owner[sid] != nil || seen[sid] {
				continue
			}
			if seen == nil {
				seen = map[string]bool{}
			}
			seen[sid] = true
			dst = append(dst, b.away[id].rows[i])
		}
	}
	return dst
}

// awayEarlier is the earlier sessions of session id when it is a row of a
// runtime that left (appendAway), nil for any other. Callers hold b.mu.
func (b *runtimeRegistry) awayEarlier(id string) []string {
	for _, a := range b.away {
		if a.transcripts[id] != "" && time.Since(a.gone) <= unlistedKeep {
			return a.earlier[id]
		}
	}
	return nil
}

// awayTranscript is the transcript of session id when it is a row of a runtime
// that left (appendAway), "" for any other. Callers hold b.mu.
func (b *runtimeRegistry) awayTranscript(id string) string {
	for _, a := range b.away {
		if t := a.transcripts[id]; t != "" && time.Since(a.gone) <= unlistedKeep {
			return t
		}
	}
	return ""
}
