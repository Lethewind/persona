package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
)

const maxSupervisionBatchMinutes = settings.MaxSupervisionBatchMinutes

// syncBatchInterval releases optional deadlines when batching is switched off. The next routing pass applies the
// ordinary recipient cooldown instead; a disabled hour-long batch must not survive as a routine cooldown. b.mu is held.
func (b *superviseBook) syncBatchInterval(interval time.Duration) {
	if b.batchInterval > 0 && interval <= 0 {
		clear(b.batch)
		for id, g := range b.pending {
			g.batchTo, g.batchUntil = "", time.Time{}
			b.pending[id] = g
		}
	}
	b.batchInterval = interval
}

// Coalesce routine notices for the same conversation (#11614). Decisions
// and returns take the held notices with them immediately (#22427).
var superviseRoutineCooldown = 10 * time.Minute

// routineCooldown is p's cooldown, or superviseRoutineCooldown bounded by five times the shortest spacing: the hub's
// tests that shorten the spacing get a cooldown as short, production gets the full ten minutes.
func (p superviseTimings) routineCooldown() time.Duration {
	if p.cooldown > 0 {
		return p.cooldown
	}
	return min(superviseRoutineCooldown, 5*min(p.urgent, p.every))
}

// toldRecipient notes that a supervision message went in or queued for conversation to at now.
func (s *Service) toldRecipient(to string, now time.Time) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.told == nil {
		b.told = map[string]time.Time{}
	}
	if now.After(b.told[to]) {
		b.told[to] = now
	}
}

// supervisionBatchMinutesOf is the additional per-recipient routine batching interval. Zero keeps the legacy shared
// gather and spacing exactly as they were. Invalid saved values fail back to that behavior.
func supervisionBatchMinutesOf(v Settings) int {
	return settings.SupervisionBatchMinutesOf(v.SupervisionBatchMinutes)
}

// digestWaitWithBatch is digestWait while optional batching is off. With it on, recipient batch deadlines replace the
// legacy shared last-message gap, so one recipient cannot hold up another. New routine signals make one scheduling pass
// after the ordinary gather, where gateDigestBatches assigns their recipient's deadline.
func digestWaitWithBatch(now, last time.Time, pending []superviseSignal, p superviseTimings, batch time.Duration) (time.Duration, bool) {
	return digestWaitWithBatchEnabled(now, last, pending, p, batch, false)
}

func digestWaitWithBatchEnabled(now, last time.Time, pending []superviseSignal, p superviseTimings, batch time.Duration,
	digestEnabled bool) (time.Duration, bool) {
	if batch > 0 {
		last = time.Time{} // per-recipient deadlines replace the shared cooldown
	}
	return digestWaitWithUrgency(now, last, pending, p, digestEnabled)
}

// supervisionBatchDeferred reports whether g stays pending while another recipient or an immediate signal is delivered.
// The optional urgency verdict belongs to the enabled digest only; the legacy path uses custody class alone.
func supervisionBatchDeferred(g superviseSignal, now time.Time, digestEnabled bool) bool {
	atOnce := g.immediate()
	if digestEnabled {
		atOnce = g.digestAtOnce()
	}
	return !atOnce && g.batchUntil.After(now.Add(time.Second))
}

// Legacy callers share one recipient deadline. Both policies use the
// same release path, including the per-key checkpoint and retry guards.
func (s *Service) gateDigestBatches(order []string, groups map[string][]superviseSignal, now time.Time, interval, cooldown time.Duration) []string {
	return s.gateDigestBatchesForPolicy(context.Background(), order, groups, now, supervisionDigestPolicy{Batch: interval}, cooldown)
}

// rescheduleSupervision makes a settings write take effect without waiting for an old timer. Existing nonzero batch
// deadlines stay anchored; setting zero releases them through the legacy scheduler on the newly scheduled pass.
func (s *Service) rescheduleSupervision() {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) > 0 {
		s.scheduleDigestLocked(time.Now())
	}
}

// schedulePendingSupervision arms a batch stranded by an early screening return. Delivery failures already set a
// retry timer: preserve that backoff instead of making an old pending signal immediately due again.
func (s *Service) schedulePendingSupervision() {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer == nil && len(b.pending) > 0 {
		s.scheduleDigestLocked(time.Now())
	}
}

func (s *Service) setSupervisionBatchMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	before := supervisionBatchMinutesOf(s.settings(ctx))
	prepared, err := settings.PrepareSupervisionBatchMinutes[Settings](raw, before, s.lang(ctx),
		func() bool { return s.store() != nil }, s.updatePreparedSetting, s.settingsChanged,
		func(context.Context) { s.rescheduleSupervision() },
		func(v Settings) any { return v.SupervisionBatchMinutes },
		func(v *Settings, value int) error {
			v.SupervisionBatchMinutes = &value
			return nil
		})
	if err != nil {
		return nil, err
	}
	return s.preparedOwnChange(ctx, prepared), nil
}
