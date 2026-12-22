package store

// Synthetic, fully offline tests for the corrections.jsonl append/load store
// . Every slot, ref and quote is a generic placeholder; synthetic data only.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func synthCorrectionEvent(id, typ string) settle.CorrectionEvent {
	return settle.CorrectionEvent{
		ID:      id,
		At:      "2026-12-05T08:00:00Z",
		Type:    settle.CorrectionType(typ),
		Slot:    "self|career.level",
		ValueFP: settle.Fingerprint("self|career.level", "synth-level-m"),
		Quote:   "合成短引文：纠正陈述",
		Ref: settle.CorrectionRef{
			Source: "S1",
			Ref:    "chats/synth-correction-unit",
			Day:    "2026-12-04",
			N:      7,
		},
		By: settle.CorrectionByTool,
	}
}

func TestCorrectionsAppendLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	ev1 := synthCorrectionEvent("ct-synth-1", string(settle.CorrectionTombstone))
	ev2 := synthCorrectionEvent("ct-synth-2", string(settle.CorrectionUntombstone))
	ev2.ValueFP = ""
	ev2.Quote = ""

	if err := AppendCorrection(dir, ev1); err != nil {
		t.Fatalf("AppendCorrection tombstone: %v", err)
	}
	if n, err := AppendCorrectionEvents(dir, []settle.CorrectionEvent{ev2}); err != nil || n != 1 {
		t.Fatalf("AppendCorrectionEvents untombstone: n=%d err=%v", n, err)
	}

	info, err := os.Stat(CorrectionsPath(dir))
	if err != nil {
		t.Fatalf("stat corrections file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("corrections file perm = %o, want 0600", perm)
	}

	raw, err := os.ReadFile(CorrectionsPath(dir))
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatal("corrections file must end with a newline")
	}
	// Each line must be exactly one compact JSON object.
	lines := splitNonEmptyLines(string(raw))
	if len(lines) != 2 {
		t.Fatalf("want 2 JSON lines, got %d", len(lines))
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("line 1 not JSON: %v", err)
	}
	if first["id"] != "ct-synth-1" || first["type"] != "tombstone" || first["by"] != "tool" {
		t.Fatalf("line 1 payload wrong: %v", first)
	}

	events, issues, err := LoadCorrections(dir)
	if err != nil {
		t.Fatalf("LoadCorrections: %v", err)
	}
	if issues != 0 {
		t.Fatalf("issues = %d, want 0", issues)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[0].Slot != ev1.Slot || events[0].ValueFP != ev1.ValueFP ||
		events[0].Ref.Ref != ev1.Ref.Ref || events[0].Ref.N != 7 {
		t.Fatalf("event 1 round-trip mismatch: %+v", events[0])
	}
	if events[1].Type != settle.CorrectionUntombstone || events[1].ValueFP != "" {
		t.Fatalf("event 2 round-trip mismatch: %+v", events[1])
	}
}

func TestCorrectionsLoadMissingFile(t *testing.T) {
	events, issues, err := LoadCorrections(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil {
		t.Fatalf("missing file must not error: %v", err)
	}
	if len(events) != 0 || issues != 0 {
		t.Fatalf("missing file: events=%d issues=%d, want 0/0", len(events), issues)
	}
	all, di, err := LoadCorrectionIssues(t.TempDir())
	if err != nil || len(all) != 0 || len(di) != 0 {
		t.Fatalf("LoadCorrectionIssues missing: all=%d issues=%d err=%v", len(all), len(di), err)
	}
}

func TestCorrectionsLoadToleratesBadLines(t *testing.T) {
	dir := t.TempDir()
	good := synthCorrectionEvent("ct-synth-good", string(settle.CorrectionTombstone))
	goodLine, err := json.Marshal(good)
	if err != nil {
		t.Fatal(err)
	}
	// A second valid event after the bad lines.
	good2 := synthCorrectionEvent("ct-synth-good-2", string(settle.CorrectionCorrect))
	good2.NewValue = "synth-level-o"
	good2Line, err := json.Marshal(good2)
	if err != nil {
		t.Fatal(err)
	}
	content := "\n" + // leading blank line
		"{not json\n" + // malformed JSON
		"{\"id\":\"ct-bad\",\"at\":\"2026-12-05T08:00:00Z\",\"type\":\"tombstone\"}\n" + // missing slot/ref/by
		string(goodLine) + "\n" +
		"   \n" + // blank
		string(good2Line) + "\n"
	if err := os.WriteFile(CorrectionsPath(dir), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	events, issues, err := LoadCorrections(dir)
	if err != nil {
		t.Fatalf("LoadCorrections: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("valid events = %d, want 2", len(events))
	}
	if events[0].ID != "ct-synth-good" || events[1].ID != "ct-synth-good-2" {
		t.Fatalf("event order wrong: %s, %s", events[0].ID, events[1].ID)
	}
	if issues != 2 {
		t.Fatalf("issues = %d, want 2 (bad JSON + invalid event)", issues)
	}
	_, detailedIssues, derr := LoadCorrectionIssues(dir)
	if derr != nil || len(detailedIssues) != 2 {
		t.Fatalf("LoadCorrectionIssues: %d issues err=%v", len(detailedIssues), derr)
	}
	if detailedIssues[0].Line != 2 || detailedIssues[1].Line != 3 {
		t.Fatalf("issue line numbers = %d,%d want 2,3", detailedIssues[0].Line, detailedIssues[1].Line)
	}
}

func TestCorrectionsAppendRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	bad := synthCorrectionEvent("ct-bad", string(settle.CorrectionTombstone))
	bad.Slot = "" // required
	if err := AppendCorrection(dir, bad); err == nil {
		t.Fatal("expected error for missing slot")
	}
	if _, err := os.Stat(CorrectionsPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("invalid event must not create the log file, stat err=%v", err)
	}

	tooLong := synthCorrectionEvent("ct-long", string(settle.CorrectionTombstone))
	tooLong.Quote = repeatRune('合', settle.MaxCorrectionQuoteRunes+1)
	if err := AppendCorrection(dir, tooLong); err == nil {
		t.Fatal("expected error for quote over 120 runes")
	}

	badType := synthCorrectionEvent("ct-type", "rewrite")
	if err := AppendCorrection(dir, badType); err == nil {
		t.Fatal("expected error for invalid type")
	}

	correctNoNew := synthCorrectionEvent("ct-correct-nonew", string(settle.CorrectionCorrect))
	correctNoNew.NewValue = ""
	if err := AppendCorrection(dir, correctNoNew); err == nil {
		t.Fatal("correct event without new_value must be rejected")
	}
}

func TestCorrectionsAppendConcurrent(t *testing.T) {
	dir := t.TempDir()
	const goroutines = 16
	const perG = 25
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perG; i++ {
				ev := synthCorrectionEvent(
					"ct-conc-"+strconv.Itoa(g)+"-"+strconv.Itoa(i),
					string(settle.CorrectionTombstone))
				if err := AppendCorrection(dir, ev); err != nil {
					errCh <- err
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent append: %v", err)
	}
	events, issues, err := LoadCorrections(dir)
	if err != nil {
		t.Fatal(err)
	}
	if issues != 0 {
		t.Fatalf("concurrent appends produced %d decode issues (torn lines?)", issues)
	}
	if want := goroutines * perG; len(events) != want {
		t.Fatalf("events = %d, want %d", len(events), want)
	}
	seen := map[string]bool{}
	for _, ev := range events {
		if seen[ev.ID] {
			t.Fatalf("duplicate event id %s", ev.ID)
		}
		seen[ev.ID] = true
	}
}

func TestCorrectionsAppendEventsBatchAtomicValidation(t *testing.T) {
	dir := t.TempDir()
	good := synthCorrectionEvent("ct-batch-good", string(settle.CorrectionTombstone))
	bad := synthCorrectionEvent("ct-batch-bad", string(settle.CorrectionTombstone))
	bad.Ref.Day = ""
	n, err := AppendCorrectionEvents(dir, []settle.CorrectionEvent{good, bad})
	if err == nil {
		t.Fatal("batch with an invalid event must fail")
	}
	if n != 0 {
		t.Fatalf("batch validation must write nothing, wrote %d", n)
	}
	if _, err := os.Stat(CorrectionsPath(dir)); !os.IsNotExist(err) {
		t.Fatal("no log file should exist after a rejected batch")
	}
}

func splitNonEmptyLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func repeatRune(r rune, n int) string {
	b := make([]rune, n)
	for i := range b {
		b[i] = r
	}
	return string(b)
}
