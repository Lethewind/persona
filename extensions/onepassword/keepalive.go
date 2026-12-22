package main

import (
	"context"
	"log"
	"time"
)

// Desktop authorization is 10 minutes idle, at most 12 hours, and revoked by App locking.
// Refresh only after an interactive foreground call has succeeded in this resident process. Never keep
// retrying a failed/locked session or try to defeat the hard limit. All keepalive output is discarded.
const (
	keepaliveEvery   = 5 * time.Minute
	keepaliveTimeout = 5 * time.Second
	authIdleWindow   = 9 * time.Minute
	authHardWindow   = 12*time.Hour - keepaliveEvery
)

// whoamiMode records whether `op whoami --format json` reflects desktop app authorization on this CLI.
// Under 1Password CLI v2 with Desktop App Integration (and no OP_SESSION*), `op whoami` returns
// `account is not signed in` even while the resident process holds an active desktop authorization lease.
type whoamiMode uint8

const (
	whoamiUnknown whoamiMode = iota
	whoamiSupported
	whoamiUnsupported
)

// Connection states. The process itself is the authorization boundary: a new plugin process starts cold and only
// a successful prompt-capable op data command seeds its lease. awaiting_approval covers an authorize attempt that
// has not succeeded yet, including one whose wait timed out; it never means a usable lease.
const (
	authStateAbsent           = "absent"            // op is not installed
	authStateCold             = "cold"              // no valid lease in this process
	authStateAwaitingApproval = "awaiting_approval" // an authorization prompt was attempted; approval not confirmed
	authStateAuthorized       = "authorized"        // the lease is valid, or whoami currently confirms authorization
	authStateLocked           = "locked"            // the app is locked, dismissed the prompt, or invalidated the lease
)

func (n *nodeApp) setConnState(state string) {
	n.stateMu.Lock()
	n.connState = state
	n.stateMu.Unlock()
}

func (n *nodeApp) connectionState() string {
	n.stateMu.RLock()
	defer n.stateMu.RUnlock()
	if n.connState == "" {
		return authStateCold
	}
	return n.connState
}

func (n *nodeApp) clock() time.Time {
	if n.now != nil {
		return n.now()
	}
	return time.Now()
}

func (n *nodeApp) noteAuthorization(now time.Time) {
	if n.keepaliveStarted.IsZero() || n.keepaliveBlocked || now.Sub(n.keepaliveStarted) >= 12*time.Hour {
		n.keepaliveStarted = now
	}
	n.keepaliveAt = now
	n.keepaliveBlocked = false
	n.keepaliveFailureCode = ""
	n.setConnState(authStateAuthorized)
}

func (n *nodeApp) noteAuthFailure(err error) {
	code := opCode(err)
	switch code {
	case codeMissing, codeNotSignedIn, codeLocked:
		n.keepaliveBlocked = true
		n.keepaliveFailureCode = code
		switch code {
		case codeMissing:
			n.setConnState(authStateAbsent)
		case codeNotSignedIn:
			n.setConnState(authStateCold)
		default:
			n.setConnState(authStateLocked)
		}
	}
}

// coldLeaseReason says why the process lease is cold, and returns "" when it is blocked by a concrete op failure
// (an app lock, dismissal, sign-out or missing binary) rather than merely absent or lapsed. The caller holds n.mu.
func (n *nodeApp) coldLeaseReason(now time.Time) string {
	if n.keepaliveBlocked {
		return ""
	}
	switch {
	case n.keepaliveStarted.IsZero():
		return "process_cold"
	case now.Sub(n.keepaliveStarted) >= authHardWindow:
		return "hard_window_elapsed"
	case now.Sub(n.keepaliveAt) >= authIdleWindow:
		return "idle_window_elapsed"
	}
	return ""
}

func (n *nodeApp) authValid(now time.Time) bool {
	return !n.keepaliveBlocked &&
		!n.keepaliveStarted.IsZero() &&
		!n.keepaliveAt.IsZero() &&
		now.Sub(n.keepaliveAt) < authIdleWindow &&
		now.Sub(n.keepaliveStarted) < authHardWindow
}

func (n *nodeApp) leaseFailureReason(now time.Time) string {
	switch {
	case n.keepaliveBlocked:
		return "authorization lease invalidated after lock or error"
	case n.keepaliveStarted.IsZero():
		return "process not yet authorized"
	case now.Sub(n.keepaliveStarted) >= authHardWindow:
		return "12-hour authorization window elapsed"
	default:
		return "idle authorization window elapsed"
	}
}

func (n *nodeApp) keepaliveDue(now time.Time) bool {
	return !n.keepaliveBlocked && !n.keepaliveStarted.IsZero() && now.Sub(n.keepaliveAt) >= keepaliveEvery && now.Sub(n.keepaliveStarted) < authHardWindow
}

func (n *nodeApp) keepaliveTick(ctx context.Context, now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.keepaliveDue(now) {
		return
	}
	method := "whoami"
	args := []string{"whoami", "--format", "json"}
	if n.whoami == whoamiUnsupported {
		method = "vault_list"
		args = []string{"vault", "list", "--format", "json"}
	}
	c, cancel := context.WithTimeout(ctx, keepaliveTimeout)
	out, err := n.run(c, args...)
	clear(out)
	cancel()
	if err != nil && method == "whoami" && opCode(err) == codeNotSignedIn && n.whoami == whoamiUnknown {
		// On CLIs where `op whoami` does not reflect desktop app integration, fall back once to `op vault list`.
		c2, cancel2 := context.WithTimeout(ctx, keepaliveTimeout)
		out2, err2 := n.run(c2, "vault", "list", "--format", "json")
		clear(out2)
		cancel2()
		method = "vault_list"
		err = err2
		if err == nil {
			n.whoami = whoamiUnsupported
			log.Printf("op.auth whoami=unsupported cause=not_signed_in mode=process_lease idle=%s hard=%s",
				authIdleWindow, authHardWindow)
		}
	}
	if err != nil {
		n.keepaliveBlocked = true
		n.keepaliveFailureCode = opCode(err)
		switch opCode(err) {
		case codeMissing:
			n.setConnState(authStateAbsent)
		case codeNotSignedIn:
			n.setConnState(authStateCold)
		default:
			n.setConnState(authStateLocked)
		}
		log.Printf("op.keepalive method=%s failed code=%s (pausing background refresh until next authorized call)", method, opCode(err))
		return
	}
	n.keepaliveAt = now
	n.setConnState(authStateAuthorized)
}

func (n *nodeApp) keepalive(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			n.keepaliveTick(ctx, now)
		}
	}
}
