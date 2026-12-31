//go:build !node_shard || node_codex

package node

import (
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/node/usagezst"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func encodeZst(t testing.TB, raw string) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	return enc.EncodeAll([]byte(raw), nil)
}

func countCodexOriginOpens(t *testing.T) *atomic.Int64 {
	t.Helper()
	var count atomic.Int64
	orig := codexdesktop.CodexOriginOpen
	codexdesktop.CodexOriginOpen = func(name string) (*os.File, error) {
		count.Add(1)
		return orig(name)
	}
	t.Cleanup(func() { codexdesktop.CodexOriginOpen = orig })
	return &count
}

func TestReadCodexOriginCompressedAndCached(t *testing.T) {
	dir := t.TempDir()
	opens := countCodexOriginOpens(t)

	ts := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	cases := []struct {
		name  string
		line  string
		check func(t *testing.T, o codexdesktop.Origin)
	}{
		{
			name: "desktop",
			line: `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"originator":"Codex Desktop","source":"vscode","thread_source":"user"}}` + "\n",
			check: func(t *testing.T, o codexdesktop.Origin) {
				if !o.Desktop() || !o.UserChat() || o.CLI() || o.Sub() || o.Exec() {
					t.Fatalf("desktop origin = %+v", o)
				}
				if o.Started() == nil || !o.Started().StartedAt.Equal(ts) {
					t.Fatalf("started = %+v, want %v", o.Started(), ts)
				}
			},
		},
		{
			name: "cli",
			line: `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"originator":"codex-tui","source":"cli"}}` + "\n",
			check: func(t *testing.T, o codexdesktop.Origin) {
				if !o.CLI() || o.Desktop() || o.Sub() || o.Exec() {
					t.Fatalf("cli origin = %+v", o)
				}
			},
		},
		{
			name: "persona",
			line: `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"originator":"` + codexAppClient + `","source":"vscode"}}` + "\n",
			check: func(t *testing.T, o codexdesktop.Origin) {
				if !o.Persona() || !o.Desktop() || o.Sub() {
					t.Fatalf("persona origin = %+v", o)
				}
			},
		},
		{
			name: "subagent",
			line: `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"originator":"Codex Desktop","session_id":"root-1","source":{"subagent":{"thread_spawn":{"parent_thread_id":"parent-1","depth":1}}}}}` + "\n",
			check: func(t *testing.T, o codexdesktop.Origin) {
				if !o.Desktop() || !o.Sub() || o.Parent() != "parent-1" || o.Root() != "root-1" {
					t.Fatalf("subagent origin = %+v", o)
				}
			},
		},
		{
			name: "guardian",
			line: `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"originator":"Codex Desktop","source":{"subagent":{"other":"guardian"}}}}` + "\n",
			check: func(t *testing.T, o codexdesktop.Origin) {
				if !o.Guardian() || !o.Sub() {
					t.Fatalf("guardian origin = %+v", o)
				}
			},
		},
	}

	// Verify pooled zstd decoder recovers cleanly after decoding a corrupt .zst file.
	corrupt := filepath.Join(dir, "rollout-corrupt.jsonl.zst")
	writeFile(t, corrupt, "not-valid-zstd-bytes")
	if o := readCodexOriginIn(corrupt, nil); o.Desktop() || o.CLI() || o.Originator() != "" {
		t.Fatalf("corrupt zst origin = %+v, want zero", o)
	}
	opens.Store(0)

	paths := make([]string, len(cases))
	for i, tc := range cases {
		p := filepath.Join(dir, "rollout-"+tc.name+".jsonl.zst")
		writeFile(t, p, string(encodeZst(t, tc.line)))
		paths[i] = p
		tc.check(t, readCodexOriginIn(p, nil))
	}
	if got := opens.Load(); got != int64(len(cases)) {
		t.Fatalf("first read opens = %d, want %d", got, len(cases))
	}

	// Second reads (including concurrent readers) must hit the shared origin cache without reopening any file.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i, tc := range cases {
				for range 5 {
					tc.check(t, readCodexOriginIn(paths[i], nil))
				}
			}
		}()
	}
	wg.Wait()
	if got := opens.Load(); got != int64(len(cases)) {
		t.Fatalf("cached reads reopened files: opens = %d, want %d", got, len(cases))
	}
}

func TestReadCodexOriginNegativeCacheAndGrowth(t *testing.T) {
	dir := t.TempDir()
	opens := countCodexOriginOpens(t)

	// 1. Brand-new empty rollout -> negative-cached while (size, mtime) unchanged, re-read once written.
	growing := filepath.Join(dir, "rollout-growing.jsonl")
	writeFile(t, growing, "")
	if o := readCodexOriginIn(growing, nil); o.Originator() != "" {
		t.Fatalf("empty file origin = %+v", o)
	}
	if opens.Load() != 1 {
		t.Fatalf("opens after empty = %d, want 1", opens.Load())
	}
	pass := newListRound()
	for range 7 {
		if o := readCodexOriginIn(growing, pass.codexFacts()); o.Originator() != "" {
			t.Fatalf("cached empty origin = %+v", o)
		}
	}
	if opens.Load() != 1 {
		t.Fatalf("unchanged empty file reopened: opens = %d, want 1", opens.Load())
	}
	// Write a non-session_meta line (size changes): re-reads once, still negative-cached while unchanged.
	writeFile(t, growing, `{"type":"event_msg","payload":{"type":"task_started"}}`+"\n")
	if o := readCodexOriginIn(growing, nil); o.Originator() != "" {
		t.Fatalf("non-meta origin = %+v", o)
	}
	if opens.Load() != 2 {
		t.Fatalf("opens after non-meta write = %d, want 2", opens.Load())
	}
	for range 5 {
		if o := readCodexOriginIn(growing, nil); o.Originator() != "" {
			t.Fatalf("cached non-meta origin = %+v", o)
		}
	}
	if opens.Load() != 2 {
		t.Fatalf("unchanged non-meta file reopened: opens = %d, want 2", opens.Load())
	}
	// Replace with valid session_meta (size/mtime changes): re-reads once and promotes to positive cache.
	valid := `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"originator":"codex-tui","source":"cli"}}` + "\n"
	writeFile(t, growing, valid)
	if o := readCodexOriginIn(growing, nil); !o.CLI() || o.Originator() != "codex-tui" {
		t.Fatalf("after writing session_meta: %+v", o)
	}
	if opens.Load() != 3 {
		t.Fatalf("opens after valid write = %d, want 3", opens.Load())
	}
	for range 5 {
		if o := readCodexOriginIn(growing, nil); !o.CLI() {
			t.Fatalf("positive cached origin = %+v", o)
		}
	}
	if opens.Load() != 3 {
		t.Fatalf("positive cache reopened file: opens = %d, want 3", opens.Load())
	}

	// 2. Corrupted .jsonl.zst -> negative-cached while unchanged, recovers when replaced with valid .jsonl.zst.
	zst := filepath.Join(dir, "rollout-bad.jsonl.zst")
	writeFile(t, zst, "corrupt-zst")
	opens.Store(0)
	if o := readCodexOriginIn(zst, nil); o.Desktop() || o.Originator() != "" {
		t.Fatalf("corrupt zst = %+v", o)
	}
	for range 5 {
		if o := readCodexOriginIn(zst, nil); o.Desktop() || o.Originator() != "" {
			t.Fatalf("cached corrupt zst = %+v", o)
		}
	}
	if opens.Load() != 1 {
		t.Fatalf("corrupt zst reopened: opens = %d, want 1", opens.Load())
	}
	validDesktop := `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"originator":"Codex Desktop","source":"vscode"}}` + "\n"
	writeFile(t, zst, string(encodeZst(t, validDesktop)))
	if o := readCodexOriginIn(zst, nil); !o.Desktop() {
		t.Fatalf("repaired zst origin = %+v, want desktop", o)
	}
	if opens.Load() != 2 {
		t.Fatalf("repaired zst opens = %d, want 2", opens.Load())
	}

	// 3. Deleted negative-cached file does not reopen.
	gone := filepath.Join(dir, "rollout-gone.jsonl")
	writeFile(t, gone, "bad\n")
	opens.Store(0)
	_ = readCodexOriginIn(gone, nil)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if o := readCodexOriginIn(gone, nil); o.Originator() != "" {
		t.Fatalf("deleted file origin = %+v", o)
	}
	if opens.Load() != 1 {
		t.Fatalf("deleted negative-cached file reopened: opens = %d, want 1", opens.Load())
	}
}

func TestAuditedCodexZstReaders(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	dayDir := filepath.Join(codexHome, "sessions", "2026", "02", "03")
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		t.Fatal(err)
	}

	const (
		baseID = "019b1111-1111-7111-8111-111111111111"
		segID  = "019b2222-2222-7222-8222-222222222222"
	)
	workDir := filepath.Join(home, "work-project")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rolloutBody := strings.Join([]string{
		fmt.Sprintf(`{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"cli_version":"0.173.0","originator":"Codex Desktop","source":"vscode"}}`, baseID, workDir),
		`{"timestamp":"2026-02-03T04:05:07Z","type":"event_msg","payload":{"type":"task_started"}}`,
		`{"timestamp":"2026-02-03T04:05:08Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"Fix compressed rollouts"}]}}}`,
	}, "\n") + "\n"
	zstPath := filepath.Join(dayDir, "rollout-2026-02-03T04-05-06-"+baseID+".jsonl.zst")
	writeFile(t, zstPath, string(encodeZst(t, rolloutBody)))

	// 1. codexDesktopTurn on .jsonl.zst (working -> done).
	n := &Node{home: home}
	if got := n.codexDesktopTurn(zstPath); got != proto.StatusWorking {
		t.Fatalf("codexDesktopTurn working zst = %q, want %q", got, proto.StatusWorking)
	}
	doneBody := rolloutBody + `{"timestamp":"2026-02-03T04:05:09Z","type":"event_msg","payload":{"type":"task_complete"}}` + "\n"
	writeFile(t, zstPath, string(encodeZst(t, doneBody)))
	if got := n.codexDesktopTurn(zstPath); got != proto.StatusDone {
		t.Fatalf("codexDesktopTurn done zst = %q, want %q", got, proto.StatusDone)
	}

	// 2. readSessionMarks / agentfilters on .jsonl.zst.
	marks := transcriptindex.SessionMarks(zstPath)
	if marks.Originator != "Codex Desktop" || marks.First != "Fix compressed rollouts" {
		t.Fatalf("sessionMarks(.zst) = %+v", marks)
	}

	// 3. scopedTranscriptAllows on .jsonl.zst.
	scoped := &Node{home: home, sessionScope: &nodeSessionScope{dir: workDir, codex: codexHome}}
	if !scoped.scopedTranscriptAllows(zstPath) {
		t.Fatal("scopedTranscriptAllows rejected valid .zst rollout in scope")
	}
	otherDir := filepath.Join(home, "other-project")
	scopedOther := &Node{home: home, sessionScope: &nodeSessionScope{dir: otherDir, codex: codexHome}}
	if scopedOther.scopedTranscriptAllows(zstPath) {
		t.Fatal("scopedTranscriptAllows accepted .zst rollout outside scope")
	}

	// 4. codexRolloutVersion on .jsonl.zst.
	if got := codexRolloutVersion(zstPath); got != "0.173.0" {
		t.Fatalf("codexRolloutVersion(.zst) = %q, want 0.173.0", got)
	}

	// 5. codexContinuationPath and codexHistorySegments on .jsonl.zst (including stale .jsonl RolloutPath).
	segJSONL := filepath.Join(dayDir, "rollout-2026-02-03T05-00-00-"+baseID+"_"+segID+".jsonl")
	segZst := segJSONL + ".zst"
	if !codexdesktop.IsContinuationPath(segZst) {
		t.Fatalf("codexContinuationPath(%q) = false, want true", segZst)
	}
	segHeader := fmt.Sprintf(`{"timestamp":"2026-02-03T05:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"history_base":{"thread_id":%q,"end_ordinal_exclusive":3}}}`+"\n", baseID, workDir, baseID)
	writeFile(t, segZst, string(encodeZst(t, segHeader)))
	segs, err := historySegmentsForTest(codexHome, appdb.Thread{ID: baseID, RolloutPath: segJSONL, Paginated: true})
	if err != nil {
		t.Fatalf("codexHistorySegments(.zst) error: %v", err)
	}
	if len(segs) != 2 || segs[0].ID != baseID || segs[0].End == nil || *segs[0].End != 3 || segs[1].ID != segID || segs[1].End != nil {
		t.Fatalf("codexHistorySegments(.zst) = %+v", segs)
	}

	// 6. readQuickMetaSince / n.meta and backgroundTasks on .jsonl.zst.
	st, err := os.Stat(zstPath)
	if err != nil {
		t.Fatal(err)
	}
	qm := n.meta(zstPath, st)
	if !qm.codex || qm.cwd != workDir || qm.surface != transcript.SurfaceDesktop || qm.first != "Fix compressed rollouts" {
		t.Fatalf("quickMeta(.zst) = %+v", qm)
	}

	// 7. headCwd on .jsonl.zst.
	if got := usagezst.HeadCwd(zstPath, usageledger.Host.Open, usageledger.DirHeadMost); got != workDir {
		t.Fatalf("headCwd(.zst) = %q, want %q", got, workDir)
	}
}

func TestListedCodexSourceAndRolloutPathScaleCompressed(t *testing.T) {
	noFakeCodexBus(t)
	n := remoteTestNode(t)
	codexHome := canonicalCodexHome(n.codexHome(), n.home)
	const count = 2000

	now := time.Now()
	oldDay := now.AddDate(0, 0, -30)
	oldDir := filepath.Join(codexHome, "sessions", oldDay.Format("2006"), oldDay.Format("01"), oldDay.Format("02"))
	recentDir := filepath.Join(codexHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	for _, dir := range []string{oldDir, recentDir, filepath.Join(codexHome, "archived_sessions")} { // archived_sessions: steady-state glob (#32326) must not ENOENT
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	workDir := filepath.Join(n.home, "workspace")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-encode one template per originator class to keep fixture creation fast.
	stalePaths := make(map[string]string, count)
	zstPaths := make(map[string]string, count)
	ids := make([]string, count)

	// Half old compressed threads (outside 14d window), half recent compressed threads (inside 14d window).
	for i := range count {
		id := fmt.Sprintf("019c%04x-0000-7000-8000-%012x", i, i+1)
		ids[i] = id
		dir := oldDir
		stamp := oldDay
		if i >= count/2 {
			dir = recentDir
			stamp = now.Add(-time.Hour)
		}
		staleJSONL := filepath.Join(dir, fmt.Sprintf("rollout-%s-%s.jsonl", stamp.Format("2006-01-02T15-04-05"), id))
		zstPath := staleJSONL + ".zst"
		line := fmt.Sprintf(`{"timestamp":"2026-01-15T10:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"codex-tui","source":"cli"}}`+"\n", id, workDir)
		writeFile(t, zstPath, string(enc.EncodeAll([]byte(line), nil)))
		if err := os.Chtimes(zstPath, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		stalePaths[id] = staleJSONL
		zstPaths[id] = zstPath
		// Simulate registry entries whose path still points to stale .jsonl (as SQLite holds before compression).
		n.registerCanonicalCodex(codexHome, id, staleJSONL)
	}
	ageDirs(t, codexHome)

	perID, _ := countRolloutGlobs(t, codexHome)
	originOpens := countCodexOriginOpens(t)

	// Mark index fresh so Tick 1 specifically exercises listedCodexSource resolving stale .jsonl -> .jsonl.zst
	// without registerRollouts overwriting the recent half first.
	primeCodexHome(n.codices.index, codexHome, true, false, time.Hour)

	pass1 := newListRound()
	t1Start := time.Now()
	rows1 := n.codexSessionsIn(map[string]bool{}, pass1)
	t1Dur := time.Since(t1Start)
	if len(rows1) != count {
		t.Fatalf("tick 1 listed %d rows, want %d", len(rows1), count)
	}
	// Each thread's origin must be opened at most once on Tick 1 (never 7x per pass!).
	if got := originOpens.Load(); got != count {
		t.Fatalf("tick 1 origin opens = %d, want %d", got, count)
	}
	if got := perID.Load(); got != 0 {
		t.Fatalf("tick 1 per-ID globs = %d, want 0 (direct .jsonl -> .jsonl.zst resolution)", got)
	}
	// Verify all registry entries now hold the resolved .jsonl.zst path.
	for _, id := range ids {
		src, ok := n.codexSource(id)
		if !ok || src.path != zstPaths[id] {
			t.Fatalf("after tick 1, thread %s path = %q, want %q", id, src.path, zstPaths[id])
		}
	}

	// Tick 2 & Tick 3: steady-state 1s polls must produce ZERO origin opens, ZERO ENOENT stats, ZERO per-ID globs.
	originOpens.Store(0)
	perID.Store(0)
	for tick := 2; tick <= 3; tick++ {
		pass := newListRound()
		start := time.Now()
		rows := n.codexSessionsIn(map[string]bool{}, pass)
		dur := time.Since(start)
		if len(rows) != count {
			t.Fatalf("tick %d listed %d rows, want %d", tick, len(rows), count)
		}
		var enoents int
		for _, st := range pass.fs.stats {
			if errors.Is(st.err, os.ErrNotExist) {
				enoents++
			}
		}
		if enoents != 0 {
			t.Fatalf("tick %d had %d ENOENT stats, want 0", tick, enoents)
		}
		if got := originOpens.Load(); got != 0 {
			t.Fatalf("tick %d reopened %d origins, want 0", tick, got)
		}
		if got := perID.Load(); got != 0 {
			t.Fatalf("tick %d ran %d per-ID globs, want 0", tick, got)
		}
		t.Logf("scale(%d threads): tick %d completed in %v (tick 1: %v)", count, tick, dur, t1Dur)
	}

	// Exercise rolloutPathIn O(1) index across all 1,000 recent threads in one pass (after warming the 5s scan once).
	expireRollouts(codexHome, false)
	if got := len(rollouts(codexHome)); got != count/2 {
		t.Fatalf("warm rollouts = %d, want %d", got, count/2)
	}
	passIdx := newListRound()
	idxStart := time.Now()
	for i := count / 2; i < count; i++ {
		if got := rolloutPathIn(codexHome, ids[i], passIdx.rolloutFacts()); got != zstPaths[ids[i]] {
			t.Fatalf("rolloutPathIn(%s) = %q, want %q", ids[i], got, zstPaths[ids[i]])
		}
	}
	idxDur := time.Since(idxStart)
	if got := perID.Load(); got != 0 {
		t.Fatalf("rolloutPathIn recent index ran %d per-ID globs, want 0", got)
	}
	t.Logf("rolloutPathIn O(1) lookup for %d recent threads: %v", count/2, idxDur)
}

func TestListedCodexSourceCompressedDeletionReappearanceAndSQLiteGuard(t *testing.T) {
	noFakeCodexBus(t)
	n := remoteTestNode(t)
	home := canonicalCodexHome(n.codexHome(), n.home)
	project := t.TempDir()
	old := time.Now().Add(-20 * 24 * time.Hour).Truncate(time.Millisecond)

	// Write a compressed rollout whose SQLite row still holds the stale .jsonl path.
	dayDir := filepath.Join(home, "sessions", old.Format("2006"), old.Format("01"), old.Format("02"))
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	staleJSONL := filepath.Join(dayDir, "rollout-"+old.Format("2006-01-02T15-04-05")+"-"+appOld+".jsonl")
	zstPath := staleJSONL + ".zst"
	meta := fmt.Sprintf(`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"Codex Desktop","source":"vscode"}}`+"\n", appOld, project)
	writeFile(t, zstPath, string(encodeZst(t, meta)))
	if err := os.Chtimes(zstPath, old, old); err != nil {
		t.Fatal(err)
	}
	ageDirs(t, home)

	writeCodexApp(t, home, project, codexAppSchema+
		codexAppRow(appOld, staleJSONL, project, "Compressed App Chat", old, 0))

	// Tick 1: indexCodexHome + registerCodexAppThreads resolves stale .jsonl -> .jsonl.zst directly.
	rows := rowsByThread(n.codexSessions(map[string]bool{}))
	if _, ok := rows[appOld]; !ok {
		t.Fatalf("compressed app chat missing: %+v", rows)
	}
	if src, ok := n.codexSource(appOld); !ok || src.path != zstPath {
		t.Fatalf("registered path = %q (ok=%v), want %q", src.path, ok, zstPath)
	}

	// Re-registering stale .jsonl (e.g. from SQLite reload or remote metadata) must NOT overwrite live .jsonl.zst.
	n.registerCodex(home, appOld, staleJSONL)
	if src, _ := n.codexSource(appOld); src.path != zstPath {
		t.Fatalf("stale .jsonl overwrote live .jsonl.zst: got %q, want %q", src.path, zstPath)
	}
	// Simulating a full SQLite reload (new codexAppDB entry) must keep .jsonl.zst without reverting to stale .jsonl.
	appdb.StateRows.Reset()
	n.registerCodexAppThreads(home, nil)
	if src, _ := n.codexSource(appOld); src.path != zstPath {
		t.Fatalf("SQLite reload reverted .jsonl.zst: got %q, want %q", src.path, zstPath)
	}

	// Delete the compressed rollout: listedCodexSource must detect it cleanly and clear the stale cached path.
	if err := os.Remove(zstPath); err != nil {
		t.Fatal(err)
	}
	pass := newListRound()
	cur, _ := n.codexSource(appOld)
	resolved, visible := n.listedCodexSource(appOld, cur, pass.codexFacts())
	if !visible {
		t.Fatal("app sidebar chat should remain visible via DB fallback after rollout deletion")
	}
	if resolved.path != "" {
		t.Fatalf("deleted .jsonl.zst still returned stale path %q", resolved.path)
	}
	if src, _ := n.codexSource(appOld); src.path != "" {
		t.Fatalf("cached registry path was not cleared after deletion: %q", src.path)
	}

	// Non-app thread whose cached .jsonl.zst is deleted must disappear cleanly, and reappear if a new rollout arrives.
	const standalone = "019d0000-0000-7000-8000-000000000099"
	now := time.Now()
	todayDir := filepath.Join(home, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(todayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sJSONL := filepath.Join(todayDir, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+standalone+".jsonl")
	sZst := sJSONL + ".zst"
	sMeta := fmt.Sprintf(`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"codex-tui","source":"cli"}}`+"\n", standalone, project)
	writeFile(t, sZst, string(encodeZst(t, sMeta)))
	n.registerCanonicalCodex(home, standalone, sJSONL)
	if got, vis := n.listedCodexSource(standalone, codexSource{home: home, thread: standalone, path: sJSONL}, newListRound().codexFacts()); !vis || got.path != sZst {
		t.Fatalf("initial resolve: path=%q vis=%v, want %q true", got.path, vis, sZst)
	}
	if err := os.Remove(sZst); err != nil {
		t.Fatal(err)
	}
	expireRollouts(home, false)
	if got, vis := n.listedCodexSource(standalone, codexSource{home: home, thread: standalone, path: sZst}, newListRound().codexFacts()); vis || got.path != "" {
		t.Fatalf("after deletion: path=%q vis=%v, want empty false", got.path, vis)
	}
	// Reappear as plain .jsonl in today's directory.
	writeFile(t, sJSONL, sMeta)
	expireRollouts(home, false)
	if got, vis := n.listedCodexSource(standalone, codexSource{home: home, thread: standalone, path: ""}, newListRound().codexFacts()); !vis || got.path != sJSONL {
		t.Fatalf("after reappearance: path=%q vis=%v, want %q true", got.path, vis, sJSONL)
	}
	if src, _ := n.codexSource(standalone); src.path != sJSONL {
		t.Fatalf("cached path after reappearance = %q, want %q", src.path, sJSONL)
	}
}

func TestCodexZstdDecoderWindowCapAndPoolRecovery(t *testing.T) {
	dir := t.TempDir()
	// Valid RFC 8878 zstd frame requesting a 64 MiB window (Window_Descriptor 0x80 => exponent 16 => 1<<26 > 32 MiB)
	// followed by an empty last raw block header.
	bigWindowFrame := []byte{
		0x28, 0xb5, 0x2f, 0xfd, // ZSTD magic
		0x00,             // Frame_Header_Descriptor: single_segment=0, window_descriptor present
		0x80,             // Window_Descriptor: 1 << (10 + 16) = 64 MiB
		0x01, 0x00, 0x00, // Last_Block=1, Raw_Block, size=0
	}
	oversized := filepath.Join(dir, "rollout-big-window.jsonl.zst")
	writeFile(t, oversized, string(bigWindowFrame))

	// Direct stream read must reject the oversized window without panicking.
	f, err := os.Open(oversized)
	if err != nil {
		t.Fatal(err)
	}
	reader, closeReader, err := codexRolloutReader(f)
	if err != nil {
		f.Close()
		t.Fatalf("codexRolloutReader open: %v", err)
	}
	_, readErr := io.ReadAll(reader)
	closeReader()
	f.Close()
	if !errors.Is(readErr, zstd.ErrDecoderSizeExceeded) && !errors.Is(readErr, zstd.ErrWindowSizeExceeded) {
		t.Fatalf("oversized window read err = %v, want ErrDecoderSizeExceeded or ErrWindowSizeExceeded", readErr)
	}

	// Origin and rollout meta readers must reject it cleanly.
	if o := readCodexOriginIn(oversized, nil); o.Desktop() || o.CLI() || o.Originator() != "" {
		t.Fatalf("oversized window origin = %+v, want zero", o)
	}
	if m, whole := readRolloutMeta(oversized); whole || m.valid || m.cwd != "" {
		t.Fatalf("oversized window meta = %+v (whole=%v), want zero", m, whole)
	}

	// Pool recovery: immediately reading a valid .jsonl.zst must succeed cleanly.
	validPath := filepath.Join(dir, "rollout-valid-after-window-reject.jsonl.zst")
	validLine := `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"id":"019e0000-0000-7000-8000-000000000001","cwd":"/work/ok","originator":"Codex Desktop","source":"vscode"}}` + "\n"
	writeFile(t, validPath, string(encodeZst(t, validLine)))
	if o := readCodexOriginIn(validPath, nil); !o.Desktop() || o.Originator() != "Codex Desktop" {
		t.Fatalf("valid zst after window rejection origin = %+v", o)
	}
	if m, whole := readRolloutMeta(validPath); !whole || !m.valid || m.cwd != "/work/ok" {
		t.Fatalf("valid zst after window rejection meta = %+v (whole=%v)", m, whole)
	}
}

func TestListedCodexSourceHomeUnavailableDoesNotClearCachedPath(t *testing.T) {
	n := remoteTestNode(t)
	home := canonicalCodexHome(n.codexHome(), n.home)
	const id = "019e1111-1111-7111-8111-111111111111"
	stalePath := filepath.Join(home, "sessions", "2026", "02", "03", "rollout-2026-02-03T00-00-00-"+id+".jsonl")
	n.registerCanonicalCodex(home, id, stalePath)

	// Hold home's rollout cache mutex so rolloutPathIn aborts via nonblocking TryLock and marks home unavailable.
	cache := rolloutCacheFor(home)
	cache.lock("test-clear-benchmark-metas")
	defer cache.unlock()

	pass := newListRound()
	src, _ := n.codexSource(id)
	_, _ = n.listedCodexSource(id, src, pass.codexFacts())
	if !pass.rolloutFacts().homeUnavailable(home) {
		t.Fatal("expected pass.homeUnavailable(home) to be true under lock contention")
	}
	after, ok := n.codexSource(id)
	if !ok || after.path != stalePath {
		t.Fatalf("cached path cleared during unavailable pass: got %q (ok=%v), want %q", after.path, ok, stalePath)
	}
}

func TestCodexZstHeadBoundedStepsAndStrictExt(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "work-steps")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "019e4444-4444-7444-8444-444444444444"
	const seg = "019e5555-5555-7555-8555-555555555555"

	// Place cwd after >16KB padding and UserMessage after >40KB padding so both transcriptHeadZst and headCwd
	// advance across step sizes (16K->64K and 32K->64K) via io.ReadFull.
	body := fmt.Sprintf(`{"timestamp":"2026-02-03T00:00:00Z","type":"session_meta","payload":{"id":%q,"instructions":%q,"cwd":%q,"originator":"Codex Desktop","source":"vscode"}}`+"\n",
		id, strings.Repeat("p", 40<<10), workDir) +
		`{"timestamp":"2026-02-03T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"Step-bounded zst prompt"}]}}}` + "\n"
	zstPath := filepath.Join(home, "rollout-steps-"+id+".jsonl.zst")
	writeFile(t, zstPath, string(encodeZst(t, body)))

	st, err := os.Stat(zstPath)
	if err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home}
	qm := n.meta(zstPath, st)
	if !qm.codex || qm.cwd != workDir || qm.first != "Step-bounded zst prompt" {
		t.Fatalf("step-bounded quickMeta = %+v", qm)
	}
	if got := usagezst.HeadCwd(zstPath, usageledger.Host.Open, usageledger.DirHeadMost); got != workDir {
		t.Fatalf("step-bounded headCwd = %q, want %q", got, workDir)
	}

	// Strict .jsonl / .jsonl.zst extension check in codexContinuationPath & codexHistorySegments.
	for _, bad := range []string{
		filepath.Join(home, "rollout-2026-02-03-"+id+"_"+seg+".zst"),
		filepath.Join(home, "rollout-2026-02-03-"+id+"_"+seg+".txt.zst"),
		filepath.Join(home, "rollout-2026-02-03-"+id+"_"+seg),
	} {
		if codexdesktop.IsContinuationPath(bad) {
			t.Fatalf("codexContinuationPath(%q) = true, want false", bad)
		}
		if _, err := historySegmentsForTest(home, appdb.Thread{ID: id, RolloutPath: bad, Paginated: true}); err == nil {
			t.Fatalf("codexHistorySegments(%q) succeeded, want error for non-.jsonl extension", bad)
		}
	}
}

func historySegmentsForTest(home string, t appdb.Thread) ([]codexhistory.Segment, error) {
	return codexhistory.Segments(home, codexhistory.Thread{
		ID: t.ID, Paginated: t.Paginated, RolloutPath: t.RolloutPath,
	}, codexRolloutReader)
}
