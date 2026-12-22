package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

func TestUpdateConfig_ConcurrentHubPageAndWarmPoolRace(t *testing.T) {
	memsrc.ClearPagePoolCache()
	a := populateSyntheticScaleApp(t, 120, 12)
	t.Cleanup(func() {
		waitWarmMemoryPool(t, a)
	})

	configs := []json.RawMessage{
		json.RawMessage(`{"pause_background":true,"claims_read":"on","standing_profile":"applicability","wire_applicability":true}`),
		json.RawMessage(`{"pause_background":true,"claims_read":"off","standing_profile":"legacy","wire_applicability":false}`),
		json.RawMessage(`{"pause_background":true,"claims_read":"on","standing_profile":"core15","wire_applicability":false}`),
		json.RawMessage(`{"pause_background":true,"claims_read":"on","standing_profile":"applicability","wire_applicability":true}`),
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	// Reader goroutines continuously paginate through memoryPageCtx (which invokes
	// memsrc.HubPageWithContext) while config switches invalidate caches and start
	// background warmMemoryPoolAsync workers.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			for i := 0; i < 12; i++ {
				res, _, err := a.memoryPageCtx(ctx, memsrc.Params{
					Contribution: memorySourceID,
					Limit:        20,
				})
				if err != nil {
					errCh <- err
					return
				}
				if res.HasMore && res.After != "" {
					if _, _, err := a.memoryPageCtx(ctx, memsrc.Params{
						Contribution: memorySourceID,
						Limit:        20,
						After:        res.After,
					}); err != nil {
						errCh <- err
						return
					}
				}
			}
		}()
	}

	// Config-writer goroutine flips claims_read, standing_profile, and wire_applicability.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for round := 0; round < 3; round++ {
			for _, raw := range configs {
				if err := a.UpdateConfig(raw); err != nil {
					errCh <- err
					return
				}
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent UpdateConfig / HubPageWithContext error: %v", err)
	}

	// Settle on applicability + claims_read=on + wire_applicability=true and wait
	// for the triggered warmMemoryPoolAsync worker to complete.
	finalCfg := json.RawMessage(`{"pause_background":true,"claims_read":"on","standing_profile":"applicability","wire_applicability":true}`)
	if err := a.UpdateConfig(finalCfg); err != nil {
		t.Fatalf("final UpdateConfig error: %v", err)
	}
	waitWarmMemoryPool(t, a)

	res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution: memorySourceID,
		Limit:        20,
	})
	if err != nil {
		t.Fatalf("post-settle memoryPageCtx error: %v", err)
	}
	if res.StandingBytes != memsrc.ApplicabilityMaxResidentBytes {
		t.Fatalf("post-settle StandingBytes = %d, want %d (stale config snapshot leaked)", res.StandingBytes, memsrc.ApplicabilityMaxResidentBytes)
	}

	// Flip back to legacy and confirm no applicability snapshot leaks through.
	legacyCfg := json.RawMessage(`{"pause_background":true,"claims_read":"off","standing_profile":"legacy","wire_applicability":false}`)
	if err := a.UpdateConfig(legacyCfg); err != nil {
		t.Fatalf("legacy UpdateConfig error: %v", err)
	}
	waitWarmMemoryPool(t, a)

	resLegacy, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution: memorySourceID,
		Limit:        20,
	})
	if err != nil {
		t.Fatalf("post-legacy memoryPageCtx error: %v", err)
	}
	if resLegacy.StandingBytes != 0 {
		t.Fatalf("post-legacy StandingBytes = %d, want 0 (stale applicability snapshot leaked)", resLegacy.StandingBytes)
	}
}

func TestUpdateConfig_NilContextDoesNotPanic(t *testing.T) {
	a := &app{}
	raw := json.RawMessage(`{"pause_background":true,"claims_read":"on","standing_profile":"applicability","wire_applicability":true}`)
	if err := a.UpdateConfig(raw); err != nil {
		t.Fatalf("UpdateConfig on nil-context app returned error: %v", err)
	}
}
