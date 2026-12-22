package traexstore

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const sampleMeta = `{"timestamp":"2026-12-18T09:00:00Z","type":"session_meta","payload":{"id":"11111111-1111-4111-8111-111111111111","cwd":"/work/demo"}}` + "\n"

const sampleUser = `{"timestamp":"2026-12-18T09:00:05Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"write a plan"}]}}` + "\n"

const sampleAssistant = `{"timestamp":"2026-12-18T09:00:06Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Here is the plan"}]}}` + "\n"

func seedRollout(t *testing.T, home, id string) string {
	t.Helper()
	day := filepath.Join(home, "sessions", "2026", "12", "18")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(day, "rollout-2026-12-18T09-00-00-"+id+".jsonl")
	body := sampleMeta + sampleUser + sampleAssistant
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestScanAndReadItems(t *testing.T) {
	home := t.TempDir()
	id := "11111111-1111-4111-8111-111111111111"
	seedRollout(t, home, id)
	if err := os.WriteFile(filepath.Join(home, "history.jsonl"),
		[]byte(`{"session_id":"`+id+`","text":"write a plan","ts":1797500000}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := New(home)
	sessions, err := st.Scan()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	if sessions[0].CWD != "/work/demo" {
		t.Fatalf("cwd = %q", sessions[0].CWD)
	}
	if sessions[0].LastText != "Here is the plan" {
		t.Fatalf("lastText = %q", sessions[0].LastText)
	}
	items, toSeq, err := st.ReadItems(id, ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if toSeq != int64(len(items)) || len(items) < 2 {
		t.Fatalf("items=%d toSeq=%d", len(items), toSeq)
	}
	var sawUser, sawAssistant bool
	for _, it := range items {
		if it.Role == "user" && it.Text == "write a plan" {
			sawUser = true
		}
		if it.Role == "assistant" && it.Text == "Here is the plan" {
			sawAssistant = true
		}
	}
	if !sawUser || !sawAssistant {
		t.Fatalf("missing projected messages: user=%v assistant=%v", sawUser, sawAssistant)
	}
}

func TestHalfLineCursorTail(t *testing.T) {
	home := t.TempDir()
	id := "22222222-2222-4222-8222-222222222222"
	path := seedRollout(t, home, id)
	st := New(home)

	items, _, err := st.ReadItems(id, ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Append a half-written line (no trailing newline).
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	half := `{"timestamp":"2026-12-18T09:01:00Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"partial`
	if _, err := f.WriteString(half); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	info, _ := os.Stat(path)
	committed := info.Size() - int64(len(half))
	got, next, partial, err := st.Tail(id, committed, int64(len(items)))
	if err != nil {
		t.Fatal(err)
	}
	if !partial {
		t.Fatalf("expected partial line detection, got items=%d next=%d", len(got), next)
	}
	if next != committed {
		t.Fatalf("cursor advanced past half line: next=%d committed=%d", next, committed)
	}

	// Complete the line with its newline and the rest of the JSON.
	f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(` done"}]}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, next, partial, err = st.Tail(id, committed, int64(len(items)))
	if err != nil {
		t.Fatal(err)
	}
	if partial {
		t.Fatal("completed line still reported partial")
	}
	if len(got) != 1 || got[0].Text != "partial done" {
		t.Fatalf("tail items = %#v", got)
	}
	if next <= committed {
		t.Fatalf("cursor did not advance: next=%d", next)
	}
}

func TestPathForFindsNewlyCreatedEmptyRollout(t *testing.T) {
	home := t.TempDir()
	id := "33333333-3333-4333-8333-333333333333"
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+id+".jsonl")
	if err := os.WriteFile(wantPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	st := New(home)
	sessions, err := st.Scan()
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(sessions) != 1 || sessions[0].ID != id {
		t.Fatalf("Scan sessions = %+v, want 1 session %q", sessions, id)
	}
	gotPath, err := st.PathFor(id)
	if err != nil {
		t.Fatalf("PathFor empty rollout failed: %v", err)
	}
	if gotPath != wantPath {
		t.Fatalf("PathFor = %q, want %q", gotPath, wantPath)
	}
	page, _, err := st.ReadPage(id, PageParams{})
	if err != nil {
		t.Fatalf("ReadPage empty rollout failed: %v", err)
	}
	if len(page.Items) != 0 {
		t.Fatalf("empty rollout items = %d, want 0", len(page.Items))
	}
}

func TestPathForMatchesScanOnNewerSmallerForkRollout(t *testing.T) {
	id := "44444444-4444-4444-8444-444444444444"
	base := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

	olderBody := sampleMeta + sampleUser +
		`{"timestamp":"2026-12-18T09:00:06Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"older larger transcript with lots of historical context padding"}]}}` + "\n"
	newerBody := `{"timestamp":"2026-12-19T10:00:00Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"forked reply"}]}}` + "\n"

	for _, tc := range []struct {
		name     string
		olderDir string
		newerDir string
	}{
		{name: "newer walks after older", olderDir: "2026/12/18", newerDir: "2026/12/19"},
		{name: "newer walks before older", olderDir: "2026/12/19", newerDir: "2026/12/18"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			oldDay := filepath.Join(home, "sessions", tc.olderDir)
			newDay := filepath.Join(home, "sessions", tc.newerDir)
			if err := os.MkdirAll(oldDay, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(newDay, 0o755); err != nil {
				t.Fatal(err)
			}
			oldPath := filepath.Join(oldDay, "rollout-2026-12-18T09-00-00-"+id+".jsonl")
			newPath := filepath.Join(newDay, "rollout-2026-12-19T10-00-00-"+id+".jsonl")
			if err := os.WriteFile(oldPath, []byte(olderBody), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(newPath, []byte(newerBody), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(oldPath, base, base); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(newPath, base.Add(time.Hour), base.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}

			st := New(home)
			sessions, err := st.Scan()
			if err != nil {
				t.Fatalf("Scan: %v", err)
			}
			if len(sessions) != 1 || sessions[0].Path != newPath {
				t.Fatalf("Scan picked %+v, want newer fork %q", sessions, newPath)
			}
			gotPath, err := st.PathFor(id)
			if err != nil {
				t.Fatalf("PathFor: %v", err)
			}
			if gotPath != newPath {
				t.Fatalf("PathFor = %q, want newer fork %q (matching Scan)", gotPath, newPath)
			}
			items, _, err := st.ReadItems(id, ReadOptions{})
			if err != nil {
				t.Fatalf("ReadItems: %v", err)
			}
			if len(items) != 1 || items[0].Text != "forked reply" {
				t.Fatalf("ReadItems = %+v, want single item from newer fork", items)
			}
		})
	}
}
