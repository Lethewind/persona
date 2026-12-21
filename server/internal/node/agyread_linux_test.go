//go:build linux && (!node_shard || node_agy)

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Measure reads on this thread so background node goroutines cannot charge
// this fixture for their I/O. Linux counts cached reads as well as disk reads.
func agyTestRchar(t *testing.T) int64 {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/self/task/%d/io", unix.Gettid()))
	if err != nil {
		t.Skipf("thread I/O counters unavailable: %v", err)
	}
	var n int64
	if _, err := fmt.Sscanf(string(data), "rchar: %d", &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAgyReadBytesForUnchangedAndAppendedExport(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	large := agyParseLine(0, "PLANNER_RESPONSE", "DONE", "2026-01-01T00:00:00Z", strings.Repeat("x", 8<<20))
	file := agyTestFile(t, dir, agyTestID, large)
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the transcript metadata to settle", func() bool {
		return time.Since(info.ModTime()) > time.Second && time.Since(fileChangeTime(info)) > time.Second
	})
	first := agyReadNow(t, n, dir)
	if len(first.Items()) != 1 {
		t.Fatalf("warm-up returned %d items", len(first.Items()))
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	before := agyTestRchar(t)
	for range 3 {
		if h := agyReadNow(t, n, dir); h.Seq() != 1 || h.Token() != first.Token() {
			t.Fatalf("unchanged export returned seq %d and history %q", h.Seq(), h.Token())
		}
	}
	steady := agyTestRchar(t) - before

	agyTestAppend(t, file, agyParseLine(1, "USER_INPUT", "DONE", "2026-01-01T00:00:01Z", "next"))
	before = agyTestRchar(t)
	h := agyReadNow(t, n, dir)
	incremental := agyTestRchar(t) - before
	if len(h.Items()) != 2 || h.Items()[1].Text != "next" || h.Token() != first.Token() {
		t.Fatalf("append returned %d items and history %q", len(h.Items()), h.Token())
	}
	t.Logf("three settled reads: %d bytes, one append: %d bytes", steady, incremental)
	if steady > 4<<10 || incremental > 32<<10 {
		t.Fatalf("unexpected full export read: settled %d bytes, append %d bytes", steady, incremental)
	}
}

func TestAgyReadDetectsSameSizeRewriteWithRestoredMtime(t *testing.T) {
	n := &Node{}
	dir := t.TempDir()
	file := agyTestFile(t, dir, agyTestID, agyParseLine(0, "USER_INPUT", "DONE", "2026-01-01T00:00:00Z", "first"))
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	root, err := agyBrain(dir, agyTestID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	key := filepath.Join(dir, agyTestID)
	initial, previous, err := n.agyRead(root, key, agyTestID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(agyParseLine(0, "USER_INPUT", "DONE", "2026-01-01T00:00:00Z", "other")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	rewritten, _, err := n.agyRead(root, key, agyTestID, previous)
	if err != nil || rewritten.Token() == initial.Token() || len(rewritten.Items()) != 1 || rewritten.Items()[0].Text != "other" {
		t.Fatalf("watch reused overwritten export: history %q, %d items, error %v", rewritten.Token(), len(rewritten.Items()), err)
	}
}

func TestAgyReadVerifiesPrefixWhenGrowthStops(t *testing.T) {
	const contentSize = 32 << 10
	const firstTime = "2026-01-01T00:00:00Z"
	original := strings.Repeat("x", contentSize)
	line := agyParseLine(0, "PLANNER_RESPONSE", "DONE", firstTime, original)
	n := &Node{}
	dir := t.TempDir()
	file := agyTestFile(t, dir, agyTestID, line)
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(file, past, past); err != nil {
		t.Fatal(err)
	}
	before := agyReadNow(t, n, dir)
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	const changed = contentSize / 2
	_, writeErr := f.WriteAt([]byte("y"), int64(strings.Index(line, original)+changed))
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	agyTestAppend(t, file, agyParseLine(1, "USER_INPUT", "DONE", "2026-01-01T00:00:01Z", "next"))
	firstGrowthRead := agyReadNow(t, n, dir)
	if len(firstGrowthRead.Items()) != 2 {
		t.Fatalf("growth returned %d items, want two", len(firstGrowthRead.Items()))
	}
	confirmed := agyReadNow(t, n, dir)
	if len(confirmed.Items()) != 2 || confirmed.Items()[0].Text[changed] != 'y' || confirmed.Token() == before.Token() {
		t.Fatal("the next read did not verify the prefix and update its generation")
	}
	t.Logf("same-inode rewrite in a growing file: first read %q, reverified %q", firstGrowthRead.Items()[0].Text[changed], confirmed.Items()[0].Text[changed])
}

func TestAgyReadVerifiesPrefixDuringContinuousGrowth(t *testing.T) {
	const contentSize = 32 << 10
	const firstTime = "2026-01-01T00:00:00Z"
	original := strings.Repeat("x", contentSize)
	line := agyParseLine(0, "PLANNER_RESPONSE", "DONE", firstTime, original)
	n := &Node{}
	dir := t.TempDir()
	file := agyTestFile(t, dir, agyTestID, line)
	baseline := agyReadNow(t, n, dir)
	key := filepath.Join(dir, agyTestID)
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	const changed = contentSize / 2
	_, writeErr := f.WriteAt([]byte("y"), int64(strings.Index(line, original)+changed))
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	agyTestAppend(t, file, agyParseLine(1, "USER_INPUT", "DONE", "2026-01-01T00:00:01Z", "first append"))
	appended := agyReadNow(t, n, dir)
	if len(appended.Items()) != 2 || appended.Items()[1].Text != "first append" {
		t.Fatal("the first appended record was not visible")
	}
	// Keep growing the same inode, with unchanged head and tail evidence.
	// Advance the elapsed time since the full verification without sleeping.
	n.mu.Lock()
	cached, ok := n.agySnapshots.peek(key)
	if ok {
		cached.primary.SetVerifiedAt(time.Now().Add(-agyAppendVerifyInterval))
	}
	n.mu.Unlock()
	if !ok {
		t.Fatal("expected the growing transcript in the snapshot cache")
	}
	agyTestAppend(t, file, agyParseLine(2, "USER_INPUT", "DONE", "2026-01-01T00:00:02Z", "second append"))
	confirmed := agyReadNow(t, n, dir)
	if len(confirmed.Items()) != 3 || confirmed.Items()[0].Text[changed] != 'y' || confirmed.Token() == baseline.Token() {
		t.Fatal("continuous growth past the verification interval did not refresh the overwritten prefix")
	}
}
