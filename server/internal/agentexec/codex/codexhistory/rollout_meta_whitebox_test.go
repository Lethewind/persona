package codexhistory

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
)

// writeMetaRollout writes a made-up Codex rollout under <home>/.codex (the
// node root's writeRollout layout) started on day in cwd, last written at
// written.
func writeMetaRollout(t *testing.T, home, id, cwd string, day, written time.Time) {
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
}

// These three tests are the exact-name move of the node-root
// codex_rollouts_test.go suite. The *Node rollout cache assembly is replaced by
// the node-free MetaCache; every assertion and scenario is retained.

// A rollout listed before its first line is written (Codex 0.167 creates it empty and writes session_meta some
// milliseconds later) gets its directory once the line is there: what an empty or half-written line said is not kept.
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
		cache.Expire(true)
		got := cache.List(codex)
		if len(got) != 1 || got[0].meta.cwd != "" {
			t.Fatalf("%d bytes written: %+v", len(part), got)
		}
		if m := cache.MetaOf(p); m.cwd != "" {
			t.Fatalf("%d bytes written: metaOf %+v", len(part), m)
		}
	}
	if err := os.WriteFile(p, whole, 0o644); err != nil {
		t.Fatal(err)
	}
	cache.Expire(true)
	if got := cache.List(codex); len(got) != 1 || got[0].meta.cwd != "/w" {
		t.Fatalf("written: %+v", got)
	}
	if m := cache.MetaOf(p); m.cwd != "/w" {
		t.Fatalf("written: metaOf %+v", m)
	}
}

// The session_meta cache keeps only rollouts still on disk: once the older days are listed again, deleted threads
// (recent, or older ones resumed lately) leave it, while a rollout outside the window read on demand stays.
func TestRolloutsMetasPruned(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(home, ".codex")
	now := time.Now()
	older := now.AddDate(0, 0, -40)
	const (
		recentKept    = "a1111111-1111-1111-1111-111111111111"
		recentGone    = "a2222222-2222-2222-2222-222222222222"
		resumedKept   = "b1111111-1111-1111-1111-111111111111"
		resumedGone   = "b2222222-2222-2222-2222-222222222222"
		outsideWindow = "c1111111-1111-1111-1111-111111111111"
	)
	writeMetaRollout(t, home, recentKept, "/w", now, now)
	writeMetaRollout(t, home, recentGone, "/w", now, now)
	writeMetaRollout(t, home, resumedKept, "/w", older, now)
	writeMetaRollout(t, home, resumedGone, "/w", older, now)
	writeMetaRollout(t, home, outsideWindow, "/w", older.AddDate(0, 0, -1), older)

	cache := NewMetaCache()
	if got := len(cache.List(codex)); got != 4 {
		t.Fatalf("rollouts in the window: %d, want 4", got)
	}
	p := cache.Path(codex, outsideWindow)
	if p == "" || cache.MetaOf(p).cwd != "/w" {
		t.Fatalf("rollout outside the window: %q", p)
	}
	if got := cache.MetaCount(); got != 5 {
		t.Fatalf("metas before: %d, want 5", got)
	}

	for _, id := range []string{recentGone, resumedGone} {
		if err := os.Remove(cache.Path(codex, id)); err != nil {
			t.Fatal(err)
		}
	}
	cache.Expire(true)
	got := cache.List(codex)
	if len(got) != 2 || got[0].id == got[1].id {
		t.Fatalf("rollouts after deleting two: %+v", got)
	}
	for _, r := range got {
		if r.id != recentKept && r.id != resumedKept {
			t.Fatalf("unexpected rollout %q", r.id)
		}
	}
	// The two kept rollouts and the one outside the window, still on disk.
	if n := cache.MetaCount(); n != 3 {
		t.Fatalf("metas after the older days are listed again: %d, want 3", n)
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
			if got := cache.Path(home, id); got != path {
				t.Fatalf("path = %q, want %q", got, path)
			}
			if meta, whole := cache.ReadMeta(path); !whole || meta.cwd != "/w" || meta.threadID != id {
				t.Fatalf("metadata = %+v, whole = %v", meta, whole)
			}
			if began, first := cache.ThreadStart(path); !began.Equal(old) || first != "hello" {
				t.Fatalf("start = %v, %q", began, first)
			}
		})
	}
}

// rolloutID is the package-local filename identity, mirroring the node root's
// thin codexrewrite binding used by the moved assertion.
func rolloutID(path string) string { return codexrewrite.RolloutID(path) }
