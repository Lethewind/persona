package supervisequeue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// OfflineBackoffMax caps exponential retry backoff when a relay target's machine is offline
// (30s -> 1m -> 2m -> 4m -> 5m with the default 30s base). A live reconnect clears backoff immediately.
const OfflineBackoffMax = 5 * time.Minute

// OfflineLogInterval bounds how often repeated offline-machine relay failures are logged per conversation.
const OfflineLogInterval = 10 * time.Minute

// IsOfflineRelayError reports whether a failed relay send failed because the target machine is offline.
func IsOfflineRelayError(err error, code, machineOfflineCode string) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, apierr.ErrOffline) || (machineOfflineCode != "" && code == machineOfflineCode)
}

type offlineEntry struct {
	fails      int
	until      time.Time
	lastLogged time.Time
	suppressed int
}

// OfflineTracker tracks per-conversation exponential backoff and log rate-limiting for offline-machine
// relay failures. Callers synchronize access under their relay queue mutex.
type OfflineTracker struct {
	entries map[string]offlineEntry
}

// Record notes an offline-machine delivery failure for conversation conv at now, advancing its exponential
// retry delay and reporting whether this attempt should be logged along with how many earlier attempts
// were suppressed since the previous log entry.
func (t *OfflineTracker) Record(conv string, base, maxCap, logInterval time.Duration, now time.Time) (delay time.Duration, shouldLog bool, suppressed int) {
	if t.entries == nil {
		t.entries = map[string]offlineEntry{}
	}
	cur := t.entries[conv]
	cur.fails++
	delay = SetupDelay(base, maxCap, cur.fails)
	cur.until = now.Add(delay)
	if cur.lastLogged.IsZero() || logInterval <= 0 || now.Sub(cur.lastLogged) >= logInterval {
		shouldLog = true
		suppressed = cur.suppressed
		cur.suppressed = 0
		cur.lastLogged = now
	} else {
		cur.suppressed++
	}
	t.entries[conv] = cur
	return delay, shouldLog, suppressed
}

// RecordIfOffline checks whether err is an offline-machine failure for conv; when so, it records the
// failure with default OfflineBackoffMax and OfflineLogInterval caps and returns the backoff delay,
// the rate-limited log line (empty when suppressed), and handled=true.
func (t *OfflineTracker) RecordIfOffline(convLabel, conv string, err error, code, machineOfflineCode string, base time.Duration, now time.Time) (delay time.Duration, logLine string, handled bool) {
	if !IsOfflineRelayError(err, code, machineOfflineCode) {
		return 0, "", false
	}
	delay, shouldLog, suppressed := t.Record(conv, base, OfflineBackoffMax, OfflineLogInterval, now)
	if shouldLog {
		logLine = FormatOfflineRelayLog(convLabel, err, delay, suppressed)
	}
	return delay, logLine, true
}

// Remaining returns how much offline-machine backoff remains for conv at now (0 when eligible or untracked).
func (t *OfflineTracker) Remaining(conv string, now time.Time) time.Duration {
	e, ok := t.entries[conv]
	if !ok || e.until.IsZero() {
		return 0
	}
	if d := e.until.Sub(now); d > 0 {
		return d
	}
	return 0
}

// Fails returns the consecutive offline-machine failure count currently tracked for conv.
func (t *OfflineTracker) Fails(conv string) int { return t.entries[conv].fails }

// Len returns how many conversations currently have tracked offline-machine backoff state.
func (t *OfflineTracker) Len() int { return len(t.entries) }

// Clear removes offline-machine backoff and log-throttle state for conv and reports whether an entry existed.
func (t *OfflineTracker) Clear(conv string) bool {
	if _, ok := t.entries[conv]; !ok {
		return false
	}
	delete(t.entries, conv)
	return true
}

// FormatOfflineRelayLog formats a rate-limited log line for an offline-machine relay retry.
func FormatOfflineRelayLog(convLabel string, err error, nextRetry time.Duration, suppressed int) string {
	if suppressed > 0 {
		return fmt.Sprintf("relay to %s: %v (next retry in %s; %d earlier offline attempts suppressed)", convLabel, err, nextRetry, suppressed)
	}
	if nextRetry > 0 {
		return fmt.Sprintf("relay to %s: %v (next retry in %s)", convLabel, err, nextRetry)
	}
	return fmt.Sprintf("relay to %s: %v", convLabel, err)
}

// originRetryLog reports the first refusal and then only retries at the cap.
// Never include the node's message or the pending answer.
func originRetryLog(delay, gap time.Duration) string {
	if delay != gap && delay < relayRetryLimit {
		return ""
	}
	return fmt.Sprintf("relay outcome=held reason=%s retry_in=%s", assistantwire.ReasonOriginUnavailable, delay)
}

// RelayFailureLog returns the log message for a failed relay delivery, returning "" when offlineHandled
// suppressed the log line.
func RelayFailureLog(convLabel string, err error, offlineHandled bool, offlineLog string, delay, gap time.Duration) string {
	if offlineHandled {
		return offlineLog
	}
	if OriginUnavailable(err) {
		return originRetryLog(delay, gap)
	}
	return fmt.Sprintf("relay to %s: %v", convLabel, err)
}

// ChainCtxFunc combines two optional context callbacks so first runs before second.
func ChainCtxFunc(first, second func(context.Context)) func(context.Context) {
	if second == nil {
		return first
	}
	if first == nil {
		return second
	}
	return func(ctx context.Context) {
		first(ctx)
		second(ctx)
	}
}
