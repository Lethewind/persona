package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/tokenuse"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// The backfill reads every transcript from since to before with the live meter's rules and sums the replies by the
// hour: a reply in two files once, <synthetic> skipped, nothing before since or in the live window (from before on).
func TestUsageBackfillScan(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Hour)
	since, before := now.Add(-10*24*time.Hour), now.Add(-26*time.Hour)
	day := now.Add(-3 * 24 * time.Hour)
	project := filepath.Join(home, ".claude", "projects", "-work-app")
	files := map[string]string{
		filepath.Join(project, "s1.jsonl"): claudeReply(since.Add(-time.Hour), "old", "claude-opus-5-5", 1, 1, 1, 1) + // before since
			claudeReply(day.Add(5*time.Minute), "r1", "claude-opus-5-5", 2, 100, 1000, 50) +
			claudeReply(day.Add(5*time.Minute), "r1", "claude-opus-5-5", 2, 100, 1000, 50) + // its next content block
			claudeReply(day.Add(50*time.Minute), "r2", "claude-opus-5-5", 3, 0, 500, 20) +
			claudeReply(day.Add(70*time.Minute), "r3", "<synthetic>", 0, 0, 0, 0) +
			claudeReply(before.Add(time.Minute), "live", "claude-opus-5-5", 9, 9, 9, 9), // the live meter's
		filepath.Join(project, "s2.jsonl"): claudeReply(day.Add(5*time.Minute), "r1", "claude-opus-5-5", 2, 100, 1000, 50) + // a fork's copy
			claudeReply(day.Add(2*time.Hour), "r4", "claude-sonnet-5-5", 4, 0, 40, 7),
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lim := &readLimiter{Rate: 1 << 30, Start: time.Now()}
	buckets, err := n.backfillScan(context.Background(), n.backfillFiles(context.Background(), since, lim), nil, since, before, lim)
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 2 {
		t.Fatalf("buckets = %+v", buckets)
	}
	if b := buckets[0]; b.Minute != day.Unix() || b.Model != "claude-opus-5-5" || b.Requests != 2 || b.Output != 70 || b.CacheRead != 1500 || b.Input != 5 {
		t.Fatalf("the first hour = %+v", b)
	}
	if b := buckets[1]; b.Minute != day.Add(2*time.Hour).Unix() || b.Output != 7 {
		t.Fatalf("two hours on = %+v", b)
	}

	// The connection ended: the scan stops.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := n.backfillScan(ctx, n.backfillFiles(context.Background(), since, lim), nil, since, before, lim); err == nil {
		t.Fatal("a scan after its connection ended")
	}
}

// The limiter keeps the reads to its rate, and a connection that ends stops the wait.
func TestUsageBackfillWeeks(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Hour)
	w1 := now.Add(-21 * 24 * time.Hour)
	w2 := w1.Add(backfillSlice)
	project := filepath.Join(home, ".claude", "projects", "-work-app")
	var long strings.Builder
	long.WriteString(claudeReply(w1.Add(time.Hour), "a1", "claude-opus-5-5", 0, 0, 100, 1))
	for i := range 200 { // the second week: a long tail the first week's read stops in
		long.WriteString(claudeReply(w2.Add(time.Duration(i)*time.Minute), fmt.Sprintf("b%d", i), "claude-opus-5-5", 0, 0, 10, 1))
	}
	files := map[string]string{
		filepath.Join(project, "s1.jsonl"): long.String(),
		filepath.Join(project, "s2.jsonl"): claudeReply(w1.Add(time.Hour), "a1", "claude-opus-5-5", 0, 0, 100, 1) + // a fork's copy
			claudeReply(w2.Add(2*time.Hour), "b0", "claude-opus-5-5", 0, 0, 10, 1), // and of a second-week reply
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lim := &readLimiter{Rate: 1 << 30, Start: time.Now()}
	listed := n.backfillFiles(context.Background(), w1.Add(-backfillSlice), lim)
	if start := backfillStart(listed, nil, w1.Add(-backfillSlice)); !start.Equal(w1.Add(time.Hour)) {
		t.Fatalf("the weeks start at %v, want the first line's hour %v", start, w1.Add(time.Hour))
	}
	first, err := n.backfillScan(context.Background(), listed, nil, w1, w2, lim)
	if err != nil || len(first) != 1 || first[0].Requests != 1 || first[0].CacheRead != 100 || first[0].Minute != w1.Add(time.Hour).Unix() {
		t.Fatalf("the first week = %+v, %v", first, err)
	}
	second, err := n.backfillScan(context.Background(), listed, nil, w2, w2.Add(backfillSlice), lim)
	var replies int
	for _, b := range second {
		replies += b.Requests
	}
	if err != nil || replies != 200 {
		t.Fatalf("the second week has %d replies (%v), want 200", replies, err)
	}

	// The first week's read of the long file stopped soon after the week's end.
	f := testUsagePath(t, filepath.Join(project, "s1.jsonl"))
	st := f.Stat
	m := newUsageMeter()
	m.Step, m.Until, m.Seen = 3600, w2, map[uint64]struct{}{}
	read, err := m.ScanSlice(context.Background(), f, w1, w2, lim)
	if err != nil || read >= st.Size()/2 || read == 0 {
		t.Fatalf("read %d of %d bytes for the first week (%v)", read, st.Size(), err)
	}
}

// Compressed .jsonl.zst rollouts must produce identical token counts, models, directories, head timestamps, and fork
// deduplication to uncompressed .jsonl rollouts across live metering, weekly backfill, and directory re-split.
func TestUsageZstPlaintextEquivalence(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	now := time.Now().UTC().Truncate(time.Hour)
	day1, day2, recent := now.Add(-10*24*time.Hour), now.Add(-4*24*time.Hour), now.Add(-2*time.Hour)
	type snapshot struct {
		firstTimes              []time.Time
		backfill, resplit, live []proto.UsageBucket
	}
	run := func(compressed bool) snapshot {
		n, home := testNode(t)
		zsttest.WriteEquivalenceSet(t, home, day1, day2, recent, now, compressed)
		n.usageDirs.p.Store(newUsageDirs(home))
		lim := &readLimiter{Rate: 1 << 40, Start: time.Now()}
		since, before := now.Add(-20*24*time.Hour), now.Add(-26*time.Hour)
		files := n.backfillFiles(context.Background(), since, lim)
		var firsts []time.Time
		for _, f := range files {
			firsts = append(firsts, f.First)
		}
		slices.SortFunc(firsts, time.Time.Compare)
		var bf []proto.UsageBucket
		for start := backfillStart(files, nil, since); start.Before(before); {
			end := zsttest.MinTime(start.Add(backfillSlice), before)
			got, err := n.usageScanHorizon(context.Background(), files, nil, start, end, before, lim, 3600)
			if err != nil {
				t.Fatal(err)
			}
			bf = append(bf, got...)
			start = end
		}
		resplitSince, resplitBefore := now.Add(-7*24*time.Hour).Truncate(resplitStep), before.Truncate(resplitStep)
		rs, err := n.usageScanHorizon(context.Background(), n.backfillFiles(context.Background(), resplitSince, lim), nil, resplitSince, resplitBefore, resplitBefore, lim, int64(resplitStep/time.Second))
		if err != nil {
			t.Fatal(err)
		}
		m := newUsageMeter()
		m.FileDir = n.usageFileDirs(false)
		cutoff := now.Add(-usageWindow)
		for _, f := range n.usageFiles(cutoff) {
			m.Scan(f, cutoff)
		}
		var live []proto.UsageBucket
		for _, b := range m.Buckets {
			live = append(live, b.UsageBucket)
		}
		zsttest.SortBuckets(live)
		return snapshot{firsts, bf, rs, live}
	}
	plain, zst := run(false), run(true)
	if len(plain.backfill) == 0 || len(plain.resplit) == 0 || len(plain.live) == 0 {
		t.Fatalf("empty baseline: backfill=%d resplit=%d live=%d", len(plain.backfill), len(plain.resplit), len(plain.live))
	}
	if !reflect.DeepEqual(plain, zst) {
		t.Fatalf("plain vs zst mismatch:\nplain=%+v\nzst  =%+v", plain, zst)
	}
	if got := (usagemeterlocal.Codex{}).Session("/tmp/rollout-custom.jsonl.zst"); got != "rollout-custom" {
		t.Fatalf("session fallback = %q, want rollout-custom", got)
	}
}

// Live meter handles .jsonl <-> .jsonl.zst compression transitions without doubling and skips unchanged .jsonl.zst.
func TestUsageZstLiveMeterCachingAndCompressionSwitch(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute).Add(10 * time.Second)
	cutoff := now.Add(-usageWindow)
	dir := t.TempDir()
	const id = "019b2000-0000-7000-8000-000000000001"
	plainPath := filepath.Join(dir, "rollout-2026-01-01T00-00-00-"+id+".jsonl")
	zstPath := plainPath + ".zst"

	zsttest.WriteRollout(t, plainPath, zsttest.SyntheticCodexRollout(id, "/work/app", now, "gpt-6-codex", 2, time.Second), false, time.Time{})
	var opens zsttest.OpenCounter
	orig := usageOpen
	usageOpen = opens.Wrap(orig)
	t.Cleanup(func() { usageOpen = orig })

	m := newUsageMeter()
	key := usageKey{Minute: now.Unix() / 60 * 60, Model: "gpt-6-codex", Launcher: "", Agent: tokenuse.Codex, Dir: ""}
	scanFile(t, m, plainPath, cutoff)
	if b := m.Buckets[key]; b == nil || b.Requests != 2 {
		t.Fatalf("after plain scan = %+v", b)
	}
	zsttest.WriteRollout(t, zstPath, zsttest.SyntheticCodexRollout(id, "/work/app", now, "gpt-6-codex", 3, time.Second), true, time.Time{})
	_ = os.Remove(plainPath)
	opens.Reset()
	scanFile(t, m, zstPath, cutoff)
	if opens.Count(zstPath) != 1 || m.Buckets[key].Requests != 3 {
		t.Fatalf("after .jsonl->.zst: opens=%d reqs=%d", opens.Count(zstPath), m.Buckets[key].Requests)
	}
	opens.Reset()
	for range 5 {
		scanFile(t, m, zstPath, cutoff)
	}
	if opens.Count(zstPath) != 0 {
		t.Fatalf("unchanged .zst reopened %d times, want 0", opens.Count(zstPath))
	}
	zsttest.WriteRollout(t, zstPath, zsttest.SyntheticCodexRollout(id, "/work/app", now, "gpt-6-codex", 4, time.Second), true, time.Time{})
	opens.Reset()
	scanFile(t, m, zstPath, cutoff)
	if opens.Count(zstPath) != 1 || m.Buckets[key].Requests != 4 {
		t.Fatalf("after updated .zst: opens=%d reqs=%d", opens.Count(zstPath), m.Buckets[key].Requests)
	}
	zsttest.WriteRollout(t, plainPath, zsttest.SyntheticCodexRollout(id, "/work/app", now, "gpt-6-codex", 5, time.Second), false, time.Time{})
	_ = os.Remove(zstPath)
	scanFile(t, m, plainPath, cutoff)
	if m.Buckets[key].Requests != 5 {
		t.Fatalf("after .zst->.jsonl: reqs=%d, want 5", m.Buckets[key].Requests)
	}
}

// Across weekly slices with usageDirs/headCwd active, each .jsonl.zst is streamed once and filtered-out agents are skipped.
func TestUsageBackfillZstSinglePassNoCrossWeekRedecoding(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Hour)
	w1 := now.Add(-6 * backfillSlice)
	w2, w3, horizon := w1.Add(backfillSlice), w1.Add(2*backfillSlice), now.Add(-26*time.Hour)
	usageTempRootsAre(t)
	claudePath := filepath.Join(home, ".claude", "projects", "-work-app", "ignored.jsonl")
	zsttest.WriteRollout(t, claudePath, claudeReply(w1.Add(time.Hour), "c1", "claude-opus-5-5", 1, 0, 0, 1), false, time.Time{})
	singlePath, multiPath, forkPath := zsttest.WriteSinglePassSet(t, home, w1, w2, w3, now, backfillHead+4096)
	n.usageDirs.p.Store(newUsageDirs(home))

	var opens zsttest.OpenCounter
	orig := usageOpen
	usageOpen = opens.Wrap(orig)
	t.Cleanup(func() { usageOpen = orig })

	lim := &readLimiter{Rate: 1 << 40, Start: time.Now()}
	ranges := map[string]backfillRange{tokenuse.Codex: {Since: w1.Unix(), Before: horizon.Unix()}}
	files := n.backfillFilesFor(context.Background(), w1.Add(-backfillSlice), lim, ranges)
	if opens.Count(claudePath) != 0 {
		t.Fatalf("filtered-out claude file opened %d times", opens.Count(claudePath))
	}
	opens.Reset()
	var totalReqs int
	var totalOut int64
	dirsSeen := map[string]int{}
	for start := w1; start.Before(horizon); {
		end := zsttest.MinTime(start.Add(backfillSlice), horizon)
		buckets, err := n.usageScanHorizon(context.Background(), files, nil, start, end, horizon, lim, 3600)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range buckets {
			totalReqs += b.Requests
			totalOut += b.Output
			dirsSeen[b.Dir] += b.Requests
		}
		start = end
	}
	if totalReqs != 6 || totalOut != 285 || dirsSeen["~/work-a"] != 2 || dirsSeen["~/work-b"] != 4 {
		t.Fatalf("totals=%d/%d dirs=%v", totalReqs, totalOut, dirsSeen)
	}
	if opens.Count(singlePath) != 1 || opens.Count(multiPath) != 2 || opens.Count(forkPath) != 1 {
		t.Fatalf("scan opens across 6 weeks (headCwd active): single=%d multi=%d fork=%d, want 1/2/1", opens.Count(singlePath), opens.Count(multiPath), opens.Count(forkPath))
	}
}

// backfillUsage advertises zst:true, survives corrupt streams, and aborts without sending done:true when a stream hits the cap.
func TestUsageZstWireBackfill(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	oldDelay := backfillDelay
	backfillDelay = 0
	t.Cleanup(func() { backfillDelay = oldDelay })

	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Hour)
	day := now.Add(-3 * 24 * time.Hour)
	since, before := day.Add(-time.Hour), now.Add(-26*time.Hour)
	archived := filepath.Join(home, ".codex", "archived_sessions")
	repoDir := usageMkdir(t, home, "repo")
	validPath := filepath.Join(archived, "rollout-2026-01-01T00-00-00-019b5000-0000-7000-8000-000000000001.jsonl.zst")
	corruptPath := filepath.Join(archived, "rollout-2026-01-01T00-00-00-019b5000-0000-7000-8000-000000000002.jsonl.zst")
	zsttest.WriteRollout(t, corruptPath, "not-valid-zstd", false, time.Time{})
	zsttest.WriteRollout(t, validPath, zsttest.SyntheticCodexRollout("019b5000-0000-7000-8000-000000000001", repoDir, day.Add(5*time.Minute), "gpt-6-codex", 2, time.Minute), true, time.Time{})

	runWire := func() (json.RawMessage, []json.RawMessage) {
		in, answers := io.Pipe()
		mgr := zsttest.NewBackfillWireManager(answers, since.Unix(), before.Unix())
		n.logger = log.New(io.Discard, "", 0)
		n.peer = rpc.New("backfill-zst-test", mgr)
		go func() { _ = n.peer.Serve(context.Background(), in) }()
		ready := make(chan struct{})
		close(ready)
		n.backfillUsage(context.Background(), ready)
		n.peer.Close(io.EOF)
		_ = answers.Close()
		return <-mgr.Statuses, mgr.DrainPuts()
	}

	stRaw, puts := runWire()
	zsttest.AssertZstPut(t, stRaw, puts, 2)

	// Decompression bomb hitting cap aborts backfillUsage WITHOUT sending done:true.
	t.Cleanup(usagezst.SetLimitsForTest(32<<10, 2, 0))
	bombPath := filepath.Join(archived, "rollout-2026-01-01T00-00-00-019b5000-0000-7000-8000-000000000003.jsonl.zst")
	zsttest.WriteRollout(t, bombPath, zsttest.BombRollout("019b5000-0000-7000-8000-000000000003", repoDir, day.Add(5*time.Minute), 256<<10), true, time.Time{})
	expireRollouts(filepath.Join(home, ".codex"), true)
	if _, bombPuts := runWire(); len(bombPuts) != 0 {
		t.Fatalf("capped bomb sent %d backfill puts (must abort without marking done): %s", len(bombPuts), bombPuts[0])
	}
}
