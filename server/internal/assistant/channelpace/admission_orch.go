package channelpace

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
)

// Delivery backoff bounds mirror the root admission run: a changed binding resets immediately, while any other
// delivery failure backs off idle from 5s up to 30s.
const (
	deliveryMinBackoff = 5 * time.Second
	deliveryMaxBackoff = 30 * time.Second
)

// DeliveryLoop runs one admission's ordered delivery. It first waits on the predecessor reservation's completion
// signal (the queue head has a nil prev), then repeatedly calls deliver until it succeeds or ctx ends. A changed
// binding classification resets the backoff and retries immediately; any other failure is reported to logFailure and
// waits out the idle backoff. The root owns the reservation cleanup and the concrete delivery/DB types; this loop
// only owns the ordering and retry policy.
type DeliveryLoop struct{}

// NewDeliveryLoop builds the admission delivery loop.
func NewDeliveryLoop() *DeliveryLoop { return &DeliveryLoop{} }

// Run drives deliver in the exact order of the former root channelAdmission.run body. changed classifies the deliver
// error against the root sentinel (the deliver closure returns that root error, so the classification keeps the
// root's error identity). logFailure records a non-change delivery error with its admission sequence.
func (l *DeliveryLoop) Run(ctx context.Context, prev <-chan struct{}, deliver func(context.Context) error,
	changed func(error) bool, logFailure func(error)) {
	if prev != nil {
		select {
		case <-ctx.Done():
			return
		case <-prev:
		}
	}
	backoff := relaypriority.NewIdleBackoff(deliveryMinBackoff, deliveryMaxBackoff)
	for ctx.Err() == nil {
		if err := deliver(ctx); err == nil {
			return
		} else if changed != nil && changed(err) {
			backoff.Reset()
			continue // check the row immediately after a concurrent unbind or checkpoint
		} else {
			logFailure(err)
		}
		if !backoff.Wait(ctx, nil) {
			return
		}
		backoff.Next(false)
	}
}

// InsertMayHaveCommitted reports whether a failed insert that returned a nonzero sequence may have committed before
// the writer lost the response. The root re-reads that sequence to decide.
func InsertMayHaveCommitted(err error, seq int64) bool { return err != nil && seq != 0 }

// LostCommitRereadAcceptable reports whether a re-read row proves the failed insert actually committed: the read
// itself succeeded and the row names the same channel and message the insert attempted.
func LostCommitRereadAcceptable(readErr error, rowChannel, rowMessageID, channelID, messageID string) bool {
	return readErr == nil && rowChannel == channelID && rowMessageID == messageID
}

// AdmissionBook is the minimal root surface the admission orchestration relies on. Every method is already
// implemented by the root channelPorts adapter (logging and channel sending); the lock/DB/JSON/map skeleton stays in
// the root methods and is passed through closures, so no extra root wrapper methods are added.
type AdmissionBook interface {
	Logf(format string, args ...any)
	Send(ctx context.Context, id, ref, text, kind, replyTo string) error
}
