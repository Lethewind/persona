package kb

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A transient read failure on any retained message day file (simulated portably via
// EISDIR) must fail closed during PruneSelected so sweepAttachmentPoolLocked does
// not permanently delete live blobs from attachments/by-hash/.
func TestPruneSelectedSkipsPoolSweepWhenDayFileUnreadable(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.zone = time.UTC
	liveBytes := []byte("%PDF-1.7 live-attachment-under-unreadable-day")
	src := &bytesDownloadSource{
		named: "lark",
		blobs: map[string][]byte{"doc-1": liveBytes},
	}
	e := &Engine{Store: st, AttachmentDays: 30, TextDays: 365}
	now := time.Now().UTC().Truncate(time.Minute)
	day := now.AddDate(0, 0, -2)
	dayStr := day.Format("2006-01-02")

	if n, err := e.Ingest(context.Background(), src, SourceChat{ID: "c1", Name: "Chat 1", Kind: "group"}, []SourceMessage{
		{ID: "m1", At: day, SenderName: "Alice", Type: "FILE", Media: []string{"doc-1"}},
	}); err != nil || n != 1 {
		t.Fatalf("ingest: n=%d err=%v", n, err)
	}
	before := listPoolFiles(t, st)
	if len(before) != 1 {
		t.Fatalf("expected 1 pool blob before prune, got %v", before)
	}

	// Replace the day file with a directory so os.ReadFile fails with a non-ErrNotExist error (EISDIR).
	dayPath := st.path(KindChat, "lark-c1", "messages", dayStr+".md")
	if err := os.Remove(dayPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dayPath, 0o700); err != nil {
		t.Fatal(err)
	}

	st.PruneSelected(now, nil, Retention{TextDays: 365, AttachmentDays: 30})

	after := listPoolFiles(t, st)
	if len(after) != 1 || after[0] != before[0] {
		t.Fatalf("live pool blob was deleted despite unreadable day file: before=%v after=%v", before, after)
	}
}

// ForgetSource sweeps unreferenced shared pool blobs across all remaining chats.
// If any remaining chat's day file fails to read with a non-ErrNotExist error,
// the sweep must fail closed instead of deleting live blobs belonging to retained chats.
func TestForgetSourceSkipsPoolSweepWhenRetainedChatUnreadable(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.zone = time.UTC
	now := time.Now().UTC().Truncate(time.Minute)
	day := now.AddDate(0, 0, -1)
	dayStr := day.Format("2006-01-02")

	srcDrop := &bytesDownloadSource{
		named: "drop-src",
		blobs: map[string][]byte{"a": []byte("%PDF-1.7 drop-source-doc")},
	}
	srcKeep := &bytesDownloadSource{
		named: "keep-src",
		blobs: map[string][]byte{"b": []byte("%PDF-1.7 keep-source-doc")},
	}
	e := &Engine{Store: st, AttachmentDays: 30, TextDays: 365}

	if n, err := e.Ingest(context.Background(), srcDrop, SourceChat{ID: "c1", Name: "Drop", Kind: "group"}, []SourceMessage{
		{ID: "m1", At: day, SenderName: "Alice", Type: "FILE", Media: []string{"a"}},
	}); err != nil || n != 1 {
		t.Fatalf("ingest drop-src: n=%d err=%v", n, err)
	}
	if n, err := e.Ingest(context.Background(), srcKeep, SourceChat{ID: "c2", Name: "Keep", Kind: "group"}, []SourceMessage{
		{ID: "m2", At: day, SenderName: "Bob", Type: "FILE", Media: []string{"b"}},
	}); err != nil || n != 1 {
		t.Fatalf("ingest keep-src: n=%d err=%v", n, err)
	}

	// Capture keep-src's pool blob path before making its day file unreadable.
	keepBlobsBefore := listPoolFiles(t, st)
	if len(keepBlobsBefore) != 2 {
		t.Fatalf("expected 2 pool blobs before ForgetSource, got %v", keepBlobsBefore)
	}
	dayPath := st.path(KindChat, "keep-src-c2", "messages", dayStr+".md")
	keepText, err := os.ReadFile(dayPath)
	if err != nil {
		t.Fatal(err)
	}
	liveKeep := map[string]bool{}
	collectPoolRefs(string(keepText), liveKeep)
	if len(liveKeep) != 1 {
		t.Fatalf("expected 1 pool ref in keep-src day file, got %v", liveKeep)
	}
	var keepRel string
	for rel := range liveKeep {
		keepRel = rel
	}
	keepAbs := filepath.Join(st.Dir, filepath.FromSlash(keepRel))

	// Make keep-src's day file unreadable (EISDIR) before forgetting drop-src.
	if err := os.Remove(dayPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dayPath, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := e.ForgetSource("drop-src"); err != nil {
		t.Fatalf("ForgetSource: %v", err)
	}

	if _, err := os.Stat(keepAbs); err != nil {
		t.Fatalf("retained chat pool blob %s was deleted by ForgetSource despite unreadable day file: %v", keepAbs, err)
	}
}

// In mixed-retention mode (per-rule attachment days exceeding the default), a
// non-ErrNotExist read error on messages/<day>.md must skip pruning that day's
// legacy chat-local attachments rather than falling back to the shorter default.
func TestPruneSelectedPreservesMixedRetentionChatLocalAttachmentsWhenDayUnreadable(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.zone = time.UTC
	e := &Engine{Store: st, AttachmentDays: 7, TextDays: 365}

	now := time.Now().UTC().Truncate(time.Minute)
	day20 := now.AddDate(0, 0, -20)
	dayStr := day20.Format("2006-01-02")

	// Selection with shorter default (7d) and a longer mention rule (60d) creates a mixed attachment range.
	mentionAttDays := 60
	sel := Defaults()
	mr := sel.Messages.Rules[RuleMentions]
	mr.AttachmentDays = &mentionAttDays
	sel.Messages.Rules[RuleMentions] = mr
	ret := Retention{TextDays: 365, AttachmentDays: 7}

	src := named("lark")
	if n, err := e.Ingest(context.Background(), src, SourceChat{ID: "c-mixed", Name: "Mixed", Kind: "group"}, []SourceMessage{
		{ID: "m1", At: day20, SenderName: "Alice", Mentioned: true, Text: "kept for 60 days"},
	}); err != nil || n != 1 {
		t.Fatalf("ingest: n=%d err=%v", n, err)
	}

	// Place a legacy chat-local attachment on day20 and make messages/<day20>.md unreadable (EISDIR).
	chatID := ChatID("lark", "c-mixed")
	attPath := st.path(KindChat, chatID, "attachments", dayStr, "important.jpg")
	if err := os.MkdirAll(filepath.Dir(attPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(attPath, []byte("precious-photo"), 0o600); err != nil {
		t.Fatal(err)
	}
	dayPath := st.path(KindChat, chatID, "messages", dayStr+".md")
	if err := os.Remove(dayPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dayPath, 0o700); err != nil {
		t.Fatal(err)
	}

	st.PruneSelected(now, &sel, ret)

	if _, err := os.Stat(attPath); err != nil {
		t.Fatalf("mixed-retention chat-local attachment %s was prematurely deleted when day file was unreadable: %v", attPath, err)
	}
}
