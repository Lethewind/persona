//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTraexPathInSharesListPassAndSkipsMissingHomeSubdirs(t *testing.T) {
	n := remoteTestNode(t)
	traexHome := n.traexHome()
	if _, err := os.Stat(traexHome); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing traexHome %q, got err=%v", traexHome, err)
	}

	pass := newListRound()
	calls := map[string]int{}
	pass.fs.statPath = func(path string) (os.FileInfo, error) {
		calls[path]++
		return os.Stat(path)
	}

	ids := []string{
		"11111111-1111-4111-8111-000000000001",
		"11111111-1111-4111-8111-000000000002",
		"11111111-1111-4111-8111-000000000003",
	}
	for _, id := range ids {
		if got := n.traexPathIn(id, pass.rolloutFacts()); got != "" {
			t.Fatalf("traexPathIn(%q) = %q, want empty", id, got)
		}
	}
	if calls[traexHome] != 1 {
		t.Fatalf("missing traexHome stat count = %d, want 1", calls[traexHome])
	}
	for p, count := range calls {
		if p != traexHome && codexdesktop.PathWithin(p, traexHome) {
			t.Fatalf("missing traexHome still stat'ed child %q (%d times), want 0", p, count)
		}
	}

	// Once traexHome exists with a rollout, a new pass resolves it identically to traexPath.
	day := time.Now()
	dir := filepath.Join(traexHome, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+ids[0]+".jsonl")
	line := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + ids[0] + `","cwd":"/work/app","originator":"codex-tui","source":"cli"}}` + "\n"
	if err := os.WriteFile(rollout, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := newListRound()
	if got, want := n.traexPathIn(ids[0], fresh.rolloutFacts()), n.traexPath(ids[0]); got != rollout || got != want {
		t.Fatalf("traexPathIn = %q, traexPath = %q, want %q", got, want, rollout)
	}
}

func TestAssistantSessionRouteMemoizedPerPass(t *testing.T) {
	n := remoteTestNode(t)
	parentID := "22222222-2222-4222-8222-000000000001"
	pass := newListRound()
	statCalls := 0
	pass.fs.statPath = func(path string) (os.FileInfo, error) {
		statCalls++
		return os.Stat(path)
	}

	if n.isAssistantSessionIn(parentID, pass) {
		t.Fatal("unknown parent unexpectedly treated as assistant")
	}
	afterFirst := statCalls
	if afterFirst == 0 {
		t.Fatal("expected first assistantSessionRoute lookup to touch filesystem")
	}
	for range 5 {
		if n.isAssistantSessionIn(parentID, pass) {
			t.Fatal("memoized parent lookup changed result")
		}
	}
	if statCalls != afterFirst {
		t.Fatalf("repeated isAssistantSessionIn made %d extra stats, want 0", statCalls-afterFirst)
	}

	// State changes are observed by a fresh pass (nothing leaks across passes).
	recordtest.Put(n.state, parentID, recordtest.Row{RuntimeAssistant: true})
	if n.isAssistantSessionIn(parentID, pass) {
		t.Fatal("same pass should return its memoized answer")
	}
	if !n.isAssistantSessionIn(parentID, newListRound()) {
		t.Fatal("new pass did not observe updated assistant ownership")
	}
}

func TestCodexSharedRemoteInAndDesktopRunningUsePass(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test for POSIX homes")
	}
	n := remoteTestNode(t)
	realHome := canonicalCodexHome(t.TempDir(), n.home)
	alias := filepath.Join(t.TempDir(), "codex-alias")
	if err := os.Symlink(realHome, alias); err != nil {
		t.Fatal(err)
	}
	remote := &codexRemote{
		spec:  proto.CodexServer{ID: "r1", Home: realHome, Endpoint: codexhome.ControlEndpoint(realHome)},
		ready: true,
		wire:  &nodeassistant.CodexConn{},
	}
	n.codices.mu.Lock()
	n.codices.remotes[remote.spec.ID] = remote
	n.codices.desktopHomes = map[string]bool{realHome: true}
	n.codices.mu.Unlock()

	pass := newListRound()
	evalCalls := map[string]int{}
	pass.fs.evalPath = func(path string) (string, error) {
		evalCalls[path]++
		return filepath.EvalSymlinks(path)
	}
	for range 5 {
		if got := n.codexSharedRemoteIn(alias, pass.files()); got != remote {
			t.Fatalf("codexSharedRemoteIn = %v, want %v", got, remote)
		}
	}
	if evalCalls[alias] != 1 {
		t.Fatalf("codexSharedRemoteIn resolved %q %d times in one pass, want 1", alias, evalCalls[alias])
	}
	if got := n.codexSharedRemoteIn(alias, nil); got != remote {
		t.Fatalf("codexSharedRemote = %v, want %v", got, remote)
	}

	// desktopRunning also resolves alias through pass rather than bypassing it.
	noFakeCodexBus(t)
	pass.codex.desktop[alias] = false
	pass.codex.desktopQueue[alias] = ""
	for range 3 {
		if !pass.codexFacts().desktopRunning(n, alias) {
			t.Fatal("desktopRunning did not recognize aliased desktop home")
		}
	}
	if evalCalls[alias] != 1 {
		t.Fatalf("desktopRunning added extra evalPath calls for %q: got %d, want 1", alias, evalCalls[alias])
	}
}

func TestCodexQueueCanOpenInUsesPass(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("asking an App by its bundle is darwin-only")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cli := "/Applications/Codex.app/Contents/Resources/codex"
	defaultHome := filepath.Join(userHome, ".codex")
	otherHome := t.TempDir()

	pass := newListRound()
	evalCalls := map[string]int{}
	pass.fs.evalPath = func(path string) (string, error) {
		evalCalls[path]++
		return filepath.EvalSymlinks(path)
	}
	canonicalIn := func(pass *listFS) func(string, string) string {
		return func(home, user string) string { return canonicalCodexHomeIn(home, user, pass) }
	}
	for range 5 {
		if got, want := codexdesktop.QueueCanOpen(cli, defaultHome, canonicalIn(pass.files())), codexdesktop.QueueCanOpen(cli, defaultHome, canonicalIn(nil)); got != want {
			t.Fatalf("QueueCanOpen(default) = %t, want %t", got, want)
		}
		if got, want := codexdesktop.QueueCanOpen(cli, otherHome, canonicalIn(pass.files())), codexdesktop.QueueCanOpen(cli, otherHome, canonicalIn(nil)); got != want {
			t.Fatalf("QueueCanOpen(other) = %t, want %t", got, want)
		}
	}
	for path, count := range evalCalls {
		if count > 1 {
			t.Fatalf("QueueCanOpen called evalPath(%q) %d times in one pass, want <= 1", path, count)
		}
	}
}

func TestToolLoopOfInUsesPass(t *testing.T) {
	n := remoteTestNode(t)
	const id = "33333333-3333-4333-8333-000000000001"
	dir := filepath.Join(n.home, ".claude", "projects", "-work-app")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.localTranscripts.Paths().SetNow(id, path)

	pass := newListRound()
	statCalls := map[string]int{}
	pass.fs.statPath = func(p string) (os.FileInfo, error) {
		statCalls[p]++
		return os.Stat(p)
	}
	for range 3 {
		if got := n.toolLoopOfIn(id, pass); got != nil {
			t.Fatalf("unexpected tool loop candidate: %+v", got)
		}
	}
	if statCalls[path] != 1 {
		t.Fatalf("toolLoopOfIn stat'ed %q %d times in one pass, want 1", path, statCalls[path])
	}
}

func TestCodexSourceArchivedSkipsEvalSymlinks(t *testing.T) {
	n := remoteTestNode(t)
	home := canonicalCodexHome(t.TempDir(), n.home)
	codexapptest.CheckArchivePaths(t, home, func(eval func(string) (string, error)) func(string) bool {
		pass := newListRound()
		pass.fs.evalPath = eval
		return func(path string) bool {
			return n.codexSourceArchived(remoteRaw, codexSource{home: home, thread: remoteRaw, path: path}, pass.codexFacts())
		}
	})
}

func TestCodexSessionsInEarlySkipsDBGuardians(t *testing.T) {
	home := t.TempDir()
	n := remoteTestNode(t)
	n.configureCodex(proto.CodexConfig{Homes: []string{home}, LegacyHome: home})
	const guardianID = "019a0000-0000-7000-8000-000000000701"
	const normalID = "019a0000-0000-7000-8000-000000000702"
	n.codices.mu.Lock()
	n.codices.threads[guardianID] = codexSource{home: home, thread: guardianID}
	n.codices.threads[normalID] = codexSource{home: home, thread: normalID}
	n.codices.mu.Unlock()

	guardianRow := appdb.Thread{ID: guardianID, Source: `{"subagent":{"other":"guardian"}}`, Cwd: t.TempDir(), UpdatedAtMs: time.Now().UnixMilli()}
	normalRow := appdb.Thread{ID: normalID, Source: "vscode", Title: "normal-chat", Cwd: t.TempDir(), UpdatedAtMs: time.Now().UnixMilli()}
	seedCodexAppRows(home, map[string]appdb.Thread{guardianID: guardianRow, normalID: normalRow}, nil, nil)
	t.Cleanup(func() { appdb.StateRows.Invalidate(home) })

	pass := newListRound()
	pass.rollouts.paginated[home] = nil
	pass.codex.apps[home] = &codexAppState{projectless: map[string]bool{normalID: true}}
	pass.rollouts.looks[home] = &missLook{}
	pass.codex.checkedRolloutPaths = map[string]bool{home: true}

	rows := n.codexSessionsIn(map[string]bool{}, pass)
	if len(rows) != 1 || rows[0].SourceThreadID != normalID {
		t.Fatalf("listed rows = %+v, want only %s", rows, normalID)
	}
	if _, checked := pass.assistantRoutes[guardianID]; checked {
		t.Fatal("guardian thread reached assistantSessionRoute instead of early-skipping")
	}
	if _, checked := pass.assistantRoutes[normalID]; !checked {
		t.Fatal("normal thread did not run assistantSessionRoute")
	}
}

func TestAssistantSessionRouteSkipsCodexTranscriptLookup(t *testing.T) {
	home := t.TempDir()
	n := remoteTestNode(t)
	const codexID = "019a0000-0000-7000-8000-000000000801"
	rollout := filepath.Join(home, "sessions", "2026", "12", "15", "rollout-2026-12-15T00-00-00-"+codexID+".jsonl")
	n.codices.mu.Lock()
	n.codices.threads[codexID] = codexSource{home: home, thread: codexID, path: rollout}
	n.codices.mu.Unlock()

	pass := newListRound()
	stats := 0
	pass.fs.statPath = func(p string) (os.FileInfo, error) { stats++; return os.Stat(p) }
	if n.isAssistantSessionIn(codexID, pass) {
		t.Fatal("non-assistant Codex session reported as assistant")
	}
	if stats != 0 {
		t.Fatalf("non-assistant Codex session triggered %d stats, want 0", stats)
	}
	// An assistant-owned process must still be detected immediately.
	n.processes.Register(codexID, "", testProc(agentexec.ProcessStart{}))
	if !n.isAssistantSessionIn(codexID, newListRound()) {
		t.Fatal("assistant-owned Codex session was not detected")
	}
}

func TestUltracodeRowOfflineSkipsAssistantProbe(t *testing.T) {
	n := remoteTestNode(t)
	const offlineID = "11111111-1111-4111-8111-111111111111"
	const storedID = "22222222-2222-4222-8222-222222222222"
	recordtest.Set(n.state, storedID, recordtest.Row{StartedAt: time.Now().UTC(), Ultracode: &recordwire.Ultracode{Since: time.Now().UTC(), Value: new(recordwire.UltracodeSwitch(true))}})

	pass := newListRound()
	s1 := proto.Session{SessionID: offlineID, Agent: "claude", Status: proto.StatusOffline}
	n.ultraSwitches().Row(&s1, ultracodePort{n, pass})
	if _, checked := pass.assistantRoutes[offlineID]; checked {
		t.Fatal("offline Claude session with no ultracode state probed isAssistantSessionIn")
	}
	if s1.Ultracode != nil || s1.UltracodePending || s1.UltracodeNote != "" {
		t.Fatalf("unexpected ultracode fields on empty offline row: %+v", s1)
	}

	s2 := proto.Session{SessionID: storedID, Agent: "claude", Status: proto.StatusOffline}
	n.ultraSwitches().Row(&s2, ultracodePort{n, pass})
	if s2.Ultracode == nil || !*s2.Ultracode {
		t.Fatalf("stored offline ultracode state not restored: %+v", s2)
	}
}

func TestCodexTailStatFastPathPromptTitleAndDirStamps(t *testing.T) {
	// 1. codexTail.read fast path skips re-reading settled unchanged file, reads new lines immediately.
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"session_meta"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	tail := (&codexCards{}).tail("stat-fast-path", path)
	if !tail.read() || tail.cursor.Off() <= 0 {
		t.Fatalf("initial codexTail.read failed: off=%d", tail.cursor.Off())
	}
	prevOff := tail.cursor.Off()
	if !tail.read() || tail.cursor.Off() != prevOff {
		t.Fatalf("unchanged codexTail.read changed off %d -> %d", prevOff, tail.cursor.Off())
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"event_msg","payload":{"type":"agent_message","message":"hi"}}` + "\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if !tail.read() || tail.cursor.Off() <= prevOff {
		t.Fatalf("appended line not read by codexTail.read: off=%d prev=%d", tail.cursor.Off(), prevOff)
	}

	// 2. untitled reuses cached promptTitle and still falls back when promptTitleSet is false.
	var sCached proto.Session
	untitled(&sCached, quickMeta{first: "ignored", promptTitle: "cached-title", promptTitleSet: true})
	if sCached.Title != "cached-title" {
		t.Fatalf("untitled cached title = %q, want cached-title", sCached.Title)
	}
	var sFallback proto.Session
	untitled(&sFallback, quickMeta{first: "hello world"})
	if sFallback.Title != "hello world" {
		t.Fatalf("untitled fallback title = %q, want hello world", sFallback.Title)
	}

	// 3. dirStampsIn short-circuits missing parent directories once per pass.
	missingMonth := filepath.Join(dir, "sessions", "2026", "12")
	dirs := []string{filepath.Join(missingMonth, "01"), filepath.Join(missingMonth, "02"), filepath.Join(missingMonth, "03")}
	pass := newListRound()
	statCount := 0
	pass.fs.statPath = func(p string) (os.FileInfo, error) { statCount++; return os.Stat(p) }
	stamps := dirStampsIn(dirs, pass.files())
	if len(stamps) != 3 || stamps[0] != 0 || stamps[1] != 0 || stamps[2] != 0 {
		t.Fatalf("dirStampsIn missing month = %v, want all zeros", stamps)
	}
	if statCount != 1 {
		t.Fatalf("dirStampsIn missing month made %d stats, want 1", statCount)
	}
}

func TestSessionListPollArchiveStatCompressedRollouts(t *testing.T) {
	if !nodekit.PollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	noFakeCodexBus(t)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n := remoteTestNode(t)
	home := canonicalCodexHome(n.codexHome(), n.home)
	cwd := t.TempDir()
	now := time.Now()
	at := now.Add(time.Hour)
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	const count = 40
	var paths []string
	var heldID, heldPath string
	for i := range count {
		id := fmt.Sprintf("019b0000-0000-7000-8000-%012x", i+1)
		day := now.AddDate(0, 0, -2-i%4)
		dir := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl.zst")
		raw := `{"timestamp":"` + day.UTC().Format(time.RFC3339) + `","type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `","originator":"codex-tui","source":"cli"}}` + "\n" +
			event("task_started") + "\n" + event("task_complete") + "\n"
		if err := os.WriteFile(p, enc.EncodeAll([]byte(raw), nil), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, day, day); err != nil {
			t.Fatal(err)
		}
		n.registerCanonicalCodex(home, id, p)
		paths = append(paths, p)
		if i == 0 {
			heldID, heldPath = id, p
		}
	}
	n.codices.mu.Lock()
	n.codices.liveRollouts = map[string]string{heldID: codexHolderCLI}
	primeCodexHome(n.codices.index, home, true, false, time.Hour)
	n.codices.mu.Unlock()

	wantRows := n.sessionListIn(context.Background(), false, nil)
	wantJSON, err := json.Marshal(wantRows)
	if err != nil {
		t.Fatal(err)
	}

	// Warm pass.
	pass, _ := countedPollExistsPass(t, n, at)
	_ = n.sessionListIn(context.Background(), false, pass)

	// Steady-state pass: offline .jsonl.zst rollouts make 0 per-file stats; live-held rollout still stats fresh.
	pass, calls := countedPollExistsPass(t, n, at.Add(time.Second))
	gotRows := n.sessionListIn(context.Background(), false, pass)
	gotJSON, err := json.Marshal(gotRows)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("compressed rollout session list changed with archiveStat\n got %s\nwant %s", gotJSON, wantJSON)
	}
	for _, p := range paths {
		wantCalls := 0
		if p == heldPath {
			wantCalls = 1
		}
		if calls[p] != wantCalls {
			t.Fatalf("warm poll pass made %d stats on %q (held=%t), want %d", calls[p], p, p == heldPath, wantCalls)
		}
	}
}

func TestCodexWriterLockHeldInUsesDirNamesAndMemoizesPerPass(t *testing.T) {
	if !nodekit.PollExistsOn {
		t.Skip("the poll cache requires directory change times")
	}
	n := remoteTestNode(t)
	home := canonicalCodexHome(t.TempDir(), n.home)
	lockDir := filepath.Join(home, "thread-writer-locks")

	origProbe := probeCodexWriterLock
	probes := map[string]int{}
	lockedSet := map[string]bool{}
	probeCodexWriterLock = func(src codexSource) bool {
		probes[src.thread]++
		return lockedSet[src.thread]
	}
	t.Cleanup(func() { probeCodexWriterLock = origProbe })

	at := time.Now().Add(time.Hour)
	absentA := codexSource{home: home, thread: "44444444-4444-4444-8444-000000000001"}
	absentB := codexSource{home: home, thread: "44444444-4444-4444-8444-000000000002"}
	presentHeld := codexSource{home: home, thread: "44444444-4444-4444-8444-000000000003"}
	presentFree := codexSource{home: home, thread: "44444444-4444-4444-8444-000000000004"}

	// 1. Missing lockDir: zero OS lock probes, one stat on lockDir.
	pass, stats, reads := countedPollDirNamesPass(t, n, at)
	for _, src := range []codexSource{absentA, absentB} {
		if n.codexWriterLockHeldIn(src, pass.codexFacts()) {
			t.Fatalf("missing lockDir reported %s held", src.thread)
		}
	}
	if len(probes) != 0 || stats[lockDir] != 1 || reads[lockDir] != 0 {
		t.Fatalf("missing lockDir probes=%v stats=%d reads=%d, want 0 probes, 1 stat, 0 reads", probes, stats[lockDir], reads[lockDir])
	}

	// 2. Present lockDir with two lock files (one held, one free) and absent threads.
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{presentHeld.thread, presentFree.thread} {
		if err := os.WriteFile(filepath.Join(lockDir, id+".lock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		t.Fatal(err)
	}
	lockedSet[presentHeld.thread] = true

	// Cold pass reads lockDir once, probes present files once even when asked twice, never probes absent files.
	pass, _, reads = countedPollDirNamesPass(t, n, at)
	for range 2 {
		if n.codexWriterLockHeldIn(absentA, pass.codexFacts()) || n.codexWriterLockHeldIn(absentB, pass.codexFacts()) {
			t.Fatal("absent lock file reported held")
		}
		if !n.codexWriterLockHeldIn(presentHeld, pass.codexFacts()) {
			t.Fatal("held lock file reported free")
		}
		if n.codexWriterLockHeldIn(presentFree, pass.codexFacts()) {
			t.Fatal("free lock file reported held")
		}
	}
	if reads[lockDir] != 1 || probes[absentA.thread] != 0 || probes[absentB.thread] != 0 ||
		probes[presentHeld.thread] != 1 || probes[presentFree.thread] != 1 {
		t.Fatalf("cold pass reads=%d probes=%v, want 1 read and 1 probe each for present files only", reads[lockDir], probes)
	}

	// 3. Warm pass: 0 directory reads, still probes existing lock file and observes lock state flip without dir change.
	lockedSet[presentFree.thread] = true
	pass, _, reads = countedPollDirNamesPass(t, n, at.Add(time.Second))
	if !n.codexWriterLockHeldIn(presentFree, pass.codexFacts()) {
		t.Fatal("warm pass missed newly acquired lock on existing .lock file")
	}
	if n.codexWriterLockHeldIn(absentA, pass.codexFacts()) {
		t.Fatal("absent thread falsely held on warm pass")
	}
	if reads[lockDir] != 0 || probes[absentA.thread] != 0 || probes[presentFree.thread] != 2 {
		t.Fatalf("warm pass reads=%d probes=%v, want 0 reads, 0 absent probes, 2 presentFree probes", reads[lockDir], probes)
	}

	// 4. Creating a brand-new .lock file updates lockDir and is observed immediately on the next pass.
	if err := os.WriteFile(filepath.Join(lockDir, absentA.thread+".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bump := old.Add(time.Minute)
	if err := os.Chtimes(lockDir, bump, bump); err != nil {
		t.Fatal(err)
	}
	lockedSet[absentA.thread] = true
	pass, _, reads = countedPollDirNamesPass(t, n, at.Add(2*time.Second))
	if !n.codexWriterLockHeldIn(absentA, pass.codexFacts()) || reads[lockDir] != 1 || probes[absentA.thread] != 1 {
		t.Fatalf("newly created lock file: held probe=%d reads=%d, want 1 each", probes[absentA.thread], reads[lockDir])
	}

	// 5. Nil pass always probes directly.
	if !n.codexWriterLockHeldIn(absentA, nil) || probes[absentA.thread] != 2 {
		t.Fatalf("nil pass did not probe directly: probes=%d", probes[absentA.thread])
	}

	// 6. Permission/read error on lockDir falls back to direct probe (fail-safe).
	pass, _, _ = countedPollDirNamesPass(t, n, at.Add(3*time.Second))
	pass.fs.statPath = func(p string) (os.FileInfo, error) {
		if p == lockDir {
			return nil, os.ErrPermission
		}
		return os.Stat(p)
	}
	lockedSet[absentB.thread] = true
	if !n.codexWriterLockHeldIn(absentB, pass.codexFacts()) || probes[absentB.thread] != 1 {
		t.Fatalf("lockDir stat error did not fall back to direct probe: probes=%d", probes[absentB.thread])
	}

	// 7. Test hook n.takeovers.lockHeld takes precedence over pass.
	hookCalled := 0
	n.takeovers.lockHeld = func(src codexSource) bool {
		hookCalled++
		return src.thread == absentB.thread
	}
	t.Cleanup(func() { n.takeovers.lockHeld = nil })
	pass, _, _ = countedPollDirNamesPass(t, n, at.Add(4*time.Second))
	if !n.codexWriterLockHeldIn(absentB, pass.codexFacts()) || hookCalled != 1 {
		t.Fatalf("takeovers.lockHeld hook not respected: hookCalled=%d", hookCalled)
	}
}

func BenchmarkCodexListSteadyStateCompressed(b *testing.B) {
	if !nodekit.PollExistsOn {
		b.Skip("the poll cache requires directory change times")
	}
	b.Setenv("CODEX_HOME", "")
	b.Setenv("CLAUDE_CONFIG_DIR", "")
	n, base := testNode(b)
	n.hosts = herdrHosts(nil)
	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }
	n.transcriptMetaCache.ClearMetaAndScans()
	n.dir = filepath.Join(base, ".persona")
	n.configureCodex(proto.CodexConfig{})
	home := canonicalCodexHome(n.codexHome(), n.home)
	cwd := b.TempDir()
	now := time.Now()
	at := now.Add(time.Hour)
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		b.Fatal(err)
	}
	defer enc.Close()

	const count = 200
	const subagents = 20
	missingParent := "019c0000-0000-7000-8000-ffffffffffff"
	for i := range count {
		id := fmt.Sprintf("019c0000-0000-7000-8000-%012x", i+1)
		day := now.AddDate(0, 0, -2-i%20)
		dir := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		p := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl.zst")
		source := `"cli"`
		if i < subagents {
			source = `{"subagent":{"thread_spawn":{"parent_thread_id":"` + missingParent + `","depth":1}}}`
		}
		raw := `{"timestamp":"` + day.UTC().Format(time.RFC3339) + `","type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `","originator":"codex-tui","source":` + source + `}}` + "\n" +
			event("task_started") + "\n" + event("task_complete") + "\n"
		if err := os.WriteFile(p, enc.EncodeAll([]byte(raw), nil), 0o600); err != nil {
			b.Fatal(err)
		}
		if err := os.Chtimes(p, day, day); err != nil {
			b.Fatal(err)
		}
		n.registerCanonicalCodex(home, id, p)
	}
	lockDir := filepath.Join(home, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		b.Fatal(err)
	}
	old := now.Add(-time.Hour)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		b.Fatal(err)
	}
	primeCodexHome(n.codices.index, home, true, false, time.Hour)

	for _, mode := range []struct {
		name string
		poll bool
	}{{"poll_cache", true}, {"direct_pass", false}} {
		b.Run(mode.name, func(b *testing.B) {
			newPass := func(t time.Time) *listRound {
				var p *listRound
				if mode.poll {
					p = n.newPollRound()
					p.fs.pollExistsAt = t
				} else {
					p = newListRound()
				}
				p.codex.desktop[home] = false
				p.codex.desktopQueue[home] = ""
				return p
			}
			// Warm caches.
			if rows := n.codexSessionsIn(map[string]bool{}, newPass(at)); len(rows) != count {
				b.Fatalf("listed %d rows, want %d", len(rows), count)
			}
			b.ReportAllocs()
			round := 0
			for b.Loop() {
				p := newPass(at.Add(time.Duration(round%50+1) * time.Second))
				_ = n.codexSessionsIn(map[string]bool{}, p)
				round++
			}
		})
	}
}
