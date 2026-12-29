package supervisequeue

import (
	"cmp"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RestoreAcceptance joins a queued receipt to the original attempt only.
// The caller has already selected the base and delivery ID. Older records
// lack an attempt timestamp, so exclude attempts newer than installation.
func RestoreAcceptance[R, C any](r *Receipt, installed time.Time, m *db.RelayMessage[R, C], now time.Time, maxWait time.Duration) bool {
	if r == nil || m.DeliveryQueued || DeliveryQueuedExpired(m.TriedAt, now, maxWait) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.accepted || r.confirmed {
		return false
	}
	if r.attempt.IsZero() {
		if m.TriedAt.After(installed) {
			return false
		}
	} else if !r.attempt.Equal(m.TriedAt) {
		return false
	}
	m.DeliveryQueued = true
	m.DoubtedAt = cmp.Or(m.DoubtedAt, m.TriedAt)
	return true
}

// RecheckExpiredReceipt makes the next transcript check due now once the
// runtime queue has cleared. It does not reset the original delivery identity.
func RecheckExpiredReceipt[Request, Reply any](m *db.RelayMessage[Request, Reply], now time.Time, maxWait time.Duration) {
	if m.DeliveryQueued && m.ReadFailures == 0 && m.ScanFrom == 0 && m.LookAfter.After(now) &&
		DeliveryQueuedExpired(DeliveryQueuedSince(m.TriedAt, m.DoubtedAt, m.QueuedAt, m.At), now, maxWait) {
		m.LookAfter = time.Time{}
	}
}

// PendingRelayOrder holds later routine messages from the same sender during
// verification. Aging and persistent outages release the order constraint.
func PendingRelayOrder[R, C any](count int, at func(int) *db.RelayMessage[R, C], now time.Time, maxWait time.Duration, limit int) func(int, bool) bool {
	pending := make(map[string]time.Time)
	for i := range count {
		m := at(i)
		since := QueuedSince(m.QueuedAt, m.At)
		if m.Tool == "conversation_send" && !m.Withdrawn && m.From != "" && m.ReadFailures < limit &&
			now.Sub(since) < maxWait && (m.ScanFrom > 0 || m.ReadFailures > 0 || m.Looks > 0) {
			if prev := pending[m.From]; prev.IsZero() || since.Before(prev) {
				pending[m.From] = since
			}
		}
	}
	return func(i int, urgent bool) bool {
		m := at(i)
		first := pending[m.From]
		return !first.IsZero() && m.Tool == "conversation_send" && QueuedSince(m.QueuedAt, m.At).After(first) && !m.Owner && !urgent
	}
}

// DeferRelayScan keeps incomplete checks out of the retry budget, including
// for a restored head already at the look limit.
func DeferRelayScan[R, C any](m *db.RelayMessage[R, C], now time.Time, gap time.Duration, limit int, pending bool) time.Duration {
	if pending {
		m.ReadFailures = 0
	} else {
		m.CancellationCount = 0
		m.ReadFailures = min(m.ReadFailures+1, limit)
		gap *= 1 << m.ReadFailures
	}
	m.LookAfter = now.Add(gap)
	return gap
}

// RecordRelayMiss advances the retry schedule only after a complete scan.
func RecordRelayMiss[R, C any](m *db.RelayMessage[R, C], now time.Time, gap, maxWait time.Duration, limit int, parked func() bool, released func(time.Duration)) time.Duration {
	if m.DeliveryQueued && DeliveryQueuedExpired(DeliveryQueuedSince(m.TriedAt, m.DoubtedAt, m.QueuedAt, m.At), now, maxWait) && parked() {
		wait := ParkedDeliveryQueuedRecheckWait(gap, maxWait)
		m.LookAfter = now.Add(wait)
		return wait
	}
	wait, elapsed, done := AdvanceRelayLook(&m.DeliveryQueued, &m.Looks, &m.LookAfter, m.TriedAt, m.DoubtedAt, m.QueuedAt, m.At, now, gap, maxWait, limit)
	if m.CancellationCount > 0 && m.Looks == 1 && !CancellationExpired(m, now) {
		wait = min(time.Minute<<min(m.CancellationCount-1, 4), waitBackoffMax)
		m.LookAfter = now.Add(wait)
	}
	if done {
		released(elapsed)
	}
	return wait
}

// ClearRelayAttempt resets the scan together with the attempt it belongs to.
func ClearRelayAttempt[R, C any](m *db.RelayMessage[R, C]) {
	m.TriedAt, m.DoubtedAt, m.LookAfter = time.Time{}, time.Time{}, time.Time{}
	m.Looks, m.ConfirmFails, m.DeliveryQueued, m.ConfirmPending = 0, 0, false, false
	m.ScanFrom, m.ScanThrough, m.ReadFailures = 0, 0, 0
	m.CancellationCount, m.RetryStopped, m.UnreadableTold = 0, false, false
}

// AttemptWaitKey describes why the queue is waiting for this attempt.
func AttemptWaitKey[R, C any](msg *db.RelayMessage[R, C]) string {
	if msg.DeliveryQueued {
		return "assistant-conversations.relay_wait_receiver_queued"
	}
	if !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() {
		return "assistant-conversations.relay_wait_confirming"
	}
	return ""
}

// ScanDelivery scans the attested fork before the base. Keep the original
// delivery ID and separate cursors even when a scan needs several drains.
func ScanDelivery[R, C any](r *Receipt, base, id string, receiver *string, m *db.RelayMessage[R, C],
	read func(string, *db.RelayMessage[R, C]) (bool, error), save func()) (bool, error) {
	if fork := *receiver; fork != base {
		attempt := *m
		attempt.OnceID = id
		found, err := r.ScanFork(fork, func(from, through int) (bool, error, int, int) {
			attempt.ScanFrom, attempt.ScanThrough = from, through
			ok, err := read(fork, &attempt)
			return ok, err, attempt.ScanFrom, attempt.ScanThrough
		}, save)
		if found || err != nil {
			return found, err
		}
	}
	found, err := read(base, m)
	if found {
		*receiver = base
	}
	return found, err
}

// FinishRetry counts a completed supervision retry even if its first check
// spanned several drains. Receiver queue time and read errors are not misses.
func FinishRetry[R, C any](m *db.RelayMessage[R, C], limit int, r *Receipt) (exhausted, scanning bool) {
	scanning = m.ScanFrom != 0 || m.ReadFailures != 0
	if r != nil {
		r.mu.Lock()
		scanning = scanning || r.cursor[0] != 0
		r.mu.Unlock()
	}
	if !m.ConfirmPending || scanning || m.DeliveryQueued {
		return false, scanning
	}
	m.ConfirmPending = false
	m.ConfirmFails++
	return m.ConfirmFails >= limit, false
}

// ChangedDigestExhausted gives the original payload one follow-up check
// after reaching the look limit, then counts each complete miss.
func ChangedDigestExhausted[R, C any](m *db.RelayMessage[R, C], previous, looks, limit int) bool {
	if previous < looks {
		return false
	}
	m.ConfirmFails++
	return m.ConfirmFails >= limit
}

const cancellationLimit = 5

// CountCancellation counts explicit RPC replies only. A local timeout or
// context cancellation says nothing about the receiver.
func CountCancellation(err error, previous int) int {
	if e, ok := errors.AsType[*rpc.Error](err); ok && e.Code == "cancelled" {
		return min(previous+1, cancellationLimit)
	}
	return 0
}

// CancellationExpired is checked only after a complete negative transcript pass.
func CancellationExpired[R, C any](m *db.RelayMessage[R, C], now time.Time) bool {
	since := QueuedSince(m.QueuedAt, m.At)
	return m.Tool == "conversation_send" && m.From != "" && m.CancellationCount >= cancellationLimit && !since.IsZero() && now.Sub(since) > waitEnd &&
		!m.DeliveryQueued && m.ReadFailures == 0 && m.ScanFrom == 0
}

// SaveCheck keeps the earliest doubt even if a concurrent digest update changed the head.
func SaveCheck[R, C any](head, m *db.RelayMessage[R, C]) {
	head.DoubtedAt = cmp.Or(head.DoubtedAt, m.DoubtedAt)
	head.Looks, head.LookAfter, head.ConfirmFails = m.Looks, m.LookAfter, m.ConfirmFails
	head.DeliveryQueued, head.ConfirmPending = m.DeliveryQueued, m.ConfirmPending
	head.ScanFrom, head.ScanThrough, head.ReadFailures = m.ScanFrom, m.ScanThrough, m.ReadFailures
	head.CancellationCount, head.UnreadableTold = m.CancellationCount, m.UnreadableTold
}

// NormalizeTimes compares attempts by instant after JSON round trips.
func NormalizeTimes[R, C any](m *db.RelayMessage[R, C]) {
	m.At = m.At.Round(0).UTC()
	m.QueuedAt = m.QueuedAt.Round(0).UTC()
	m.DecisionAt = m.DecisionAt.Round(0).UTC()
	m.Due = m.Due.Round(0).UTC()
	m.WakeAt = m.WakeAt.Round(0).UTC()
	m.LookBy = m.LookBy.Round(0).UTC()
	m.TriedAt = m.TriedAt.Round(0).UTC()
	m.LookAfter = m.LookAfter.Round(0).UTC()
	m.DoubtedAt = m.DoubtedAt.Round(0).UTC()
}
