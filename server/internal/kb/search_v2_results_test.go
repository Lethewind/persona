package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHybridGroupedDaySpill(t *testing.T) {
	e, dir := tierTestEngine(t)
	const newest = "chats/sound/messages/2025-06-05.md"
	const older = "chats/sound/messages/2025-06-04.md"
	const meta = "chats/sound/meta.json"
	tierWrite(t, dir, meta, `{"id":"sound","name":"withheld","kind":"group"}`)
	tierWrite(t, dir, newest, strings.Repeat("x", 65537)+"\nreef buoy\n")
	tierWrite(t, dir, older, "reef buoy\n")
	hide := func(path string) bool { return path == meta }
	for range 2 {
		got := e.SearchTieredResults("reef buoy", KindChat, true, 1, hide)
		if len(got) != 1 || got[0].Count != 2 || len(got[0].Hits) != 2 || got[0].Hits[0].Path != newest || got[0].Entry.Name == "withheld" {
			t.Fatalf("unexpected group: %+v", got)
		}
		text, n, ids, cut, expanded := e.SearchCoverage("reef buoy", KindChat, true, 1, hide)
		if !strings.Contains(text, newest) || n != 2 || len(ids) != 0 || !cut || expanded {
			t.Fatal(text, n, ids, cut, expanded)
		}
	}
}

func TestHybridGroupedDocumentScope(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "docs/leaf.json", "{\n\"id\":\"leaf\",\n\"title\":\"withheld\",\n\"content\":\"fern grove\"\n}")
	tierWrite(t, dir, "docs/leaf.md", "fern grove")
	denied := false
	hide := func(p string) bool { return denied && p == "docs/leaf.json" }
	for _, deny := range []bool{false, true, false} {
		denied = deny
		for _, q := range []string{"fern", "fern grove"} {
			got := e.SearchTieredResults(q, KindDoc, false, 5, hide, func(l string) bool { return strings.Contains(l, "withheld") })
			if deny && len(got) != 0 || !deny && (len(got) != 1 || got[0].Count != 2 || got[0].Entry.Name == "withheld") {
				t.Fatalf("deny=%v query=%q: %+v", deny, q, got)
			}
		}
	}
}

func TestHybridVisibleEntryAfterPolicyChange(t *testing.T) {
	e, dir := tierTestEngine(t)
	const meta = "chats/harbor/meta.json"
	tierWrite(t, dir, meta, `{"id":"harbor","name":"Harbor crew","source":"archive","tags":["bay"]}`)
	tierWrite(t, dir, "chats/harbor/messages/2024-07-05.md", "cypress shore\n")
	hide := ""
	path := func(p string) bool { return p == hide }
	for _, hide = range []string{"", "docs/unrelated.json", meta, "", "chats/harbor/messages/2024-07-05.md", ""} {
		got := e.SearchTieredResults("cypress shore", KindChat, true, 1, path, func(string) bool { return false })
		if strings.HasSuffix(hide, ".md") {
			if len(got) != 0 {
				t.Fatalf("denied day: %+v", got)
			}
			continue
		}
		if len(got) != 1 || got[0].Count != 1 {
			t.Fatalf("unexpected group: %+v", got)
		}
		en := got[0].Entry
		if hide == meta {
			if en.Name != "harbor" || en.Source != "" || len(en.Tags) != 0 {
				t.Fatalf("hidden: %+v", en)
			}
		} else if en.Name != "Harbor crew" || en.Source != "archive" || len(en.Tags) != 1 || en.Tags[0] != "bay" {
			t.Fatalf("visible: %+v", en)
		}
	}
}

func TestHybridProjectDoesNotEnrichFromHiddenChat(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "projects/garden/meta.json", `{"slug":"garden","name":"Garden","chats":["hidden"]}`)
	tierWrite(t, dir, "projects/garden/summary.md", "cypress shore")
	tierWrite(t, dir, "chats/hidden/meta.json", `{"id":"hidden","name":"Crew","state":"withheld"}`)
	deny := func(p string) bool { return strings.HasPrefix(p, "chats/") }
	got := e.SearchTieredResults("cypress shore", KindProject, false, 1, deny)
	if len(got) != 1 || got[0].Entry.Name != "Garden" || len(got[0].Entry.Sources) != 0 || got[0].Entry.Freshness != nil {
		t.Fatalf("unexpected project: %+v", got)
	}
}

func TestHybridRecordingMinutesRecencyReuseRespectsMetaVisibility(t *testing.T) {
	e, dir := tierTestEngine(t)
	const (
		metaRel    = "recordings/rec1/meta.json"
		minutesRel = "recordings/rec1/minutes.md"
	)
	started := time.Date(2025, 10, 1, 12, 0, 0, 0, time.UTC)
	tierWrite(t, dir, metaRel, `{"id":"rec1","name":"Rec1","started_at":"2025-10-01T12:00:00Z"}`)
	tierWrite(t, dir, minutesRel, "amber beacon minutes\n")
	oldTime := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	minutesPath := filepath.Join(dir, minutesRel)
	if err := os.Chtimes(minutesPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	st := statFile(minutesPath)
	p := &v2Parsed{
		stat:  fileStat{path: minutesPath, mod: st.mod, size: st.size},
		raw:   "amber beacon minutes\n",
		lines: make([]v2Line, 2),
	}
	if !p.parse(minutesRel) {
		t.Fatal("parse failed")
	}
	ent := newDirEnt("recordings/rec1", "minutes.md", false)
	entries := []*dirEnt{&ent}
	selected := []int{0}
	stats := []fileTime{st}
	x := &v2Snapshot{
		zone:  e.Store.Zone(),
		files: []v2File{{rel: minutesRel, parsed: p, at: started, first: 0, end: 1}},
	}
	openScan := &tieredScan{
		engine:    e,
		zone:      e.Store.Zone(),
		recording: e.Store.recordingSearchSourceContext(t.Context()),
	}
	if _, ok := openScan.reuse(x, entries, selected, stats); !ok {
		t.Fatal("expected reuse when recording meta.json is visible and recency matches")
	}
	restrictedScan := &tieredScan{
		engine:    e,
		zone:      e.Store.Zone(),
		skipPath:  func(rel string) bool { return rel == metaRel },
		recording: e.Store.recordingSearchSourceContext(t.Context()),
	}
	if _, ok := restrictedScan.reuse(x, entries, selected, stats); ok {
		t.Fatal("reused snapshot with recording meta.json started_at despite meta.json being hidden")
	}
}
