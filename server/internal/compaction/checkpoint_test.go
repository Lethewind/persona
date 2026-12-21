package compaction

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compaction/discussion"
)

func fixture(t *testing.T, dir string) string {
	t.Helper()
	name := filepath.Join(dir, "room.jsonl")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(role, text string) {
		if err := json.NewEncoder(f).Encode(map[string]any{"type": role, "sessionId": "room", "message": map[string]string{"content": text}}); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("<&>界", 1200)
	encode("user", "<pasted_content> Scope "+long+"\nCorrection: must use 24 MB "+long)
	encode("assistant", "Rejected because "+long+"\nVerify branch "+long)
	if _, err := f.WriteString(`{"attachment":"` + strings.Repeat("A", 17<<20) + "\"}\n"); err != nil {
		t.Fatal(err)
	}
	encode("assistant", "plan.md:42 finding "+long)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestCompactEscapesAndAttachments(t *testing.T) {
	dir := t.TempDir()
	name := fixture(t, dir)
	for _, p := range []CompactionProfile{Delivery(), Discussion()} {
		if !Capture(t.Context(), dir, "room", name, p) {
			t.Fatal("capture failed")
		}
		raw := Load(dir, "room")
		block := Restore(raw, p)
		if block == "" || len(block) > p.Budget() || strings.Contains(block, "<pasted_content>") || !utf8.ValidString(block) {
			t.Fatal(len(block))
		}
		var l struct{ Question, Constraints, Rejected, Evidence, Corrections, Open []string }
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatal(err)
		}
		for _, s := range [][]string{l.Question, l.Constraints, l.Rejected, l.Corrections, l.Evidence, l.Open} {
			if len(s) == 0 || !strings.HasSuffix(s[0], "…") || strings.Contains(s[0], "�") {
				t.Fatal(s)
			}
		}
		if !strings.Contains(l.Evidence[0], "plan.md:42") {
			t.Fatal(l.Evidence)
		}

	}
}

func TestCompactFileGuards(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "room.jsonl")
	dest := path(dir, "room")
	if !cacheOK(dir, true) {
		t.Fatal("cache")
	}
	write := func(name, data string) {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(file, `{"type":"user","sessionId":"room","message":{"content":"<tag> valid"}}`)
	write(dest, strings.Repeat("x", Discussion().Budget()+1))
	if Load(dir, "room") != "" {
		t.Fatal("oversized file")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if Capture(ctx, dir, "room", file, Discussion()) {
		t.Fatal("published after cancellation")
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, dest); err != nil {
		t.Skip(err)
	}
	if Load(dir, "room") != "" || Capture(t.Context(), dir, "room", file, Discussion()) {
		t.Fatal("followed cache link")
	}
	linked := filepath.Join(t.TempDir(), "room.jsonl")
	if err := os.Symlink(file, linked); err != nil {
		t.Fatal(err)
	}
	if regular(linked) != nil || regular(dir) != nil {
		t.Fatal("accepted link or directory")
	}
}

func TestCompactConcurrentReadWriteAndExpiry(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "room.jsonl")
	if err := os.WriteFile(file, []byte(`{"type":"user","sessionId":"room","message":{"content":"<tag> valid"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			// This reader queues behind the other writers' durable replacements. Seven fsyncs can outlast Load's 250 ms
			// bound on a busy disk, and Load then reports no cache by design. The publication is what is checked here,
			// so the reader waits for the stripe as long as the test runs.
			if !Capture(t.Context(), dir, "room", file, Discussion()) ||
				Restore(discussion.Cached("room", loadWithin(t.Context(), dir, "room"), Discussion()), Discussion()) == "" {
				t.Error("unstable publication")
			}
		})
	}
	wg.Wait()
	if Restore(Load(dir, "room"), Discussion()) == "" {
		t.Fatal("published snapshot not loadable")
	}
	Prune(t.Context(), dir, time.Now().Add(lifetime+time.Minute))
	if _, err := os.Lstat(path(dir, "room")); !os.IsNotExist(err) {
		t.Fatal("expired snapshot retained", err)
	}
}

func TestDiscussionProfileSwitchAndCacheLoss(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "room.jsonl")
	saved := ""
	capture := func(line string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
		if !CaptureSession(t.Context(), dir, "room", path, Discussion(), func() string { return saved }, func(record string) bool { saved = record; return true }) {
			t.Fatal("failed to capture")
		}
	}
	capture(`{"type":"user","sessionId":"room","message":{"content":"Check guide.md:42?"}}`)
	capture(`{"type":"assistant","sessionId":"room","message":{"content":"Verified 14 MB in next.md:10"}}`)
	for _, from := range []string{dir, t.TempDir()} {
		raw := Recovery(from, "room", Discussion(), saved)
		block := Restore(raw, Discussion())
		if len(raw) >= Delivery().Budget() || !strings.Contains(block, "guide.md:42") || !strings.Contains(block, "next.md:10") ||
			Restore(raw, Delivery()) != "" || Recovery(from, "room", Delivery(), saved) != "" {
			t.Fatalf("incorrect role isolation: %q", raw)
		}
	}
	cached := Recovery(dir, "room", Discussion(), "")
	if cached == "" || Restore(cached, Delivery()) != "" || Recovery(dir, "room", Delivery(), "") != "" {
		t.Fatal("cache crossed profiles")
	}
	if Restore(`{"Question":["legacy"]}`, Delivery()) == "" {
		t.Fatal("legacy delivery checkpoint rejected")
	}
}

func TestCompactHookCanFallBackDuringSlowWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release, returned := make(chan struct{}), make(chan struct{})
	done := make(chan bool, 1)
	go func() {
		done <- CaptureForHook(ctx, func(scan context.Context) bool {
			cancel()
			<-release
			close(returned)
			return scan.Err() == nil
		})
	}()
	select {
	case ok := <-done:
		close(release)
		<-returned
		if ok {
			t.Fatal("late write authorized compaction")
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("hook blocked behind storage")
	}
}
