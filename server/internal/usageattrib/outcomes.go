package usageattrib

import "sort"

// NewRate builds a rate with a nil value at zero denominator.
func NewRate(num, den int) Rate {
	r := Rate{Numerator: num, Denominator: den}
	if den > 0 {
		v := float64(num) / float64(den)
		r.Value = &v
	}
	return r
}

// SummarizeRates computes the layered rates from task facts.
//
// Window grouping (contract §3 / plan §5): task-outcome rates and duration
// percentiles use only tasks whose durable FIRST delivery falls in the window
// (WindowDelivered). Tasks with window consumption but no in-window delivery
// stay in the open partition and never enter the rate denominators. Token and
// cache rates are consumption measures over EVERY attributed task in the
// window, so they reconcile to the full attributed token total and cost basis.
//
// First-pass: window-delivered tasks with a first acceptance conclusion.
// Rework: tasks with ≥1 quality rework over window-delivered tasks with a
// completed first acceptance. Upgrade resolution: handoffs with a known
// re-verification result. Cache hit: cache_read / (input + cache_write +
// cache_read), the same formula the usage docs and page use.
func SummarizeRates(tasks []TaskFacts) OutcomeRates {
	var firstConcluded, firstPass, firstAcceptedTotal int
	var reworked int
	var upgradesConcluded, upgradesPassed int
	var targeted, fulfilled, unknown int
	var cacheRead, cacheDenominator int64
	var durations []int64

	for _, t := range tasks {
		// Consumption/cost/cache denominator: every window-attributed task.
		cacheRead += t.Tokens.CacheRead
		cacheDenominator += t.Tokens.In + t.Tokens.CacheWrite + t.Tokens.CacheRead
		targeted += t.RouteTargeted
		fulfilled += t.RouteFulfilled
		unknown += t.RouteUnknown
		// Upgrade resolution is a per-handoff measure and is counted across all
		// tasks whose hand-offs have a known first re-verification; window
		// delivery grouping does not drop a concluded hand-off.
		upgradesConcluded += t.UpgradeConcluded
		upgradesPassed += t.UpgradeFirstPassed
		// Outcome rates and duration are grouped by in-window first delivery.
		if !t.WindowDelivered {
			continue
		}
		// A zero duration means created/delivery timestamps were missing, not a
		// measured zero-length task; exclude it from the percentile sample.
		if t.DurationSeconds > 0 {
			durations = append(durations, t.DurationSeconds)
		}
		if t.FirstAcceptanceExists && t.FirstPassed != nil {
			firstConcluded++
			firstAcceptedTotal++
			if *t.FirstPassed {
				firstPass++
			}
			if t.QualityReworks != nil && *t.QualityReworks > 0 {
				reworked++
			}
		}
	}

	durationCount := len(durations)
	var p50, p95 *int64
	if durationCount > 0 {
		v50 := Quantile(durations, 0.5)
		v95 := Quantile(durations, 0.95)
		p50, p95 = &v50, &v95
	}

	return OutcomeRates{
		FirstPassRate:         NewRate(firstPass, firstConcluded),
		ReworkRate:            NewRate(reworked, firstAcceptedTotal),
		UpgradeResolutionRate: NewRate(upgradesPassed, upgradesConcluded),
		RouteFulfillmentRate:  NewRate(fulfilled, targeted),
		CacheHitRate:          NewRate(int(cacheRead), int(cacheDenominator)),
		DurationP50:           p50,
		DurationP95:           p95,
		DurationCount:         durationCount,
		RouteUnknownRequests:  unknown,
	}
}

// MissingRates aggregates per-field missing counts against the expected
// population for each field. Expected is supplied by the adapter because the
// denominator differs per field (e.g. cost expected on every priced request).
func MissingRates(expected map[string]int, missing MissingFields) []MissingRate {
	vals := map[string]int{
		"served_model":   missing.ServedModel,
		"served_effort":  missing.ServedEffort,
		"classification": missing.Classification,
		"acceptance":     missing.Acceptance,
		"parent_link":    missing.ParentLink,
		"cache":          missing.Cache,
		"cost":           missing.Cost,
	}
	order := []string{"served_model", "served_effort", "classification", "acceptance", "parent_link", "cache", "cost"}
	out := make([]MissingRate, 0, len(order))
	for _, f := range order {
		m := vals[f]
		e := expected[f]
		var r *float64
		if e > 0 {
			v := float64(m) / float64(e)
			r = &v
		}
		out = append(out, MissingRate{Field: f, Expected: e, Missing: m, Rate: r})
	}
	return out
}

// Quantile returns the q-th percentile (q in 0..1) of durations using nearest
// rank. Empty input yields 0. Durations are seconds.
func Quantile(values []int64, q float64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := make([]int64, len(values))
	copy(sorted, values)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	if q <= 0 {
		return sorted[0]
	}
	if q >= 1 {
		return sorted[len(sorted)-1]
	}
	rank := int(q*float64(len(sorted)-1) + 0.5)
	if rank >= len(sorted) {
		rank = len(sorted) - 1
	}
	return sorted[rank]
}
