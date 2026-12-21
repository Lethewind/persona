package codexdaemon

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

// RejectEvery is how long a refused endpoint waits between log lines while its
// handshakes keep being refused.
const RejectEvery = 5 * time.Minute

// RejectLog is the node-free state machine for refused Codex endpoint
// handshakes: the first refusal of an (endpoint, status) is reported at once;
// afterwards one line is reported on the first refusal at least RejectEvery
// after the previous line; a status change flushes the old status's pending
// count and reports the new status's first line. A successful handshake clears
// the endpoint.
//
// The node registry owns the mutex around the book; this type only holds the
// pure transition state and never does IO.
type RejectLog struct {
	entries map[string]*rejectEntry
}

type rejectEntry struct {
	status   int
	count    int       // refusals not yet logged
	lastAt   time.Time // when the newest counted refusal returned
	lastLine time.Time // when this key's last line was written
}

// NewRejectLog returns an empty refusal book.
func NewRejectLog() *RejectLog { return &RejectLog{} }

// NoteRejected records that a handshake to endpoint was refused with status at
// at, and returns the lines to log.
func (l *RejectLog) NoteRejected(endpoint string, status int, at time.Time) []string {
	if l.entries == nil {
		l.entries = map[string]*rejectEntry{}
	}
	var lines []string
	k := l.entries[endpoint]
	if k != nil && k.status != status {
		if k.count > 0 {
			lines = append(lines, RejectLine(endpoint, k.status, k.count, k.lastAt))
		}
		k = nil
	}
	if k == nil {
		l.entries[endpoint] = &rejectEntry{status: status, lastAt: at, lastLine: at}
		return append(lines, RejectLine(endpoint, status, 1, at))
	}
	k.count++
	k.lastAt = at
	if at.Sub(k.lastLine) >= RejectEvery {
		lines = append(lines, RejectLine(endpoint, status, k.count, at))
		k.count, k.lastLine = 0, at
	}
	return lines
}

// NoteReached forgets endpoint's refusals: its handshake went through.
func (l *RejectLog) NoteReached(endpoint string) { delete(l.entries, endpoint) }

// PendingCount reports the number of refusals awaiting the next log line.
func (l *RejectLog) PendingCount(endpoint string) int {
	if k := l.entries[endpoint]; k != nil {
		return k.count
	}
	return 0
}

// LastAt reports when the newest counted refusal returned.
func (l *RejectLog) LastAt(endpoint string) (time.Time, bool) {
	k, ok := l.entries[endpoint]
	if !ok {
		return time.Time{}, false
	}
	return k.lastAt, true
}

// RejectLine renders one refusal summary line.
func RejectLine(endpoint string, status, attempts int, lastAt time.Time) string {
	return fmt.Sprintf("codex dial rejected endpoint=%s status=%d attempts=%d last_at=%s",
		endpoint, status, attempts, lastAt.UTC().Format(time.RFC3339Nano))
}

// RetryBook tracks, per server id, endpoint attempts that did not reach the
// handshake since the last that did. The node registry owns the mutex; this
// type holds the pure schedule state.
type RetryBook struct {
	entries map[string]RetryEntry
}

// RetryEntry is one endpoint's attempt bookkeeping. Fields are unexported so
// the library package adds no exported-record surface; tests use the accessors.
type RetryEntry struct {
	spec  proto.CodexServer // what was dialled
	at    time.Time         // when the last attempt started
	print string            // the socket as it looked then
	fails int
}

// NewRetryBook returns an empty retry book.
func NewRetryBook() *RetryBook { return &RetryBook{} }

// Due reports whether id may be dialled at now for spec whose socket looks
// like print. A missing entry, a zero failure count, a changed spec or socket
// print, or an empty print makes the endpoint due immediately.
func (b *RetryBook) Due(id string, spec proto.CodexServer, now time.Time, print string) bool {
	e, ok := b.entries[id]
	if !ok || e.fails == 0 || e.spec != spec || print == "" || print != e.print {
		return true
	}
	return now.Sub(e.at) >= codex.RetryWait(e.fails)-codex.RetrySlack
}

// Begin records that id is being dialled from now, its socket looking like
// print.
func (b *RetryBook) Begin(id string, spec proto.CodexServer, now time.Time, print string) {
	e := b.entries[id]
	if e.spec != spec {
		e = RetryEntry{spec: spec}
	}
	e.at, e.print = now, print
	if b.entries == nil {
		b.entries = map[string]RetryEntry{}
	}
	b.entries[id] = e
}

// End records that id's connection ended; reached means its handshake went
// through.
func (b *RetryBook) End(id string, spec proto.CodexServer, reached bool) {
	e, ok := b.entries[id]
	if !ok || e.spec != spec {
		return
	}
	if reached {
		delete(b.entries, id)
		return
	}
	e.fails++
	b.entries[id] = e
}

// Forget drops id's bookkeeping (inventory removal, socket change elsewhere).
func (b *RetryBook) Forget(id string) { delete(b.entries, id) }

// Has reports whether id has a retry entry.
func (b *RetryBook) Has(id string) bool {
	_, ok := b.entries[id]
	return ok
}

// Fails reports the consecutive failed-attempt count for id.
func (b *RetryBook) Fails(id string) int { return b.entries[id].fails }

// At reports when id's last attempt started.
func (b *RetryBook) At(id string) (time.Time, bool) {
	e, ok := b.entries[id]
	return e.at, ok
}

// Print reports the socket print recorded for id.
func (b *RetryBook) Print(id string) string { return b.entries[id].print }

// Spec reports the spec recorded for id.
func (b *RetryBook) Spec(id string) (proto.CodexServer, bool) {
	e, ok := b.entries[id]
	return e.spec, ok
}
