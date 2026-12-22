package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestSwitchRapidStateMachine checks the small switch state group against a
// sequential model: successful and failed loads/refreshes, successful and
// failed writes, and a read that started before a newer write. The clock never
// moves, so State cannot start a background refresh; every operation is
// synchronous and needs no sleeps or timing guesses.
func TestSwitchRapidStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		clock := newControlledClock()
		cache := New(time.Minute)
		var readEnabled, readExplicit, readOK bool
		var writeErr error

		sw := NewSwitch(time.Minute, clock.now, cache, nil, func() (bool, bool, bool) {
			return readEnabled, readExplicit, readOK
		}, func(context.Context, bool) error {
			return writeErr
		})

		readEnabled = rapid.Bool().Draw(rt, "initialEnabled")
		readExplicit = rapid.Bool().Draw(rt, "initialExplicit")
		readOK = true
		sw.Load()

		modelEnabled := readEnabled
		modelExplicit := readExplicit
		var modelVersion uint64
		var modelCacheGen uint64

		assertModel := func() {
			enabled, explicit := sw.State()
			if enabled != modelEnabled || explicit != modelExplicit {
				rt.Fatalf("State = (%v, %v), want (%v, %v)", enabled, explicit, modelEnabled, modelExplicit)
			}
			sw.mu.Lock()
			version := sw.version
			sw.mu.Unlock()
			if version != modelVersion {
				rt.Fatalf("version = %d, want %d", version, modelVersion)
			}
			cache.mu.Lock()
			gen := cache.gen
			cache.mu.Unlock()
			if gen != modelCacheGen {
				rt.Fatalf("cache generation = %d, want %d", gen, modelCacheGen)
			}
		}

		for range 40 {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // startup-style Load
				readEnabled = rapid.Bool().Draw(rt, "loadEnabled")
				readExplicit = rapid.Bool().Draw(rt, "loadExplicit")
				readOK = rapid.Bool().Draw(rt, "loadOK")
				sw.Load()
				if readOK {
					modelEnabled, modelExplicit = readEnabled, readExplicit
				}
			case 1: // synchronous TTL refresh
				readEnabled = rapid.Bool().Draw(rt, "refreshEnabled")
				readExplicit = rapid.Bool().Draw(rt, "refreshExplicit")
				readOK = rapid.Bool().Draw(rt, "refreshOK")
				sw.Refresh()
				if readOK {
					modelEnabled, modelExplicit = readEnabled, readExplicit
				}
			case 2: // user write, successful or failed
				enabled := rapid.Bool().Draw(rt, "setEnabled")
				fails := rapid.Bool().Draw(rt, "setFails")
				writeErr = nil
				if fails {
					writeErr = errors.New("injected write failure")
				}
				err := sw.Set(context.Background(), enabled)
				if fails {
					if err == nil {
						rt.Fatalf("failed Set returned nil error")
					}
				} else {
					if err != nil {
						rt.Fatalf("Set: %v", err)
					}
					modelEnabled, modelExplicit = enabled, true
					modelVersion++
					modelCacheGen++
				}
				writeErr = nil
			case 3: // read started before the write, released afterwards
				oldVersion := sw.version
				enabled := rapid.Bool().Draw(rt, "staleSetEnabled")
				if err := sw.Set(context.Background(), enabled); err != nil {
					rt.Fatalf("Set before stale refresh: %v", err)
				}
				modelEnabled, modelExplicit = enabled, true
				modelVersion++
				modelCacheGen++
				readEnabled = rapid.Bool().Draw(rt, "staleReadEnabled")
				readExplicit = rapid.Bool().Draw(rt, "staleReadExplicit")
				readOK = true
				sw.refresh(oldVersion)
			}
			assertModel()
		}
	})
}
