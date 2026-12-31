//go:build !node_shard || node_codex

// Node-free unit tests migrated to agentexec/codex subpackages (Refs #41307, W13-5D):
//   - TestCodexListTitleLookupUsesPublishedSnapshot -> agentexec/codex/codexhistory/titles_test.go
//   - TestRolloutScanPrunesDeletedMeta -> agentexec/codex/codexhistory/scan_test.go
//   - TestCodexRolloutCacheContentionRequiresHealthySnapshot -> agentexec/codex/codexhome/snapshot_refresh_window_test.go
//   - TestCodexRolloutSnapshotRequiresHealthyHomeIndex -> agentexec/codex/codexhome/snapshot_refresh_window_test.go

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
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
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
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
				index := n.codices.index
				n.logger = log.New(&logs, "", 0)
				assertList := func(wantTitle string) {
					t.Helper()
					pass := newListRound()
					rows := make(chan []proto.Session, 1)
					go func() { rows <- n.codexSessionsIn(map[string]bool{}, pass) }()
					select {
					case listed := <-rows:
						if pass.rolloutFacts().homeUnavailable(home) || strings.Contains(logs.String(), "codex home unavailable") {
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
				restoreOpen := codexhistory.SwapOpenTitleIndex(openIndex)
				t.Cleanup(func() {
					unblock()
					synctest.Wait()
					restoreOpen()
				})
				if reader == "index warm-up" {
					index.Invalidate(home)
					go n.indexCodexHome(home, time.Now().Add(codexhome.DefaultListWait))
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

func TestCodexListKeepsCompletedRolloutsDuringHomeIndexScan(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	for _, tc := range []struct {
		name         string
		firstScan    bool
		expiredGrace time.Duration
	}{
		{name: "within_grace"},
		{name: "past_grace", expiredGrace: 2 * codexhome.DefaultScanWait},
		{name: "first_scan", firstScan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := boundedTestNode(t)
				home := canonicalCodexHome(n.codexHome(), n.home)
				const id = "bef00000-0000-4000-8000-000000000011"
				path := writeCodexTestRollout(t, home, id, n.home, "codex-tui", "cli", time.Now())
				index := n.codices.index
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
					index.Invalidate(home)
					synctest.Sleep(appdb.Refresh)
				}
				var logs bytes.Buffer
				n.logger = log.New(&logs, "", 0)
				index = codexhome.NewHomeIndex(0, 0, tc.expiredGrace)
				n.codices.index = index
				if !tc.firstScan {
					primeCodexHome(index, home, true, false, time.Minute)
					index.Invalidate(home)
				}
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
				type listResult struct {
					rows []proto.Session
					pass *listRound
				}
				var listed [2]listResult
				results := make(chan listResult, len(listed))
				for range listed {
					go func() {
						pass := newListRound()
						rows := n.codexSessionsIn(map[string]bool{}, pass)
						n.linkCodexSidesIn(rows, pass.rolloutFacts())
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
					unavailable, refreshing := result.pass.rolloutFacts().homeUnavailable(home), result.pass.rolloutFacts().refreshingRollouts(home)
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
				if !n.codexHomeStalled(home) || n.codexHomeReadable(home, time.Now().Add(codexhome.DefaultListWait)) {
					t.Fatal("list changed the in-flight index availability")
				}

				release()
				pass := newListRound()
				row := requireCodexSession(t, n.codexSessionsIn(map[string]bool{}, pass), id)
				if pass.rolloutFacts().homeUnavailable(home) || pass.rolloutFacts().refreshingRollouts(home) || row.Status != proto.StatusOffline ||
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
		healthy    bool
	}{
		{name: "previous_scan_failed"},
		{name: "previous_scan_absent", previousOK: true, absent: true},
		{name: "no_completed_snapshot", previousOK: true, noSnapshot: true},
		{name: "probe_in_progress", previousOK: true, probe: true},
		{name: "rollout_cache_busy", previousOK: true, cacheBusy: true},
		{name: "healthy_control", previousOK: true, healthy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := boundedTestNode(t)
				home := canonicalCodexHome(n.codexHome(), n.home)
				index := n.codices.index

				// Establish the named previous scan outcome through the real
				// public Scan completion path, then invalidate it so the status
				// call below joins a new blocked run instead of reading fresh state.
				primedOK, primedAbsent, _ := index.Scan(home, time.Now().Add(time.Second),
					func(*codexhome.ScanRun, int) (time.Duration, bool, bool) {
						return time.Minute, tc.previousOK, tc.absent
					}, nil)
				if primedOK != tc.previousOK || primedAbsent != tc.absent {
					t.Fatalf("prime scan = (%t, %t), want (%t, %t)", primedOK, primedAbsent, tc.previousOK, tc.absent)
				}
				index.Invalidate(home)

				entered := make(chan struct{})
				unblock := make(chan struct{})
				finished := make(chan struct{})
				var releaseOnce sync.Once
				release := func() {
					releaseOnce.Do(func() {
						close(unblock)
						<-finished
					})
				}
				defer release()
				if tc.probe {
					go func() {
						index.ProbeWithFailure(home, time.Now().Add(time.Hour), func() []string {
							close(entered)
							<-unblock
							return nil
						})
						close(finished)
					}()
				} else {
					go func() {
						index.Scan(home, time.Now().Add(time.Hour), func(*codexhome.ScanRun, int) (time.Duration, bool, bool) {
							close(entered)
							<-unblock
							return 0, false, false
						}, nil)
						close(finished)
					}()
				}
				<-entered
				if tc.probe {
					// A probe younger than the scan budget is reported as running;
					// the other cases cross the budget while remaining inside grace.
					synctest.Sleep(time.Millisecond)
				} else {
					synctest.Sleep(codexhome.DefaultScanWait + time.Millisecond)
					if !index.Stalled(home) {
						t.Fatal("precondition: blocked scan is not over its wait budget")
					}
				}

				cache := rolloutCacheFor(home)
				cache.lock("test-index-snapshot")
				if !tc.noSnapshot {
					cache.publishCompleted(&rolloutSnapshot{})
				}
				hasCompletedSnapshot := cache.completed != nil
				if hasCompletedSnapshot == tc.noSnapshot {
					t.Fatalf("precondition: completed snapshot present=%t, noSnapshot=%t", hasCompletedSnapshot, tc.noSnapshot)
				}
				if tc.cacheBusy {
					if holder, _ := cache.lockHolder(); holder != "test-index-snapshot" {
						t.Fatalf("precondition: cache holder = %q, want test-index-snapshot", holder)
					}
					defer cache.unlock()
				} else {
					cache.unlock()
				}

				pass := newListRound()
				pass.rollouts.index = index
				now := time.Now()
				ok, absent, failure := n.codexListHomeStatus(home, now.Add(codexhome.DefaultListWait), pass.rolloutFacts())
				wantReason := codexhome.ReasonStall
				if tc.probe {
					wantReason = codexhome.ReasonProbeRunning
				}
				if tc.healthy {
					wantReason = ""
				}
				if !tc.probe && failure.ScanRun() != nil {
					canReuse := index.CanUseSnapshotForScan(home, failure.ScanRun())
					wantVerified := tc.previousOK && !tc.absent
					if canReuse != wantVerified {
						t.Fatalf("snapshot gate reusable=%t, want %t (previous ok=%t absent=%t)", canReuse, wantVerified, tc.previousOK, tc.absent)
					}
				}
				refreshing := pass.rolloutFacts().refreshingRollouts(home)
				if ok != tc.healthy || absent || failure.Reason() != wantReason || refreshing != tc.healthy {
					t.Fatalf("home status = (%t, %t, %q), refreshing=%t, want ok=%t reason=%q refreshing=%t",
						ok, absent, failure.Reason(), refreshing, tc.healthy, wantReason, tc.healthy)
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
				index := n.codices.index
				index = codexhome.NewHomeIndex(0, 0, grace)
				n.codices.index = index
				baseline := requireCodexSession(t, n.codexSessions(map[string]bool{}), id)
				if baseline.Status != proto.StatusOffline || !baseline.Capabilities.Read {
					t.Fatalf("baseline is not readable history: %+v", baseline)
				}
				var logs bytes.Buffer
				n.logger = log.New(&logs, "", 0)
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

				pass := newListRound()
				rows := make(chan []proto.Session, 1)
				go func() { rows <- n.codexSessionsIn(map[string]bool{}, pass) }()
				var row proto.Session
				select {
				case listed := <-rows:
					row = requireCodexSession(t, listed, id)
				case <-time.After(2 * time.Second):
					t.Fatal("list waited for the rollout cache lock")
				}
				if pass.rolloutFacts().homeUnavailable(home) != tc.wantBusy || pass.rolloutFacts().refreshingRollouts(home) == tc.wantBusy {
					t.Fatalf("home unavailable=%t, refreshing=%t, want %t, %t; log: %s",
						pass.rolloutFacts().homeUnavailable(home), pass.rolloutFacts().refreshingRollouts(home), tc.wantBusy, !tc.wantBusy, &logs)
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
					if snapshot := pass.rollouts.rolloutSnapshots[home]; snapshot == nil || snapshot != cache.published.Load() {
						t.Fatal("list did not pin the latest completed rollout snapshot")
					}
					if got := rolloutPathIn(home, id, pass.rolloutFacts()); got != path {
						t.Fatalf("pinned rollout path = %q, want %q", got, path)
					}
					if got := rolloutPathIn(home, missing, pass.rolloutFacts()); got != "" || pass.rollouts.looks[home] != nil {
						t.Fatalf("snapshot miss started rollout discovery: path=%q, look=%+v", got, pass.rollouts.looks[home])
					}
					panePass := newListRound()
					panePass.rollouts.index = index
					if n.liveCodexHomeReady(id, time.Now().Add(codexhome.DefaultListWait), panePass.rolloutFacts()) ||
						!panePass.rolloutFacts().refreshingRollouts(home) || panePass.rolloutFacts().homeUnavailable(home) || logs.Len() != 0 {
						t.Fatalf("pane lookup did not defer decoration while leaving history available; log: %s", &logs)
					}
				}

				release()
				if holder, held := cache.lockHolder(); holder != "" || held != 0 {
					t.Fatalf("released cache reports holder %q after %v", holder, held)
				}
				next := newListRound()
				row = requireCodexSession(t, n.codexSessionsIn(map[string]bool{}, next), id)
				if next.rolloutFacts().homeUnavailable(home) || next.rolloutFacts().refreshingRollouts(home) || row.Status != baseline.Status || !row.Capabilities.Read {
					t.Fatalf("released home did not recover readable history: %+v", row)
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
		index := n.codices.index
		const grace = 2 * time.Second
		index.Invalidate(home)
		index = codexhome.NewHomeIndex(0, 0, grace)
		n.codices.index = index
		primeCodexHome(index, home, true, false, time.Minute)
		index.Invalidate(home)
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
		panePass := newListRound()
		panePass.rollouts.index = index
		if n.liveCodexHomeReady(known, time.Now().Add(codexhome.DefaultListWait), panePass.rolloutFacts()) ||
			!panePass.rolloutFacts().refreshingRollouts(home) || panePass.rolloutFacts().homeUnavailable(home) {
			t.Fatal("pane lookup did not defer decoration while leaving history available")
		}

		pass := newListRound()
		pass.rollouts.index = index
		before, byThread, ok := scanRollouts(home, pass.rolloutFacts(), nil)
		if !ok || len(before) != 2 || byThread[known] != path || byThread[other] == "" || byThread[resumed] != "" {
			t.Fatalf("busy rollout index = %v, %v (ok=%v), want the two completed rows", before, byThread, ok)
		}
		beforeCopy, byThreadCopy := slices.Clone(before), maps.Clone(byThread)

		unavailable := newListRound()
		unavailable.rollouts.index = index
		unavailable.rolloutFacts().markHomeUnavailable(home, codexhome.NewHomeFailure(codexhome.ReasonError))
		if _, _, ok := scanRollouts(home, unavailable.rolloutFacts(), nil); ok {
			t.Fatal("the refresh snapshot overrode a home already marked unavailable")
		}

		// A miss in that snapshot is inconclusive. It cannot erase a remembered path.
		movedPath := filepath.Join(filepath.Dir(path), "rollout-moved-"+moved+".jsonl")
		n.registerCanonicalCodex(home, moved, movedPath)
		src, _ := n.codexSource(moved)
		n.listedCodexSource(moved, src, pass.codexFacts())
		if after, _ := n.codexSource(moved); after.path != movedPath {
			t.Fatal("an in-progress relist erased a remembered path")
		}

		// The same unfinished scan loses the fallback after the rollout grace.
		synctest.Sleep(grace - time.Since(refresh.started) + time.Millisecond)
		expired := newListRound()
		expired.rollouts.index = index
		if ok, absent, _ := n.codexListHomeStatus(home, time.Now().Add(codexhome.DefaultListWait), expired.rolloutFacts()); ok || absent {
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
		index := n.codices.index
		if !index.Available(home, time.Now().Add(codexhome.DefaultListWait), func() (time.Duration, bool) { return time.Second, true }) {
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
		pass := newListRound()
		pass.rollouts.index = index
		if _, _, ok := scanRollouts(home, pass.rolloutFacts(), nil); ok || !pass.rolloutFacts().homeUnavailable(home) {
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

func TestCodexListUsesCachedAppReadersDuringRolloutRefresh(t *testing.T) {
	home := t.TempDir()
	const id = "bef00000-0000-4000-8000-000000000006"
	src := codexSource{home: home, thread: id}
	app := &codexAppState{}
	codexAppStates.Store(home, codexAppStateCache{state: app})
	seedCodexAppRows(home, map[string]appdb.Thread{id: {ID: id}}, nil, nil)
	seedCodexPagedRows(home, map[string]appdb.Thread{id: {ID: id, Paginated: true}})

	appGlob, numberedGlob := codexAppDBGlob, codexNumberedDBGlob
	noGlob := func(pattern string) ([]string, error) {
		t.Errorf("App reader started a filesystem glob during rollout refresh: %s", pattern)
		return nil, nil
	}
	codexAppDBGlob, codexNumberedDBGlob = noGlob, noGlob
	t.Cleanup(func() {
		codexAppDBGlob, codexNumberedDBGlob = appGlob, numberedGlob
		codexAppStates.Delete(home)
		appdb.StateRows.Invalidate(home)
		appdb.PagedRows.Invalidate(home)
	})
	pass := newListRound()
	pass.rollouts.refreshingHomes = map[string]bool{home: true}
	if got := pass.codexFacts().appState(home); got != app {
		t.Fatal("missing cached App state")
	}
	if tdb, ok := codexAppThreadOfIn(src, pass.rolloutFacts()); !ok || tdb.ID != id {
		t.Fatal("missing cached App thread")
	}
	if tdb, ok := pass.rolloutFacts().paginatedThreadOf(src); !ok || !tdb.Paginated {
		t.Fatal("missing cached paginated App thread")
	}
}

func assertCodexRefreshUnavailable(t *testing.T, row proto.Session) {
	t.Helper()
	if row.Status != proto.StatusUnknown || row.Capabilities == nil || *row.Capabilities != (proto.SessionCapabilities{}) {
		t.Fatalf("unavailable row = %+v (%+v), want unknown with no capabilities", row, row.Capabilities)
	}
}

func TestCodexListKeepsJoinedLiveHerdrPaneStableDuringRolloutRefresh(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		n.hosts = host.NewRegistry(&fakeTakeoverLauncherHost{kind: host.Herdr})
		n.takeovers.lockHeld = func(codexSource) bool { return false }
		home := canonicalCodexHome(n.codexHome(), n.home)
		const (
			id     = "bef00000-0000-4000-8000-000000000010"
			todoID = "todo_eaac6170309dfb5a"
		)
		now := time.Now()
		path := writeCodexTestRollout(t, home, id, n.home, "codex-tui", "cli", now)
		n.registerCanonicalCodex(home, id, path)
		recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex", TodoCreationID: todoID})
		owner := &codexRemote{
			n:     n,
			spec:  proto.CodexServer{ID: "discovered-live", Home: home},
			ready: true,
			threads: map[string]remoteThread{
				id: {id: id, publicID: id, status: proto.StatusDone, joined: true, cwd: n.home, model: "gpt-5.4", effort: "high"},
			},
		}
		n.codices.mu.Lock()
		n.codices.remotes["discovered-live"] = owner
		n.codices.mu.Unlock()
		seedLiveAgent(n, id, host.Agent{
			Agent: "codex", PaneID: "w7:p3", TabID: "w7:t3", WorkspaceID: "w7",
			Cwd: n.home, ForegroundCwd: n.home, AgentStatus: proto.StatusDone,
			Tokens: map[string]string{"persona_todo_ref": todoID + "@m1/" + id},
		})

		list := func() []proto.Session { return n.sessionList(context.Background(), false) }
		encodeRow := func(rows []proto.Session) []byte {
			t.Helper()
			data, err := json.Marshal(requireCodexSession(t, rows, id))
			if err != nil {
				t.Fatal(err)
			}
			return data
		}

		baselineRows := list()
		baseline := requireCodexSession(t, baselineRows, id)
		if !baseline.StartedByPersona || baseline.CreationID() != todoID ||
			baseline.PaneID != "w7:p3" || baseline.Host != "herdr" || baseline.SpaceKind != "herdr" || baseline.SpaceID != "w7" ||
			baseline.SourceKind != "" || baseline.CodexRoute != codexdaemon.RouteAppServer ||
			baseline.Capabilities == nil || !baseline.Capabilities.Terminal {
			t.Fatalf("unexpected baseline live pane row: %+v (caps=%+v)", baseline, baseline.Capabilities)
		}
		want := encodeRow(baselineRows)

		expireRollouts(home, true)
		const grace = 2 * time.Second
		index := codexhome.NewHomeIndex(0, 0, grace)
		n.codices.index = index
		primeCodexHome(index, home, true, false, time.Minute)
		index.Invalidate(home)
		entered, release := blockCodexGlobsFor(t, n, home, &rolloutRefreshGlob)
		first := encodeRow(list())
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("rollout refresh did not reach the glob hook")
		}
		refresh := rolloutCacheFor(home).refresh.Load()
		synctest.Sleep(750 * time.Millisecond)

		if !bytes.Equal(first, want) {
			t.Fatalf("live herdr pane row changed when rollout refresh started\nbefore: %s\nfirst:  %s", want, first)
		}
		if during := encodeRow(list()); !bytes.Equal(during, want) {
			t.Fatalf("live herdr pane row changed during grace-period rollout refresh\nbefore: %s\nduring: %s", want, during)
		}

		// Once the refresh outlives grace, the unavailable fallback must still retain Persona provenance and pane placement
		// so manager hidden_in_agents decoration does not flip.
		synctest.Sleep(grace - time.Since(refresh.started) + time.Millisecond)
		stalled := requireCodexSession(t, list(), id)
		if !stalled.StartedByPersona || stalled.CreationID() != todoID ||
			stalled.PaneID != "w7:p3" || stalled.Host != baseline.Host || stalled.SpaceKind != baseline.SpaceKind ||
			stalled.SpaceID != baseline.SpaceID || stalled.SlotID != baseline.SlotID {
			t.Fatalf("stalled unavailable fallback lost provenance or placement: %+v", stalled)
		}
		if stalled.SourceKind != "codex_app_server" || stalled.SourceInstanceID != "discovered-live" {
			t.Fatalf("stalled unavailable fallback did not fall back to app-server owner: %+v", stalled)
		}

		release()
		if recovered := encodeRow(list()); !bytes.Equal(recovered, want) {
			t.Fatalf("live herdr pane row did not recover identically after rollout refresh\nbefore:    %s\nrecovered: %s", want, recovered)
		}
	})
}
