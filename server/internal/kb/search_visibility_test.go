package kb

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSearchRedactedCoverage(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "docs/visible.json", "{\n\"id\":\"restricted-id\",\n\"title\":\"copper schedule\",\n\"body_state\":\"pending_sync\"\n}")
	hide := func(line string) bool { return strings.Contains(line, "restricted-id") }
	e.AliasExpand = true
	writeTestLexicon(t, e, `{"version":1,"equivalents":[["copper","bronze"]]}`)
	for _, q := range []string{"copper", "copper schedule", "bronze", "copper unknown"} {
		text, n, ids, _ := e.SearchCoverageText(q, KindDoc, false, 10, nil, hide)
		if !strings.Contains(text, "copper") || n == 0 || len(ids) != 0 || strings.Contains(text, "restricted-id") {
			t.Fatal(q, text, n, ids)
		}
	}
}

func TestSearchRedactedMetadataDoesNotReuseDecodedItem(t *testing.T) {
	e, dir := tierTestEngine(t)
	// Two titled docs with identical file mtimes. The older-mtime file carries a very recent
	// modified_at on a line that the caller hides; redacted metadata must not reuse the decoded
	// Item for source recency or bodyless-ID reporting.
	tierWrite(t, dir, "docs/redacted.json", "{\n\"id\":\"redacted\",\n\"title\":\"lantern schedule\",\n\"modified_at\":\"2026-12-20T00:00:00Z\",\n\"note\":\"hidden-marker\"\n}")
	tierWrite(t, dir, "docs/plain.json", "{\n\"id\":\"plain\",\n\"title\":\"lantern schedule\",\n\"modified_at\":\"2026-06-01T00:00:00Z\",\n\"content\":\"body\"\n}")
	oldTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	newTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(dir, "docs/redacted.json"), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, "docs/plain.json"), newTime, newTime); err != nil {
		t.Fatal(err)
	}
	hide := func(line string) bool { return strings.Contains(line, "hidden-marker") }
	text, n, ids, _ := e.SearchCoverageText("lantern", KindDoc, false, 10, nil, hide)
	if n != 2 || len(ids) != 0 {
		t.Fatalf("expected 2 matches and 0 bodyless IDs, got n=%d ids=%v", n, ids)
	}
	// With redacted.json falling back to its older file mtime (2025), plain.json (2026) ranks first.
	plainIdx := strings.Index(text, "docs/plain.json")
	redactedIdx := strings.Index(text, "docs/redacted.json")
	if plainIdx < 0 || redactedIdx < 0 || plainIdx > redactedIdx {
		t.Fatalf("redacted doc reused hidden modified_at for ranking:\n%s", text)
	}
}

func TestScopedMetaVisibilityBoundaries(t *testing.T) {
	e, dir := tierTestEngine(t)
	// Project with one visible summary/log and a meta.json referencing a restricted chat and a moment.
	tierWrite(t, dir, "chats/hidden-chat/meta.json", `{"id":"hidden-chat","name":"Private","sensitive_categories":["health"]}`)
	tierWrite(t, dir, "projects/cedar/meta.json", "{\n\"slug\":\"cedar\",\n\"name\":\"Cedar MetaOnly\",\n\"status\":\"active\",\n\"chats\":[\"hidden-chat\"],\n\"moments\":[{\"id\":\"m1\",\"note\":\"moment-note\"}]\n}")
	tierWrite(t, dir, "projects/cedar/summary.md", "Cedar summary narrative\n")
	tierWrite(t, dir, "projects/cedar/log.md", "- 2026-12-20 10:00 · ops · Cedar timeline entry\n")

	// 1. Restricted unscrubbed reader (e.g. outward reader with DocSkipPath):
	// raw meta.json with unverifiable/hidden links is omitted, while summary.md and log.md remain searchable.
	skipSensitive := DocSkipPath(e, DocSensitive)
	metaText, metaN, _, _ := e.SearchCoverageText("MetaOnly", KindProject, false, 10, skipSensitive)
	if metaN != 0 || strings.Contains(metaText, "MetaOnly") {
		t.Fatalf("unscrubbed restricted reader matched meta.json with hidden links: n=%d text=%q", metaN, metaText)
	}
	sumText, sumN, _, _ := e.SearchCoverageText("Cedar summary", KindProject, false, 10, skipSensitive)
	if sumN == 0 || !strings.Contains(sumText, "projects/cedar/summary.md") {
		t.Fatalf("restricted reader lost project summary recall: n=%d text=%q", sumN, sumText)
	}
	logText, logN, _, _ := e.SearchCoverageText("Cedar timeline", KindProject, false, 10, skipSensitive)
	if logN == 0 || !strings.Contains(logText, "projects/cedar/log.md") {
		t.Fatalf("restricted reader lost project log recall: n=%d text=%q", logN, logText)
	}

	// 2. Scrubbed guest reader: ScrubSearchText strips chats/moments from meta.json so allowlisted fields remain searchable.
	allowGuest := func(kind, id string) bool { return kind == KindProject && id == "cedar" }
	skipGuest := func(rel string) bool { return !strings.HasPrefix(rel, "projects/cedar/") }
	scrubGuest := func(rel, raw string) string { return ScrubSearchText(rel, raw, allowGuest) }
	guestText, guestN, _, _, _ := e.SearchCoverageScoped("MetaOnly", KindProject, false, 10, skipGuest, scrubGuest)
	if guestN == 0 || !strings.Contains(guestText, "projects/cedar/meta.json") {
		t.Fatalf("scrubbed guest reader lost allowlisted meta.json recall: n=%d text=%q", guestN, guestText)
	}
	momentText, momentN, _, _, _ := e.SearchCoverageScoped("moment-note", KindProject, false, 10, skipGuest, scrubGuest)
	if momentN != 0 || strings.Contains(momentText, "moment-note") {
		t.Fatalf("scrubbed guest reader matched stripped moment text: n=%d text=%q", momentN, momentText)
	}
}

func TestTieredEntryVisibility(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "chats/field/meta.json", `{"id":"field","name":"Field notes"}`)
	tierWrite(t, dir, "chats/field/messages/2001-01-01.md", "orchard\n")
	for _, policy := range []string{"full", "path", "line", "full"} {
		skipPath := func(p string) bool { return policy == "path" && strings.HasSuffix(p, "meta.json") }
		skipLine := func(l string) bool { return policy == "line" && strings.Contains(l, "Field notes") }
		got := e.SearchTieredResults("orchard", KindChat, true, 1, skipPath, skipLine)
		if len(got) != 1 || got[0].Count != 1 || len(got[0].Hits) != 1 || got[0].Hits[0].Line != "orchard" {
			t.Fatalf("%s: expected one visible line", policy)
		}
		if (got[0].Entry.Name == "Field notes") != (policy == "full") {
			t.Errorf("%s: unexpected entry name", policy)
		}
	}
}

func TestTieredUntitledFilter(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "docs/sample.json", "{\n\"id\":\"sample\",\n\"title\":\"\",\n\"note\":\"orchard\"\n}")
	hide := func(line string) bool { return strings.Contains(line, "sample") }
	if text, n, ids, cut := e.SearchCoverageText("orchard", KindDoc, false, 1, nil, hide); text != "" || n != 0 || len(ids) != 0 || cut {
		t.Fatal("untitled entries must stay excluded")
	}
}

func TestGroupedSearchSourceVisibility(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "projects/apple/meta.json", `{"slug":"apple","name":"Apple","chats":["tree"]}`)
	tierWrite(t, dir, "projects/apple/summary.md", "harvest")
	tierWrite(t, dir, "topics/pear/meta.json", `{"slug":"pear","name":"Pear","points":2,"chats":["tree"]}`)
	tierWrite(t, dir, "topics/pear/summary.md", "harvest")
	tierWrite(t, dir, "chats/tree/meta.json", `{"id":"tree","state":"open","relevance":80}`)
	for _, kind := range []string{KindProject, KindTopic} {
		full := e.SearchTieredResults("harvest", kind, true, 1, nil)
		if len(full) != 1 {
			t.Fatal(kind)
		}
		for _, prefix := range []string{"docs/", "chats/", "docs/"} {
			got := e.SearchTieredResults("harvest", kind, true, 1, func(path string) bool { return strings.HasPrefix(path, prefix) })
			if len(got) != 1 || got[0].Entry.Name != full[0].Entry.Name {
				t.Fatal(kind, "missing result")
			}
			entry := got[0].Entry
			if prefix == "docs/" {
				if !reflect.DeepEqual(full, got) {
					t.Error(kind, "unrelated filter changed result")
				}
			} else if entry.Freshness != nil || len(entry.Sources) != 0 || entry.Importance != "" || entry.Relevance != 0 {
				t.Error(kind, "unexpected derived fields")
			}
		}
	}
}

func TestTieredPurgeDuringRead(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "projects/elm/summary.md", "orchard")
	for range 2 {
		var once sync.Once
		skip := func(string) bool { once.Do(e.Store.SearchIndexPurge); return false }
		if got := e.SearchTieredResults("orchard", KindProject, true, 1, nil, skip); len(got) != 0 {
			t.Error("stale result")
		}
		if got := e.SearchTieredResults("orchard", KindProject, true, 1, nil); len(got) != 1 {
			t.Error("missing fresh result")
		}
	}
}

func TestVisibleCatalogRespectsContextCancel(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "chats/c1/meta.json", `{"id":"c1","source_url":"https://example.invalid/pr/1","state":"open"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	v := searchEvidence{e: e, ctx: ctx}
	if got := v.visibleCatalog(); got != nil {
		t.Fatalf("expected nil catalog on canceled context, got %+v", got)
	}
}
