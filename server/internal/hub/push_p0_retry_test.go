//go:build !hub_shard || hub_push

package hub

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestP0PushExtendedRetryVsNonP0Unchanged(t *testing.T) {
	t.Run("default retry schedules", func(t *testing.T) {
		p := newPusher(t.TempDir(), nil, t.Logf)
		p1Waits, p1Budget := p.retryScheduleFor(assistantwire.LevelP1)
		if !slices.Equal(p1Waits, []time.Duration{time.Second, 4 * time.Second}) || p1Budget != 0 {
			t.Fatalf("P1 schedule = (%v, %v), want ([1s 4s], 0)", p1Waits, p1Budget)
		}
		p2Waits, p2Budget := p.retryScheduleFor(assistantwire.LevelP2)
		if !slices.Equal(p2Waits, []time.Duration{time.Second, 4 * time.Second}) || p2Budget != 0 {
			t.Fatalf("P2 schedule = (%v, %v), want ([1s 4s], 0)", p2Waits, p2Budget)
		}
		p0Waits, p0Budget := p.retryScheduleFor(assistantwire.LevelP0)
		if len(p0Waits) <= len(p1Waits) {
			t.Fatalf("P0 waits %v must have more retries than non-P0 %v", p0Waits, p1Waits)
		}
		var sum time.Duration
		for _, w := range p0Waits {
			sum += w
		}
		if sum > 60*time.Second || sum < 30*time.Second || p0Budget != 60*time.Second {
			t.Fatalf("P0 waits %v (sum=%v, budget=%v), want total backoff in [30s, 60s] with 60s budget", p0Waits, sum, p0Budget)
		}
	})

	newDirectPusher := func(t *testing.T, handler http.Handler) (*Pusher, *[]time.Duration, *sync.Mutex, chan assistantwire.PushDeliveryFailed) {
		t.Helper()
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		p := newPusher(t.TempDir(), nil, t.Logf)
		disablePushGradingForTest(t, p)
		t.Cleanup(p.sends.Wait)
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		p.direct = apns.NewWithKey(apnsConfig{KeyID: "K", TeamID: "T", Topic: "app.example"}, key)
		p.direct.Base = srv.URL

		var mu sync.Mutex
		now := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
		var sleeps []time.Duration
		p.now = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		p.sleep = func(d time.Duration) {
			mu.Lock()
			sleeps = append(sleeps, d)
			now = now.Add(d)
			mu.Unlock()
		}
		failures := make(chan assistantwire.PushDeliveryFailed, 4)
		p.onZeroAccepted = func(_ string, ev assistantwire.PushDeliveryFailed) {
			failures <- ev
		}
		if err := p.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "devtok-p0-retry", Topic: "app.example"}); err != nil {
			t.Fatal(err)
		}
		return p, &sleeps, &mu, failures
	}

	t.Run("direct APNs non-P0 keeps exact 1s and 4s retries", func(t *testing.T) {
		f := &flakyAPNs{fail: 10, status: http.StatusServiceUnavailable}
		p, sleeps, mu, failures := newDirectPusher(t, f)
		p.sendFromPolicy(assistantwire.AssistantID, pushPolicy{level: assistantwire.LevelP1, relatedKey: "rk:p1", title: "P1 notice", body: "Non-urgent"},
			func(i18n.Lang) map[string]any {
				return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "P1 notice"}}}
			}, "", nil, quietNone, nil, nil)
		p.sends.Wait()
		if got := f.count(); got != 3 {
			t.Fatalf("non-P0 APNs attempts = %d, want 3", got)
		}
		mu.Lock()
		gotSleeps := slices.Clone(*sleeps)
		mu.Unlock()
		if !slices.Equal(gotSleeps, []time.Duration{time.Second, 4 * time.Second}) {
			t.Fatalf("non-P0 retry sleeps = %v, want [1s 4s]", gotSleeps)
		}
		ev := <-failures
		if ev.Level != assistantwire.LevelP1 {
			t.Fatalf("non-P0 failure event level = %q, want P1", ev.Level)
		}
	})

	t.Run("direct APNs P0 uses extended backoff within 60s and emits P0 failure", func(t *testing.T) {
		f := &flakyAPNs{fail: 20, status: http.StatusServiceUnavailable}
		p, sleeps, mu, failures := newDirectPusher(t, f)
		p.sendFromPolicy(assistantwire.AssistantID, pushPolicy{
			level:          assistantwire.LevelP0,
			notificationID: "ntf_p0_direct",
			relatedKey:     "rk:p0-direct",
			title:          "P0 outage",
			body:           "Database down.",
		}, func(i18n.Lang) map[string]any {
			return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "P0 outage"}}}
		}, "", nil, quietNone, nil, nil)
		p.sends.Wait()
		wantTries := 1 + len(defaultP0RetryWaits)
		if got := f.count(); got != wantTries {
			t.Fatalf("P0 APNs attempts = %d, want %d", got, wantTries)
		}
		mu.Lock()
		gotSleeps := slices.Clone(*sleeps)
		mu.Unlock()
		if !slices.Equal(gotSleeps, defaultP0RetryWaits) {
			t.Fatalf("P0 retry sleeps = %v, want %v", gotSleeps, defaultP0RetryWaits)
		}
		ev := <-failures
		if ev.Level != assistantwire.LevelP0 || ev.NotificationID != "ntf_p0_direct" || ev.Title != "P0 outage" || ev.Body != "Database down." {
			t.Fatalf("P0 failure event = %+v, want P0 metadata", ev)
		}
	})

	t.Run("direct APNs P0 recovers on a later extended retry with no failure event", func(t *testing.T) {
		f := &flakyAPNs{fail: 4, status: http.StatusServiceUnavailable}
		p, _, _, failures := newDirectPusher(t, f)
		p.sendFromPolicy(assistantwire.AssistantID, pushPolicy{level: assistantwire.LevelP0, relatedKey: "rk:p0-recover", title: "P0"},
			func(i18n.Lang) map[string]any {
				return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "P0"}}}
			}, "", nil, quietNone, nil, nil)
		p.sends.Wait()
		if got := f.count(); got != 5 {
			t.Fatalf("P0 recovery APNs attempts = %d, want 5", got)
		}
		select {
		case ev := <-failures:
			t.Fatalf("unexpected push.delivery_failed after recovery: %+v", ev)
		default:
		}
	})

	t.Run("direct APNs P0 does not retry permanent 410 refusal", func(t *testing.T) {
		f := &flakyAPNs{fail: 10, status: http.StatusGone}
		p, sleeps, mu, _ := newDirectPusher(t, f)
		p.sendFromPolicy(assistantwire.AssistantID, pushPolicy{level: assistantwire.LevelP0, relatedKey: "rk:p0-gone", title: "P0"},
			func(i18n.Lang) map[string]any {
				return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "P0"}}}
			}, "", nil, quietNone, nil, nil)
		p.sends.Wait()
		if got := f.count(); got != 1 {
			t.Fatalf("P0 permanent 410 attempts = %d, want 1", got)
		}
		mu.Lock()
		gotSleeps := slices.Clone(*sleeps)
		mu.Unlock()
		if len(gotSleeps) != 0 {
			t.Fatalf("P0 permanent 410 slept %v, want no sleeps", gotSleeps)
		}
	})

	t.Run("direct APNs P0 stops retrying when elapsed approaches 60s budget", func(t *testing.T) {
		var mu sync.Mutex
		now := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
		attempts := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			attempts++
			// Simulate each slow attempt consuming 25s.
			now = now.Add(25 * time.Second)
			mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(srv.Close)
		p := newPusher(t.TempDir(), nil, t.Logf)
		disablePushGradingForTest(t, p)
		t.Cleanup(p.sends.Wait)
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		p.direct = apns.NewWithKey(apnsConfig{KeyID: "K", TeamID: "T", Topic: "app.example"}, key)
		p.direct.Base = srv.URL
		p.now = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		var sleeps []time.Duration
		p.sleep = func(d time.Duration) {
			mu.Lock()
			sleeps = append(sleeps, d)
			now = now.Add(d)
			mu.Unlock()
		}
		_ = p.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "devtok-budget", Topic: "app.example"})

		p.sendFromPolicy(assistantwire.AssistantID, pushPolicy{level: assistantwire.LevelP0, relatedKey: "rk:p0-budget"},
			func(i18n.Lang) map[string]any {
				return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "P0"}}}
			}, "", nil, quietNone, nil, nil)
		p.sends.Wait()
		mu.Lock()
		gotAttempts := attempts
		gotSleeps := slices.Clone(sleeps)
		mu.Unlock()
		// Try 1 (25s) -> sleep 1s (26s) -> Try 2 (51s) -> sleep 2s (53s) -> Try 3 (78s >= 60s, stop).
		if gotAttempts != 3 || !slices.Equal(gotSleeps, []time.Duration{time.Second, 2 * time.Second}) {
			t.Fatalf("slow P0 budget: attempts=%d sleeps=%v, want 3 attempts and [1s 2s]", gotAttempts, gotSleeps)
		}
	})

	t.Run("relay P0 uses extended backoff while non-P0 keeps 1s and 4s", func(t *testing.T) {
		runRelay := func(t *testing.T, level string) (int, []time.Duration, assistantwire.PushDeliveryFailed) {
			t.Helper()
			var mu sync.Mutex
			tries := 0
			relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				tries++
				mu.Unlock()
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"busy"}`))
			}))
			t.Cleanup(relaySrv.Close)

			p := newPusher(t.TempDir(), nil, t.Logf)
			disablePushGradingForTest(t, p)
			t.Cleanup(p.sends.Wait)
			now := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
			var sleeps []time.Duration
			p.now = func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			}
			p.sleep = func(d time.Duration) {
				mu.Lock()
				sleeps = append(sleeps, d)
				now = now.Add(d)
				mu.Unlock()
			}
			failures := make(chan assistantwire.PushDeliveryFailed, 2)
			p.onZeroAccepted = func(_ string, ev assistantwire.PushDeliveryFailed) { failures <- ev }

			priv, err := ecdh.P256().GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			pub := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
			if err := p.register(Device{
				DeviceID:   "phone-relay",
				Name:       "phone-relay",
				RelayURL:   relaySrv.URL,
				RelayGrant: "grant-test",
				PushKey:    pub,
			}); err != nil {
				t.Fatal(err)
			}

			p.sendFromPolicy(assistantwire.AssistantID, pushPolicy{
				level:          level,
				notificationID: "ntf_relay_" + level,
				relatedKey:     "rk:relay:" + level,
				title:          "Relay " + level,
				body:           "Body " + level,
			}, func(i18n.Lang) map[string]any {
				return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "Relay " + level}}}
			}, "", nil, quietNone, nil, nil)
			p.sends.Wait()
			mu.Lock()
			gotTries, gotSleeps := tries, slices.Clone(sleeps)
			mu.Unlock()
			return gotTries, gotSleeps, <-failures
		}

		p0Tries, p0Sleeps, p0Ev := runRelay(t, assistantwire.LevelP0)
		if p0Tries != 1+len(defaultP0RetryWaits) || !slices.Equal(p0Sleeps, defaultP0RetryWaits) || p0Ev.Level != assistantwire.LevelP0 {
			t.Fatalf("relay P0: tries=%d sleeps=%v ev=%+v", p0Tries, p0Sleeps, p0Ev)
		}
		p1Tries, p1Sleeps, p1Ev := runRelay(t, assistantwire.LevelP1)
		if p1Tries != 3 || !slices.Equal(p1Sleeps, []time.Duration{time.Second, 4 * time.Second}) || p1Ev.Level != assistantwire.LevelP1 {
			t.Fatalf("relay P1: tries=%d sleeps=%v ev=%+v", p1Tries, p1Sleeps, p1Ev)
		}
	})
}
