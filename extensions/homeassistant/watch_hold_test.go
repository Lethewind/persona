package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestWatchDoorHold(test *testing.T) {
	originalUnit := holdUnit
	holdUnit = 10 * time.Millisecond
	defer func() { holdUnit = originalUnit }()
	server := newRichHA(test)
	application := richApp(test, server, Config{Watches: []string{
		"binary_sensor.door_* from=off to=on for=1m",
		"binary_sensor.threshold from=off to=on attr=battery >50 for=1m",
	}})
	watch := application.watch
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watch.run(ctx)
	waitFor(test, "watch subscription", func() bool {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		return watch.connected
	})

	const quiet = "binary_sensor.door_quiet"
	const updated = "binary_sensor.door_updated"
	const closed = "binary_sensor.door_closed"
	const threshold = "binary_sensor.threshold"
	state := func(entity, value string, battery int) *State {
		return st(entity, value, map[string]any{"battery": battery})
	}
	start := time.Now()
	for _, entity := range []string{quiet, updated, closed, threshold} {
		server.push(entity, state(entity, "off", 90), state(entity, "on", 90))
	}
	waitFor(test, "four active holds", func() bool {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		return len(watch.timers) == 4
	})
	rule := watch.rules()[0]
	key := rule.ID + "|" + updated
	watch.mu.Lock()
	original := watch.timers[key]
	watch.mu.Unlock()
	time.Sleep(rule.holdFor() / 2)
	server.push(updated, state(updated, "on", 90), state(updated, "on", 89))
	server.push(closed, state(closed, "on", 90), state(closed, "off", 90))
	server.push(threshold, state(threshold, "on", 90), state(threshold, "on", 50))
	waitFor(test, "threshold update", func() bool {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		return watch.last[threshold].attr("battery") == "50"
	})
	watch.mu.Lock()
	if original == nil || watch.timers[key] != original || len(watch.timers) != 2 {
		test.Errorf("after updates: %d timers, original retained = %v", len(watch.timers), watch.timers[key] == original)
	}
	watch.mu.Unlock()
	waitFor(test, "hold expiry", func() bool {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		return len(watch.timers) == 0
	})
	watch.mu.Lock()
	defer watch.mu.Unlock()
	counts := map[string]int{}
	for _, queued := range watch.queue {
		counts[queued.Entity]++
		test.Logf("%s queued at %v, hold %v", queued.Entity, queued.At.Sub(start), rule.holdFor())
	}
	test.Logf("quiet, battery, closed, threshold: %d/%d/%d/%d", counts[quiet], counts[updated], counts[closed], counts[threshold])
	if counts[quiet] != 1 || counts[updated] != 1 || counts[closed] != 0 || counts[threshold] != 0 {
		test.Errorf("unexpected reminders: %v", counts)
	}
}

func TestWatchHoldDeadline(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		watch := newApp(test.Logf).watch
		watch.setSettings([]string{"binary_sensor.* from=off to=on for=1m"})
		start := time.Now()
		for _, entity := range []string{"binary_sensor.quiet", "binary_sensor.updated"} {
			watch.change(entity, st(entity, "off", nil), *st(entity, "on", nil))
		}
		time.Sleep(30 * time.Second)
		const entity = "binary_sensor.updated"
		watch.change(entity, st(entity, "on", nil), *st(entity, "on", map[string]any{"battery": 89}))
		time.Sleep(30 * time.Second)
		synctest.Wait()
		watch.mu.Lock()
		defer watch.mu.Unlock()
		if len(watch.queue) != 2 {
			test.Fatalf("at the original deadline got %d reminders, want 2", len(watch.queue))
		}
		for _, queued := range watch.queue {
			test.Logf("%s queued at %v", queued.Entity, queued.At.Sub(start))
			if queued.At.Sub(start) != time.Minute {
				test.Errorf("unexpected deadline for %s", queued.Entity)
			}
		}
	})
}

func TestWatchFromOnlyHold(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		const closed = "binary_sensor.closed"
		const updated = "binary_sensor.updated"
		const idle = "binary_sensor.idle"
		watch := newApp(test.Logf).watch
		watch.setSettings([]string{"binary_sensor.* from=off for=1m"})
		start := time.Now()
		for _, entity := range []string{closed, updated} {
			watch.change(entity, st(entity, "off", nil), *st(entity, "on", nil))
		}
		watch.mu.Lock()
		started := len(watch.timers)
		watch.mu.Unlock()
		if started != 2 {
			test.Fatalf("started %d holds, want 2", started)
		}
		time.Sleep(30 * time.Second)
		watch.change(closed, st(closed, "on", nil), *st(closed, "off", nil))
		watch.change(updated, st(updated, "on", nil), *st(updated, "on", map[string]any{"battery": 89}))
		watch.change(idle, st(idle, "off", nil), *st(idle, "off", map[string]any{"battery": 89}))
		watch.mu.Lock()
		active := len(watch.timers)
		watch.mu.Unlock()
		if active != 1 {
			test.Errorf("after 30s got %d holds, want only the open door", active)
		}
		time.Sleep(30 * time.Second)
		synctest.Wait()
		watch.mu.Lock()
		defer watch.mu.Unlock()
		for _, queued := range watch.queue {
			test.Logf("%s queued at %v", queued.Entity, queued.At.Sub(start))
		}
		if len(watch.queue) != 1 || watch.queue[0].Entity != updated || watch.queue[0].At.Sub(start) != time.Minute {
			test.Errorf("expected only the open door at 1m, got %d reminders", len(watch.queue))
		}
	})
}

func TestWatchStaleHoldCallback(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		const entity = "binary_sensor.door"
		watch := newApp(test.Logf).watch
		watch.setSettings([]string{entity + " from=off to=on for=1m"})
		key := watch.rules()[0].ID + "|" + entity
		open := func() { watch.change(entity, st(entity, "off", nil), *st(entity, "on", nil)) }
		open()
		time.Sleep(30 * time.Second)
		watch.mu.Lock()
		delete(watch.timers, key)
		watch.mu.Unlock()
		open()
		watch.mu.Lock()
		replacement := watch.timers[key]
		watch.mu.Unlock()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		watch.mu.Lock()
		preserved := len(watch.queue) == 0 && replacement != nil && watch.timers[key] == replacement
		watch.mu.Unlock()
		if !preserved {
			test.Fatal("stale callback fired or removed the replacement hold")
		}
		time.Sleep(30 * time.Second)
		synctest.Wait()
		watch.mu.Lock()
		defer watch.mu.Unlock()
		if len(watch.queue) != 1 || len(watch.timers) != 0 {
			test.Fatal("replacement hold did not fire exactly once")
		}
	})
}
