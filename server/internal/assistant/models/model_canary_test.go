package models

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
)

func saveTestLauncher(t *testing.T, mux http.Handler, payload map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := launcherCall(t, mux, http.MethodPost, "/api/v1/launchers", string(raw)); code != http.StatusOK {
		t.Fatalf("save launcher %v: %d %s", payload["name"], code, body)
	}
}

func TestModelCanaryEnvParsingAndDefaultOff(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want CanaryMode
	}{
		{"", CanaryModeOff},
		{"off", CanaryModeOff},
		{"invalid", CanaryModeOff},
		{"OBSERVE", CanaryModeObserve},
		{" enforce ", CanaryModeEnforce},
	} {
		if got := ParseCanaryMode(tc.raw); got != tc.want {
			t.Fatalf("ParseCanaryMode(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{
		{"", DefaultCanaryInterval},
		{"-5m", DefaultCanaryInterval},
		{"0", DefaultCanaryInterval},
		{"abc", DefaultCanaryInterval},
		{"NaN", DefaultCanaryInterval},
		{"1m", MinCanaryInterval},
		{"29m59s", MinCanaryInterval},
		{"30m", 30 * time.Minute},
		{"2h", 2 * time.Hour},
		{"12h", 12 * time.Hour},
	} {
		if got := ParseCanaryInterval(tc.raw); got != tc.want {
			t.Fatalf("ParseCanaryInterval(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	// Default off mode executes 0 HTTP requests and reports StateClosed.
	var hits atomic.Int32
	srv := httptest.NewServer(noCatalog(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s, mux := launcherTestService(t)
	saveTestLauncher(t, mux, map[string]any{
		"name": "api-off", "kind": "api", "api": "messages", "base_url": srv.URL,
		"model": "m-off", "api_key": fakeKey,
	})
	t.Setenv(EnvModelCanaryMode, "")
	if n := s.RunCanaryRound(t.Context()); n != 0 {
		t.Fatalf("default off mode probed %d targets, want 0", n)
	}
	if hits.Load() != 0 {
		t.Fatalf("default off mode sent %d HTTP requests, want 0", hits.Load())
	}
	if snaps := s.CanaryBreakerSnapshots(time.Now()); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("default off breaker = %+v, want StateClosed", snaps)
	}
}

func TestModelCanaryEligibilityFilters(t *testing.T) {
	now := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	s, h, _ := modelService(t)
	s.canary.modeFn = func() CanaryMode { return CanaryModeObserve }
	s.canary.intervalFn = func() time.Duration { return MinCanaryInterval }
	s.canary.nowFn = func() time.Time { return now }
	s.canary.logger = slog.New(slog.DiscardHandler)

	var probed []string
	s.canary.probeFn = func(_ context.Context, l StoredLauncher, model, token string) canaryProbeOutcome {
		probed = append(probed, l.Name+":"+model)
		return canaryProbeOutcome{text: fmt.Sprintf(`{"canary":%q,"ok":true}`, token), latency: 200 * time.Millisecond, ok: true, httpCode: http.StatusOK}
	}

	saveTestLauncher(t, h, map[string]any{
		"name": "cli-sub", "kind": "launcher", "agent": "claude", "base_url": "https://api.example.com",
		"model": "cli-model", "api_key": fakeKey,
	})
	saveTestLauncher(t, h, map[string]any{
		"name": "api-healthy", "kind": "api", "api": "messages", "base_url": "https://api.example.com",
		"model": "m-ok", "api_key": fakeKey,
	})
	saveTestLauncher(t, h, map[string]any{
		"name": "api-purpose-open", "kind": "api", "api": "messages", "base_url": "https://api2.example.com",
		"model": "m-open", "api_key": fakeKey,
	})
	saveTestLauncher(t, h, map[string]any{
		"name": "api-term-cool", "kind": "api", "api": "messages", "base_url": "https://api3.example.com",
		"model": "m-cool", "api_key": fakeKey,
	})
	saveTestLauncher(t, h, map[string]any{
		"name": "api-rate-cool", "kind": "api", "api": "messages", "base_url": "https://rate429.example.com",
		"model": "m-429", "api_key": fakeKey,
	})

	// 1. Standby Hub/Manager skips everything.
	h.mu.Lock()
	h.hello.Assistant.Standby = true
	h.mu.Unlock()
	if n := s.RunCanaryRound(t.Context()); n != 0 || len(probed) != 0 {
		t.Fatalf("standby should probe 0 targets, got n=%d probed=%v", n, probed)
	}
	h.mu.Lock()
	h.hello.Assistant.Standby = false
	h.mu.Unlock()

	// 2. Breached spendcap skips everything without blocking.
	lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithSafetyDailyCap(assistantwire.BudgetModeShadow, 1.0))
	lim.Configure(spendcap.WithPricer(func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }))
	lim.RecordAgentUsage(t.Context(), "m1", "m", "codex", 200_000, 0, 0, 0, 0)
	s.canary.spendCap = lim
	if n := s.RunCanaryRound(t.Context()); n != 0 || len(probed) != 0 {
		t.Fatalf("breached spendcap should probe 0 targets, got n=%d probed=%v", n, probed)
	}
	s.canary.spendCap = spendcap.New(spendcap.WithClock(func() time.Time { return now }))

	// 3. Open non-canary purpose circuit, terminal cooldown, and 429 channel cooling are all skipped; CLI launcher is skipped.
	s.purposeHealth.Now = func() time.Time { return now }
	s.purposeHealth.MinSamples = 1
	s.purposeHealth.Record(PurposeHealthKey{Purpose: "kb.project", Provider: "launcher.api-purpose-open", Model: "m-open"},
		context.DeadlineExceeded, false, 0, false, nil)
	s.terminalCooldown.Now = func() time.Time { return now }
	s.terminalCooldown.Trip(terminalCooldownKey{Provider: "launcher.api-term-cool", Model: "m-cool"})
	s.ratePace.RecordRateLimit(
		assistantwire.ChannelPaceKey{Channel: "endpoint:" + NormalGatewayEndpoint("https://rate429.example.com"), Model: "m-429"},
		"s1", now, 10*time.Minute, nil, now,
	)

	if n := s.RunCanaryRound(t.Context()); n != 1 {
		t.Fatalf("eligible round probed %d targets (%v), want 1 (api-healthy:m-ok)", n, probed)
	}
	if len(probed) != 1 || probed[0] != "api-healthy:m-ok" {
		t.Fatalf("probed = %v, want [api-healthy:m-ok]", probed)
	}

	// Re-running before interval elapses probes 0 targets.
	if n := s.RunCanaryRound(t.Context()); n != 0 {
		t.Fatalf("round inside interval probed %d, want 0", n)
	}
}

func TestModelCanaryFailureClassesEWMAObserveEnforceAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	s, h, _ := modelService(t)
	var logBuf bytes.Buffer
	mode := CanaryModeObserve
	s.canary.modeFn = func() CanaryMode { return mode }
	s.canary.intervalFn = func() time.Duration { return MinCanaryInterval }
	s.canary.nowFn = func() time.Time { return now }
	s.canary.spendCap = spendcap.New(spendcap.WithClock(func() time.Time { return now }))
	s.canary.logger = slog.New(slog.NewTextHandler(&logBuf, nil))
	s.purposeHealth.Now = func() time.Time { return now }
	s.terminalCooldown.Now = func() time.Time { return now }

	saveTestLauncher(t, h, map[string]any{
		"name": "gw", "kind": "api", "api": "messages", "base_url": "https://gw.example.com",
		"model": "m1", "api_key": fakeKey,
	})

	var nextOutcome func(token string) canaryProbeOutcome
	s.canary.probeFn = func(_ context.Context, _ StoredLauncher, _, token string) canaryProbeOutcome {
		return nextOutcome(token)
	}
	step := func(fn func(token string) canaryProbeOutcome) {
		t.Helper()
		nextOutcome = fn
		now = now.Add(MinCanaryInterval + time.Minute)
		if n := s.RunCanaryRound(t.Context()); n != 1 {
			t.Fatalf("expected 1 probe executed, got %d", n)
		}
	}

	// 1. Healthy baseline establishes EWMA = 5s (threshold = max(15s, 4*5s) = 20s).
	step(func(token string) canaryProbeOutcome {
		return canaryProbeOutcome{text: fmt.Sprintf(`{"canary":%q,"ok":true}`, token), latency: 5 * time.Second, ok: true, httpCode: 200}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("healthy breaker = %+v, want StateClosed", snaps)
	}

	// 2. 18s is <= 4*5s (20s), so NOT latency_collapse; EWMA becomes (18+15)/4 = 8.25s -> threshold 33s.
	// Reset with a fresh low-EWMA probe flow by verifying latency_collapse (> max(15s, 4*ewma)) x2 on 34s!
	step(func(token string) canaryProbeOutcome {
		return canaryProbeOutcome{text: fmt.Sprintf(`{"canary":%q,"ok":true}`, token), latency: 18 * time.Second, ok: true, httpCode: 200}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("within 4*ewma breaker = %+v, want StateClosed", snaps)
	}
	// First 35s (> 33s) sample tolerated; does NOT inflate EWMA.
	step(func(token string) canaryProbeOutcome {
		return canaryProbeOutcome{text: fmt.Sprintf(`{"canary":%q,"ok":true}`, token), latency: 35 * time.Second, ok: true, httpCode: 200}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("1st collapsed latency should not trip yet: %+v", snaps)
	}
	// Second consecutive 35s triggers latency_collapse -> observe reports StateDegraded, zero routing impact!
	step(func(token string) canaryProbeOutcome {
		return canaryProbeOutcome{text: fmt.Sprintf(`{"canary":%q,"ok":true}`, token), latency: 35 * time.Second, ok: true, httpCode: 200}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateDegraded || snaps[0].Reason() != "latency_collapse" {
		t.Fatalf("2nd collapsed latency breaker = %+v, want StateDegraded latency_collapse", snaps)
	}
	if s.terminalCooldown.CoolingDown(terminalCooldownKey{Provider: "launcher.gw", Model: "m1"}) {
		t.Fatal("observe mode must NOT trip terminalCooldown")
	}
	if !strings.Contains(logBuf.String(), "latency_collapse") {
		t.Fatalf("expected slog warning for latency_collapse, got %q", logBuf.String())
	}

	// 3. Recovery on healthy probe restores StateClosed.
	step(func(token string) canaryProbeOutcome {
		return canaryProbeOutcome{text: fmt.Sprintf(`{"canary":%q,"ok":true}`, token), latency: time.Second, ok: true, httpCode: 200}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("recovered breaker = %+v, want StateClosed", snaps)
	}

	// 4. malformed_json / format_drift requires >= 2 consecutive failures.
	step(func(string) canaryProbeOutcome {
		return canaryProbeOutcome{text: `not valid json`, latency: 100 * time.Millisecond, ok: true, httpCode: 200}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("1st malformed_json should not trip yet: %+v", snaps)
	}
	step(func(string) canaryProbeOutcome {
		return canaryProbeOutcome{text: `{"canary":"wrong-token","ok":true}`, latency: 100 * time.Millisecond, ok: true, httpCode: 200}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateDegraded || snaps[0].Reason() != "format_drift" {
		t.Fatalf("2nd drift breaker = %+v, want StateDegraded format_drift", snaps)
	}

	// 5. Switch to enforce mode: empty_response trips StateOpen + isolated canary terminalCooldown (zero purposeHealth pollution).
	mode = CanaryModeEnforce
	step(func(string) canaryProbeOutcome {
		return canaryProbeOutcome{text: "   ", latency: 100 * time.Millisecond, ok: true, httpCode: 200}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateOpen || snaps[0].Reason() != "empty_response" {
		t.Fatalf("enforce empty_response breaker = %+v, want StateOpen empty_response", snaps)
	}
	if !s.terminalCooldown.CoolingDown(terminalCooldownKey{Provider: "launcher.gw", Model: "m1"}) {
		t.Fatal("enforce mode must trip terminalCooldown for unhealthy API model")
	}
	if s.purposeHealth.IsTripped(PurposeHealthKey{Purpose: canaryBreakerName, Provider: "launcher.gw", Model: "m1"}) {
		t.Fatal("enforce mode must NOT inject a phantom models.canary entry into purposeHealth")
	}
	if snaps := s.TerminalCooldownSnapshots(now); len(snaps) != 1 || snaps[0].Reason() != "canary:empty_response" {
		t.Fatalf("canary terminalCooldown snapshot = %+v, want reason canary:empty_response", snaps)
	}

	// 6. Hard error keeps StateOpen.
	step(func(string) canaryProbeOutcome {
		return canaryProbeOutcome{errText: "HTTP 502", latency: 100 * time.Millisecond, ok: false, httpCode: 502}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateOpen || snaps[0].Reason() != "hard_error" {
		t.Fatalf("enforce hard_error breaker = %+v, want StateOpen hard_error", snaps)
	}

	// 7. Healthy probe recovers models.canary AND canary-owned terminalCooldown cleanly!
	step(func(token string) canaryProbeOutcome {
		return canaryProbeOutcome{text: fmt.Sprintf(`{"canary":%q,"ok":true}`, token), latency: 200 * time.Millisecond, ok: true, httpCode: 200}
	})
	if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("post-enforce recovery breaker = %+v, want StateClosed", snaps)
	}
	if s.terminalCooldown.CoolingDown(terminalCooldownKey{Provider: "launcher.gw", Model: "m1"}) {
		t.Fatal("healthy recovery probe must clear canary-tripped terminalCooldown")
	}
}

func TestModelCanaryRealHTTPMessagesAndRaceSafety(t *testing.T) {
	var seenMaxTokens atomic.Int32
	srv := httptest.NewServer(noCatalog(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		seenMaxTokens.Store(int32(body.MaxTokens))
		// Echo back the exact JSON object requested in the user prompt.
		user := body.Messages[0].Content
		echo := strings.TrimPrefix(user, "Echo ")
		resp := map[string]any{
			"type": "message",
			"content": []map[string]any{
				{"type": "text", "text": echo},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	s, mux := launcherTestService(t)
	saveTestLauncher(t, mux, map[string]any{
		"name": "live-api", "kind": "api", "api": "messages", "base_url": srv.URL,
		"model": "m-live", "api_key": fakeKey,
	})
	launcherCall(t, mux, http.MethodGet, "/api/v1/launchers/live-api", "")

	s.canary.modeFn = func() CanaryMode { return CanaryModeObserve }
	s.canary.intervalFn = func() time.Duration { return MinCanaryInterval }
	s.canary.spendCap = spendcap.New()
	s.canary.logger = slog.New(slog.DiscardHandler)

	if n := s.RunCanaryRound(t.Context()); n != 1 {
		t.Fatalf("real HTTP canary probed %d, want 1", n)
	}
	if got := seenMaxTokens.Load(); got != CanaryMaxTokens {
		t.Fatalf("canary max_tokens = %d, want %d", got, CanaryMaxTokens)
	}
	if snaps := s.CanaryBreakerSnapshots(time.Now()); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("healthy real HTTP canary breaker = %+v, want StateClosed", snaps)
	}

	// Lock-free CanaryBreakerSnapshots concurrent -race stress test (zero time.Sleep).
	var wg sync.WaitGroup
	now := time.Now().UTC()
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			key := canaryKey{provider: fmt.Sprintf("p%d", id%3), model: "m"}
			for i := range 30 {
				tok := fmt.Sprintf("t%d", i)
				out := canaryProbeOutcome{text: fmt.Sprintf(`{"canary":%q,"ok":true}`, tok), latency: 100 * time.Millisecond, ok: true, httpCode: 200}
				if i%5 == 0 {
					out = canaryProbeOutcome{text: "", latency: 100 * time.Millisecond, ok: true, httpCode: 200}
				}
				s.recordCanaryOutcome(CanaryModeObserve, key, tok, out, now.Add(time.Duration(i)*time.Minute))
				_ = s.CanaryBreakerSnapshots(now)
			}
		}(g)
	}
	wg.Wait()
}

func TestModelCanaryReviewRegressionsP1AndP2(t *testing.T) {
	// B P1-1 & B P2-1: terminalCooldown provenance isolation (TripCanary / ClearCanary / production Trip / half-open probe / disabled setting).
	t.Run("terminal_cooldown_provenance_isolation", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)
		book := terminalCooldownBook{Now: func() time.Time { return now }, Cooldown: 10 * time.Minute}
		key := terminalCooldownKey{Provider: "launcher.gw", Model: "m1"}

		// Canary trip works even when terminal_cooldown setting is disabled; production CoolingDownNonCanary stays false.
		book.SetEnabled(false)
		if !book.TripCanary(key, "empty_response") {
			t.Fatal("TripCanary must succeed even when terminalCooldown setting is disabled")
		}
		if !book.CoolingDown(key) || book.CoolingDownNonCanary(key) {
			t.Fatal("canary-only entry must enforce CoolingDown while CoolingDownNonCanary stays false")
		}
		if d, _ := book.Acquire(key); d != purposeRouteFallback {
			t.Fatalf("disabled book Acquire for canary-only entry = %d, want purposeRouteFallback", d)
		}
		if book.CooldownError(key) == nil {
			t.Fatal("disabled book CooldownError for canary-only entry must be non-nil")
		}
		book.ClearCanary(key)
		if book.CoolingDown(key) {
			t.Fatal("ClearCanary must close canary-owned entry")
		}

		// Production Trip supersedes TripCanary; ClearCanary NEVER clears production cooldown.
		book.SetEnabled(true)
		book.TripCanary(key, "latency_collapse")
		if !book.Trip(key) {
			t.Fatal("production Trip must supersede canary-only entry and start a new production period")
		}
		if !book.CoolingDownNonCanary(key) {
			t.Fatal("production-owned entry must report CoolingDownNonCanary=true")
		}
		book.ClearCanary(key)
		if !book.CoolingDown(key) || !book.CoolingDownNonCanary(key) {
			t.Fatal("ClearCanary must NEVER clear a production model_unavailable cooldown")
		}

		// TripCanary must NEVER overwrite an active production cooldown or an in-flight non-canary half-open probe.
		if book.TripCanary(key, "hard_error") {
			t.Fatal("TripCanary must refuse to overwrite an active production cooldown")
		}
		now = now.Add(11 * time.Minute)
		if d, _ := book.Acquire(key); d != PurposeRouteProbe {
			t.Fatalf("expired production cooldown Acquire = %d, want PurposeRouteProbe", d)
		}
		if book.TripCanary(key, "hard_error") {
			t.Fatal("TripCanary must NEVER overwrite an in-flight non-canary half-open probe")
		}
		if !book.CoolingDownNonCanary(key) {
			t.Fatal("in-flight non-canary half-open probe must stay intact")
		}
	})

	// B P1-2: Parent ctx cancellation mid-probe records 0 hard_error and 0 breaker trips.
	t.Run("parent_ctx_cancel_skips_without_hard_error", func(t *testing.T) {
		s, mux := launcherTestService(t)
		saveTestLauncher(t, mux, map[string]any{
			"name": "cancel-gw", "kind": "api", "api": "messages", "base_url": "https://cancel.example",
			"model": "m-cancel", "api_key": fakeKey,
		})
		ctx, cancel := context.WithCancel(t.Context())
		s.canary.modeFn = func() CanaryMode { return CanaryModeEnforce }
		s.canary.intervalFn = func() time.Duration { return MinCanaryInterval }
		s.canary.spendCap = spendcap.New()
		s.canary.logger = slog.New(slog.DiscardHandler)
		s.canary.probeFn = func(_ context.Context, _ StoredLauncher, _, _ string) canaryProbeOutcome {
			cancel()
			return canaryProbeOutcome{errText: context.Canceled.Error(), ok: false}
		}
		if n := s.RunCanaryRound(ctx); n != 0 {
			t.Fatalf("cancelled parent ctx RunCanaryRound = %d, want 0", n)
		}
		if snaps := s.CanaryBreakerSnapshots(time.Now()); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
			t.Fatalf("cancelled parent ctx must NOT trip canary breaker: %+v", snaps)
		}
	})

	// B P1-3: Model-scoped ai.HeldActive (with API, Model, and proto.MessagesBaseURL normalization) skips canary probe.
	t.Run("model_scoped_ai_hold_skips_canary", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(noCatalog(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"type":"rate_limit_error","message":"slow down"}}`))
		}))
		defer srv.Close()

		s, mux := launcherTestService(t)
		// BaseURL intentionally lacks /v1 so MessagesBaseURL normalization is exercised.
		saveTestLauncher(t, mux, map[string]any{
			"name": "held-api", "kind": "api", "api": "messages", "base_url": srv.URL,
			"model": "m-held", "api_key": fakeKey,
		})
		// Trigger a real model-scoped 429 pause in ai's gate table.
		heldCfg := ai.Config{API: "messages", BaseURL: proto.MessagesBaseURL(srv.URL), APIKey: fakeKey, Model: "m-held"}
		_, _ = ai.New(heldCfg).Complete(t.Context(), "", "ping", 4)
		t.Cleanup(func() { ai.EndQuotaPauseForTest(t, heldCfg, 15*time.Minute) })
		if ai.HeldActive(heldCfg) == nil {
			t.Fatal("precondition: expected model-scoped ai.HeldActive to be active")
		}
		before := calls.Load()
		s.canary.modeFn = func() CanaryMode { return CanaryModeObserve }
		s.canary.intervalFn = func() time.Duration { return MinCanaryInterval }
		s.canary.spendCap = spendcap.New()
		s.canary.logger = slog.New(slog.DiscardHandler)
		if n := s.RunCanaryRound(t.Context()); n != 0 {
			t.Fatalf("held model canary probed %d, want 0", n)
		}
		if calls.Load() != before {
			t.Fatalf("canary sent HTTP request despite active model-scoped ai.HeldActive")
		}
	})

	// B P1-4: Direct chat provider with tier alias resolves model upfront; unresolvable alias is skipped.
	t.Run("chat_tier_alias_resolved_upfront", func(t *testing.T) {
		var seenModel atomic.Value
		srv := httptest.NewServer(noCatalog(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenModel.Store(body.Model)
			echo := ""
			for _, m := range body.Messages {
				if m.Role == "user" {
					echo = strings.TrimPrefix(m.Content, "Echo ")
				}
			}
			w.Header().Set("Content-Type", "text/event-stream")
			chunk, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{"delta": map[string]any{"content": echo}, "finish_reason": "stop"}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		}))
		defer srv.Close()

		s, _ := launcherTestService(t)
		sealed, err := s.SealKey(fakeKey)
		if err != nil {
			t.Fatal(err)
		}
		putLaunchers(t, s,
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name: "chat-alias", Kind: "api", API: "chat", BaseURL: srv.URL,
					Model: "sonnet", SonnetModel: "real-sonnet-4",
				},
				KeySealed: sealed,
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name: "chat-bad-alias", Kind: "api", API: "chat", BaseURL: srv.URL,
					Model: "opus",
				},
				KeySealed: sealed,
			},
		)
		s.canary.modeFn = func() CanaryMode { return CanaryModeEnforce }
		s.canary.intervalFn = func() time.Duration { return MinCanaryInterval }
		s.canary.spendCap = spendcap.New()
		s.canary.logger = slog.New(slog.DiscardHandler)
		if n := s.RunCanaryRound(t.Context()); n != 1 {
			t.Fatalf("chat alias round probed %d, want 1 (unresolvable opus alias skipped)", n)
		}
		if got, _ := seenModel.Load().(string); got != "real-sonnet-4" {
			t.Fatalf("canary probed model %q, want resolved real-sonnet-4", got)
		}
		// Cooling down the RESOLVED model ID must skip the next round.
		now := time.Now().UTC().Add(2 * time.Hour)
		s.canary.nowFn = func() time.Time { return now }
		s.terminalCooldown.Now = func() time.Time { return now }
		s.terminalCooldown.Trip(terminalCooldownKey{Provider: "launcher.chat-alias", Model: "real-sonnet-4"})
		if n := s.RunCanaryRound(t.Context()); n != 0 {
			t.Fatalf("cooling resolved alias model probed %d, want 0", n)
		}
	})

	// B P2-2: validateCanaryEcho strips a single clean outer Markdown code fence, rejecting prose/multi-fences.
	t.Run("validate_canary_echo_code_fences", func(t *testing.T) {
		if f := validateCanaryEcho("```json\n{\"canary\":\"c1\",\"ok\":true}\n```", "c1"); !f.IsZero() {
			t.Fatalf("clean json fence rejected: %v", f)
		}
		if f := validateCanaryEcho("```\n{\"canary\":\"c1\",\"ok\":true}\n```", "c1"); !f.IsZero() {
			t.Fatalf("clean bare fence rejected: %v", f)
		}
		if f := validateCanaryEcho("Sure:\n```json\n{\"canary\":\"c1\",\"ok\":true}\n```", "c1"); f != CanaryFailMalformedJSON {
			t.Fatalf("prose-prefixed fence got %v, want malformed_json", f)
		}
		if f := validateCanaryEcho("```json\n{\"canary\":\"c1\",\"ok\":true}\n```\n```json\n{}\n```", "c1"); f != CanaryFailMalformedJSON {
			t.Fatalf("multi-fence got %v, want malformed_json", f)
		}
	})

	// B P2-3 & B P2-4: Removed providers pruned (clearing stale breaker & canary cooldown), hidden launchers skipped, nil host safe.
	t.Run("prune_removed_skip_hidden_and_nil_host_safe", func(t *testing.T) {
		var bare Component
		bare.canary.modeFn = func() CanaryMode { return CanaryModeObserve }
		if n := bare.RunCanaryRound(t.Context()); n != 0 {
			t.Fatalf("nil host RunCanaryRound = %d, want 0", n)
		}

		s, _ := launcherTestService(t)
		now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
		s.canary.modeFn = func() CanaryMode { return CanaryModeEnforce }
		s.canary.intervalFn = func() time.Duration { return MinCanaryInterval }
		s.canary.nowFn = func() time.Time { return now }
		s.canary.spendCap = spendcap.New()
		s.canary.logger = slog.New(slog.DiscardHandler)
		s.terminalCooldown.Now = func() time.Time { return now }

		sealed, err := s.SealKey(fakeKey)
		if err != nil {
			t.Fatal(err)
		}
		putLaunchers(t, s,
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "ephemeral-api", Kind: "api", API: "messages", BaseURL: "https://eph.example", Model: "m-eph"}, KeySealed: sealed},
			StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "hidden-api", Kind: "api", API: "messages", BaseURL: "https://hid.example", Model: "m-hid"}, KeySealed: sealed},
		)
		if err := s.PutSetting(t.Context(), LaunchersHiddenKey, []string{"hidden-api"}); err != nil {
			t.Fatal(err)
		}
		var probedNames []string
		s.canary.probeFn = func(_ context.Context, l StoredLauncher, _, _ string) canaryProbeOutcome {
			probedNames = append(probedNames, l.Name)
			return canaryProbeOutcome{text: "", latency: 50 * time.Millisecond, ok: true, httpCode: 200}
		}
		if n := s.RunCanaryRound(t.Context()); n != 1 || len(probedNames) != 1 || probedNames[0] != "ephemeral-api" {
			t.Fatalf("initial probe = (%d, %v), want 1 [ephemeral-api] (hidden-api skipped)", n, probedNames)
		}
		if !s.terminalCooldown.CoolingDown(terminalCooldownKey{Provider: "launcher.ephemeral-api", Model: "m-eph"}) {
			t.Fatal("expected enforced canary cooldown before removal")
		}

		// Remove ephemeral-api from stored launchers: next round prunes stale entry, clears canary cooldown, and restores StateClosed.
		putLaunchers(t, s)
		now = now.Add(time.Hour)
		if n := s.RunCanaryRound(t.Context()); n != 0 {
			t.Fatalf("after deletion probed %d, want 0", n)
		}
		if snaps := s.CanaryBreakerSnapshots(now); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
			t.Fatalf("stale removed provider remained in canary breaker: %+v", snaps)
		}
		if s.terminalCooldown.CoolingDown(terminalCooldownKey{Provider: "launcher.ephemeral-api", Model: "m-eph"}) {
			t.Fatal("removing provider must ClearCanary its enforced cooldown")
		}
	})

	// Follow-up B3: Messages & Responses APIs resolve tier aliases just like Chat, and skip unresolvable aliases.
	t.Run("messages_and_responses_resolve_tier_aliases", func(t *testing.T) {
		var mu sync.Mutex
		seenModels := map[string]string{}
		srv := httptest.NewServer(noCatalog(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			model, _ := body["model"].(string)
			token := ""
			switch r.URL.Path {
			case "/v1/messages":
				mu.Lock()
				seenModels["messages"] = model
				mu.Unlock()
				if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
					if m0, ok := msgs[0].(map[string]any); ok {
						if txt, ok := m0["content"].(string); ok {
							if _, rest, ok := strings.Cut(txt, canaryUserPrefix); ok {
								token, _, _ = strings.Cut(rest, canaryUserSuffix)
							}
						}
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"content": []map[string]any{{"type": "text", "text": fmt.Sprintf(`{"canary":%q,"ok":true}`, token)}},
				})
			case "/v1/responses":
				mu.Lock()
				seenModels["responses"] = model
				mu.Unlock()
				if inp, ok := body["input"].(string); ok {
					if _, rest, ok := strings.Cut(inp, canaryUserPrefix); ok {
						token, _, _ = strings.Cut(rest, canaryUserSuffix)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"output": []map[string]any{{
						"type":    "message",
						"content": []map[string]any{{"type": "output_text", "text": fmt.Sprintf(`{"canary":%q,"ok":true}`, token)}},
					}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		s, _ := launcherTestService(t)
		sealed, err := s.SealKey(fakeKey)
		if err != nil {
			t.Fatal(err)
		}
		putLaunchers(t, s,
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name: "msg-alias", Kind: "api", API: "messages", BaseURL: srv.URL,
					Model: "sonnet", SonnetModel: "real-msg-sonnet",
				},
				KeySealed: sealed,
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name: "msg-bad-alias", Kind: "api", API: "messages", BaseURL: srv.URL,
					Model: "opus",
				},
				KeySealed: sealed,
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name: "resp-alias", Kind: "api", API: "responses", BaseURL: srv.URL,
					Model: "haiku", HaikuModel: "real-resp-haiku",
				},
				KeySealed: sealed,
			},
			StoredLauncher{
				ManagedLauncher: proto.ManagedLauncher{
					Name: "resp-bad-alias", Kind: "api", API: "responses", BaseURL: srv.URL,
					Model: "best",
				},
				KeySealed: sealed,
			},
		)
		s.canary.modeFn = func() CanaryMode { return CanaryModeEnforce }
		s.canary.intervalFn = func() time.Duration { return MinCanaryInterval }
		s.canary.spendCap = spendcap.New()
		s.canary.logger = slog.New(slog.DiscardHandler)
		if n := s.RunCanaryRound(t.Context()); n != 2 {
			t.Fatalf("messages+responses alias round probed %d, want 2 (unresolvable aliases skipped)", n)
		}
		mu.Lock()
		gotMsg, gotResp := seenModels["messages"], seenModels["responses"]
		mu.Unlock()
		if gotMsg != "real-msg-sonnet" || gotResp != "real-resp-haiku" {
			t.Fatalf("resolved canary models = (messages=%q, responses=%q), want (real-msg-sonnet, real-resp-haiku)", gotMsg, gotResp)
		}
	})
}
