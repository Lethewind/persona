package export

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Preview gives the files a compile writes, line by line, and leaves the
// state as it was.
func TestPreviewMatchesCompileAndChangesNothing(t *testing.T) {
	st := fixture()
	before, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	files, err := Preview(context.Background(), st, Options{Lang: "zh-Hans", Loc: time.UTC, Now: func() time.Time { return now }, Model: &echo{}})
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("Preview changed the state")
	}

	dir := t.TempDir()
	compile(t, fixture(), dir, nil)
	seen := map[string]bool{}
	for _, f := range files {
		if got := read(t, dir, f.Path); got != f.Content {
			t.Errorf("%s: preview differs from the written file:\n%s\n---\n%s", f.Path, f.Content, got)
		}
		seen[f.Exit] = true
	}
	if !seen["A"] || !seen["D"] {
		t.Fatalf("exits previewed: %v", seen)
	}
	var a *PreviewFile
	for i := range files {
		if files[i].Path == InstructionsPath {
			a = &files[i]
		}
	}
	if a == nil || len(a.Lines) == 0 {
		t.Fatalf("instructions lines: %+v", a)
	}
	ids := 0
	for _, l := range a.Lines {
		if l.Text == "" {
			t.Errorf("empty instructions line %+v", l)
		}
		if l.ID != "" {
			ids++
		}
	}
	if ids == 0 {
		t.Errorf("no instructions line carries an entry id: %+v", a.Lines)
	}
}

// Preview's lines are the lines as rendered: a single-source fact keeps its
// tag, a tip about a person its lead, and the lines made from no one entry
// (the contacts line, the never-quote list) are there without an id.
func TestPreviewLinesAreTheRenderedLines(t *testing.T) {
	st := fixture()
	compile(t, st, t.TempDir(), &echo{}) // leaves the rewritten lines on the entries
	files, err := Preview(context.Background(), st, Options{Lang: "zh-Hans", Loc: time.UTC, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]PreviewFile{}
	for _, f := range files {
		byPath[f.Path] = f
		for _, l := range f.Lines {
			if f.Path != NeverQuotePath && !strings.Contains(f.Content, "- "+l.Text+"\n") {
				t.Errorf("%s: line %q is not in the file", f.Path, l.Text)
			}
		}
	}
	find := func(path string, ok func(PreviewLine) bool) bool {
		for _, l := range byPath[path].Lines {
			if ok(l) {
				return true
			}
		}
		return false
	}
	if !find("agent/projects/project-x.md", func(l PreviewLine) bool {
		return l.ID == "o-0000000002" && strings.HasSuffix(l.Text, "（单一来源）")
	}) {
		t.Errorf("single-source line without its tag: %+v", byPath["agent/projects/project-x.md"].Lines)
	}
	if !find(InboxContextPath, func(l PreviewLine) bool { return l.ID != "" && strings.HasPrefix(l.Text, "和 用户乙：") }) {
		t.Errorf("tip line without its lead: %+v", byPath[InboxContextPath].Lines)
	}
	if !find(InboxContextPath, func(l PreviewLine) bool { return l.ID == "" && l.Text == "来往最多的人：用户乙" }) {
		t.Errorf("contacts line missing or given an id: %+v", byPath[InboxContextPath].Lines)
	}
	never := byPath[NeverQuotePath]
	if len(never.Lines) == 0 || !find(NeverQuotePath, func(l PreviewLine) bool {
		return l.ID == "" && l.Text == "他的车链总是锈到卡住（占位原话）"
	}) {
		t.Errorf("never-quote lines: %+v", never.Lines)
	}
	for _, l := range never.Lines {
		if l.ID != "" {
			t.Errorf("never-quote line with an id: %+v", l)
		}
	}
}

// Preview says so while the first-run replay is not done.
func TestPreviewPendingReplay(t *testing.T) {
	st := fixture()
	st.Backfill = &store.Backfill{}
	if _, err := Preview(context.Background(), st, Options{Lang: "zh-Hans", Loc: time.UTC, Now: func() time.Time { return now }}); !errors.Is(err, ErrPreviewPending) {
		t.Fatalf("got %v", err)
	}
}
