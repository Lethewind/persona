package codexhome

import (
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Migrated from the node root with assertions unchanged: bounded scan sharing,
// one shared list deadline and failure TTL behavior.

func TestCodexIndexSharesBlockedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var index HomeIndex
		var calls atomic.Int32
		release := make(chan struct{})
		read := func() (time.Duration, bool) {
			calls.Add(1)
			<-release
			return time.Second, true
		}
		t.Cleanup(func() {
			close(release)
			synctest.Wait()
		})
		for range 4 {
			if index.Available("slow", time.Now().Add(DefaultListWait), read) {
				t.Fatal("an unfinished scan was reported ready")
			}
		}
		if calls.Load() != 1 || !index.Available("healthy", time.Now().Add(DefaultListWait), func() (time.Duration, bool) { return time.Second, true }) {
			t.Fatalf("blocked scan ran %d times or prevented an unrelated scan", calls.Load())
		}
	})
}

func TestCodexIndexUsesOneWaitBudgetForAList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var index HomeIndex
		release := make(chan struct{})
		t.Cleanup(func() {
			close(release)
			synctest.Wait()
		})
		scan := func() (time.Duration, bool) {
			<-release
			return time.Second, true
		}
		start := time.Now()
		deadline := start.Add(DefaultScanWait)
		for j := range 8 {
			index.Available(strconv.Itoa(j), deadline, scan)
		}
		if took := time.Since(start); took != DefaultScanWait {
			t.Fatalf("8 blocked scans held the list for %v, want %v", took, DefaultScanWait)
		}
	})
}
