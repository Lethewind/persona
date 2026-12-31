package node

import (
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

// primeCodexHome performs a real completed scan so later list passes observe a
// fresh verified home without reaching into the owner's private maps.
func primeCodexHome(index *codexhome.HomeIndex, home string, ok, absent bool, freshFor time.Duration) {
	_, _, _ = index.Scan(home, time.Now().Add(time.Second), func(*codexhome.ScanRun, int) (time.Duration, bool, bool) {
		return freshFor, ok, absent
	}, nil)
}

// blockHomeProbe starts a real blocked probe and returns its entered signal and
// release function.
func blockHomeProbe(index *codexhome.HomeIndex, home string) (started <-chan struct{}, release func()) {
	entered := make(chan struct{})
	unblock := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		index.Probe(home, time.Now().Add(time.Hour), func() []string {
			close(entered)
			<-unblock
			return nil
		})
		close(finished)
	}()
	var once sync.Once
	return entered, func() {
		once.Do(func() {
			close(unblock)
			<-finished
		})
	}
}

// fillHomeScanSlotsForTest occupies every bounded worker slot with real scans
// of distinct nonexistent homes and returns a release+wait function.
func fillHomeScanSlotsForTest() func() {
	release := make(chan struct{})
	entered := make(chan struct{}, codexhome.ScanSlots)
	done := make(chan struct{}, codexhome.ScanSlots)
	index := codexhome.NewHomeIndex(0, 0, 0)
	root := "/nonexistent-persona-scan-slot-fixture"
	for i := range codexhome.ScanSlots {
		home := filepath.Join(root, string(rune('a'+i)))
		go func() {
			index.Scan(home, time.Now().Add(time.Hour), func(*codexhome.ScanRun, int) (time.Duration, bool, bool) {
				entered <- struct{}{}
				<-release
				return 0, false, false
			}, nil)
			done <- struct{}{}
		}()
	}
	for range codexhome.ScanSlots {
		<-entered
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			close(release)
			for range codexhome.ScanSlots {
				<-done
			}
		})
	}
}
