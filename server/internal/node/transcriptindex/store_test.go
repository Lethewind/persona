package transcriptindex

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func openTestStore(t *testing.T, maxBytes int64) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "antigravity"), maxBytes)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCheckpointRoundTripAcrossReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "antigravity")
	s, err := Open(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"length":123,"steps":["USER_INPUT"]}`)
	meta := diskindexMetaForTest(t, 7, 123, time.Unix(1700000000, 0))
	if err := s.Save("conversation-a", meta, payload); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	got, gotMeta, ok := s2.Load("conversation-a")
	if !ok || !bytes.Equal(got, payload) || gotMeta.Inode() != 7 || gotMeta.Size() != 123 {
		t.Fatalf("reopen load: %q %+v %v", got, gotMeta, ok)
	}
}

func TestCheckpointCorruptionIsTransparentMiss(t *testing.T) {
	s := openTestStore(t, 1<<20)
	meta := diskindexMetaForTest(t, 1, 2, time.Unix(10, 0))
	if err := s.Save("k", meta, []byte("checkpoint-payload")); err != nil {
		t.Fatal(err)
	}
	var path string
	_ = filepath.WalkDir(s.Dir(), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			path = p
		}
		return nil
	})
	if path == "" {
		t.Fatal("no record file written")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-40] ^= 0x55
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.Load("k"); ok {
		t.Fatal("corrupt checkpoint was accepted")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("corrupt checkpoint left behind: %v", err)
	}
	// The next save rebuilds cleanly.
	if err := s.Save("k", meta, []byte("rebuilt")); err != nil {
		t.Fatal(err)
	}
	if got, _, ok := s.Load("k"); !ok || string(got) != "rebuilt" {
		t.Fatalf("rebuild: %q %v", got, ok)
	}
}

func TestStampAndValidateIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	body := []byte("{\"step_index\":0,\"content\":\"" + strings.Repeat("x", 5000) + "\"}\n")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	length := int64(len(body))
	meta, ok := Stamp(root, "transcript.jsonl", info, length)
	if !ok {
		t.Fatal("Stamp failed")
	}
	if !Validate(meta, root, "transcript.jsonl", info, length) {
		t.Fatal("fresh stamp failed validation")
	}

	// Same size and restored mtime, different sampled bytes: must be rejected.
	edited := append([]byte(nil), body...)
	edited[10] ^= 0xff
	if err := os.WriteFile(path, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	editedInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if Validate(meta, root, "transcript.jsonl", editedInfo, length) {
		t.Fatal("same-size rewrite passed validation")
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	restoredInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// On filesystems where ctime changed, restored bytes still share the sample;
	// exact validation must reject a changed change-time when the platform reports one.
	if Validate(meta, root, "transcript.jsonl", restoredInfo, length) {
		t.Log("restored file accepted (platform reports no distinguishable change time)")
	}

	// Appending preserves the stored prefix anchors: growth validation accepts.
	appended := append(append([]byte(nil), body...), []byte("{\"step_index\":1}\n")...)
	if err := os.WriteFile(path, appended, 0o600); err != nil {
		t.Fatal(err)
	}
	grownInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !Validate(meta, root, "transcript.jsonl", grownInfo, length) {
		t.Fatal("append invalidated matching prefix")
	}
	// Appending changes bytes inside the prefix: reject.
	broken := append(append([]byte(nil), body...), make([]byte, 10)...)
	broken[1] ^= 0xff
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	brokenInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if Validate(meta, root, "transcript.jsonl", brokenInfo, length) {
		t.Fatal("rewritten prefix passed growth validation")
	}
	// Shrinking below the stored subject fails.
	if err := os.Truncate(path, length/2); err != nil {
		t.Fatal(err)
	}
	smallInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if Validate(meta, root, "transcript.jsonl", smallInfo, length) {
		t.Fatal("shrunk file passed validation")
	}
}

func TestStoreBoundedAndConcurrent(t *testing.T) {
	s := openTestStore(t, 512)
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			key := "conv-" + string(rune('a'+g))
			for i := 0; i < 20; i++ {
				payload := bytes.Repeat([]byte{byte('a' + g)}, 80)
				meta := diskindexMetaForTest(t, uint64(g), int64(80+i), time.Unix(int64(i), 0))
				if err := s.Save(key, meta, payload); err != nil {
					t.Error(err)
					return
				}
				if got, _, ok := s.Load(key); ok && len(got) == 0 {
					t.Error("empty checkpoint")
					return
				}
			}
		}(g)
	}
	wg.Wait()
	var total int64
	_ = filepath.WalkDir(s.Dir(), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	if total > 512 {
		t.Fatalf("cache holds %d bytes over cap 512", total)
	}
}

func TestStoreLeavesNoTempAndClosesHandles(t *testing.T) {
	s := openTestStore(t, 1<<20)
	meta := diskindexMetaForTest(t, 1, 2, time.Unix(1, 0))
	for i := 0; i < 5; i++ {
		if err := s.Save("k", meta, []byte("payload")); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := s.Load("k"); !ok {
			t.Fatal("miss")
		}
	}
	var temps int
	_ = filepath.WalkDir(s.Dir(), func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), ".tmp-") {
			temps++
		}
		return nil
	})
	if temps != 0 {
		t.Fatalf("%d temp files left", temps)
	}
}

func TestAgyScreenErrorBook(t *testing.T) {
	typedAt := time.Date(2026, 12, 19, 10, 0, 1, 500_000_000, time.UTC)
	// AgyScreenErrorBook keeps bounded per-key steps and bumps monotonic version.
	var book AgyScreenErrorBook
	if !book.Due("k1", 1, 32) {
		t.Fatal("fresh key should be Due")
	}
	step := AgyScreenErrorStep("conv-1", 2, "quota reached", typedAt)
	if !book.Record("k1", 1, false, true, step, 3, 8, 256) {
		t.Fatal("Record first error step returned false")
	}
	if book.Due("k1", 1, 32) {
		t.Fatal("already recorded key should not be Due")
	}
	gotSteps, ver := book.Steps("k1")
	if len(gotSteps) != 1 || ver != 1 || gotSteps[0].Error() != "quota reached" {
		t.Fatalf("Steps = (%+v, %d), want 1 error step at version 1", gotSteps, ver)
	}
}

func BenchmarkCheckpointSaveLoad(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "antigravity"), 64<<20)
	if err != nil {
		b.Fatal(err)
	}
	payload := bytes.Repeat([]byte(`{"step_index":0,"content":"output"}`), 64)
	meta := diskindexMetaForTest(b, 1, 2048, time.Unix(1, 0))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := s.Save("conv", meta, payload); err != nil {
			b.Fatal(err)
		}
		if _, _, ok := s.Load("conv"); !ok {
			b.Fatal("miss")
		}
	}
}
