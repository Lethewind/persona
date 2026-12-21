//go:build !node_shard || node_launcher

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func fakeLauncherScanOutput(names ...string) []byte {
	var body strings.Builder
	for _, name := range names {
		body.WriteString(name)
		body.WriteByte('\n')
	}
	return []byte(launcherBegin + body.String() + strings.Repeat("\x1d", 9) + launcherEnd)
}

func TestSetExtraPathInvalidatesLauncherCacheOnChange(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)

	launcherCache.Lock()
	launcherCache.at = time.Now()
	launcherCache.list = []proto.Launcher{{Name: "cached"}}
	baseGen, baseInv := launcherCache.generation, launcherCache.invalidated
	launcherCache.Unlock()
	lastPathScan.Lock()
	lastPathScan.got = &pathScan{list: []proto.Launcher{{Name: "path-cached"}}}
	lastPathScan.Unlock()

	dir := t.TempDir()
	n := &Node{home: dir}

	// Changing extra_path clears cache freshness and bumps invalidated without forging a new discovery generation.
	n.setExtraPath([]string{filepath.Join(dir, "bin")})
	launcherCache.Lock()
	if !launcherCache.at.IsZero() || launcherCache.generation != baseGen || launcherCache.invalidated != baseInv+1 {
		launcherCache.Unlock()
		t.Fatalf("setExtraPath cache state = at:%v gen:%d->%d inv:%d->%d; want zero at, unchanged gen, inv+1",
			launcherCache.at, baseGen, launcherCache.generation, baseInv, launcherCache.invalidated)
	}
	launcherCache.at = time.Now()
	afterGen, afterInv := launcherCache.generation, launcherCache.invalidated
	launcherCache.Unlock()
	lastPathScan.Lock()
	if lastPathScan.got != nil {
		lastPathScan.Unlock()
		t.Fatal("setExtraPath did not clear lastPathScan.got")
	}
	lastPathScan.Unlock()

	// Applying the same extra_path again is a no-op and preserves the warm cache.
	n.setExtraPath([]string{filepath.Join(dir, "bin")})
	launcherCache.Lock()
	defer launcherCache.Unlock()
	if launcherCache.at.IsZero() || launcherCache.generation != afterGen || launcherCache.invalidated != afterInv {
		t.Fatalf("unchanged setExtraPath invalidated warm launcherCache: at=%v gen=%d->%d inv=%d->%d",
			launcherCache.at, afterGen, launcherCache.generation, afterInv, launcherCache.invalidated)
	}
}

func TestSetExtraPathInvalidationDoesNotShortCircuitForcedRefresh(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)

	launcherCache.Lock()
	launcherCache.at = time.Now()
	launcherCache.list = []proto.Launcher{{Name: "pre-invalidation"}}
	baseGen := launcherCache.generation
	launcherCache.Unlock()

	var scans atomic.Int32
	scanLaunchersFunc = func(context.Context) ([]byte, error) {
		scans.Add(1)
		return fakeLauncherScanOutput("post-extra-path"), nil
	}

	dir := t.TempDir()
	n := &Node{home: dir}

	// setExtraPath invalidates without bumping generation; forced refresh must still run a fresh scan.
	n.setExtraPath([]string{filepath.Join(dir, "bin")})
	got, err := n.launchers(context.Background(), true)
	if err != nil {
		t.Fatalf("forced refresh err = %v", err)
	}
	if scans.Load() != 1 {
		t.Fatalf("scan count = %d, want 1", scans.Load())
	}
	if !slices.ContainsFunc(got, func(l proto.Launcher) bool { return l.Name == "post-extra-path" }) ||
		slices.ContainsFunc(got, func(l proto.Launcher) bool { return l.Name == "pre-invalidation" }) {
		t.Fatalf("forced refresh after setExtraPath = %v, want post-extra-path", got)
	}
	launcherCache.Lock()
	gotGen := launcherCache.generation
	launcherCache.Unlock()
	if gotGen != baseGen+1 {
		t.Fatalf("generation after published discovery = %d, want %d", gotGen, baseGen+1)
	}
}

func TestSetExtraPathInvalidationDuringInFlightScanForcesRescanForConcurrentRefresh(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)

	launcherCache.Lock()
	launcherCache.at = time.Now()
	launcherCache.list = []proto.Launcher{{Name: "initial"}}
	baseGen := launcherCache.generation
	launcherCache.Unlock()

	scan1Started := make(chan struct{})
	releaseScan1 := make(chan struct{})
	var scans atomic.Int32
	scanLaunchersFunc = func(context.Context) ([]byte, error) {
		n := scans.Add(1)
		if n == 1 {
			close(scan1Started)
			<-releaseScan1
			return fakeLauncherScanOutput("stale-pre-extra-path"), nil
		}
		return fakeLauncherScanOutput("fresh-post-extra-path"), nil
	}

	dir := t.TempDir()
	n := &Node{home: dir}

	type answer struct {
		list []proto.Launcher
		err  error
	}
	r1Done := make(chan answer, 1)
	go func() {
		list, err := n.launchers(context.Background(), true)
		r1Done <- answer{list: list, err: err}
	}()

	select {
	case <-scan1Started:
	case <-time.After(5 * time.Second):
		close(releaseScan1)
		t.Fatal("first scan did not start")
	}

	// Invalidate via setExtraPath while scan #1 is still running.
	n.setExtraPath([]string{filepath.Join(dir, "bin")})

	// A second concurrent forced refresh joins the in-flight singleflight group.
	r2Queued := make(chan struct{})
	r2Ctx := context.WithValue(context.Background(), launcherFetchObserverKey{}, func() { close(r2Queued) })
	r2Done := make(chan answer, 1)
	go func() {
		list, err := n.launchers(r2Ctx, true)
		r2Done <- answer{list: list, err: err}
	}()

	select {
	case <-r2Queued:
	case <-time.After(5 * time.Second):
		close(releaseScan1)
		t.Fatal("second forced refresh did not join singleflight")
	}

	// Complete the stale scan #1; both callers must observe invalidation, re-scan, and receive fresh-post-extra-path.
	close(releaseScan1)

	for name, ch := range map[string]chan answer{"first": r1Done, "second": r2Done} {
		select {
		case got := <-ch:
			if got.err != nil {
				t.Fatalf("%s refresh err = %v", name, got.err)
			}
			if !slices.ContainsFunc(got.list, func(l proto.Launcher) bool { return l.Name == "fresh-post-extra-path" }) ||
				slices.ContainsFunc(got.list, func(l proto.Launcher) bool { return l.Name == "stale-pre-extra-path" || l.Name == "initial" }) {
				t.Fatalf("%s refresh = %v, want fresh-post-extra-path", name, got.list)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s refresh timed out", name)
		}
	}

	if got := scans.Load(); got != 2 {
		t.Fatalf("scan count = %d, want 2 (stale scan + post-invalidation rescan)", got)
	}
	launcherCache.Lock()
	cachedList, cachedAt, cachedGen := launcherCache.list, launcherCache.at, launcherCache.generation
	launcherCache.Unlock()
	if cachedAt.IsZero() || cachedGen != baseGen+1 ||
		!slices.ContainsFunc(cachedList, func(l proto.Launcher) bool { return l.Name == "fresh-post-extra-path" }) {
		t.Fatalf("final cache = list:%v at:%v gen:%d (base %d); want fresh-post-extra-path with gen %d",
			cachedList, cachedAt, cachedGen, baseGen, baseGen+1)
	}
}

// An ordinary launchers.list answers an expired list at once while one background scan reads it again, and tells the hub
// when that read changed it: a slow login shell must not hold it up to the hub's timeout. A refresh, an invalidated list
// and one an edited startup file made wrong (expired or not) still wait for the scan. A background read that finds the
// same list neither notifies nor drops agentExecutable's remembered login-shell misses; a refresh does drop them.
func TestLaunchersListAnswersAnExpiredListWhileItIsReadAgain(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)
	n, _ := testNode(t)
	fh := withFakeHub(t, n)
	changes := func() int {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		return strings.Count(strings.Join(fh.events, ","), "launchers.changed")
	}
	launcherCache.Lock()
	launcherCache.at, launcherCache.failed = time.Now().Add(-launcherListTTL-time.Minute), false
	launcherCache.list = []proto.Launcher{{Name: "old"}}
	launcherCache.Unlock()
	var scans atomic.Int32
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	scanLaunchersFunc = func(context.Context) ([]byte, error) {
		name := fmt.Sprint("read-", scans.Add(1))
		<-gate
		return fakeLauncherScanOutput(name), nil
	}
	list := func(want string, params map[string]any) {
		t.Helper()
		done := make(chan string, 1)
		go func() {
			raw, _ := json.Marshal(params)
			res, err := n.handle(context.Background(), "launchers.list", raw)
			b, _ := json.Marshal(res)
			done <- fmt.Sprint(string(b), err)
		}()
		select {
		case got := <-done:
			if !strings.Contains(got, `"name":"`+want+`"`) {
				t.Fatalf("launchers.list %v = %s, want %s", params, got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("launchers.list %v waited for the login shell, want %s", params, want)
		}
	}
	list("old", nil)
	list("old", nil)
	waitFor(t, "the background scan", func() bool { return scans.Load() == 1 })
	release()
	waitFor(t, "launchers.changed after the background scan", func() bool { return changes() == 1 })
	list("read-1", nil)
	list("read-2", map[string]any{"refresh": true})
	invalidateLauncherCache()
	list("read-3", nil)
	launcherCache.Lock()
	launcherCache.rc, launcherCache.rcChecked = "an edited ~/.zshrc", time.Time{}
	launcherCache.Unlock()
	list("read-4", nil)
	launcherCache.Lock()
	launcherCache.at = time.Now().Add(-launcherListTTL - time.Minute)
	launcherCache.rcAt, launcherCache.rc, launcherCache.rcChecked = launcherCache.at, "an edited ~/.zshrc", time.Time{}
	launcherCache.Unlock()
	list("read-5", nil)

	const missing = "persona-test-missing-cli"
	var shells atomic.Int32
	oldShell := shellAgentPathFunc
	t.Cleanup(func() { shellAgentPathFunc = oldShell })
	shellAgentPathFunc = func(_ context.Context, bin string) (string, bool) { // a settled miss
		if bin == missing {
			shells.Add(1)
		}
		return "", true
	}
	missed := func(want int32) {
		t.Helper()
		if _, err := agentExecutable(missing); err == nil || shells.Load() != want {
			t.Fatalf("agentExecutable(%s) = %v after %d login shells, want a miss after %d", missing, err, shells.Load(), want)
		}
	}
	missed(1)
	missed(1)
	next := make(chan struct{}, 4) // each scan from here on waits for one
	scanLaunchersFunc = func(context.Context) ([]byte, error) {
		scans.Add(1)
		<-next
		return fakeLauncherScanOutput("read-5"), nil
	}
	expire := func(ago time.Duration, failed bool) {
		launcherCache.Lock()
		launcherCache.at, launcherCache.failed = time.Now().Add(-ago), failed
		launcherCache.Unlock()
	}
	idle := func(want int32) {
		waitFor(t, fmt.Sprint(want, " scans with none in flight"), func() bool {
			launcherCache.Lock()
			defer launcherCache.Unlock()
			return scans.Load() == want && !launcherCache.fetching
		})
	}
	next <- struct{}{}
	expire(launcherListTTL+time.Minute, false)
	list("read-5", nil)
	idle(6)
	missed(1)
	launcherCache.Lock()
	launcherCache.rc, launcherCache.rcChecked = "another edit", time.Time{}
	launcherCache.Unlock()
	next <- struct{}{}
	list("read-5", nil) // the same list, read again for the rc edit
	missed(2)
	// A failed read past its retry is answered at once and read again in the background; a refresh joins that read.
	expire(launcherRetry+time.Second, true)
	list("read-5", nil)
	waitFor(t, "the background retry", func() bool { return scans.Load() == 8 })
	joined, refreshed := make(chan struct{}), make(chan []proto.Launcher, 1)
	go func() {
		ls, _ := n.shellLaunchers(context.WithValue(context.Background(), launcherFetchObserverKey{}, func() { close(joined) }), true)
		refreshed <- ls
	}()
	<-joined
	next <- struct{}{}
	if ls := <-refreshed; len(ls) != 1 || ls[0].Name != "read-5" {
		t.Fatalf("a refresh joining the background retry = %+v, want read-5", ls)
	}
	idle(8)
	missed(3)
	expire(launcherListTTL+time.Minute, false)
	list("read-5", map[string]any{"cache_only": true})
	launcherCache.Lock()
	fetching := launcherCache.fetching
	launcherCache.Unlock()
	if got, changed := scans.Load(), changes(); got != 8 || changed != 1 || fetching {
		t.Fatalf("%d scans (one in flight: %t) and %d launchers.changed, want 8, none and 1: one changed background read (the "+
			"only change notified), a refresh, an invalidation, two rc edits, an unchanged background read, an rc edit of an "+
			"unchanged list, a background retry a refresh shared, and no read for cache_only", got, fetching, changed)
	}
}
