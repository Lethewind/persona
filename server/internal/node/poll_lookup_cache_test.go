package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const pollAgyFirst = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Check"}` + "\n" +
	`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":100,"output_tokens":10,"content":"First"}` + "\n"
const pollAgySecond = `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":200,"output_tokens":20,"content":"Second"}` + "\n"
const pollAgyRewrite = `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3-pro","input_tokens":300,"output_tokens":30,"content":"Second"}` + "\n"

func TestSessionListMatchesColdAgyMetadata(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	first := agyTestFile(t, n.agyDataRoot(), agyTestID, pollAgyFirst)
	second := agyTestFile(t, n.agyDataRoot(), agyOtherTestID, pollAgyFirst+pollAgySecond)
	old := time.Now().Add(-time.Hour)
	for i, file := range []string{first, second} {
		at := old.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID), agyTestAgent("w1:p2", home, agyOtherTestID))
	n.mu.Lock()
	n.agyMetas = nil
	n.mu.Unlock()
	list := func(pass *listRound) string {
		t.Helper()
		rows := n.sessionListIn(context.Background(), false, pass)
		if len(rows) != 2 || rows[0].OutputTokensValue() != 30 || rows[1].OutputTokensValue() != 10 {
			t.Fatalf("expected both transcript-backed rows in newest-first order: %+v", rows)
		}
		raw, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	cold := list(nil)
	pass := newListRound()
	if warm := list(pass); warm != cold {
		t.Fatalf("session rows changed on a warm pass\n got %s\nwant %s", warm, cold)
	}
	if len(pass.agy.agyMetas) != 2 || !pass.agy.agyMetas[agyTestID].readable || !pass.agy.agyMetas[agyOtherTestID].readable {
		t.Fatal("the list pass did not retain both transcript lookups")
	}
}

func TestAgyListPassReadsMetadataOncePerConversation(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := &Node{home: t.TempDir()}
	dir := n.agyDataRoot()
	file := agyTestFile(t, dir, agyTestID, pollAgyFirst)
	queries := 0
	read := func(conversation string) (agySessionMeta, bool) {
		queries++
		return n.agyTranscriptMeta(conversation)
	}
	check := func(pass *listRound, conversation string, wantOutput int, wantReadable bool) {
		t.Helper()
		meta, readable := pass.agyFacts().agyMetaOf(conversation, read)
		if meta.OutputTokens() != wantOutput || readable != wantReadable {
			t.Fatalf("metadata = (%d, %t), want (%d, %t)", meta.OutputTokens(), readable, wantOutput, wantReadable)
		}
	}
	first := newListRound()
	check(first, agyTestID, 10, true)
	check(first, agyOtherTestID, 0, false)
	agyTestAppend(t, file, pollAgySecond)
	agyTestFile(t, dir, agyOtherTestID, pollAgyFirst)
	for range 3 {
		check(first, agyTestID, 10, true)
		check(first, agyOtherTestID, 0, false)
	}
	if queries != 2 {
		t.Fatalf("first round made %d metadata queries, want 2", queries)
	}
	second := newListRound()
	check(second, agyTestID, 30, true)
	check(second, agyOtherTestID, 10, true)
	if queries != 4 {
		t.Fatalf("two rounds made %d metadata queries, want 4", queries)
	}
}

func TestAgyListCompactionRefreshesPassMetadata(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := &Node{home: t.TempDir()}
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, pollAgyFirst)
	pass := newListRound()
	if meta, ok := n.agyTranscriptMetaForList(agyTestID, pass.agyFacts()); !ok || meta.OutputTokens() != 10 {
		t.Fatal("could not warm the list pass")
	}
	agyTestAppend(t, file, pollAgySecond)
	id := agyAgent + "-" + agyTestID
	unlock, ok := n.execution().Writes().TryTake(id)
	if !ok {
		t.Fatal("could not acquire the typing lock")
	}
	defer unlock()
	if cursor := n.observeAgyCompactionsLockedIn(id, false, pass.agyFacts()); cursor == nil {
		t.Fatal("compaction observation did not read the transcript")
	}
	if meta, ok := n.agyTranscriptMetaForList(agyTestID, pass.agyFacts()); !ok || meta.OutputTokens() != 30 {
		t.Fatalf("metadata after the locked observation = (%d, %t), want (30, true)", meta.OutputTokens(), ok)
	}
}

func settledPollAgyExport(t *testing.T, dir string) (string, time.Time) {
	t.Helper()
	file := agyTestFile(t, dir, agyTestID, pollAgyFirst)
	now := time.Now()
	old := now.Add(-time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	return file, now
}

func TestAgyMetaCacheRechecksDirectoryReadPermissions(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the directory probe is only used on Linux and macOS")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read directories without the owner read bit")
	}
	n := &Node{}
	dir := t.TempDir()
	file, now := settledPollAgyExport(t, dir)
	brain := filepath.Join(dir, "brain")
	conversation := filepath.Join(brain, agyTestID)
	logs := filepath.Dir(file)
	for _, level := range []struct{ name, path string }{
		{"data-root", dir},
		{"brain", brain},
		{"conversation", conversation},
		{"system-generated", filepath.Dir(logs)},
		{"logs", logs},
	} {
		t.Run(level.name, func(t *testing.T) {
			read := func() (agySessionMeta, bool) {
				return n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath)
			}
			if meta, ok := read(); !ok || meta.OutputTokens() != 10 {
				t.Fatalf("warm-up returned (%d, %t), want (10, true)", meta.OutputTokens(), ok)
			}
			cached := n.cachedAgyMeta(filepath.Join(dir, agyTestID))
			if cached == nil || cached.dirs[0] == nil {
				t.Fatal("warm-up did not capture the directory chain")
			}
			t.Cleanup(func() {
				if err := os.Chmod(level.path, 0o700); err != nil {
					t.Error(err)
				}
			})
			if err := os.Chmod(level.path, 0o300); err != nil {
				t.Fatal(err)
			}
			files := probeAgyMetaFiles(dir, agyTestID, agyTranscriptPath)
			if !cached.reusable(files.Path(), files.File(), now) {
				t.Fatal("the export must remain stat-able and match the cached file")
			}
			if _, ok := read(); ok {
				t.Fatal("returned cached metadata after the directory became unreadable")
			}
			if err := os.Chmod(level.path, 0o700); err != nil {
				t.Fatal(err)
			}
			if meta, ok := read(); !ok || meta.OutputTokens() != 10 {
				t.Fatalf("permission restore returned (%d, %t), want (10, true)", meta.OutputTokens(), ok)
			}
		})
	}
}

func TestAgyMetaCacheRevalidatesDirectoryChangeTime(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the directory probe is only used on Linux and macOS")
	}
	n := &Node{}
	dir := t.TempDir()
	_, now := settledPollAgyExport(t, dir)
	brain := filepath.Join(dir, "brain")
	stamp := now.Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(brain, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, agyTestID)
	read := func() *agyMetaEntry {
		t.Helper()
		meta, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath)
		if !ok || meta.OutputTokens() != 10 {
			t.Fatalf("metadata = (%d, %t), want (10, true)", meta.OutputTokens(), ok)
		}
		entry := n.cachedAgyMeta(key)
		if entry == nil || entry.dirs[0] == nil {
			t.Fatal("lookup did not capture the directory chain")
		}
		return entry
	}
	before := read()
	sibling := filepath.Join(brain, "sibling")
	original := before.dirs[1]
	waitFor(t, "the brain directory change time to advance", func() bool {
		agyTestWrite(t, sibling, "")
		if err := os.Remove(sibling); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(brain, original.ModTime(), original.ModTime()); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(brain)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(original, info) || info.Mode() != original.Mode() || !info.ModTime().Equal(original.ModTime()) {
			t.Fatal("brain identity, mode or modification time changed")
		}
		return !fileChangeTime(info).Equal(fileChangeTime(original))
	})
	files := probeAgyMetaFiles(dir, agyTestID, agyTranscriptPath)
	if !before.reusable(files.Path(), files.File(), now) {
		t.Fatal("the export's file stamp changed")
	}
	after := read()
	if after == before || !fileChangeTime(after.dirs[1]).Equal(fileChangeTime(files.Dirs()[1])) {
		t.Fatal("the cache entry was not replaced with the new directory stamp")
	}
	if read() != after {
		t.Fatal("an unchanged directory missed the refreshed cache entry")
	}
}

func TestAgyMetaProbeReportsMissingConversation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the directory probe is only used on Linux and macOS")
	}
	for _, level := range []string{"brain", filepath.Join("brain", agyTestID)} {
		t.Run(filepath.Base(level), func(t *testing.T) {
			n := &Node{}
			dir := t.TempDir()
			_, now := settledPollAgyExport(t, dir)
			key := filepath.Join(dir, agyTestID)
			if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); !ok || n.cachedAgyMeta(key) == nil {
				t.Fatal("could not warm the cache")
			}
			path := filepath.Join(dir, level)
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if files := probeAgyMetaFiles(dir, agyTestID, agyTranscriptPath); !files.ConversationMissing() {
				t.Fatal("the probe did not report the missing conversation")
			}
			if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); ok || n.cachedAgyMeta(key) != nil {
				t.Fatal("a missing conversation is still readable or cached")
			}
			agyTestWrite(t, path, "")
			if files := probeAgyMetaFiles(dir, agyTestID, agyTranscriptPath); files.ConversationMissing() || files.File() != nil {
				t.Fatal("the probe did not defer a non-directory to the rooted lookup")
			}
		})
	}
}

func TestAgyMetaCacheRevalidatesExportsAndDropsMissingConversation(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	compact := agyTestFile(t, dir, agyTestID, pollAgyFirst)
	full := filepath.Join(dir, "brain", agyTestID, agyFullTranscriptPath)
	key := filepath.Join(dir, agyTestID)
	stamp := func(file string, age time.Duration) {
		t.Helper()
		at := now.Add(-age)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	check := func(output int, selected string) *agyMetaEntry {
		t.Helper()
		meta, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath)
		cached := n.cachedAgyMeta(key)
		if !ok || meta.OutputTokens() != output || cached == nil || cached.path != selected {
			t.Fatalf("metadata: output %d, readable %t, cache %+v; want %d from %q", meta.OutputTokens(), ok, cached, output, selected)
		}
		return cached
	}
	stamp(compact, 10*time.Minute)
	first := check(10, agyTranscriptPath)
	if got := check(10, agyTranscriptPath); (runtime.GOOS == "linux" || runtime.GOOS == "darwin") &&
		(first.dirs[0] == nil || got != first) {
		t.Fatal("an unchanged export missed the validated metadata cache")
	}

	agyTestAppend(t, compact, pollAgySecond)
	stamp(compact, 10*time.Minute) // Size alone invalidates an append.
	check(30, agyTranscriptPath)
	agyTestWrite(t, compact, pollAgyFirst+pollAgyRewrite)
	stamp(compact, 9*time.Minute) // This rewrite has the same size.
	check(40, agyTranscriptPath)

	if err := os.Rename(compact, full); err != nil {
		t.Fatal(err)
	}
	check(40, agyFullTranscriptPath)
	check(40, agyFullTranscriptPath)
	agyTestWrite(t, compact, pollAgyFirst)
	stamp(compact, 8*time.Minute)
	check(10, agyTranscriptPath)
	if err := os.RemoveAll(filepath.Join(dir, "brain", agyTestID)); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); ok || n.cachedAgyMeta(key) != nil {
		t.Fatal("a removed conversation is still readable or cached")
	}
}

func TestAgyMetaCacheSeparatesCompactAndFullTranscripts(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	compact := agyTestFile(t, dir, agyTestID, pollAgyFirst)
	full := filepath.Join(dir, "brain", agyTestID, agyFullTranscriptPath)
	agyTestWrite(t, full, pollAgyFirst+pollAgySecond)
	for _, f := range []string{compact, full} {
		at := now.Add(-10 * time.Minute)
		if err := os.Chtimes(f, at, at); err != nil {
			t.Fatal(err)
		}
	}
	compactKey := filepath.Join(dir, agyTestID)
	fullKey := filepath.Join(dir, agyTestID, agyFullTranscriptPath)

	metaCompact, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath)
	if !ok || metaCompact.OutputTokens() != 10 {
		t.Fatalf("compact read = (%d, %t), want (10, true)", metaCompact.OutputTokens(), ok)
	}
	pCompact := n.cachedAgyMeta(compactKey)
	if pCompact == nil || pCompact.path != agyTranscriptPath {
		t.Fatalf("compact cache entry = %+v", pCompact)
	}

	metaFull, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyFullTranscriptPath)
	if !ok || metaFull.OutputTokens() != 30 {
		t.Fatalf("full read = (%d, %t), want (30, true)", metaFull.OutputTokens(), ok)
	}
	pFull := n.cachedAgyMeta(fullKey)
	if pFull == nil || pFull.path != agyFullTranscriptPath {
		t.Fatalf("full cache entry = %+v", pFull)
	}
	if got := n.cachedAgyMeta(compactKey); got != pCompact {
		t.Fatalf("full transcript read evicted or overwrote compact cache entry: got %p, want %p", got, pCompact)
	}

	// Alternating reads must hit both cache entries without re-parsing or replacing pointers.
	if meta, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); !ok || meta.OutputTokens() != 10 {
		t.Fatalf("second compact read = (%d, %t), want (10, true)", meta.OutputTokens(), ok)
	}
	if got := n.cachedAgyMeta(compactKey); got != pCompact {
		t.Fatalf("second compact read missed cache: got %p, want %p", got, pCompact)
	}
	if meta, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyFullTranscriptPath); !ok || meta.OutputTokens() != 30 {
		t.Fatalf("second full read = (%d, %t), want (30, true)", meta.OutputTokens(), ok)
	}
	if got := n.cachedAgyMeta(fullKey); got != pFull {
		t.Fatalf("second full read missed cache: got %p, want %p", got, pFull)
	}

	// Removing transcript_full.jsonl falls back to transcript.jsonl cleanly under fullKey without disturbing compactKey.
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	if meta, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyFullTranscriptPath); !ok || meta.OutputTokens() != 10 {
		t.Fatalf("fallback full read = (%d, %t), want (10, true)", meta.OutputTokens(), ok)
	}
	pFallback := n.cachedAgyMeta(fullKey)
	if pFallback == nil || pFallback.path != agyTranscriptPath {
		t.Fatalf("fallback cache entry = %+v", pFallback)
	}
	if meta, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyFullTranscriptPath); !ok || meta.OutputTokens() != 10 || n.cachedAgyMeta(fullKey) != pFallback {
		t.Fatal("repeated fallback full read missed cache")
	}

	// Removing the conversation directory evicts both entries on lookup.
	if err := os.RemoveAll(filepath.Join(dir, "brain", agyTestID)); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); ok || n.cachedAgyMeta(compactKey) != nil {
		t.Fatal("removed conversation still cached under compact key")
	}
	if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyFullTranscriptPath); ok || n.cachedAgyMeta(fullKey) != nil {
		t.Fatal("removed conversation still cached under full key")
	}
}

func TestAgyMetaCacheRejectsEscapingLogsLink(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	file := agyTestFile(t, dir, agyTestID, pollAgyFirst)
	now := time.Now()
	old := now.Add(-time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); !ok {
		t.Fatal("could not warm the cache")
	}
	logs, outside := filepath.Dir(file), filepath.Join(t.TempDir(), "logs")
	if err := os.Rename(logs, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, logs); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	// The link exposes the very same file and stamp at the original pathname.
	if _, ok := n.agyTranscriptMetaIn(dir, agyTestID, now, agyTranscriptPath); ok {
		t.Fatal("cached metadata was available through an escaping directory link")
	}
}

// codexDirBlockedBeforePollCache reproduces the previous ordering for the per-row baseline.
func codexDirBlockedBeforePollCache(n *Node, home string) bool {
	n.codices.mu.Lock()
	patterns := slices.Clone(n.codices.blockedDirs)
	def := canonicalCodexHome(n.codexHome(), n.home)
	legacy := n.codices.config.LegacyHome
	n.codices.mu.Unlock()
	if len(patterns) == 0 {
		return false
	}
	return codexhome.BlockedCanonical(n.home, home, canonicalCodexHome(home, n.home), def, legacy, patterns, func(raw string) string {
		return canonicalCodexHome(raw, n.home)
	})
}

func BenchmarkCodexPollDirectoryFilter(b *testing.B) {
	n := &Node{home: b.TempDir(), codices: newCodexRegistry()}
	home := n.codexHome()
	if err := os.Mkdir(home, 0o700); err != nil {
		b.Fatal(err)
	}
	for _, config := range []struct {
		name     string
		patterns []string
	}{
		{"empty-blocklist", nil},
		{"configured-blocklist", []string{home}},
	} {
		b.Run(config.name, func(b *testing.B) {
			n.codices.blockedDirs = config.patterns
			b.Run("before", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					for range 400 {
						if codexDirBlockedBeforePollCache(n, home) {
							b.Fatal("default home was blocked")
						}
					}
				}
			})
			b.Run("list-pass", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					pass := newListRound()
					for range 400 {
						if n.codexDirBlockedIn(home, pass.files()) {
							b.Fatal("default home was blocked")
						}
					}
				}
			})
		})
	}
}

func BenchmarkAgyPollTranscriptMetadata(b *testing.B) {
	b.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, conversations := agyScaleNode(b, 20, 6)
	dir, now := n.agyDataRoot(), time.Now()
	for _, id := range conversations {
		if _, ok := n.agyTranscriptMetaIn(dir, id, now, agyTranscriptPath); !ok {
			b.Fatal("could not warm the cache")
		}
	}
	for _, name := range []string{"rooted", "validated", "list-pass"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var pass *listRound
				if name == "list-pass" {
					pass = newListRound()
				}
				for _, id := range conversations {
					for range 3 {
						var ok bool
						if name == "rooted" {
							root := n.agyRootKnownFor(id)
							key := filepath.Join(root, id)
							_, ok = n.readAgyTranscriptMeta(root, id, time.Now().UTC(), agyTranscriptPath, key, n.cachedAgyMeta(key), agyMetaFiles{})
						} else {
							_, ok = n.agyTranscriptMetaForList(id, pass.agyFacts())
						}
						if !ok {
							b.Fatal("unreadable export")
						}
					}
				}
			}
		})
	}
}

func BenchmarkListAssistantChecks(b *testing.B) {
	n, home := testNode(b)
	n.hosts = herdrHosts(nil)
	b.Setenv("PERSONA_HOME", n.dir)
	b.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, "agy"))
	b.Setenv("CLAUDE_CONFIG_DIR", "")
	now := time.Now()
	mkdir := func(path string) {
		b.Helper()
		if err := os.MkdirAll(path, 0o700); err != nil {
			b.Fatal(err)
		}
	}
	roomRoot := filepath.Join(home, "rooms")
	mkdir(roomRoot)
	if err := os.Symlink(roomRoot, filepath.Join(n.dir, "guest-meeting")); err != nil {
		b.Fatal(err)
	}
	const runtimeCount, stoppedCount = 8, 50
	var fixture [runtimeCount + stoppedCount]proto.Session
	for i := range runtimeCount {
		conversation := fmt.Sprintf("11111111-1111-4111-8111-%012d", i)
		id := "agy-" + conversation
		room := filepath.Join(roomRoot, conversation)
		mkdir(room)
		recordtest.Put(n.state, id, recordtest.Row{Cwd: room, Launcher: agyAgent})
		fixture[i] = proto.Session{SessionID: id, Cwd: room, Agent: agyAgent, SourceKind: proto.SourceRuntime, Status: proto.StatusDone, UpdatedAt: now}
	}
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	readyAs(h, agyRuntimeID, "")
	n.runtimes.setSessions(h, fixture[:runtimeCount])
	for i := range stoppedCount {
		id := fmt.Sprintf("22222222-2222-4222-8222-%012d", i)
		cwd := filepath.Join(home, fmt.Sprintf("project-%d", i%5))
		mkdir(cwd)
		projects := filepath.Join(home, ".claude", "projects", projectName(cwd))
		mkdir(projects)
		path := filepath.Join(projects, id+".jsonl")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			b.Fatal(err)
		}
		n.localTranscripts.Paths().SetNow(id, path)
		recordtest.Put(n.state, id, recordtest.Row{Cwd: cwd})
		fixture[runtimeCount+i] = proto.Session{SessionID: id, Cwd: cwd, Agent: "claude", Status: proto.StatusOffline}
	}

	b.Run("outside_pass", func(b *testing.B) {
		b.ReportAllocs()
		rows := fixture
		for b.Loop() {
			rows = fixture
			for _, s := range n.boundQuietAgyAssistantsIn(rows[:runtimeCount], now, nil) {
				n.runtimeAssistant(s.SessionID)
			}
			for i := runtimeCount; i < len(rows); i++ {
				n.markStoppedIn(&rows[i], nil)
			}
			n.markAgyExitedIn(rows[:], nil)
		}
	})
	b.Run("in_pass", func(b *testing.B) {
		b.ReportAllocs()
		rows := fixture
		for b.Loop() {
			rows = fixture
			pass := newListRound()
			for _, s := range n.boundQuietAgyAssistantsIn(rows[:runtimeCount], now, pass) {
				n.runtimeAssistantIn(s.SessionID, pass)
			}
			for i := runtimeCount; i < len(rows); i++ {
				n.markStoppedIn(&rows[i], pass)
			}
			n.markAgyExitedIn(rows[:], pass)
		}
	})
}
