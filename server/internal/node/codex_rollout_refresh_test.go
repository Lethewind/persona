//go:build !node_shard || node_codex

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexListKeepsHistoryDuringTitleReload(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	for _, reader := range []string{"foreground", "index warm-up"} {
		t.Run(reader, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := boundedTestNode(t)
				home := canonicalCodexHome(n.codexHome(), n.home)
				const (
					id       = "bef00000-0000-4000-8000-000000000008"
					other    = "bef00000-0000-4000-8000-000000000009"
					oldTitle = "Original name"
					newTitle = "Updated name"
				)
				now := time.Now()
				writeCodexTestRollout(t, home, id, n.home, "codex-tui", "cli", now)
				writeCodexTestRollout(t, home, other, n.home, "codex-tui", "cli", now)
				path := filepath.Join(home, "session_index.jsonl")
				original := fmt.Sprintf("{\"id\":%q,\"thread_name\":%q}\n", id, oldTitle)
				writeIndex := func(contents string, mtime time.Time) {
					t.Helper()
					if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Chtimes(path, mtime, mtime); err != nil {
						t.Fatal(err)
					}
				}
				writeIndex(original, now.Add(-time.Minute))

				var logs bytes.Buffer
				index := &n.codices.index
				index.logf = log.New(&logs, "", 0).Printf
				assertList := func(wantTitle string) {
					t.Helper()
					pass := newCodexListPass()
					rows := make(chan []proto.Session, 1)
					go func() { rows <- n.codexSessionsIn(map[string]bool{}, pass) }()
					select {
					case listed := <-rows:
						if pass.homeUnavailable(home) || strings.Contains(logs.String(), "codex home unavailable") {
							t.Fatalf("title reload made the home unavailable: %s", logs.String())
						}
						for _, thread := range []string{id, other} {
							row := requireCodexSession(t, listed, thread)
							if row.Status != proto.StatusOffline || row.SourceKind != "codex_history" || !row.Capabilities.Read {
								t.Fatalf("history row lost its status or read capability: %+v", row)
							}
							if thread == id && row.Title != wantTitle {
								t.Fatalf("title = %q, want %q", row.Title, wantTitle)
							}
						}
					case <-time.After(2 * time.Second):
						t.Fatal("list waited for the blocked title read")
					}
				}
				assertList(oldTitle)
				writeIndex(original+fmt.Sprintf("{\"id\":%q,\"thread_name\":%q}\n", id, newTitle), now)

				entered, release := make(chan struct{}), make(chan struct{})
				markEntered := sync.OnceFunc(func() { close(entered) })
				unblock := sync.OnceFunc(func() { close(release) })
				openIndex := func(name string) (*os.File, error) {
					if name == path {
						markEntered()
						<-release
					}
					return os.Open(name)
				}
				previousOpen := openThreadTitleIndex.Swap(&openIndex)
				t.Cleanup(func() {
					unblock()
					synctest.Wait()
					openThreadTitleIndex.Store(previousOpen)
				})
				if reader == "index warm-up" {
					index.mu.Lock()
					index.homes[home].fresh = time.Time{}
					index.mu.Unlock()
					go n.indexCodexHome(home, time.Now().Add(codexHomeListWait))
				} else {
					go threadTitle(home, id)
				}
				select {
				case <-entered:
				case <-time.After(2 * time.Second):
					t.Fatal("title reload did not reach the open hook")
				}
				assertList(oldTitle)
				// Even after index freshness expires, a new index run must not wait for title I/O.
				synctest.Sleep(time.Second)
				assertList(oldTitle)

				unblock()
				synctest.Wait()
				assertList(newTitle)
				match := func(want string) func(string) bool {
					return func(title string) bool { return title == want }
				}
				if got := threadsNamed(home, match(newTitle)); !slices.Equal(got, []string{id}) {
					t.Fatalf("threads named %q = %v, want [%s]", newTitle, got, id)
				}
				if !threadFormerlyNamed(home, id, match(oldTitle)) || threadFormerlyNamed(home, id, match(newTitle)) {
					t.Fatal("former names did not match the previous title only")
				}
			})
		})
	}
}

func TestCodexListTitleLookupUsesPublishedSnapshot(t *testing.T) {
	home := t.TempDir()
	const id = "bef00000-0000-4000-8000-000000000010"
	path := filepath.Join(home, "session_index.jsonl")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("{\"id\":%q,\"thread_name\":\"Named thread\"}\n", id)), 0o600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	openIndex := func(name string) (*os.File, error) {
		if name == path {
			reads++
		}
		return os.Open(name)
	}
	previousOpen := openThreadTitleIndex.Swap(&openIndex)
	t.Cleanup(func() { openThreadTitleIndex.Store(previousOpen) })
	assertTitle := func(pass *codexListPass, want string) {
		t.Helper()
		if got, ok := threadTitleIn(home, id, pass); got != want || !ok {
			t.Fatalf("list title = (%q, %t), want (%q, true)", got, ok, want)
		}
	}
	pass := newCodexListPass()
	assertTitle(pass, "")
	if reads != 0 {
		t.Fatalf("cold list title lookup opened the index %d times", reads)
	}
	if got := threadTitle(home, id); got != "Named thread" || reads != 1 {
		t.Fatalf("fresh title = %q after %d opens, want the indexed title after one open", got, reads)
	}
	// A newer mtime must not cause even a new list pass to open the index.
	next := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, next, next); err != nil {
		t.Fatal(err)
	}
	assertTitle(pass, "")
	assertTitle(newCodexListPass(), "Named thread")
	if reads != 1 {
		t.Fatalf("list title lookup opened the changed index: %d total opens, want 1", reads)
	}
}

func TestCodexListKeepsCompletedRolloutsDuringHomeIndexScan(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	for _, tc := range []struct {
		name         string
		firstScan    bool
		expiredGrace time.Duration
	}{
		{name: "within_grace"},
		{name: "past_grace", expiredGrace: 2 * codexHomeScanWait},
		{name: "first_scan", firstScan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := boundedTestNode(t)
				home := canonicalCodexHome(n.codexHome(), n.home)
				const id = "bef00000-0000-4000-8000-000000000011"
				path := writeCodexTestRollout(t, home, id, n.home, "codex-tui", "cli", time.Now())
				index := &n.codices.index
				var baseline proto.Session
				if tc.firstScan {
					// A rollout lookup can complete before the first home index scan has verified the home.
					if got := rollouts(home); len(got) != 1 {
						t.Fatalf("primed rollout snapshot has %d rows, want 1", len(got))
					}
				} else {
					baseline = requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
					if baseline.Status != proto.StatusOffline || baseline.Capabilities == nil || !baseline.Capabilities.Read {
						t.Fatalf("baseline is not readable history: %+v", baseline)
					}
					index.mu.Lock()
					index.homes[home].fresh = time.Time{}
					index.mu.Unlock()
					synctest.Sleep(codexAppDBRefresh)
				}
				var logs bytes.Buffer
				index.logf = log.New(&logs, "", 0).Printf
				index.mu.Lock()
				index.refreshGrace = tc.expiredGrace
				index.mu.Unlock()
				entered, release := blockCodexGlobsFor(t, n, home, &codexAppDBGlob)
				n.indexCodexHome(home, time.Time{})
				select {
				case <-entered:
				case <-time.After(2 * time.Second):
					t.Fatal("home index did not reach the App database glob")
				}
				cache := rolloutCacheFor(home)
				if cache.refresh.Load() != nil {
					t.Fatal("the App database glob was reached before the rollout refresh ended")
				}
				wantUnavailable := tc.firstScan || tc.expiredGrace > 0
				if !wantUnavailable {
					// Force the list to use the completed byID even though an ordinary lookup would rescan.
					expireRollouts(home, false)
					n.cacheCodexSourcePath(id, path, "")
					if src, ok := n.codexSource(id); !ok || src.path != "" {
						t.Fatal("could not clear the remembered rollout path")
					}
				}
				if tc.expiredGrace > 0 {
					synctest.Sleep(tc.expiredGrace + time.Millisecond)
				}
				index.mu.Lock()
				run := index.homes[home].run
				index.mu.Unlock()
				type listResult struct {
					rows []proto.Session
					pass *codexListPass
				}
				var listed [2]listResult
				results := make(chan listResult, len(listed))
				for range listed {
					go func() {
						pass := newCodexListPass()
						rows := n.codexSessionsIn(map[string]bool{}, pass)
						n.linkCodexSidesIn(rows, pass)
						results <- listResult{rows, pass}
					}()
				}
				for i := range listed {
					select {
					case listed[i] = <-results:
					case <-time.After(2 * time.Second):
						t.Fatal("list waited for the blocked App database glob")
					}
				}
				for _, result := range listed {
					unavailable, refreshing := result.pass.homeUnavailable(home), result.pass.refreshingRollouts(home)
					if unavailable != wantUnavailable || refreshing == wantUnavailable {
						t.Fatalf("home unavailable=%t, refreshing=%t, want %t, %t; log: %s", unavailable, refreshing, wantUnavailable, !wantUnavailable, &logs)
					}
					if !wantUnavailable {
						row := requireCodexSession(t, result.rows, id)
						if row.Status != baseline.Status || row.Title != baseline.Title || row.SourceKind != baseline.SourceKind ||
							row.Capabilities == nil || row.Capabilities.Read != baseline.Capabilities.Read {
							t.Fatalf("history changed during the home index scan: %+v", row)
						}
					} else if tc.firstScan {
						if len(result.rows) != 0 {
							t.Fatalf("unverified home returned history: %+v", result.rows)
						}
					} else {
						assertCodexRefreshUnavailable(t, requireCodexSession(t, result.rows, id))
					}
				}
				if !wantUnavailable {
					if strings.Contains(logs.String(), "codex home unavailable") {
						t.Fatalf("available home logged as unavailable: %s", &logs)
					}
					cache.lock("test-check-rescan")
					rescanned := !cache.at.IsZero()
					cache.unlock()
					if rescanned {
						t.Fatal("list rescanned the expired rollout cache")
					}
				} else if !strings.Contains(logs.String(), "reason=scan_or_probe_stalled snapshot_rows=1") {
					t.Fatalf("unavailable home log = %q, want scan_or_probe_stalled with one completed row", &logs)
				}
				index.mu.Lock()
				sameRun := run != nil && index.homes[home].run == run
				index.mu.Unlock()
				if !sameRun || !n.codexHomeStalled(home) || n.codexHomeReadable(home, time.Now().Add(codexHomeListWait)) {
					t.Fatal("list changed the in-flight index run or non-list home availability")
				}

				release()
				pass := newCodexListPass()
				row := requireCodexSession(t, n.codexSessionsIn(map[string]bool{}, pass), id)
				if pass.homeUnavailable(home) || pass.refreshingRollouts(home) || row.Status != proto.StatusOffline ||
					row.Capabilities == nil || !row.Capabilities.Read {
					t.Fatalf("released home did not recover readable history: %+v", row)
				}
			})
		})
	}
}

func TestCodexListRejectsIneligibleHomeIndexSnapshots(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	for _, tc := range []struct {
		name       string
		previousOK bool
		absent     bool
		noSnapshot bool
		probe      bool
		cacheBusy  bool
	}{
		{name: "previous_scan_failed"},
		{name: "previous_scan_absent", previousOK: true, absent: true},
		{name: "no_completed_snapshot", previousOK: true, noSnapshot: true},
		{name: "probe_in_progress", previousOK: true, probe: true},
		{name: "rollout_cache_busy", previousOK: true, cacheBusy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := boundedTestNode(t)
				home := canonicalCodexHome(n.codexHome(), n.home)
				index := &n.codices.index
				now := time.Now()
				scan := &codexHomeScan{ok: tc.previousOK, absent: tc.absent}
				wantReason := codexHomeStall
				if tc.probe {
					index.probes = map[string]*codexHomeRun{home: {started: now, done: make(chan struct{})}}
					wantReason = codexHomeProbeRunning
				} else {
					scan.run = &codexHomeRun{started: now.Add(-codexHomeScanWait), done: make(chan struct{})}
				}
				index.homes = map[string]*codexHomeScan{home: scan}
				cache := rolloutCacheFor(home)
				cache.lock("test-index-snapshot")
				if !tc.noSnapshot {
					cache.publishCompleted(&rolloutSnapshot{})
				}
				if tc.cacheBusy {
					defer cache.unlock()
				} else {
					cache.unlock()
				}
				pass := newCodexListPass()
				pass.index = index
				ok, absent, failure := n.codexListHomeStatus(home, now.Add(codexHomeListWait), pass)
				if ok || absent || failure.reason != wantReason || pass.refreshingRollouts(home) {
					t.Fatalf("home status = (%t, %t, %q), refreshing=%t, want unavailable with reason %q",
						ok, absent, failure.reason, pass.refreshingRollouts(home), wantReason)
				}
			})
		})
	}
}

func TestCodexListRolloutCacheContention(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	const grace = 20 * time.Millisecond
	for _, tc := range []struct {
		name       string
		held       time.Duration
		wantBusy   bool
		skipHolder bool
	}{
		{name: "within_grace"},
		{name: "unrecorded_holder", skipHolder: true},
		{name: "at_grace", held: grace, wantBusy: true},
		{name: "past_grace", held: grace + time.Millisecond, wantBusy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := boundedTestNode(t)
				home := canonicalCodexHome(n.codexHome(), n.home)
				const (
					id      = "bef00000-0000-4000-8000-000000000012"
					missing = "bef00000-0000-4000-8000-000000000013"
				)
				path := writeCodexTestRollout(t, home, id, n.home, "codex-tui", "cli", time.Now())
				index := &n.codices.index
				index.refreshGrace = grace
				baseline := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
				if baseline.Status != proto.StatusOffline || !baseline.Capabilities.Read {
					t.Fatalf("baseline is not readable history: %+v", baseline)
				}
				var logs bytes.Buffer
				index.logf = log.New(&logs, "", 0).Printf
				expireRollouts(home, false)
				cache := rolloutCacheFor(home)
				unlock := cache.unlock
				if tc.skipHolder {
					// Model the window between acquiring mu and recording the holder.
					cache.mu.Lock()
					unlock = cache.mu.Unlock
				} else {
					cache.lock("test-holder")
				}
				release := sync.OnceFunc(unlock)
				defer release()
				if tc.held > 0 {
					synctest.Sleep(tc.held)
				}

				pass := newCodexListPass()
				rows := make(chan []proto.Session, 1)
				go func() { rows <- n.codexSessionsIn(map[string]bool{}, pass) }()
				var row proto.Session
				select {
				case listed := <-rows:
					row = requireCodexSession(t, listed, id)
				case <-time.After(2 * time.Second):
					t.Fatal("list waited for the rollout cache lock")
				}
				if pass.homeUnavailable(home) != tc.wantBusy || pass.refreshingRollouts(home) == tc.wantBusy {
					t.Fatalf("home unavailable=%t, refreshing=%t, want %t, %t; log: %s",
						pass.homeUnavailable(home), pass.refreshingRollouts(home), tc.wantBusy, !tc.wantBusy, &logs)
				}
				if tc.wantBusy {
					assertCodexRefreshUnavailable(t, row)
					want := fmt.Sprintf("codex home unavailable home=%q reason=rollout_cache_busy snapshot_rows=1 scan_ms=0 probe_ms=0 refresh_ms=0 suppressed=0 holder=test-holder held_ms=%d\n",
						home, tc.held.Milliseconds())
					if got := logs.String(); got != want {
						t.Fatalf("log = %q, want %q", got, want)
					}
				} else {
					if row.Status != baseline.Status || row.Title != baseline.Title || row.SourceKind != baseline.SourceKind ||
						row.Capabilities.Read != baseline.Capabilities.Read || logs.Len() != 0 {
						t.Fatalf("history changed during brief cache contention: %+v; log: %s", row, &logs)
					}
					if snapshot := pass.rolloutSnapshots[home]; snapshot == nil || snapshot != cache.published.Load() {
						t.Fatal("list did not pin the latest completed rollout snapshot")
					}
					if got := rolloutPathIn(home, id, pass); got != path {
						t.Fatalf("pinned rollout path = %q, want %q", got, path)
					}
					if got := rolloutPathIn(home, missing, pass); got != "" || pass.looks[home] != nil {
						t.Fatalf("snapshot miss started rollout discovery: path=%q, look=%+v", got, pass.looks[home])
					}
					panePass := newCodexListPass()
					panePass.index = index
					if n.liveCodexHomeReady(id, time.Now().Add(codexHomeListWait), panePass) ||
						!panePass.refreshingRollouts(home) || panePass.homeUnavailable(home) || logs.Len() != 0 {
						t.Fatalf("pane lookup did not defer decoration while leaving history available; log: %s", &logs)
					}
				}

				release()
				if holder, held := cache.lockHolder(); holder != "" || held != 0 {
					t.Fatalf("released cache reports holder %q after %v", holder, held)
				}
				next := newCodexListPass()
				row = requireCodexSession(t, n.codexSessionsIn(map[string]bool{}, next), id)
				if next.homeUnavailable(home) || next.refreshingRollouts(home) || row.Status != baseline.Status || !row.Capabilities.Read {
					t.Fatalf("released home did not recover readable history: %+v", row)
				}
			})
		})
	}
}

func TestCodexRolloutCacheContentionRequiresHealthySnapshot(t *testing.T) {
	for _, state := range []string{"first_scan", "no_completed_snapshot", "failed", "absent", "probe", "scan_past_grace"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				home := t.TempDir()
				if state != "no_completed_snapshot" {
					rollouts(home)
				}
				scan := &codexHomeScan{ok: true}
				index := &codexHomeIndex{homes: map[string]*codexHomeScan{home: scan}}
				switch state {
				case "first_scan":
					scan.ok = false
					scan.run = &codexHomeRun{started: time.Now()}
				case "failed":
					scan.ok = false
				case "absent":
					scan.absent = true
				case "probe":
					index.probes = map[string]*codexHomeRun{home: {started: time.Now()}}
				case "scan_past_grace":
					scan.run = &codexHomeRun{started: time.Now().Add(-rolloutRefreshGrace)}
				}
				cache := rolloutCacheFor(home)
				cache.lock("test-holder")
				defer cache.unlock()
				pass := newCodexListPass()
				pass.index = index
				if _, _, ok := rolloutsWithIndexIn(home, pass); ok || !pass.homeUnavailable(home) || pass.refreshingRollouts(home) {
					t.Fatalf("busy cache reused an ineligible snapshot: ok=%t, unavailable=%t, refreshing=%t",
						ok, pass.homeUnavailable(home), pass.refreshingRollouts(home))
				}
			})
		})
	}
}

func TestCodexListKeepsCompletedRolloutsDuringOlderRefresh(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		n.hosts = host.NewRegistry(&fakeTakeoverLauncherHost{kind: host.Herdr})
		n.takeovers.lockHeld = func(codexSource) bool { return false }
		home := canonicalCodexHome(n.codexHome(), n.home)
		const (
			known   = "bef00000-0000-4000-8000-000000000001"
			other   = "bef00000-0000-4000-8000-000000000002"
			resumed = "bef00000-0000-4000-8000-000000000003"
			moved   = "bef00000-0000-4000-8000-000000000005"
			aged    = "bef00000-0000-4000-8000-000000000007"
			title   = "Named history"
		)
		now := time.Now()
		path := writeCodexTestRollout(t, home, known, n.home, "codex-tui", "cli", now)
		otherPath := writeCodexTestRollout(t, home, other, n.home, "codex-tui", "cli", now.Add(-time.Second))
		agedPath := writeCodexTestRollout(t, home, aged, n.home, "codex-tui", "cli", now.AddDate(0, 0, -31))
		n.registerCanonicalCodex(home, aged, agedPath)
		if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"),
			[]byte(`{"id":"`+known+`","thread_name":"`+title+`"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		list := func() []proto.Session { return n.sessionList(context.Background(), false) }
		baseline := list()
		row := requireCodexSession(t, baseline, known)
		if row.Status != proto.StatusOffline || row.SourceKind != "codex_history" || row.Title != title ||
			!row.Capabilities.Read || !row.Capabilities.Terminal {
			t.Fatalf("baseline is not resumable history with its indexed title: %+v (%+v)", row, row.Capabilities)
		}
		requireCodexSession(t, baseline, other)
		if row := requireCodexSession(t, baseline, aged); !row.Capabilities.Terminal {
			t.Fatal("history outside the rollout window should use its on-demand metadata")
		}
		encode := func(rows []proto.Session) []byte {
			t.Helper()
			data, err := json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
		want := encode(baseline)

		// A thread resumed in a previously unlisted older day needs the full relist to appear.
		resumedPath := writeCodexTestRollout(t, home, resumed, n.home, "codex-tui", "cli", now.AddDate(0, 0, -30))
		if err := os.Chtimes(resumedPath, now, now); err != nil {
			t.Fatal(err)
		}
		expireRollouts(home, true)
		index := &n.codices.index
		const grace = 2 * time.Second
		index.mu.Lock()
		index.homes[home].fresh = time.Time{}
		index.refreshGrace = grace
		index.mu.Unlock()
		entered, release := blockCodexGlobsFor(t, n, home, &rolloutRefreshGlob)
		first := encode(list())
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("older-day refresh did not reach the glob hook")
		}
		refresh := rolloutCacheFor(home).refresh.Load()
		synctest.Sleep(750 * time.Millisecond)
		if !n.codexHomeStalled(home) {
			t.Fatal("fixture did not exceed the home index wait")
		}

		// Force one row to use the completed byID rather than its registry path.
		n.cacheCodexSourcePath(other, otherPath, "")
		start := time.Now()
		if during := encode(list()); !bytes.Equal(during, want) {
			t.Fatalf("list changed during the slow older-day refresh\nbefore: %s\nduring: %s", want, during)
		}
		if waited := time.Since(start); waited != 0 {
			t.Fatalf("list waited %v on the older-day refresh", waited)
		}
		if !bytes.Equal(first, want) {
			t.Fatalf("list changed when it started the older-day refresh\nbefore: %s\nfirst: %s", want, first)
		}
		panePass := newCodexListPass()
		panePass.index = index
		if n.liveCodexHomeReady(known, time.Now().Add(codexHomeListWait), panePass) ||
			!panePass.refreshingRollouts(home) || panePass.homeUnavailable(home) {
			t.Fatal("pane lookup did not defer decoration while leaving history available")
		}

		pass := newCodexListPass()
		pass.index = index
		before, byThread, ok := rolloutsWithIndexIn(home, pass)
		if !ok || len(before) != 2 || byThread[known] != path || byThread[other] == "" || byThread[resumed] != "" {
			t.Fatalf("busy rollout index = %v, %v (ok=%v), want the two completed rows", before, byThread, ok)
		}
		beforeCopy, byThreadCopy := slices.Clone(before), maps.Clone(byThread)

		unavailable := newCodexListPass()
		unavailable.index = index
		unavailable.markHomeUnavailable(home, codexHomeFailure{reason: codexHomeError})
		if _, _, ok := rolloutsWithIndexIn(home, unavailable); ok {
			t.Fatal("the refresh snapshot overrode a home already marked unavailable")
		}

		// A miss in that snapshot is inconclusive. It cannot erase a remembered path.
		movedPath := filepath.Join(filepath.Dir(path), "rollout-moved-"+moved+".jsonl")
		n.registerCanonicalCodex(home, moved, movedPath)
		src, _ := n.codexSource(moved)
		n.listedCodexSource(moved, src, pass)
		if after, _ := n.codexSource(moved); after.path != movedPath {
			t.Fatal("an in-progress relist erased a remembered path")
		}

		// The same unfinished scan loses the fallback after the rollout grace.
		synctest.Sleep(grace - time.Since(refresh.started) + time.Millisecond)
		expired := newCodexListPass()
		expired.index = index
		if ok, absent, _ := n.codexListHomeStatus(home, time.Now().Add(codexHomeListWait), expired); ok || absent {
			t.Fatalf("home after rollout grace = (%t, %t), want unavailable", ok, absent)
		}
		stalledRows := list()
		for _, id := range []string{known, other, aged} {
			assertCodexRefreshUnavailable(t, requireCodexSession(t, stalledRows, id))
		}

		unchanged := make(chan bool, 1)
		go func() { unchanged <- slices.Equal(before, beforeCopy) && maps.Equal(byThread, byThreadCopy) }()
		release()
		if row := requireCodexSession(t, list(), resumed); row.Status != proto.StatusOffline || !row.Capabilities.Read {
			t.Fatalf("newly discovered rollout did not become readable: %+v", row)
		}
		// release waits for the bubble to settle, including the buffered comparison send.
		select {
		case same := <-unchanged:
			if !same {
				t.Fatal("the completed slice or index changed during the next refresh")
			}
		default:
			t.Fatal("snapshot comparison did not finish after releasing the refresh")
		}
		if !slices.Equal(before, beforeCopy) || !maps.Equal(byThread, byThreadCopy) {
			t.Fatal("the completed slice or index changed after publication of the next refresh")
		}
	})
}

func TestCodexListRejectsFirstRolloutRefreshWithoutSnapshot(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		home := canonicalCodexHome(n.codexHome(), n.home)
		const id = "bef00000-0000-4000-8000-000000000004"
		path := writeCodexTestRollout(t, home, id, n.home, "codex-tui", "cli", time.Now())
		n.registerCanonicalCodex(home, id, path)
		n.codices.lastRows = map[string]proto.Session{id: {
			SessionID: id, SourceThreadID: id, SourceKind: "codex_history", Status: proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true},
		}}
		// Independently verify the home to exercise the missing rollout snapshot guard.
		index := &n.codices.index
		if !index.available(home, time.Now().Add(codexHomeListWait), func() (time.Duration, bool) { return time.Second, true }) {
			t.Fatal("could not prime index readiness")
		}
		entered, release := blockCodexGlobsFor(t, n, home, &rolloutRefreshGlob)
		done := make(chan struct{})
		go func() {
			defer close(done)
			rollouts(home)
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("first refresh did not reach the glob hook")
		}
		pass := newCodexListPass()
		pass.index = index
		if _, _, ok := rolloutsWithIndexIn(home, pass); ok || !pass.homeUnavailable(home) {
			t.Fatal("the first refresh has no snapshot and should mark the home unavailable")
		}
		assertCodexRefreshUnavailable(t, requireCodexSession(t, n.codexSessions(map[string]bool{}), id))
		if got := n.firstMessageRollouts(home, time.Time{}); len(got) != 0 {
			t.Fatalf("first-message lookup saw an incomplete index: %v", got)
		}
		// The segment reader takes the cache mutex. Release the hook and finish the
		// first scan before starting it so the hook cannot strand a mutex waiter.
		release()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("first refresh did not finish after releasing the glob hook")
		}
		if got := rolloutSegments(home); len(got) != 1 || got[0].path != path {
			t.Fatalf("segment lookup = %v, want %s", got, path)
		}
	})
}

func TestCodexRolloutSnapshotRequiresHealthyHomeIndex(t *testing.T) {
	for _, tc := range []struct {
		name, reason               string
		rows, scan, probe, refresh int
	}{
		{name: "no rollout snapshot", reason: "no_rollout_snapshot"},
		{name: "unverified", reason: "no_home_snapshot", rows: 3},
		{name: "failed", reason: "snapshot_failed", rows: 3},
		{name: "absent", reason: "snapshot_absent", rows: 3},
		{name: "expired", reason: "snapshot_expired", rows: 3},
		{name: "stalled scan", reason: "scan_or_probe_stalled", rows: 3, scan: 100},
		{name: "probe in progress", reason: "probe_running", rows: 3, probe: 20},
		{name: "stalled rollout refresh", reason: "refresh_past_grace", rows: 3, refresh: 15000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				home := t.TempDir()
				now := time.Now()
				var logs bytes.Buffer
				scan := &codexHomeScan{ok: true, fresh: now.Add(time.Second)}
				index := &codexHomeIndex{
					homes: map[string]*codexHomeScan{home: scan},
					logf:  log.New(&logs, "", 0).Printf,
				}
				started := now
				previous := &rolloutSnapshot{rollouts: make([]codexRollout, 3)}
				switch tc.name {
				case "no rollout snapshot":
					previous = nil
				case "unverified":
					delete(index.homes, home)
				case "failed":
					scan.ok, scan.fresh, scan.run = false, time.Time{}, &codexHomeRun{started: now}
				case "absent":
					scan.absent = true
				case "expired":
					scan.fresh = now
				case "stalled scan":
					scan.fresh, scan.run = time.Time{}, &codexHomeRun{started: now.Add(-codexHomeScanWait)}
				case "probe in progress":
					index.probes = map[string]*codexHomeRun{home: {started: now.Add(-20 * time.Millisecond)}}
				case "stalled rollout refresh":
					started = now.Add(-rolloutRefreshGrace)
				}
				pass := newCodexListPass()
				pass.index = index
				c := rolloutCacheFor(home)
				c.lock("test-refresh-holder")
				defer c.unlock()
				c.refresh.Store(&rolloutRefresh{started: started, previous: previous})
				defer c.refresh.Store(nil)
				if _, _, ok := rolloutsWithIndexIn(home, pass); ok || !pass.homeUnavailable(home) {
					t.Fatal("an unverified home returned the previous rollout snapshot")
				}
				want := fmt.Sprintf("codex home unavailable home=%q reason=%s snapshot_rows=%d scan_ms=%d probe_ms=%d refresh_ms=%d suppressed=0 holder=test-refresh-holder held_ms=0\n",
					home, tc.reason, tc.rows, tc.scan, tc.probe, tc.refresh)
				if got := logs.String(); got != want {
					t.Fatalf("log = %q, want %q", got, want)
				}
			})
		})
	}
}

func TestCodexListUsesCachedAppReadersDuringRolloutRefresh(t *testing.T) {
	home := t.TempDir()
	const id = "bef00000-0000-4000-8000-000000000006"
	src := codexSource{home: home, thread: id}
	app := &codexAppState{}
	codexAppStates.Store(home, codexAppStateCache{state: app})
	codexAppDBs.Lock()
	codexAppDBs.byHome[home] = &codexAppDB{byID: map[string]codexAppThread{id: {ID: id}}}
	codexAppDBs.Unlock()
	codexPagedDBs.Lock()
	codexPagedDBs.byHome[home] = &codexAppDB{byID: map[string]codexAppThread{id: {ID: id, Paginated: true}}}
	codexPagedDBs.Unlock()

	appGlob, numberedGlob := codexAppDBGlob, codexNumberedDBGlob
	noGlob := func(pattern string) ([]string, error) {
		t.Errorf("App reader started a filesystem glob during rollout refresh: %s", pattern)
		return nil, nil
	}
	codexAppDBGlob, codexNumberedDBGlob = noGlob, noGlob
	t.Cleanup(func() {
		codexAppDBGlob, codexNumberedDBGlob = appGlob, numberedGlob
		codexAppStates.Delete(home)
		codexAppDBs.Lock()
		delete(codexAppDBs.byHome, home)
		codexAppDBs.Unlock()
		codexPagedDBs.Lock()
		delete(codexPagedDBs.byHome, home)
		codexPagedDBs.Unlock()
	})
	pass := newCodexListPass()
	pass.refreshingHomes = map[string]bool{home: true}
	if got := pass.appState(home); got != app {
		t.Fatal("missing cached App state")
	}
	if tdb, ok := codexAppThreadOfIn(src, pass); !ok || tdb.ID != id {
		t.Fatal("missing cached App thread")
	}
	if tdb, ok := pass.paginatedThreadOf(src); !ok || !tdb.Paginated {
		t.Fatal("missing cached paginated App thread")
	}
}

// The live scan reads through the shared metadata cache and prunes it at the
// older relist. This is the root wiring regression for codexhistory.MetaCache.
func TestRolloutScanPrunesDeletedMeta(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(home, ".codex")
	now := time.Now()
	const (
		kept = "a1111111-1111-1111-1111-111111111111"
		gone = "a2222222-2222-2222-2222-222222222222"
	)
	writeRollout(t, home, kept, "/w", now, now)
	writeRollout(t, home, gone, "/w", now, now)
	expireRollouts(codex, true)
	if got := rollouts(codex); len(got) != 2 {
		t.Fatalf("rollouts before deletion: %d, want 2", len(got))
	}
	c := rolloutCacheFor(codex)
	if n := c.metas.MetaCount(); n != 2 {
		t.Fatalf("metas before deletion: %d, want 2", n)
	}
	if err := os.Remove(rolloutPath(codex, gone)); err != nil {
		t.Fatal(err)
	}
	expireRollouts(codex, true)
	if got := rollouts(codex); len(got) != 1 || got[0].id != kept {
		t.Fatalf("rollouts after deletion: %+v", got)
	}
	if n := c.metas.MetaCount(); n != 1 {
		t.Fatalf("metas after deletion: %d, want 1", n)
	}
}

func assertCodexRefreshUnavailable(t *testing.T, row proto.Session) {
	t.Helper()
	if row.Status != proto.StatusUnknown || row.Capabilities == nil || *row.Capabilities != (proto.SessionCapabilities{}) {
		t.Fatalf("unavailable row = %+v (%+v), want unknown with no capabilities", row, row.Capabilities)
	}
}
