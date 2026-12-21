package gitops

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestGitPlaceBlockedReadsDoNotStarveHealthyRepos(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, gitPlaceReaders)
	c := newGitPlaceCache(func(cwd string) gitPlace {
		if cwd == "/healthy" {
			return gitPlace{root: "/healthy", worktree: "/healthy", branch: "main"}
		}
		entered <- struct{}{}
		<-release
		return gitPlace{branch: "stalled"}
	})
	c.stallAfter = 25 * time.Millisecond
	defer func() {
		close(release)
		for i := range gitPlaceReaders {
			awaitGitPlace(t, c, fmt.Sprintf("/hung-%d", i))
		}
	}()

	for i := range gitPlaceReaders {
		c.lookup(fmt.Sprintf("/hung-%d", i))
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("blocked reader did not start")
		}
	}

	// Wait until stalled readers are moved off the normal active pool.
	deadline := time.Now().Add(time.Second)
	for {
		c.mu.Lock()
		stalled := c.stalled
		active := c.active
		c.mu.Unlock()
		if stalled == gitPlaceReaders && active == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("blocked readers did not transition to stalled pool: active=%d stalled=%d", active, stalled)
		}
		runtime.Gosched()
	}

	got := awaitGitPlace(t, c, "/healthy")
	if got.branch != "main" {
		t.Fatalf("healthy repo starved by blocked readers: got %+v", got)
	}
}

func TestGitPlaceStalledPoolRemainsBounded(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	c := newGitPlaceCache(func(string) gitPlace {
		calls.Add(1)
		<-release
		return gitPlace{}
	})
	c.stallAfter = 5 * time.Millisecond
	totalLimit := gitPlaceReaders + gitPlaceStalledLimit
	defer func() {
		close(release)
		c.mu.Lock()
		keys := make([]string, 0, len(c.entries))
		for k := range c.entries {
			keys = append(keys, k)
		}
		c.mu.Unlock()
		for _, k := range keys {
			awaitGitPlace(t, c, k)
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for i := range totalLimit * 3 {
		c.lookup(fmt.Sprintf("/hung-%d", i))
		if int(calls.Load()) >= totalLimit {
			break
		}
		// Allow stall timers to promote active readers until stalled cap fills.
		for {
			c.mu.Lock()
			canContinue := c.active < gitPlaceReaders || c.stalled >= gitPlaceStalledLimit
			c.mu.Unlock()
			if canContinue || time.Now().After(deadline) {
				break
			}
			runtime.Gosched()
		}
	}
	for i := totalLimit * 3; i < totalLimit*4; i++ {
		c.lookup(fmt.Sprintf("/extra-%d", i))
	}
	if got := int(calls.Load()); got > totalLimit {
		t.Fatalf("started %d blocked readers, exceeds cap %d", got, totalLimit)
	}
}
