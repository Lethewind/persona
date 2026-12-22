// agy_resume.go drives the one automatic Send Now that restarts an Antigravity
// runtime's durable queue after a hub/node slot switch.
//
// The companion restores a killed turn's journal entries behind the
// recovered-resume barrier: the runtime deliberately does not dispatch them
// until an explicit session.queue.send_now validates the resume key, settings
// fingerprint and write authority. The node performs that same RPC on the
// owner's behalf once the reconnecting inventory is idle, so the runtime's
// fail-closed contract is unchanged and the owner does not have to tap Send
// Now after a deploy. A real user Stop clears the journal, and a user close
// projects the row stopped with StopCause=user, so the queues eligible here are
// the restart-cut ones, not a deliberately held Stop queue.

package runtimeextras

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// SendNow performs one session.queue.send_now RPC for a conversation on a live
// runtime connection. The node shell supplies it so this package stays free of
// the concrete runtimeConn/rpc wiring.
type SendNow func(sessionID string) error

// resumeOptions tunes the retry window; tests shorten it. It is unexported so
// this library package adds no exported record type to the domain-layer guard.
type resumeOptions struct {
	maxAttempts int
	backoff     []time.Duration
}

// defaultResumeOptions is the production cold-start retry budget. It covers the
// short window where the reconnecting ACP worker is still loading the session;
// a busy queue that survives it stays parked for this connection, and a later
// reconnect (new serial) or the reconcile patrol retries it. Review/drift gates
// park permanently for the owner's explicit Send Now.
func defaultResumeOptions() resumeOptions {
	return resumeOptions{maxAttempts: 3, backoff: []time.Duration{150 * time.Millisecond, 500 * time.Millisecond}}
}

// Evaluate reports whether a projected row is a restart-recovered runtime queue
// that may be driven through the same validation as an explicit Send Now.
// stopCause is the node-state provenance (proto.StopCause empty when unknown).
func Evaluate(s proto.Session, stopCause proto.StopCause) bool {
	if len(s.Queued) == 0 {
		return false
	}
	caps := s.Capabilities
	if caps == nil || caps.QueueSendNow == nil || !*caps.QueueSendNow {
		return false
	}
	if s.Status != proto.StatusIdle && s.Status != proto.StatusDone {
		return false
	}
	if s.Starting || s.BackgroundWorking || s.BackgroundWaiting || s.PendingInteractions > 0 ||
		s.State == proto.StateNeedsYou || s.Archived {
		return false
	}
	if caps.StopCause == proto.StopUser || caps.StopCause == proto.StopExit ||
		stopCause == proto.StopUser || stopCause == proto.StopExit {
		return false
	}
	if s.Origin == "inbox" {
		return false
	}
	return true
}

// Retryable reports whether an error is the runtime's transient cold-start/busy
// window. Every other failure (queue_changed review, fingerprint drift, echo
// uncertainty, unsupported) is a deliberate barrier the owner clears manually.
func Retryable(code string) bool {
	switch code {
	case "busy", "agy_prompt_busy", "runtime_away", "runtime_quarantined":
		return true
	}
	return false
}

// Settled reports that the queue is already gone (the owner's own Send Now or
// the runtime reconciled it first); that is a successful outcome.
func Settled(code string) bool {
	switch code {
	case "", "nothing_queued", "no_sendable_head":
		return true
	}
	return false
}

type state struct {
	inFlight bool
	done     bool
	blocked  bool
	attempts int
}

// maxTrackedSerials bounds retained connection generations when the node
// root cannot hook connection close; serials are process-unique and small.
const maxTrackedSerials = 64

// Tracker keeps per-connection/per-conversation attempt state. A fresh runtime
// connection uses a fresh serial, so a reconnect may try again; closing a
// connection drops its entries via ForgetSerial. The zero value is usable with
// the default production options.
type Tracker struct {
	opts    resumeOptions
	mu      sync.Mutex
	m       map[string]*state
	serials []int
	// start launches the bounded retry loop. Tests inject a synchronous runner;
	// nil uses the production goroutine runner.
	start func(key, id string, st *state, send SendNow, opts resumeOptions)
	// wait backs off between transient retries. Tests replace it with an instant
	// waiter so the retry loop runs deterministically without fixed sleeps.
	wait func(time.Duration)
}

func normalizeResumeOptions(opts resumeOptions) resumeOptions {
	d := defaultResumeOptions()
	if opts.maxAttempts <= 0 {
		opts.maxAttempts = d.maxAttempts
	}
	if len(opts.backoff) == 0 {
		opts.backoff = d.backoff
	}
	return opts
}

func (t *Tracker) options() resumeOptions {
	if t.opts.maxAttempts > 0 && len(t.opts.backoff) > 0 {
		return t.opts
	}
	return normalizeResumeOptions(t.opts)
}

// Key namespaces one conversation under one runtime connection serial.
func Key(serial int, sessionID string) string {
	return strconv.Itoa(serial) + ":" + sessionID
}

// Observe schedules an automatic Send Now for every eligible row that does not
// already have a pending/terminal attempt on this connection. stopCauseOf reads
// the node's durable stop provenance; nil returns empty.
func (t *Tracker) Observe(serial int, rows []proto.Session, stopCauseOf func(string) proto.StopCause, send SendNow) {
	if t == nil || send == nil {
		return
	}
	for i := range rows {
		s := rows[i]
		var cause proto.StopCause
		if stopCauseOf != nil {
			cause = stopCauseOf(s.SessionID)
		}
		if !Evaluate(s, cause) {
			continue
		}
		key := Key(serial, s.SessionID)
		t.mu.Lock()
		if t.m == nil {
			t.m = map[string]*state{}
		}
		t.trackSerialLocked(serial)
		st := t.m[key]
		if st == nil {
			st = &state{}
			t.m[key] = st
		}
		if st.inFlight || st.done || st.blocked {
			t.mu.Unlock()
			continue
		}
		st.inFlight = true
		st.attempts++
		opts := t.options()
		t.mu.Unlock()
		if t.start != nil {
			t.start(key, s.SessionID, st, send, opts)
		} else {
			t.run(key, s.SessionID, st, send, opts)
		}
	}
}

// ForgetSerial drops every entry for a closed runtime connection.
func (t *Tracker) ForgetSerial(serial int) {
	if t == nil {
		return
	}
	prefix := strconv.Itoa(serial) + ":"
	t.mu.Lock()
	t.forgetSerialLocked(serial, prefix)
	t.mu.Unlock()
}

func (t *Tracker) trackSerialLocked(serial int) {
	for _, seen := range t.serials {
		if seen == serial {
			return
		}
	}
	t.serials = append(t.serials, serial)
	if len(t.serials) <= maxTrackedSerials {
		return
	}
	oldest := t.serials[0]
	t.serials = t.serials[1:]
	t.forgetSerialLocked(oldest, strconv.Itoa(oldest)+":")
}

func (t *Tracker) forgetSerialLocked(serial int, prefix string) {
	for key := range t.m {
		if strings.HasPrefix(key, prefix) {
			delete(t.m, key)
		}
	}
	for i, seen := range t.serials {
		if seen == serial {
			t.serials = append(t.serials[:i], t.serials[i+1:]...)
			break
		}
	}
}

// Reset clears all state (tests).
func (t *Tracker) Reset() {
	t.mu.Lock()
	t.m = map[string]*state{}
	t.mu.Unlock()
}

func (t *Tracker) run(key, id string, st *state, send SendNow, opts resumeOptions) {
	go t.drive(key, id, st, send, opts)
}

// drive runs the bounded retry loop and settles the entry. It is synchronous so
// tests can invoke it through an injected start without fixed sleeps.
func (t *Tracker) drive(key, id string, st *state, send SendNow, opts resumeOptions) {
	var code string
	exhausted := false
	for attempt := 0; attempt < opts.maxAttempts; attempt++ {
		err := send(id)
		code = RPCCode(err)
		if Settled(code) {
			t.finish(key, st, true)
			return
		}
		if !Retryable(code) {
			break // deliberate review/drift/echo barrier: park for the owner
		}
		if attempt == opts.maxAttempts-1 {
			exhausted = true // transient busy survived the whole retry budget
			break
		}
		delay := opts.backoff[min(attempt, len(opts.backoff)-1)]
		if t.wait != nil {
			t.wait(delay)
		} else {
			time.Sleep(delay)
		}
	}
	t.mu.Lock()
	if t.m[key] == st {
		st.inFlight = false
		if exhausted || !Retryable(code) {
			st.blocked = true
		}
	}
	t.mu.Unlock()
}

func (t *Tracker) finish(key string, st *state, done bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m[key] != st {
		return
	}
	st.inFlight = false
	st.done = done
}

// Attempts reports the recorded attempt count (tests).
func (t *Tracker) Attempts(serial int, id string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st := t.m[Key(serial, id)]; st != nil {
		return st.attempts
	}
	return 0
}

// Blocked reports whether the conversation is parked behind a terminal barrier.
func (t *Tracker) Blocked(serial int, id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st := t.m[Key(serial, id)]; st != nil {
		return st.blocked
	}
	return false
}
