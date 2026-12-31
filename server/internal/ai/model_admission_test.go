package ai

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
)

func admissionConfig(t *testing.T, provider string, concurrent, rpm int) Config {
	t.Helper()
	cfg := Config{BaseURL: "https://gateway.example", APIKey: "fixture-key", Model: t.Name()}
	cfg.ModelLimit = aiwire.ModelLimit{Provider: provider, Model: cfg.Model, MaxConcurrent: concurrent, RPM: rpm}
	t.Cleanup(func() {
		modelBudgets.Delete([2]string{provider, normalizeGateModel(cfg.Model)})
		gates.Delete(modelGateID(cfg.API, cfg.BaseURL, cfg.APIKey, cfg.Model))
	})
	return cfg
}

func TestModelAdmissionParallel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := fakeClock(t)
		cfg := admissionConfig(t, "launcher.one", 2, 3)
		blocked, cancel := context.WithCancel(t.Context())
		defer cancel()
		var sent atomic.Int32
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			sent.Add(1)
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		results := make(chan error, 8)
		for range cap(results) {
			go func() {
				_, err := NewWith(cfg, transport).Chat(blocked, Request{})
				results <- err
			}()
		}
		synctest.Wait()
		if sent.Load() != 2 || len(results) != 6 {
			t.Fatalf("sent %d, deferred %d", sent.Load(), len(results))
		}
		for range 6 {
			if err := <-results; !IsPaused(err) {
				t.Fatalf("excess call = %v", err)
			}
		}
		ok := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			return okStreamResponse(r, ""), nil
		})
		other := admissionConfig(t, "launcher.two", 1, 1)
		if _, err := NewWith(other, ok).Chat(t.Context(), Request{}); err != nil {
			t.Fatalf("independent provider: %v", err)
		}
		cancel()
		for range 2 {
			if err := <-results; !errors.Is(err, context.Canceled) {
				t.Fatalf("in-flight call = %v", err)
			}
		}
		client := NewWith(cfg, ok)
		if _, err := client.Chat(blocked, Request{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("already canceled: %v", err)
		}
		clock.add(10 * time.Second)
		if _, err := client.Chat(t.Context(), Request{}); err != nil {
			t.Fatalf("third start after cancellation: %v", err)
		}
		var pause *PausedError
		if _, err := client.Chat(t.Context(), Request{}); !errors.As(err, &pause) || pause.Until.Sub(now()) != 50*time.Second {
			t.Fatalf("fourth start = %v, want 50s remaining", err)
		}
		clock.add(50 * time.Second)
		for i := range 3 {
			_, err := client.Chat(t.Context(), Request{})
			if i < 2 && err != nil || i == 2 && !IsPaused(err) {
				t.Fatalf("rolling minute start %d: %v", i, err)
			}
		}
	})
}

func TestModelAdmissionRetry(t *testing.T) {
	cfg := admissionConfig(t, "launcher.retry", 1, 1)
	cfg.API = "chat"
	var bodies []map[string]any
	client := NewWith(cfg, captureBodies(t, cfg.API, &bodies, func(int) *http.Response {
		return badRequest(`{"error":{"message":"response_format json_schema is not supported by this model"}}`)
	}))
	_, err := client.Chat(t.Context(), schemaRequest())
	if !IsPaused(err) || len(bodies) != 1 || Held(cfg) != nil {
		t.Fatalf("compatibility retry: err=%v sends=%d hold=%v", err, len(bodies), Held(cfg))
	}
}

func TestModelAdmissionRun(t *testing.T) {
	cfg := admissionConfig(t, "launcher.run", 1, 2)
	cfg.RunLauncher, cfg.ViaMachine = "run", "node"
	t.Cleanup(func() { gates.Delete(runKey(cfg)) })
	client := NewRun(cfg, func(context.Context, Request) (Reply, error) { panic("fixture") })
	if !recovering(func() { _, _ = client.Chat(t.Context(), Request{}) }) {
		t.Fatal("launcher did not run")
	}
	if err := runResult(t.Context(), cfg, nil); err != nil {
		t.Fatalf("slot after panic: %v", err)
	}
	if err := runResult(t.Context(), cfg, nil); !IsPaused(err) {
		t.Fatalf("third run: %v", err)
	}
}

// Local refusals must neither spend an upstream attempt nor change its backoff.
// The third allowed attempt is the successful recovery after two busy answers.
func TestModelAdmissionCooldown(t *testing.T) {
	clock := fakeClock(t)
	cfg := admissionConfig(t, "launcher.cooldown", 1, 3)
	var bodies []map[string]any
	client := NewWith(cfg, captureBodies(t, cfg.API, &bodies, func(n int) *http.Response {
		if n > 2 {
			return nil
		}
		resp := badRequest(`{"error":{"message":"busy"}}`)
		resp.StatusCode = []int{429, 529}[n-1]
		return resp
	}))
	sibling := cfg
	sibling.Model += "-other"
	sibling.ModelLimit.Model = sibling.Model
	t.Cleanup(func() { modelBudgets.Delete([2]string{sibling.ModelLimit.Provider, normalizeGateModel(sibling.Model)}) })
	var siblingBodies []map[string]any
	other := NewWith(sibling, captureBodies(t, cfg.API, &siblingBodies, nil))
	for i, delay := range []time.Duration{busyFirst, 2 * busyFirst} {
		if _, err := client.Chat(t.Context(), Request{}); !IsPaused(err) {
			t.Fatalf("busy response %d: %v", i+1, err)
		}
		if p := HeldActive(cfg); p == nil || p.Until.Sub(now()) != delay {
			t.Fatalf("hold = %v, want %v", p, delay)
		}
		if _, err := client.Chat(t.Context(), Request{}); !IsPaused(err) || len(bodies) != i+1 {
			t.Fatalf("during hold: %v, sends=%d", err, len(bodies))
		}
		if _, err := other.Chat(t.Context(), Request{}); err != nil {
			t.Fatalf("sibling during hold: %v", err)
		}
		clock.add(delay)
	}
	if _, err := client.Chat(t.Context(), Request{}); err != nil || Held(cfg) != nil || len(bodies) != 3 {
		t.Fatalf("recovery: %v, hold=%v sends=%d", err, Held(cfg), len(bodies))
	}
}
