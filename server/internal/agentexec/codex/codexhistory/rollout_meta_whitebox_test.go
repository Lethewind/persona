package codexhistory

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
)

const metaTestSettle = 2 * time.Second // nodekit.PollExistsSettle

// writeMetaRollout writes a made-up Codex rollout under <home>/.codex (the
// node root's writeRollout layout) started on day in cwd, last written at
// written, and returns its path.
func writeMetaRollout(t *testing.T, home, id, cwd string, day, written time.Time) string {
	t.Helper()
	codex := filepath.Join(home, ".codex")
	dir := filepath.Join(codex, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `"}}`
	p := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	if err := os.WriteFile(p, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, written, written); err != nil {
		t.Fatal(err)
	}
	return p
}

func inspectMeta(t *testing.T, cache *MetaCache, path, id string) (Meta, string, bool) {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return cache.Inspect(path, id, st, time.Now(), metaTestSettle)
}

func cachedMetaPaths(cache *MetaCache) map[string]bool {
	cache.mu.RLock()
	defer cache.mu.RUnlock()
	paths := make(map[string]bool, len(cache.metas))
	for path := range cache.metas {
		paths[path] = true
	}
	return paths
}

// A rollout inspected before its first line is written (Codex 0.167 creates it
// empty and writes session_meta some milliseconds later) is not negatively
// cached while active, so the completed header is read on the next scan.
func TestRolloutsMetaAfterTheFileIsWritten(t *testing.T) {
	codex := filepath.Join(t.TempDir(), ".codex")
	const id = "d1111111-1111-1111-1111-111111111111"
	now := time.Now()
	dir := filepath.Join(codex, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	whole := []byte(`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/w"}}` + "\n")
	cache := NewMetaCache()
	for _, part := range [][]byte{nil, whole[:len(whole)/2]} {
		if err := os.WriteFile(p, part, 0o644); err != nil {
			t.Fatal(err)
		}
		meta, _, ok := inspectMeta(t, cache, p, id)
		if !ok || meta.Cwd() != "" {
			t.Fatalf("%d bytes written: meta %+v, ok %v", len(part), meta, ok)
		}
		if _, cached := cache.Get(p); cached {
			t.Fatalf("%d bytes written: an active partial header was cached", len(part))
		}
	}
	if err := os.WriteFile(p, whole, 0o644); err != nil {
		t.Fatal(err)
	}
	meta, _, ok := inspectMeta(t, cache, p, id)
	if !ok || !meta.Valid() || meta.Cwd() != "/w" {
		t.Fatalf("written: meta %+v, ok %v", meta, ok)
	}
	if got := cache.MetaCount(); got != 1 {
		t.Fatalf("metas after the header completed: %d, want 1", got)
	}
}

// The shared metadata cache keeps only rollouts still present in the recent
// and older directory listings. Deleted recent and resumed-older files leave
// it at the next relist; a file outside the window read on demand remains.
func TestRolloutsMetasPruned(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	older := now.AddDate(0, 0, -40)
	const (
		recentKept    = "a1111111-1111-1111-1111-111111111111"
		recentGone    = "a2222222-2222-2222-2222-222222222222"
		resumedKept   = "b1111111-1111-1111-1111-111111111111"
		resumedGone   = "b2222222-2222-2222-2222-222222222222"
		outsideWindow = "c1111111-1111-1111-1111-111111111111"
	)
	paths := map[string]string{
		recentKept:    writeMetaRollout(t, home, recentKept, "/w", now, now),
		recentGone:    writeMetaRollout(t, home, recentGone, "/w", now, now),
		resumedKept:   writeMetaRollout(t, home, resumedKept, "/w", older, now),
		resumedGone:   writeMetaRollout(t, home, resumedGone, "/w", older, now),
		outsideWindow: writeMetaRollout(t, home, outsideWindow, "/w", older.AddDate(0, 0, -1), older),
	}

	cache := NewMetaCache()
	for _, id := range []string{recentKept, recentGone, resumedKept, resumedGone, outsideWindow} {
		if meta, _, ok := inspectMeta(t, cache, paths[id], id); !ok || meta.Cwd() != "/w" {
			t.Fatalf("rollout %s: meta %+v, ok %v", id, meta, ok)
		}
	}
	if got := cache.MetaCount(); got != 5 {
		t.Fatalf("metas before: %d, want 5", got)
	}

	for _, id := range []string{recentGone, resumedGone} {
		if err := os.Remove(paths[id]); err != nil {
			t.Fatal(err)
		}
	}
	// The node passes the paths from its new recent scan and older relist.
	cache.Prune([]string{paths[recentKept], paths[resumedKept], paths[outsideWindow]})
	if n := cache.MetaCount(); n != 3 {
		t.Fatalf("metas after the older days are listed again: %d, want 3", n)
	}
	retained := cachedMetaPaths(cache)
	for _, id := range []string{recentKept, resumedKept, outsideWindow} {
		if !retained[paths[id]] {
			t.Fatalf("kept rollout %s lost its meta", id)
		}
	}
	for _, id := range []string{recentGone, resumedGone} {
		if retained[paths[id]] {
			t.Fatalf("deleted rollout %s kept its meta", id)
		}
	}
}

func TestCodexRolloutCompressedMetadataAndStart(t *testing.T) {
	const id = "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	for _, dir := range []string{"sessions/2026/01/02", "archived_sessions"} {
		t.Run(dir, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, dir, "rollout-time-"+id+"_11111111-2222-3333-4444-555555555555.jsonl.zst")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			encoder, err := zstd.NewWriter(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer encoder.Close()
			data := `{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/w"}}` + "\n" +
				`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"text":"hello"}]}}}` + "\n"
			if err := os.WriteFile(path, encoder.EncodeAll([]byte(data), nil), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+".tmp", []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			if rolloutID(path) != id || !RolloutIDPattern.MatchString(path) || rolloutID(path+".tmp") != "" {
				t.Fatal("compressed rollout identity")
			}
			cache := NewMetaCache()
			if meta, whole := cache.ReadMeta(path); !whole || meta.Cwd() != "/w" || meta.ThreadID() != id {
				t.Fatalf("metadata = %+v, whole = %v", meta, whole)
			}
			if began, first := codexstart.ThreadStart(path, codexstart.RolloutOpener(defaultOpen)); !began.Equal(old) || first != "hello" {
				t.Fatalf("start = %v, %q", began, first)
			}
		})
	}
}

// A complete session_meta JSON object at EOF without a trailing newline is
// whole in both plain and compressed rollouts, and a valid header is reused.
func TestRolloutMetaWithoutTrailingNewlineConsistent(t *testing.T) {
	home := t.TempDir()
	const (
		plainID = "019e2222-2222-7222-8222-222222222222"
		zstID   = "019e3333-3333-7333-8333-333333333333"
	)
	dayDir := filepath.Join(home, "sessions", "2026", "02", "03")
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(dayDir, "rollout-2026-02-03T00-00-00-"+plainID+".jsonl")
	plainMeta := `{"timestamp":"2026-02-03T00:00:00Z","type":"session_meta","payload":{"id":"` + plainID + `","cwd":"/work/no-nl"}}`
	if err := os.WriteFile(plainPath, []byte(plainMeta), 0o600); err != nil {
		t.Fatal(err)
	}
	zstPath := filepath.Join(dayDir, "rollout-2026-02-03T00-00-00-"+zstID+".jsonl.zst")
	zstMeta := `{"timestamp":"2026-02-03T00:00:00Z","type":"session_meta","payload":{"id":"` + zstID + `","cwd":"/work/zst-no-nl"}}`
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()
	if err := os.WriteFile(zstPath, encoder.EncodeAll([]byte(zstMeta), nil), 0o600); err != nil {
		t.Fatal(err)
	}

	cache := NewMetaCache()
	for _, tc := range []struct {
		name, path, id, cwd string
	}{
		{"plain", plainPath, plainID, "/work/no-nl"},
		{"zst", zstPath, zstID, "/work/zst-no-nl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, _, ok := inspectMeta(t, cache, tc.path, tc.id)
			second, _, ok2 := inspectMeta(t, cache, tc.path, tc.id)
			if !ok || !ok2 || first != second || !first.Valid() || first.ThreadID() != tc.id || first.Cwd() != tc.cwd {
				t.Fatalf("meta first=%+v second=%+v, ok=%v/%v", first, second, ok, ok2)
			}
		})
	}
}

// rolloutID is the package-local filename identity, mirroring the node root's
// thin codexrewrite binding used by the moved assertion.
func rolloutID(path string) string { return codexrewrite.RolloutID(path) }
