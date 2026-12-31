package switchflow

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RestartRetry and RestartMaxRetry bound how often a restart that cannot run
// yet is put off: it doubles from the first wait up to the maximum.
const (
	RestartRetry    = 3 * time.Second
	RestartMaxRetry = time.Minute
)

// RestartMaxAge is how long a pick of a mode waits for the turn to end. Long enough for a long turn, short enough that a
// pick the owner has forgotten does not run hours later (#10296; a launcher switch waits MaxAge).
const RestartMaxAge = 2 * time.Hour

// RestartTicket is the queue entry for one session waiting to restart in
// another permission mode. It keeps the process identity the pick was made
// for so a later, different process is never restarted by an old choice.
type RestartTicket struct {
	mode     string
	at       time.Time
	proc     Process
	applying bool
	retryAt  time.Time
	delay    time.Duration
}

// Mode is the mode to restart in, "" when no restart waits.
func (t RestartTicket) Mode() string { return t.mode }

// Applying says that the restart is being carried out now.
func (t RestartTicket) Applying() bool { return t.applying }

// Proc is the process the restart was picked for.
func (t RestartTicket) Proc() Process { return t.proc }

// Restarts is the in-memory queue of the sessions that wait to start again in
// another permission mode. It lives as long as the resident node process: a
// node restart forgets it, and nothing restarts an agent behind the user's
// back after that. The zero queue is empty and ready.
type Restarts struct {
	mu   sync.Mutex
	rows map[string]RestartTicket
}

// Set queues mode for the identified process. An identical pick keeps its place and its backoff.
func (r *Restarts) Set(id, mode string, now time.Time, proc Process) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rows == nil {
		r.rows = map[string]RestartTicket{}
	}
	if cur, ok := r.rows[id]; ok && cur.mode == mode && cur.proc == proc {
		return
	}
	r.rows[id] = RestartTicket{mode: mode, at: now, proc: proc}
}

// Expire drops an entry older than maxAge unless it is being carried out, and
// returns its mode ("" when nothing went).
func (r *Restarts) Expire(id string, now time.Time, maxAge time.Duration) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.rows[id]
	if t.mode == "" || t.applying || now.Sub(t.at) <= maxAge {
		return ""
	}
	delete(r.rows, id)
	return t.mode
}

// Take marks the entry as being tried and returns its mode, "" when none is due
// now. An entry older than maxAge is dropped.
func (r *Restarts) Take(id string, now time.Time, maxAge time.Duration) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.rows[id]
	if t.mode == "" || t.applying || now.Before(t.retryAt) {
		return ""
	}
	if now.Sub(t.at) > maxAge {
		delete(r.rows, id)
		return ""
	}
	t.applying = true
	r.rows[id] = t
	return t.mode
}

// Settle ends a try. A completed or non-retryable failure drops the entry and
// reports true; a retryable wait doubles the backoff. False means the entry
// was dropped or replaced meanwhile and its outcome must not be reported as a
// completion.
func (r *Restarts) Settle(id, mode string, err error, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.rows[id]
	if t.mode == "" || t.mode != mode {
		return false
	}
	t.applying = false
	if !errors.Is(err, ErrRestartLater) {
		delete(r.rows, id)
		return true
	}
	t.delay = min(max(t.delay*2, RestartRetry), RestartMaxRetry)
	t.retryAt = now.Add(t.delay)
	r.rows[id] = t
	return true
}

// Drop removes the entry for id.
func (r *Restarts) Drop(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.rows, id)
}

// Ticket returns a copy of the entry for id, zero when none waits.
func (r *Restarts) Ticket(id string) RestartTicket {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rows[id]
}

// Gone says why the restart no longer belongs to a running agent, "" while it does: the claude process it was picked
// for has exited, or the hooks report the session in another process (a resume) since. alive is that process', pane
// the one the session is in now, hookPID and hookStart the hooks' process. code is a ModeRestartReason….
func (t RestartTicket) Gone(alive bool, pane string, hookPID int, hookStart string, hookAlive bool) (why, code string) {
	switch {
	case t.proc.pid <= 0 && (t.proc.pane == "" || t.proc.panePID <= 0):
		return "it was not picked for a known claude process", proto.ModeRestartReasonProcessUnknown
	case t.proc.pid <= 0 && pane != t.proc.pane, t.proc.pid > 0 && !alive:
		return t.Exited()
	case t.proc.pid <= 0 && hookPID > 0 && hookAlive:
		return fmt.Sprintf("the session runs in claude %d now, not in pane %s pid %d it was picked for", hookPID, t.proc.pane, t.proc.panePID), proto.ModeRestartReasonProcessReplaced
	case t.proc.pid > 0 && hookPID > 0 && (hookPID != t.proc.pid || hookStart != "" && t.proc.start != "" && hookStart != t.proc.start):
		return fmt.Sprintf("the session runs in claude %d now, not in claude %d it was picked for", hookPID, t.proc.pid), proto.ModeRestartReasonProcessReplaced
	}
	return "", ""
}

// Exited is Gone's answer for a process that is known to have ended.
func (t RestartTicket) Exited() (why, code string) {
	who := fmt.Sprintf("claude %d", t.proc.pid)
	if t.proc.pid <= 0 {
		who = fmt.Sprintf("claude %d in %s", t.proc.panePID, t.proc.pane)
	}
	return who + ", the process it was picked for, has exited", proto.ModeRestartReasonProcessExited
}

// Process is the agent process a restart was picked for, by value: its pid and start in the node's PID namespace, or,
// for one in a sibling namespace the node cannot see into, pid 0 and the pane with the pid its terminal host names. The
// zero Process is none that is known.
type Process struct {
	pid     int
	start   string
	pane    string
	panePID int
}

// NewProcess builds a Process from its identity fields.
func NewProcess(pid int, start, pane string, panePID int) Process {
	return Process{pid: pid, start: start, pane: pane, panePID: panePID}
}

// PID is the pid in the node's PID namespace, Start its start mark, Pane its terminal pane and PanePID its pid there.
func (p Process) PID() int      { return p.pid }
func (p Process) Start() string { return p.start }
func (p Process) Pane() string  { return p.pane }
func (p Process) PanePID() int  { return p.panePID }

// Known reports whether any process identity was found.
func (p Process) Known() bool { return p.pid > 0 || (p.pane != "" && p.panePID > 0) }

// ErrRestartLater says that a restart could not go now and is tried again.
var ErrRestartLater = errors.New("the agent is busy: the restart waits for its turn to end")

// RestartGoneError is the restart-dropped signal carrying the ModeRestartReason code.
type RestartGoneError struct {
	why  string
	code string
}

// NewRestartGoneError builds a RestartGoneError.
func NewRestartGoneError(why, code string) RestartGoneError {
	return RestartGoneError{why: why, code: code}
}

func (e RestartGoneError) Error() string { return e.why }

// Code is the ModeRestartReason… code for the drop.
func (e RestartGoneError) Code() string { return e.code }

// RestartFailure is the ModeRestartReason… of a restart that did not work, "" for one the node cannot name.
func RestartFailure(err error) string {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return ""
	}
	switch re.Code {
	case proto.CodeSwitchNotStopped:
		return proto.ModeRestartReasonNotStopped
	case proto.CodeSwitchFailed:
		return proto.ModeRestartReasonStartFailed
	case proto.CodeSwitchFailedStopped:
		return proto.ModeRestartReasonStopped
	case proto.CodeClaudeNotLoggedIn:
		// The synchronous pick gate normally answers this before the restart is queued; this covers the narrow race
		// where the probe failed open at pick time or the profile signed out while the restart waited for the turn.
		return proto.ModeRestartReasonClaudeNotLoggedIn
	}
	return ""
}

// RestartOutcome is what to report of a restart that ended with err, "" for one that goes on waiting.
func RestartOutcome(err error) (outcome, reason string) {
	var gone RestartGoneError
	switch {
	case err == nil:
		return proto.ModeRestartDone, ""
	case errors.Is(err, ErrRestartLater):
		return "", ""
	case errors.As(err, &gone):
		return proto.ModeRestartDropped, gone.Code()
	}
	return proto.ModeRestartFailed, RestartFailure(err)
}
