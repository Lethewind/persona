package supervisequeue

import (
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// RecheckExpiredReceipt makes the next transcript check due now once the
// runtime queue has cleared. It does not reset the original delivery identity.
func RecheckExpiredReceipt[Request, Reply any](m *db.RelayMessage[Request, Reply], now time.Time, maxWait time.Duration) {
	if m.DeliveryQueued && m.LookAfter.After(now) &&
		DeliveryQueuedExpired(DeliveryQueuedSince(m.TriedAt, m.DoubtedAt, m.QueuedAt, m.At), now, maxWait) {
		m.LookAfter = time.Time{}
	}
}
