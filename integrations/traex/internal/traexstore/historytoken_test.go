package traexstore

import (
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// P2-6: the history token is stable across pure appends but changes on
// same-path rewrite and truncation even when the item count is unchanged.
func TestRound2HistoryTokenRewrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	v1 := "{\"timestamp\":\"2026-12-19T10:00:00Z\",\"type\":\"session_meta\",\"payload\":{\"id\":\"t1\"}}\n" +
		"{\"timestamp\":\"2026-12-19T10:00:01Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"id\":\"a\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"question one\"}]}}\n"
	if err := os.WriteFile(path, []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	t1 := HistoryToken(path)
	if t1 == "" {
		t.Fatal("empty token")
	}

	// A pure append keeps the generation token.
	appendLine := "{\"timestamp\":\"2026-12-19T10:00:02Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"id\":\"b\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"answer\"}]}}\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(appendLine); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	t2 := HistoryToken(path)
	if t2 != t1 {
		t.Fatalf("append changed token %q -> %q (must stay generation-stable)", t1, t2)
	}

	// A same-path rewrite with the same number of records that GROWS the file
	// and keeps the first line identical must still change the token: the
	// mutated prefix contains replaced item content/ids (P2-6).
	oldSize := int64(len(v1) + len(appendLine))
	grown := "{\"timestamp\":\"2026-12-19T10:00:00Z\",\"type\":\"session_meta\",\"payload\":{\"id\":\"t1\"}}\n" +
		"{\"timestamp\":\"2026-12-19T10:00:01Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"id\":\"a\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"question REWRITTEN WITH MORE CONTEXT THAT MAKES THE FILE LONGER\"}]}}\n" +
		appendLine
	if int64(len(grown)) <= oldSize {
		t.Fatalf("test setup: grown rewrite len %d must exceed previous %d", len(grown), oldSize)
	}
	if err := os.WriteFile(path, []byte(grown), 0o644); err != nil {
		t.Fatal(err)
	}
	t2g := HistoryToken(path)
	if t2g == t2 {
		t.Fatal("growing same-path rewrite with changed prefix did not change the history token")
	}

	// A further pure append after the rewrite stays stable at the new generation.
	f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(appendLine); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	t2g2 := HistoryToken(path)
	if t2g2 != t2g {
		t.Fatalf("append after rewrite changed token %q -> %q", t2g, t2g2)
	}

	// A same-path rewrite that keeps the same item count changes the token.
	rewritten := "{\"timestamp\":\"2026-12-19T10:00:00Z\",\"type\":\"session_meta\",\"payload\":{\"id\":\"t1\"}}\n" +
		"{\"timestamp\":\"2026-12-19T10:00:01Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"id\":\"a\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"question REWRITTEN\"}]}}\n"
	if err := os.WriteFile(path, []byte(rewritten), 0o644); err != nil {
		t.Fatal(err)
	}
	t3 := HistoryToken(path)
	if t3 == t2g2 {
		t.Fatal("same-path rewrite did not change the history token")
	}

	// Shortening the file changes the token too.
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	t4 := HistoryToken(path)
	if t4 == t3 {
		t.Fatal("truncation did not change the history token")
	}
}

// TestRound3HashHistoryFileReturnsHashedBytes pins the Round-3 P2 contract:
// hashHistoryFile reports the exact byte count it streamed and the whole-file
// CRC is over precisely those bytes (multi-chunk file, larger than the 64KiB
// read buffer).
func TestRound3HashHistoryFileReturnsHashedBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	first := `{"type":"session_meta","id":"t1"}` + "\n"
	// ~200 KiB of records so the stream crosses several 64KiB reads.
	var b strings.Builder
	b.WriteString(first)
	line := strings.Repeat("0123456789abcdef", 64) + "\n" // 1025 bytes
	for b.Len() < 200*1024 {
		b.WriteString(line)
	}
	content := []byte(b.String())
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	wholeCRC, _, firstCRC, hashed := hashHistoryFile(f, 0, false)
	if hashed != int64(len(content)) {
		t.Fatalf("hashed bytes = %d, want %d", hashed, len(content))
	}
	if want := crc32.ChecksumIEEE(content); wholeCRC != want {
		t.Fatalf("wholeCRC = %08x, want %08x over %d bytes", wholeCRC, want, len(content))
	}
	wantFirst := crc32.ChecksumIEEE([]byte(strings.TrimSuffix(first, "\n")))
	if firstCRC != wantFirst {
		t.Fatalf("firstCRC = %08x, want %08x", firstCRC, wantFirst)
	}
}

// TestRound3TokenPairsHashedSizeWithCRC verifies the registry stores the
// streamed byte count paired with the CRC of exactly that many bytes, rather
// than an earlier Stat size. The two must be one snapshot even on a large file.
func TestRound3TokenPairsHashedSizeWithCRC(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	content := []byte("{\"type\":\"session_meta\"}\n" + strings.Repeat("x", 150*1024) + "\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if tok := HistoryToken(path); tok == "" {
		t.Fatal("empty token")
	}

	historyTokens.mu.Lock()
	g := historyTokens.seens[path]
	var got historyGeneration
	if g != nil {
		got = *g
	}
	historyTokens.mu.Unlock()
	if g == nil {
		t.Fatal("registry did not record the path")
	}
	if got.size != int64(len(content)) {
		t.Fatalf("stored size = %d, want hashed %d", got.size, len(content))
	}
	if want := crc32.ChecksumIEEE(content); got.prefixCRC != want {
		t.Fatalf("stored CRC = %08x, want %08x for %d bytes", got.prefixCRC, want, len(content))
	}
	if got.gen != 0 {
		t.Fatalf("first observation gen = %d, want 0", got.gen)
	}
}

// TestRound3ConcurrentAppendNeverRotatesToken exercises the Stat/read growth
// window directly: many readers observe the same actively-appended file. Under
// the consistent size/CRC pairing a pure append is never a rewrite, so the
// generation suffix stays zero. The assertion is an invariant of the fix and is
// therefore timing-independent; it also runs under -race.
func TestRound3ConcurrentAppendNeverRotatesToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	first := "{\"type\":\"session_meta\",\"id\":\"t1\"}\n"
	if err := os.WriteFile(path, []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}

	const readers = 6
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = HistoryToken(path)
			}
		}()
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		close(stop)
		wg.Wait()
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := f.WriteString("{\"type\":\"response_item\",\"seq\":" + strings.Repeat("1", 20) + "}\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()

	tok := HistoryToken(path)
	if !strings.HasSuffix(tok, ".r0") {
		t.Fatalf("pure concurrent appends rotated generation: token %q must end .r0", tok)
	}
	historyTokens.mu.Lock()
	g := historyTokens.seens[path]
	gen := int64(-1)
	if g != nil {
		gen = g.gen
	}
	historyTokens.mu.Unlock()
	if gen != 0 {
		t.Fatalf("generation = %d after pure concurrent appends, want 0", gen)
	}
}

func TestHashHistoryFileLongFirstLineIncludesFullPrefix(t *testing.T) {
	dir := t.TempDir()
	// First line exceeds the 64 KiB read buffer so the newline arrives in chunk 2.
	makeContent := func(prefixChar string) ([]byte, []byte) {
		firstLine := `{"type":"session_meta","instructions":"` +
			strings.Repeat(prefixChar, 70*1024) +
			strings.Repeat("z", 2*1024) + `"}`
		full := firstLine + "\n" + `{"type":"response_item","id":"m1"}` + "\n"
		return []byte(firstLine), []byte(full)
	}

	firstA, contentA := makeContent("a")
	pathA := filepath.Join(dir, "rollout-a.jsonl")
	if err := os.WriteFile(pathA, contentA, 0o644); err != nil {
		t.Fatal(err)
	}
	fA, err := os.Open(pathA)
	if err != nil {
		t.Fatal(err)
	}
	defer fA.Close()
	_, _, gotA, _ := hashHistoryFile(fA, 0, false)
	if wantA := crc32.ChecksumIEEE(firstA); gotA != wantA {
		t.Fatalf("firstCRC for >64 KiB first line = %08x, want %08x", gotA, wantA)
	}

	// Two rollouts differing only inside the first 64 KiB must not collide.
	firstB, contentB := makeContent("b")
	pathB := filepath.Join(dir, "rollout-b.jsonl")
	if err := os.WriteFile(pathB, contentB, 0o644); err != nil {
		t.Fatal(err)
	}
	fB, err := os.Open(pathB)
	if err != nil {
		t.Fatal(err)
	}
	defer fB.Close()
	_, _, gotB, _ := hashHistoryFile(fB, 0, false)
	if wantB := crc32.ChecksumIEEE(firstB); gotB != wantB {
		t.Fatalf("firstCRC B = %08x, want %08x", gotB, wantB)
	}
	if gotA == gotB {
		t.Fatalf("distinct >64 KiB first lines collided on firstCRC %08x", gotA)
	}
}

func TestHistoryTokenIncludesProjectionRevision(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	body := `{"timestamp":"2026-12-21T10:00:00Z","type":"session_meta","payload":{"id":"t1"}}` + "\n" +
		`{"timestamp":"2026-12-21T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"hi"}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	tok := HistoryToken(path)
	if !strings.HasPrefix(tok, "traex-hist-p3-") {
		t.Fatalf("HistoryToken = %q, want projection-versioned prefix %q so pre-upgrade cursors reset", tok, "traex-hist-p3-")
	}
	if !strings.HasSuffix(tok, ".r0") {
		t.Fatalf("HistoryToken = %q, want .r0 suffix preserved", tok)
	}

	missing := HistoryToken(filepath.Join(dir, "missing.jsonl"))
	if !strings.HasPrefix(missing, "traex-hist-p3-") {
		t.Fatalf("missing path HistoryToken = %q, want projection-versioned prefix %q", missing, "traex-hist-p3-")
	}
}
