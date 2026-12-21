package autopull

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Generic platform-idle detection. It deliberately fails closed: a missing,
// stale, reset or changed quota source, an unreadable usage ledger, or an
// incomplete observation window can never prove that consumption is idle.
const (
	IdleUsageWindow       = time.Hour
	IdleUsageMinSpan      = 50 * time.Minute
	IdleQuotaFresh        = 30 * time.Minute
	IdleQuotaDeltaPercent = 0.05
	IdleCheckInterval     = 10 * time.Minute
	IdleDebounce          = 15 * time.Minute
	IdleCooldown          = 2 * time.Hour
	IdleMaxTaskPreviews   = 3
)

type idleQuotaKey struct {
	account, provider, label, model string
	minutes                         int
	resetsUnix                      int64
}

type idleQuotaSample struct {
	at     time.Time
	values map[idleQuotaKey]float64
}

// idleQuotaValues accepts the whole fleet only when every account carries a
// fresh rate-limit window. Balance-only or failed accounts are unknown: their
// consumption cannot be ruled out.
func idleQuotaValues(accounts []proto.UsageAccount, now time.Time) (map[idleQuotaKey]float64, string) {
	if len(accounts) == 0 {
		return nil, "quota_missing"
	}
	values := make(map[idleQuotaKey]float64)
	for _, a := range accounts {
		if a.Problem != "" || a.Stale || a.SampledAt.IsZero() || now.Sub(a.SampledAt) > IdleQuotaFresh ||
			a.StaleAt != nil && !now.Before(*a.StaleAt) || len(a.Windows) == 0 {
			return nil, "quota_stale_or_incomplete"
		}
		for _, w := range a.Windows {
			var reset int64
			if w.ResetsAt != nil {
				reset = w.ResetsAt.Unix()
			}
			k := idleQuotaKey{account: a.ID, provider: a.Provider, label: w.Label, model: w.Model,
				minutes: w.WindowMinutes, resetsUnix: reset}
			values[k] = w.UsedPercent
		}
	}
	if len(values) == 0 {
		return nil, "quota_missing"
	}
	return values, ""
}

// ObserveIdleUsage records one fresh quota observation and classifies the
// recent window. requests and tokens are totals from a settled ledger window;
// ledgerOK false makes the whole observation unknown. Active use always wins.
func (b *Book) ObserveIdleUsage(now time.Time, accounts []proto.UsageAccount, ledgerOK bool, requests, tokens int64) (bool, string) {
	values, quotaReason := idleQuotaValues(accounts, now)

	b.mu.Lock()
	defer b.mu.Unlock()
	if quotaReason != "" {
		b.idleQuota = nil
		b.idleFirstEligible = time.Time{}
		return false, quotaReason
	}
	if !ledgerOK {
		b.idleFirstEligible = time.Time{}
		return false, "usage_ledger_unavailable"
	}
	if requests > 0 || tokens > 0 {
		b.appendIdleQuotaLocked(now, values)
		b.idleFirstEligible = time.Time{}
		return false, "recent_consumption"
	}
	b.appendIdleQuotaLocked(now, values)

	// The regular sweep can delay a fixed-phase tick by one tick timeout.
	// Allow that much extra history without shortening the minimum span.
	cutoff := now.Add(-IdleUsageWindow - TickTimeout)
	oldest := -1
	for i, sample := range b.idleQuota {
		if sample.at.Before(cutoff) {
			continue
		}
		if now.Sub(sample.at) >= IdleUsageMinSpan {
			oldest = i
			break
		}
	}
	if oldest < 0 || len(b.idleQuota) < 3 {
		return false, "usage_window_warming"
	}
	first := b.idleQuota[oldest]
	last := b.idleQuota[len(b.idleQuota)-1]
	if len(first.values) != len(last.values) {
		b.idleQuota = nil
		return false, "quota_window_changed"
	}
	maxDelta := 0.0
	for k, before := range first.values {
		after, ok := last.values[k]
		if !ok {
			b.idleQuota = nil
			return false, "quota_window_changed"
		}
		if after+IdleQuotaDeltaPercent < before {
			// A reset or replacement makes the two percentages incomparable.
			b.idleQuota = nil
			return false, "quota_window_reset"
		}
		if delta := after - before; delta > maxDelta {
			maxDelta = delta
		}
	}
	if maxDelta > IdleQuotaDeltaPercent {
		b.idleFirstEligible = time.Time{}
		return false, "quota_consumption"
	}
	return true, "near_zero"
}

func (b *Book) appendIdleQuotaLocked(now time.Time, values map[idleQuotaKey]float64) {
	if len(b.idleQuota) > 0 && !now.After(b.idleQuota[len(b.idleQuota)-1].at) {
		b.idleQuota[len(b.idleQuota)-1] = idleQuotaSample{at: now, values: values}
	} else {
		b.idleQuota = append(b.idleQuota, idleQuotaSample{at: now, values: values})
	}
	cutoff := now.Add(-IdleUsageWindow - IdleCheckInterval)
	first := 0
	for first < len(b.idleQuota) && b.idleQuota[first].at.Before(cutoff) {
		first++
	}
	if first > 0 {
		b.idleQuota = slices.Clone(b.idleQuota[first:])
	}
}

// IdleDue throttles expensive fleet and readiness reads.
func (b *Book) IdleDue(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.idleLastCheck.IsZero() && now.Sub(b.idleLastCheck) < IdleCheckInterval-TickTimeout {
		return false
	}
	b.idleLastCheck = now
	return true
}

// IdleGate applies debounce and a global wake cooldown after the three platform
// preconditions have been evaluated. Only confirmed delivery commits cooldown.
func (b *Book) IdleGate(now time.Time, ready int, slots bool, nearZero bool) (bool, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !nearZero {
		b.idleFirstEligible = time.Time{}
		return false, "consumption_not_idle"
	}
	if ready == 0 {
		b.idleFirstEligible = time.Time{}
		return false, "no_ready_task"
	}
	if !slots {
		b.idleFirstEligible = time.Time{}
		return false, "no_compute_slot"
	}
	if !b.idle.LastWakeAt.IsZero() && now.Sub(b.idle.LastWakeAt) < IdleCooldown {
		return false, "cooldown"
	}
	if b.idleFirstEligible.IsZero() {
		b.idleFirstEligible = now
	}
	if now.Sub(b.idleFirstEligible) < IdleDebounce {
		return false, "debounce"
	}
	return true, "wake"
}

// IdleOnceID is stable for one supervisor's same ready-task generation within a cooldown bucket, so a
// retry or manager handover cannot send the same idle wake again.
func IdleOnceID(supervisor string, taskKeys []string, now time.Time) string {
	keys := slices.Clone(taskKeys)
	slices.Sort(keys)
	sum := sha256.New()
	_, _ = fmt.Fprintf(sum, "idle-capacity|%s|%d|", supervisor, now.UTC().Unix()/int64(IdleCooldown.Seconds()))
	for _, key := range keys {
		_, _ = fmt.Fprintf(sum, "%s,", key)
	}
	return "idle-capacity:" + hex.EncodeToString(sum.Sum(nil))[:20]
}

// FormatIdleWakeText builds one internal, supervisor-directed prompt. It never
// broadcasts to a direction list and contains no quota account metadata.
func FormatIdleWakeText(ready []TodoPreview, freeMachines int) string {
	shown := ready
	extra := 0
	if len(shown) > IdleMaxTaskPreviews {
		extra = len(shown) - IdleMaxTaskPreviews
		shown = shown[:IdleMaxTaskPreviews]
	}
	var b strings.Builder
	b.WriteString("Persona platform-idle check (not a user message).\n")
	fmt.Fprintf(&b, "Recent model consumption is near zero, a verified compute slot is free, and %d ready task(s) have their prerequisites satisfied.", len(ready))
	if freeMachines > 0 {
		fmt.Fprintf(&b, " Capacity was verified on %d reachable computer(s).", freeMachines)
	}
	b.WriteString("\nReview these tasks and start the appropriate one only if it is still unstarted and no other agent has taken it:")
	for _, p := range shown {
		fmt.Fprintf(&b, "\n- %s: %s", SafeID(p.id), SafeText(p.title, 160))
	}
	if extra > 0 {
		fmt.Fprintf(&b, "\n- %d additional ready task(s) are in the task list.", extra)
	}
	b.WriteString("\nDo not send a group announcement or create duplicate work; handle this in the owning supervisor conversation.")
	return b.String()
}
