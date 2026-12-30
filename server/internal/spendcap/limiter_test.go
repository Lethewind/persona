package spendcap_test

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
)

func floatPtr(v float64) *float64 { return &v }
func int64Ptr(v int64) *int64     { return &v }

func TestValidatePolicy(t *testing.T) {
	t.Parallel()

	t.Run("disabled default normalizes empty action to stop", func(t *testing.T) {
		got, err := spendcap.ValidatePolicy(assistantwire.SpendingCapPolicy{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Action != assistantwire.SpendingCapActionStop {
			t.Fatalf("action = %q, want %q", got.Action, assistantwire.SpendingCapActionStop)
		}
	})

	t.Run("enabled without any positive limit is rejected", func(t *testing.T) {
		_, err := spendcap.ValidatePolicy(assistantwire.SpendingCapPolicy{
			Enabled: true,
			Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(0)},
		})
		if err == nil {
			t.Fatal("expected error for enabled policy with no positive limits")
		}
	})

	t.Run("invalid action is rejected", func(t *testing.T) {
		_, err := spendcap.ValidatePolicy(assistantwire.SpendingCapPolicy{
			Enabled: true,
			Action:  "ignore",
			Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(10)},
		})
		if err == nil {
			t.Fatal("expected error for unknown action")
		}
	})

	t.Run("negative and non-finite limits are rejected", func(t *testing.T) {
		cases := []assistantwire.SpendingCapPolicy{
			{Enabled: true, Daily: assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(-1)}},
			{Enabled: true, Daily: assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(math.NaN())}},
			{Enabled: true, Monthly: assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(math.Inf(1))}},
			{Enabled: true, Daily: assistantwire.SpendingCapWindowConfig{MaxTokens: int64Ptr(-5)}},
			{Enabled: true, Monthly: assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(-1)}},
		}
		for i, tc := range cases {
			if _, err := spendcap.ValidatePolicy(tc); err == nil {
				t.Errorf("case %d: expected error", i)
			}
		}
	})

	t.Run("zero pointers normalize to nil", func(t *testing.T) {
		got, err := spendcap.ValidatePolicy(assistantwire.SpendingCapPolicy{
			Enabled: true,
			Action:  assistantwire.SpendingCapActionAskOwner,
			Daily: assistantwire.SpendingCapWindowConfig{
				MaxCostUSD: floatPtr(0),
				MaxTokens:  int64Ptr(0),
				MaxCalls:   int64Ptr(5),
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Daily.MaxCostUSD != nil || got.Daily.MaxTokens != nil || got.Daily.MaxCalls == nil || *got.Daily.MaxCalls != 5 {
			t.Fatalf("unexpected normalized daily config: %+v", got.Daily)
		}
	})
}

func TestEstimateCostUSD(t *testing.T) {
	t.Parallel()

	if got := spendcap.EstimateCostUSD(nil, 1_000_000, 1_000_000, 0, 0, 0); got != 0 {
		t.Fatalf("nil price cost = %v, want 0", got)
	}
	cr := 0.30
	cw := 3.75
	cw1h := 6.00
	price := &proto.ModelPrice{
		Input:        3.00,
		Output:       15.00,
		CacheRead:    &cr,
		CacheWrite:   &cw,
		CacheWrite1h: &cw1h,
	}
	// 500k input ($1.50) + 100k output ($1.50) + 1M cache_read ($0.30)
	// + 200k 5m cache_write ($0.75) + 100k 1h cache_write ($0.60) = $4.65
	got := spendcap.EstimateCostUSD(price, 500_000, 100_000, 1_000_000, 300_000, 100_000)
	if math.Abs(got-4.65) > 1e-9 {
		t.Fatalf("EstimateCostUSD = %.6f, want 4.65", got)
	}
}

func TestP0ExemptionAndActionModes(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	var notices []assistantwire.SpendingCapNotice
	lim := spendcap.New(
		spendcap.WithClock(func() time.Time { return now }),
		spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
			notices = append(notices, n)
		}),
		spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
			Enabled:  true,
			Action:   assistantwire.SpendingCapActionStop,
			ExemptP0: true,
			Daily:    assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(1)},
		}),
	)

	ctx := spendcap.WithCaller(context.Background(), assistantwire.SpendingCapCallerBackground, "purpose:inbox.triage")
	finish, err := lim.BeginModelCall(ctx, "gpt-5", "model_api")
	if err != nil {
		t.Fatalf("first call unexpectedly blocked: %v", err)
	}
	finish("gpt-5", aiwire.Usage{InputTokens: 100, OutputTokens: 50}, true, false)

	// Normal caller is now blocked; owner was already notified once on the threshold crossing.
	if _, err := lim.BeginModelCall(ctx, "gpt-5", "model_api"); !spendcap.IsExceeded(err) {
		t.Fatalf("second normal call err = %v, want ExceededError", err)
	}
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1", len(notices))
	}

	// P0 caller bypasses blocking when ExemptP0 is true, and is still counted in totals.
	p0Ctx := spendcap.WithPriority(ctx, assistantwire.SpendingCapPriorityP0)
	finishP0, err := lim.BeginModelCall(p0Ctx, "gpt-5", "model_api")
	if err != nil {
		t.Fatalf("P0 call unexpectedly blocked: %v", err)
	}
	finishP0("gpt-5", aiwire.Usage{InputTokens: 20, OutputTokens: 10}, true, false)
	if snap := lim.Snapshot(); snap.Daily.Calls != 2 || snap.Daily.TotalTokens != 180 {
		t.Fatalf("unexpected P0-accounted snapshot: %+v", snap.Daily)
	}

	// warn_only mode allows normal callers while still notifying at most once per window.
	if err := lim.SetPolicy(assistantwire.SpendingCapPolicy{
		Enabled: true,
		Action:  assistantwire.SpendingCapActionWarnOnly,
		Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(1)},
	}); err != nil {
		t.Fatalf("SetPolicy warn_only: %v", err)
	}
	finishWarn, err := lim.BeginModelCall(ctx, "gpt-5", "model_api")
	if err != nil {
		t.Fatalf("warn_only call unexpectedly blocked: %v", err)
	}
	finishWarn("gpt-5", aiwire.Usage{InputTokens: 10, OutputTokens: 5}, true, false)
	if len(notices) != 1 {
		t.Fatalf("warn_only should not duplicate owner notice in same window: got %d", len(notices))
	}

	// ask_owner mode reports Action == ask_owner on the ExceededError.
	if err := lim.SetPolicy(assistantwire.SpendingCapPolicy{
		Enabled: true,
		Action:  assistantwire.SpendingCapActionAskOwner,
		Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(1)},
	}); err != nil {
		t.Fatalf("SetPolicy ask_owner: %v", err)
	}
	_, err = lim.BeginModelCall(ctx, "gpt-5", "model_api")
	se, ok := spendcap.AsExceeded(err)
	if !ok {
		t.Fatalf("ask_owner err = %v, want *ExceededError", err)
	}
	if se.Action() != assistantwire.SpendingCapActionAskOwner {
		t.Fatalf("action = %q, want %q", se.Action(), assistantwire.SpendingCapActionAskOwner)
	}
	if re := se.RPCError(); re.Code != assistantwire.CodeSpendingCapExceeded {
		t.Fatalf("rpc code = %q, want %q", re.Code, assistantwire.CodeSpendingCapExceeded)
	}

	// Raising the limit clears breached without erasing recorded usage.
	if err := lim.SetPolicy(assistantwire.SpendingCapPolicy{
		Enabled: true,
		Action:  assistantwire.SpendingCapActionStop,
		Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(10)},
	}); err != nil {
		t.Fatalf("SetPolicy raise: %v", err)
	}
	snap := lim.Snapshot()
	if snap.Daily.Breached || snap.Daily.Calls != 3 {
		t.Fatalf("after raising limit: breached=%v calls=%d, want false / 3", snap.Daily.Breached, snap.Daily.Calls)
	}
}

type memSettingsStore struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (m *memSettingsStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, ok := m.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memSettingsStore) PutSetting(_ context.Context, key string, v any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.data[key] = raw
	return nil
}

func TestHTTPRoutesAndPersistence(t *testing.T) {
	t.Parallel()

	st := &memSettingsStore{}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }))

	mux := http.NewServeMux()
	full := true
	spendcap.Routes(
		func(pattern string, h http.HandlerFunc) { mux.HandleFunc(pattern, h) },
		func() spendcap.Store { return st },
		lim,
		func(*http.Request) bool { return full },
		func(*http.Request) i18n.Lang { return i18n.En },
	)

	// Non-full access is forbidden.
	full = false
	req := httptest.NewRequest(http.MethodGet, "/api/v1/settings/spending-cap", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-full GET status = %d, want 403", rec.Code)
	}

	// Full access PUT validates and persists policy.
	full = true
	badBody := `{"enabled":true}`
	req = httptest.NewRequest(http.MethodPut, "/api/v1/settings/spending-cap", strings.NewReader(badBody))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid PUT status = %d, want 400", rec.Code)
	}

	goodBody := `{"enabled":true,"action":"stop","exempt_p0":true,"daily":{"max_cost_usd":2.5,"max_calls":5},"monthly":{"max_cost_usd":50}}`
	req = httptest.NewRequest(http.MethodPut, "/api/v1/settings/spending-cap", strings.NewReader(goodBody))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid PUT status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var snap assistantwire.SpendingCapSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode PUT response: %v", err)
	}
	if !snap.Policy.Enabled || !snap.Policy.ExemptP0 || snap.Policy.Daily.MaxCalls == nil || *snap.Policy.Daily.MaxCalls != 5 {
		t.Fatalf("unexpected PUT snapshot policy: %+v", snap.Policy)
	}

	// Reload into a brand-new Limiter from store verifies persistence contract.
	reloaded := spendcap.New(spendcap.WithClock(func() time.Time { return now }))
	if err := spendcap.LoadPolicy(context.Background(), st, reloaded); err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	if rp := reloaded.Policy(); !rp.Enabled || rp.Daily.MaxCostUSD == nil || *rp.Daily.MaxCostUSD != 2.5 {
		t.Fatalf("reloaded policy = %+v", rp)
	}

	// Record a call, then POST /reset clears counters.
	lim.RecordModelCall(context.Background(), "gpt-5", "model_api", aiwire.Usage{InputTokens: 400, OutputTokens: 100}, false)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/settings/spending-cap/reset", bytes.NewBufferString(`{"window":"daily"}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST reset status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode reset response: %v", err)
	}
	if snap.Daily.Calls != 0 || snap.Daily.TotalTokens != 0 {
		t.Fatalf("daily counters not reset: %+v", snap.Daily)
	}
	if snap.Monthly.Calls != 1 {
		t.Fatalf("monthly counters should remain intact on daily reset: %+v", snap.Monthly)
	}
}

func TestMidnightSpringForwardDailyWindowDoesNotResetEarly(t *testing.T) {
	t.Parallel()

	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatalf("load America/Havana: %v", err)
	}
	// In America/Havana, 2026-03-08 springs forward at 00:00 (-05:00) -> 01:00 (-04:00).
	mar7Start := time.Date(2026, 3, 7, 0, 0, 0, 0, havana)
	mar8Start := time.Date(2026, 3, 8, 1, 0, 0, 0, havana)
	mar9Start := time.Date(2026, 3, 9, 0, 0, 0, 0, havana)

	t.Run("eve_23h_hour_keeps_daily_cap_enforced", func(t *testing.T) {
		now := time.Date(2026, 3, 7, 23, 15, 0, 0, havana)
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithLocation(func() *time.Location { return havana }),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(2)},
			}),
		)
		for i := range 2 {
			if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err != nil {
				t.Fatalf("call %d unexpectedly blocked: %v", i+1, err)
			}
			now = now.Add(10 * time.Minute)
		}
		err := lim.AdmitAgentRun(context.Background(), "m1", "test")
		if err == nil {
			t.Fatalf("3rd call at %s should have been blocked (snap=%+v)", now, lim.Snapshot().Daily)
		}
		snap := lim.Snapshot().Daily
		if !snap.PeriodStart.Equal(mar7Start) || !snap.ResetsAt.Equal(mar8Start) {
			t.Fatalf("eve bounds = [%s, %s), want [%s, %s)", snap.PeriodStart, snap.ResetsAt, mar7Start, mar8Start)
		}
		if snap.Calls != 2 {
			t.Fatalf("eve calls = %d, want 2", snap.Calls)
		}

		// Crossing into 2026-03-08 01:00 -04:00 rolls over cleanly.
		now = mar8Start
		if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err != nil {
			t.Fatalf("first call after midnight spring-forward unexpectedly blocked: %v", err)
		}
		snap = lim.Snapshot().Daily
		if !snap.PeriodStart.Equal(mar8Start) || !snap.ResetsAt.Equal(mar9Start) || snap.Calls != 1 {
			t.Fatalf("post-rollover daily = %+v, want [%s, %s) calls=1", snap, mar8Start, mar9Start)
		}
	})

	t.Run("spring_forward_day_23h_hour_keeps_daily_cap_and_breaker_aligned", func(t *testing.T) {
		now := time.Date(2026, 3, 8, 12, 0, 0, 0, havana)
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithLocation(func() *time.Location { return havana }),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(2)},
			}),
		)
		if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err != nil {
			t.Fatalf("midday call blocked: %v", err)
		}
		now = time.Date(2026, 3, 8, 23, 15, 0, 0, havana)
		if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err != nil {
			t.Fatalf("23:15 call blocked: %v", err)
		}
		now = time.Date(2026, 3, 8, 23, 45, 0, 0, havana)
		if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err == nil {
			t.Fatalf("3rd call at %s should have been blocked (snap=%+v)", now, lim.Snapshot().Daily)
		}
		snap := lim.Snapshot().Daily
		if !snap.PeriodStart.Equal(mar8Start) || !snap.ResetsAt.Equal(mar9Start) || snap.Calls != 2 {
			t.Fatalf("spring-forward day daily = %+v, want [%s, %s) calls=2", snap, mar8Start, mar9Start)
		}
		if bs := lim.BreakerSnapshots(now); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
			t.Fatalf("breaker at %s = %+v, want open", now, bs)
		}
		if bs := lim.BreakerSnapshots(mar9Start); len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
			t.Fatalf("breaker at %s = %+v, want closed", mar9Start, bs)
		}
	})
}

func TestLimiterEastOfUTCRepeatedMidnightRolloverAndBreaker(t *testing.T) {
	t.Parallel()

	amman, err := time.LoadLocation("Asia/Amman")
	if err != nil {
		t.Fatalf("load Asia/Amman: %v", err)
	}
	// Asia/Amman falls back on 2021-10-29 at 01:00 (+03:00 EEST) -> 00:00 (+02:00 EET).
	// First 2021-10-29 00:00 is 2021-10-28 21:00:00 UTC; next day 2021-10-30 00:00 is 2021-10-29 22:00:00 UTC (25h window).
	now := time.Date(2021, 10, 28, 20, 59, 0, 0, time.UTC)
	lim := spendcap.New(
		spendcap.WithClock(func() time.Time { return now }),
		spendcap.WithLocation(func() *time.Location { return amman }),
		spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
			Enabled: true,
			Action:  assistantwire.SpendingCapActionStop,
			Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(1)},
		}),
	)

	ctx := context.Background()
	finish1, err := lim.BeginModelCall(ctx, "gpt-5", "model_api")
	if err != nil {
		t.Fatalf("2021-10-28 23:59 EEST call unexpectedly blocked: %v", err)
	}
	finish1("gpt-5", aiwire.Usage{InputTokens: 10, OutputTokens: 5}, true, false)
	if _, err := lim.BeginModelCall(ctx, "gpt-5", "model_api"); !spendcap.IsExceeded(err) {
		t.Fatalf("second call on 2021-10-28 err = %v, want ExceededError", err)
	}

	// Advance 2 minutes into the first pass of 2021-10-29 00:01:00 +03:00 EEST (21:01:00 UTC).
	now = time.Date(2021, 10, 28, 21, 1, 0, 0, time.UTC)
	finish2, err := lim.BeginModelCall(ctx, "gpt-5", "model_api")
	if err != nil {
		t.Fatalf("2021-10-29 00:01 EEST call unexpectedly blocked (failed rollover): %v", err)
	}

	wantStart := time.Date(2021, 10, 28, 21, 0, 0, 0, time.UTC)
	wantReset := time.Date(2021, 10, 29, 22, 0, 0, 0, time.UTC)
	snap := lim.Snapshot().Daily
	if !snap.PeriodStart.Equal(wantStart) || !snap.ResetsAt.Equal(wantReset) || snap.ResetsAt.Sub(snap.PeriodStart) != 25*time.Hour {
		t.Fatalf("2021-10-29 daily bounds = [%s, %s) (%s), want [%s, %s) (25h)",
			snap.PeriodStart.UTC(), snap.ResetsAt.UTC(), snap.ResetsAt.Sub(snap.PeriodStart), wantStart, wantReset)
	}

	// Breach the 2021-10-29 cap during the first 00:xx EEST pass (21:05:00 UTC) and check breaker at 21:06:00 UTC.
	now = time.Date(2021, 10, 28, 21, 5, 0, 0, time.UTC)
	finish2("gpt-5", aiwire.Usage{InputTokens: 10, OutputTokens: 5}, true, false)
	if _, err := lim.BeginModelCall(ctx, "gpt-5", "model_api"); !spendcap.IsExceeded(err) {
		t.Fatalf("post-breach call at 00:05 EEST err = %v, want ExceededError", err)
	}

	checkAt := time.Date(2021, 10, 28, 21, 6, 0, 0, time.UTC)
	bs := lim.BreakerSnapshots(checkAt)
	if len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
		t.Fatalf("BreakerSnapshots(%s) = %+v, want single StateOpen", checkAt, bs)
	}
}

func TestRepeatedMidnightAtMonthStart(t *testing.T) {
	t.Parallel()

	loc, err := time.LoadLocation("Asia/Gaza")
	if err != nil {
		t.Fatal(err)
	}
	// October 2004 began twice at 00:00, first at UTC+3, then at UTC+2.
	start := time.Date(2004, 9, 30, 21, 0, 0, 0, time.UTC)
	end := time.Date(2004, 10, 31, 22, 0, 0, 0, time.UTC)
	now := start.Add(-time.Minute)
	lim := spendcap.New(
		spendcap.WithClock(func() time.Time { return now }),
		spendcap.WithLocation(func() *time.Location { return loc }),
	)
	if got := lim.Snapshot().Monthly.ResetsAt; !got.Equal(start) {
		t.Errorf("September resets at %s, want %s", got, start)
	}
	for _, elapsed := range []time.Duration{time.Minute, time.Hour + time.Minute} {
		now = start.Add(elapsed)
		snap := lim.Snapshot().Monthly
		if !snap.PeriodStart.Equal(start) || !snap.ResetsAt.Equal(end) {
			t.Errorf("at %s got [%s, %s), want [%s, %s)", now, snap.PeriodStart, snap.ResetsAt, start, end)
		}
	}
}

func TestMidnightSpringForwardMonthlyWindowDoesNotResetEarly(t *testing.T) {
	t.Parallel()

	asuncion, err := time.LoadLocation("America/Asuncion")
	if err != nil {
		t.Fatalf("load America/Asuncion: %v", err)
	}
	// In America/Asuncion, 2023-10-01 (the 1st of October) springs forward at 00:00 (-04:00) -> 01:00 (-03:00).
	sepStart := time.Date(2023, 9, 1, 0, 0, 0, 0, asuncion)
	octStart := time.Date(2023, 10, 1, 1, 0, 0, 0, asuncion)
	novStart := time.Date(2023, 11, 1, 0, 0, 0, 0, asuncion)

	t.Run("september_last_hour_keeps_monthly_cap_enforced", func(t *testing.T) {
		now := time.Date(2023, 9, 30, 23, 15, 0, 0, asuncion)
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithLocation(func() *time.Location { return asuncion }),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Monthly: assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(2)},
			}),
		)
		for range 2 {
			if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err != nil {
				t.Fatalf("unexpected block: %v", err)
			}
			now = now.Add(15 * time.Minute)
		}
		if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err == nil {
			t.Fatalf("3rd call at %s should have been blocked (snap=%+v)", now, lim.Snapshot().Monthly)
		}
		snap := lim.Snapshot().Monthly
		if !snap.PeriodStart.Equal(sepStart) || !snap.ResetsAt.Equal(octStart) {
			t.Fatalf("sep bounds = [%s, %s), want [%s, %s)", snap.PeriodStart, snap.ResetsAt, sepStart, octStart)
		}
	})

	t.Run("october_final_25h_keeps_monthly_cap_enforced", func(t *testing.T) {
		now := time.Date(2023, 10, 15, 12, 0, 0, 0, asuncion)
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithLocation(func() *time.Location { return asuncion }),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Monthly: assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(2)},
			}),
		)
		if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err != nil {
			t.Fatalf("mid-oct call blocked: %v", err)
		}
		now = time.Date(2023, 10, 30, 23, 30, 0, 0, asuncion)
		if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err != nil {
			t.Fatalf("oct 30 23:30 call blocked: %v", err)
		}
		now = time.Date(2023, 10, 31, 23, 45, 0, 0, asuncion)
		if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err == nil {
			t.Fatalf("3rd call on Oct 31 23:45 should have been blocked (snap=%+v)", lim.Snapshot().Monthly)
		}
		snap := lim.Snapshot().Monthly
		if !snap.PeriodStart.Equal(octStart) || !snap.ResetsAt.Equal(novStart) || snap.Calls != 2 {
			t.Fatalf("oct monthly = %+v, want [%s, %s) calls=2", snap, octStart, novStart)
		}
	})
}

func TestMidnightFallBackAndSkippedDayWindows(t *testing.T) {
	t.Parallel()

	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatalf("load America/Havana: %v", err)
	}
	// America/Havana falls back on 2026-11-01 at 01:00 (-04:00) -> 00:00 (-05:00), so 00:00..00:59 repeats.
	// First 00:30 is 04:30 UTC (-04:00); second 00:30 is 05:30 UTC (-05:00).
	first0030 := time.Date(2026, 11, 1, 4, 30, 0, 0, time.UTC).In(havana)
	second0030 := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC).In(havana)
	nov1Start := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC).In(havana)
	nov2Start := time.Date(2026, 11, 2, 0, 0, 0, 0, havana)

	now := first0030
	lim := spendcap.New(
		spendcap.WithClock(func() time.Time { return now }),
		spendcap.WithLocation(func() *time.Location { return havana }),
		spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
			Enabled: true,
			Action:  assistantwire.SpendingCapActionStop,
			Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(2)},
		}),
	)
	if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err != nil {
		t.Fatalf("first 00:30 call blocked: %v", err)
	}
	now = second0030
	if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err != nil {
		t.Fatalf("second 00:30 call blocked: %v", err)
	}
	if err := lim.AdmitAgentRun(context.Background(), "m1", "test"); err == nil {
		t.Fatalf("3rd call during repeated midnight hour should be blocked")
	}
	snap := lim.Snapshot().Daily
	if !snap.PeriodStart.Equal(nov1Start) || !snap.ResetsAt.Equal(nov2Start) {
		t.Fatalf("fall-back bounds = [%s, %s), want [%s, %s)", snap.PeriodStart, snap.ResetsAt, nov1Start, nov2Start)
	}

	// Pacific/Apia skipped the entire calendar date 2011-12-30 when jumping across the International Date Line.
	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatalf("load Pacific/Apia: %v", err)
	}
	dec29 := time.Date(2011, 12, 29, 23, 30, 0, 0, apia)
	dec31Start := time.Date(2011, 12, 31, 0, 0, 0, 0, apia)
	apiaLim := spendcap.New(
		spendcap.WithClock(func() time.Time { return dec29 }),
		spendcap.WithLocation(func() *time.Location { return apia }),
	)
	apiaSnap := apiaLim.Snapshot().Daily
	if apiaSnap.PeriodStart.After(dec29) || !dec29.Before(apiaSnap.ResetsAt) || !apiaSnap.ResetsAt.Equal(dec31Start) {
		t.Fatalf("Pacific/Apia 2011-12-29 bounds = [%s, %s), want ResetsAt=%s", apiaSnap.PeriodStart, apiaSnap.ResetsAt, dec31Start)
	}
}

func TestLimiterFloat64PrecisionReachesExactUSDAndSafetyCaps(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	fixedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	t.Run("10_calls_of_0.01_reach_0.10_cap", func(t *testing.T) {
		var notices []assistantwire.SpendingCapNotice
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return fixedNow }),
			spendcap.WithPricer(func(string) *proto.ModelPrice {
				return &proto.ModelPrice{Input: 1.00}
			}),
			spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
				notices = append(notices, n)
			}),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Daily:   assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(0.10)},
			}),
		)

		for i := range 10 {
			finish, err := lim.BeginModelCall(ctx, "m", "model_api")
			if err != nil {
				t.Fatalf("call %d unexpectedly blocked: %v", i+1, err)
			}
			finish("m", aiwire.Usage{InputTokens: 10_000}, true, false)
		}
		if len(notices) != 1 {
			t.Fatalf("notices after 10 calls = %d, want 1", len(notices))
		}
		if _, err := lim.BeginModelCall(ctx, "m", "model_api"); err == nil {
			t.Fatal("11th call should have been rejected")
		} else if se, ok := spendcap.AsExceeded(err); !ok || se.Metric() != assistantwire.SpendingCapMetricCostUSD {
			t.Fatalf("11th call err = %v, want ExceededError metric=%s", err, assistantwire.SpendingCapMetricCostUSD)
		}
		if bs := lim.BreakerSnapshots(fixedNow); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
			t.Fatalf("BreakerSnapshots = %+v, want single StateOpen", bs)
		}
	})

	t.Run("500_calls_of_0.015_reach_7.50_cap", func(t *testing.T) {
		var notices []assistantwire.SpendingCapNotice
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return fixedNow }),
			spendcap.WithPricer(func(string) *proto.ModelPrice {
				return &proto.ModelPrice{Output: 15.00}
			}),
			spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
				notices = append(notices, n)
			}),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Daily:   assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(7.50)},
			}),
		)

		for i := range 500 {
			finish, err := lim.BeginModelCall(ctx, "m", "model_api")
			if err != nil {
				t.Fatalf("call %d unexpectedly blocked: %v", i+1, err)
			}
			finish("m", aiwire.Usage{OutputTokens: 1_000}, true, false)
		}
		if len(notices) != 1 {
			t.Fatalf("notices after 500 calls = %d, want 1", len(notices))
		}
		if _, err := lim.BeginModelCall(ctx, "m", "model_api"); err == nil {
			t.Fatal("501st call should have been rejected")
		} else if se, ok := spendcap.AsExceeded(err); !ok || se.Metric() != assistantwire.SpendingCapMetricCostUSD {
			t.Fatalf("501st call err = %v, want ExceededError metric=%s", err, assistantwire.SpendingCapMetricCostUSD)
		}
	})

	t.Run("11_calls_of_0.015_reach_0.165_cap", func(t *testing.T) {
		var notices []assistantwire.SpendingCapNotice
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return fixedNow }),
			spendcap.WithPricer(func(string) *proto.ModelPrice {
				return &proto.ModelPrice{Output: 15.00}
			}),
			spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
				notices = append(notices, n)
			}),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Daily:   assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(0.165)},
			}),
		)

		for i := range 11 {
			finish, err := lim.BeginModelCall(ctx, "m", "model_api")
			if err != nil {
				t.Fatalf("call %d unexpectedly blocked: %v", i+1, err)
			}
			finish("m", aiwire.Usage{OutputTokens: 1_000}, true, false)
		}
		if len(notices) != 1 {
			t.Fatalf("notices after 11 calls = %d, want 1", len(notices))
		}
		if _, err := lim.BeginModelCall(ctx, "m", "model_api"); err == nil {
			t.Fatal("12th call should have been rejected")
		} else if se, ok := spendcap.AsExceeded(err); !ok || se.Metric() != assistantwire.SpendingCapMetricCostUSD {
			t.Fatalf("12th call err = %v, want ExceededError metric=%s", err, assistantwire.SpendingCapMetricCostUSD)
		}
	})

	t.Run("safety_fallback_enforce_10_calls_of_0.01_reach_0.10_cap", func(t *testing.T) {
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return fixedNow }),
			spendcap.WithPricer(func(string) *proto.ModelPrice {
				return &proto.ModelPrice{Input: 1.00}
			}),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: false,
				Action:  assistantwire.SpendingCapActionStop,
			}),
			spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 0.10),
		)

		for i := range 10 {
			finish, err := lim.BeginModelCall(ctx, "m", "model_api")
			if err != nil {
				t.Fatalf("call %d unexpectedly blocked: %v", i+1, err)
			}
			finish("m", aiwire.Usage{InputTokens: 10_000}, true, false)
		}
		if _, err := lim.BeginModelCall(ctx, "m", "model_api"); err == nil {
			t.Fatal("11th non-P0 call should have been rejected by safety cap")
		} else if se, ok := spendcap.AsExceeded(err); !ok || se.Metric() != assistantwire.SpendingCapMetricCostUSD {
			t.Fatalf("11th non-P0 call err = %v, want ExceededError metric=%s", err, assistantwire.SpendingCapMetricCostUSD)
		}
		if bs := lim.BreakerSnapshots(fixedNow); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
			t.Fatalf("BreakerSnapshots = %+v, want single StateOpen", bs)
		}
	})

	t.Run("negative_control_sub_cap_does_not_trip_prematurely", func(t *testing.T) {
		var notices []assistantwire.SpendingCapNotice
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return fixedNow }),
			spendcap.WithPricer(func(string) *proto.ModelPrice {
				return &proto.ModelPrice{Input: 0.01}
			}),
			spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
				notices = append(notices, n)
			}),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Daily:   assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(0.10)},
			}),
		)

		finish, err := lim.BeginModelCall(ctx, "m", "model_api")
		if err != nil {
			t.Fatalf("first call unexpectedly blocked: %v", err)
		}
		finish("m", aiwire.Usage{InputTokens: 9_999_999}, true, false)
		if len(notices) != 0 {
			t.Fatalf("notices = %d, want 0 below cap ($0.09999999 < $0.10)", len(notices))
		}
		if snap := lim.Snapshot().Daily; snap.Breached {
			t.Fatalf("daily unexpectedly breached at cost=%.12f", snap.EstimatedCostUSD)
		}
		finish2, err := lim.BeginModelCall(ctx, "m", "model_api")
		if err != nil {
			t.Fatalf("second call should be admitted below cap: %v", err)
		}
		finish2("m", aiwire.Usage{}, false, false)
	})

	t.Run("large_1M_cap_does_not_trip_1e-8_below_and_trips_at_exact_cap", func(t *testing.T) {
		var notices []assistantwire.SpendingCapNotice
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return fixedNow }),
			spendcap.WithPricer(func(string) *proto.ModelPrice {
				return &proto.ModelPrice{Input: 0.01}
			}),
			spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
				notices = append(notices, n)
			}),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Daily:   assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(1_000_000)},
			}),
		)

		// 99_999_999_999_999 tokens at $0.01 / 1M = $999,999.99999999 ($1e-8 below $1,000,000).
		lim.RecordAgentUsage(ctx, "m1", "m", "test", 99_999_999_999_999, 0, 0, 0, 0)
		if len(notices) != 0 {
			t.Fatalf("notices = %d, want 0 below $1,000,000 cap ($999,999.99999999)", len(notices))
		}
		if snap := lim.Snapshot().Daily; snap.Breached {
			t.Fatalf("daily unexpectedly breached at cost=%.12f", snap.EstimatedCostUSD)
		}
		finish, err := lim.BeginModelCall(ctx, "m", "model_api")
		if err != nil {
			t.Fatalf("call $1e-8 below $1,000,000 cap should be admitted: %v", err)
		}

		// Adding 1 more token reaches 100_000_000_000_000 tokens ($1,000,000.00 exactly).
		finish("m", aiwire.Usage{InputTokens: 1}, true, false)
		if len(notices) != 1 {
			t.Fatalf("notices after reaching $1,000,000 cap = %d, want 1", len(notices))
		}
		if _, err := lim.BeginModelCall(ctx, "m", "model_api"); err == nil {
			t.Fatal("call after reaching $1,000,000 cap should have been rejected")
		} else if se, ok := spendcap.AsExceeded(err); !ok || se.Metric() != assistantwire.SpendingCapMetricCostUSD {
			t.Fatalf("post-cap call err = %v, want ExceededError metric=%s", err, assistantwire.SpendingCapMetricCostUSD)
		}
		if bs := lim.BreakerSnapshots(fixedNow); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
			t.Fatalf("BreakerSnapshots = %+v, want single StateOpen", bs)
		}

		// Direct single-shot 100_000_000_000_000 tokens ($1,000,000.00) also trips cleanly.
		var directNotices []assistantwire.SpendingCapNotice
		directLim := spendcap.New(
			spendcap.WithClock(func() time.Time { return fixedNow }),
			spendcap.WithPricer(func(string) *proto.ModelPrice {
				return &proto.ModelPrice{Input: 0.01}
			}),
			spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
				directNotices = append(directNotices, n)
			}),
			spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
				Enabled: true,
				Action:  assistantwire.SpendingCapActionStop,
				Daily:   assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(1_000_000)},
			}),
		)
		directLim.RecordAgentUsage(ctx, "m1", "m", "test", 100_000_000_000_000, 0, 0, 0, 0)
		if len(directNotices) != 1 {
			t.Fatalf("direct notices = %d, want 1", len(directNotices))
		}
		if _, err := directLim.BeginModelCall(ctx, "m", "model_api"); err == nil {
			t.Fatal("direct call after $1,000,000 cap should have been rejected")
		} else if se, ok := spendcap.AsExceeded(err); !ok || se.Metric() != assistantwire.SpendingCapMetricCostUSD {
			t.Fatalf("direct post-cap call err = %v, want ExceededError metric=%s", err, assistantwire.SpendingCapMetricCostUSD)
		}
	})
}
