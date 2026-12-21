package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func metaCacheTestItem(kind, id string) *Item {
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	return &Item{
		Kind: kind, ID: id, Title: "Title " + id, URL: "https://example.invalid/" + id, At: at, Where: "source-chat",
		Source: "connector", Projects: []string{"project-a", "project-b"}, Note: "list note",
		Signals: []string{kbwire.SignalMentions}, CanonicalKey: "canonical-" + id, Aliases: []string{"alias-" + id},
		Revision: 3, BodyHash: "body-hash", BodyState: kbwire.BodyComplete, BodyFetchedAt: at,
		BodySourceUpdatedAt: at, ModifiedAt: at, Content: strings.Repeat("body text ", 2048),
		Summary: "summary", Category: "category", Writer: &kbwire.DocWriter{By: "user", Sum: "sum"},
		Sources: []kbwire.SourceRef{{Channel: "connector", Binding: "binding"}},
		Tagging: Tagging{
			Importance: "P1", Relevance: 80, Tags: []string{"tag-a", "tag-b"},
			SensitiveCategories: []string{"private"}, LockedFields: []string{"tags"},
			Excluded: map[string][]string{"people": {"person-a"}},
		},
	}
}

func metaCacheTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestItemMetadataCacheMatchesUncachedReads(t *testing.T) {
	st := metaCacheTestStore(t)
	kinds := []string{KindDoc, KindMeeting, KindEvent}
	for _, kind := range kinds {
		for i := range 3 {
			it := metaCacheTestItem(kind, fmt.Sprintf("%s-%d", kind, i))
			if i == 0 {
				// A legacy file without normalized body fields exercises the content-length scan.
				it.BodyBytes, it.BodyState = 0, ""
				if err := writeJSON(st.entityPath(kind, it.ID), it); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := st.PutItem(it); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, kind := range kinds {
		before := st.itemMeta.reads.Load()
		first := st.Items(kind)
		if len(first) != 3 {
			t.Fatalf("%s: got %d items, want 3", kind, len(first))
		}
		if got := st.itemMeta.reads.Load() - before; got != 3 {
			t.Fatalf("%s: cold reads = %d, want 3", kind, got)
		}
		for _, got := range first {
			if got.Content != "" {
				t.Fatalf("%s/%s retained %d content bytes", kind, got.ID, len(got.Content))
			}
			full, ok := st.Item(kind, got.ID)
			if !ok {
				t.Fatalf("%s/%s: full read missing", kind, got.ID)
			}
			full.Content = ""
			full.contentOmitted = true
			if !reflect.DeepEqual(got, full) {
				t.Fatalf("%s/%s: cached metadata differs from a full read\n got: %#v\nwant: %#v", kind, got.ID, got, full)
			}
			if full.MetadataOnly() {
				t.Fatalf("%s/%s: body-bearing item marked metadata-only", kind, got.ID)
			}
			if cur, ok := st.Item(kind, got.ID); !ok || !cur.awaitingTagsFor(got) {
				t.Fatalf("%s/%s: a metadata list copy must still compare as unchanged for tagging", kind, got.ID)
			}
		}
		before = st.itemMeta.reads.Load()
		second := st.Items(kind)
		if got := st.itemMeta.reads.Load(); got != before {
			t.Fatalf("%s: warm list read %d more files", kind, got-before)
		}
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("%s: warm and cold list results differ", kind)
		}

		// Callers own every slice/map/pointer they receive.
		second[0].Tags[0] = "mutated"
		second[0].Projects[0] = "mutated"
		second[0].Writer.By = "mutated"
		second[0].Sources[0].Channel = "mutated"
		second[0].Excluded["people"][0] = "mutated"
		third := st.Items(kind)
		for _, it := range third {
			if it.ID == second[0].ID && (it.Tags[0] == "mutated" || it.Projects[0] == "mutated" ||
				it.Writer.By == "mutated" || it.Sources[0].Channel == "mutated" || it.Excluded["people"][0] == "mutated") {
				t.Fatalf("%s: a caller mutated the cached value through %s", kind, it.ID)
			}
		}

		fresh, err := NewStore(st.Dir)
		if err != nil {
			t.Fatal(err)
		}
		cold := fresh.Items(kind)
		if !reflect.DeepEqual(cold, first) {
			t.Fatalf("%s: a fresh store's uncached list differs from the cached list", kind)
		}
	}
}

func TestItemMetadataCacheWriteExternalChangeAndDelete(t *testing.T) {
	st := metaCacheTestStore(t)
	it := metaCacheTestItem(KindDoc, "doc-1")
	if err := st.PutItem(it); err != nil {
		t.Fatal(err)
	}
	if got := st.Items(KindDoc); len(got) != 1 || got[0].Title != it.Title {
		t.Fatalf("initial list = %+v", got)
	}

	// Writing a metadata-only list copy updates its own fields but preserves the body on disk.
	listed := st.Items(KindDoc)[0]
	listed.Title = "title from list"
	if err := st.PutItem(listed); err != nil {
		t.Fatal(err)
	}
	full, ok := st.Item(KindDoc, it.ID)
	if !ok || full.Title != "title from list" || full.Content != it.Content {
		t.Fatalf("metadata write lost fields or body: ok=%v title=%q content=%d", ok, full.Title, len(full.Content))
	}
	if got := st.Items(KindDoc); len(got) != 1 || got[0].Title != "title from list" {
		t.Fatalf("list after write = %+v", got)
	}

	// An in-place external rewrite with the same size and inode is seen through its changed mtime.
	external := *full
	external.Title = "external title"
	path := st.entityPath(KindDoc, it.ID)
	raw, err := json.Marshal(&external)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	if got := st.Items(KindDoc); len(got) != 1 || got[0].Title != "external title" {
		t.Fatalf("external same-size change was stale: %+v", got)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := st.Items(KindDoc); len(got) != 0 {
		t.Fatalf("external delete left stale rows: %+v", got)
	}

	if err := writeJSON(path, &external); err != nil {
		t.Fatal(err)
	}
	if got := st.Items(KindDoc); len(got) != 1 || got[0].ID != it.ID {
		t.Fatalf("recreated file was not listed: %+v", got)
	}
}

func TestItemMetadataCacheConcurrentReadsAndWrites(t *testing.T) {
	st := metaCacheTestStore(t)
	for i := range 12 {
		it := metaCacheTestItem(KindDoc, fmt.Sprintf("doc-%02d", i))
		if err := st.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				items, err := st.ItemsContext(context.Background(), KindDoc)
				if err != nil {
					errs <- err
					return
				}
				for _, it := range items {
					if it.Content != "" {
						errs <- errors.New("list returned retained content")
						return
					}
					_ = it.Title
					_ = it.Tags
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 20 {
			it, ok := st.Item(KindDoc, "doc-00")
			if !ok {
				errs <- errors.New("writer missed item")
				return
			}
			it.Title = fmt.Sprintf("concurrent %d", i)
			if err := st.PutItem(it); err != nil {
				errs <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestListAllEntityKindsCachedMatchesCold(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	if err := st.PutChat(&Chat{ID: "chat-1", Name: "Chat", LastAt: at}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPerson(&Person{ID: "person-1", Name: "Person", LastSeen: at}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{Slug: "project-1", Name: "Project", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		if err := st.PutItem(metaCacheTestItem(kind, kind+"-1")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeJSON(st.path(KindRecording, "recording-1", "meta.json"), map[string]any{
		"id": "recording-1", "kind": "meeting", "title": "Recording", "started_at": at,
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(st.path(KindTopic, "topic-1", "meta.json"), map[string]any{
		"slug": "topic-1", "name": "Topic", "note": "note", "points": 1, "updated": at,
	}); err != nil {
		t.Fatal(err)
	}

	kinds := []string{KindChat, KindPerson, KindProject, KindDoc, KindMeeting, KindEvent, KindRecording, KindTopic}
	fresh, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range kinds {
		e := &Engine{Store: st}
		warm := e.List(kind, "")
		if again := e.List(kind, ""); !reflect.DeepEqual(warm, again) {
			t.Fatalf("%s: cached listings differ:\n%+v\n%+v", kind, warm, again)
		}
		cold := (&Engine{Store: fresh}).List(kind, "")
		if !reflect.DeepEqual(warm, cold) {
			t.Fatalf("%s: cached and uncached listings differ:\ncached=%+v\n  cold=%+v", kind, warm, cold)
		}
	}
}

func TestListByBodyStateCachedMatchesCold(t *testing.T) {
	st := metaCacheTestStore(t)
	complete := metaCacheTestItem(KindDoc, "complete")
	if err := st.PutItem(complete); err != nil {
		t.Fatal(err)
	}
	pending := metaCacheTestItem(KindDoc, "pending")
	pending.Title = ""
	pending.BodyState = kbwire.BodyPendingSync
	if err := st.PutItem(pending); err != nil {
		t.Fatal(err)
	}
	fresh, err := NewStore(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	warmEngine, coldEngine := &Engine{Store: st}, &Engine{Store: fresh}
	for _, includeUntitled := range []bool{false, true} {
		for _, states := range [][]string{nil, {kbwire.BodyComplete}, {kbwire.BodyPendingSync}} {
			warm := warmEngine.ListByBodyState(KindDoc, "", includeUntitled, states)
			cold := coldEngine.ListByBodyState(KindDoc, "", includeUntitled, states)
			if !reflect.DeepEqual(warm, cold) {
				t.Fatalf("includeUntitled=%v states=%v: cached=%+v cold=%+v", includeUntitled, states, warm, cold)
			}
		}
	}
}

func TestItemsContextCancellationStopsBeforeNextFile(t *testing.T) {
	st := metaCacheTestStore(t)
	for i := range 12 {
		if err := st.PutItem(metaCacheTestItem(KindDoc, fmt.Sprintf("doc-%02d", i))); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	st.itemMetaReadDone = func() { once.Do(cancel) }
	before := st.itemMeta.reads.Load()
	out, err := st.ItemsContext(ctx, KindDoc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(out) != 1 {
		t.Fatalf("returned %d items before cancellation, want 1", len(out))
	}
	if got := st.itemMeta.reads.Load() - before; got != 1 {
		t.Fatalf("metadata reads after cancellation = %d, want only the first file", got)
	}

	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	before = st.itemMeta.reads.Load()
	if _, err := st.ItemsContext(canceled, KindDoc); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled list err = %v", err)
	}
	if got := st.itemMeta.reads.Load(); got != before {
		t.Fatal("pre-canceled list read a file")
	}
	for _, kind := range []string{KindChat, KindPerson, KindProject, KindDoc, KindMeeting, KindEvent, KindRecording, KindTopic} {
		if _, err := (&Engine{Store: st}).ListContext(canceled, kind, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: pre-canceled ListContext err = %v", kind, err)
		}
	}
}

func TestScanJSONContentMatchesJSONUnmarshal(t *testing.T) {
	cases := []struct{ raw, decoded string }{
		{`""`, ""},
		{`"   \n\t"`, "   \n\t"},
		{`"\r\n"`, "\r\n"},
		{`"plain"`, "plain"},
		{`"a\\b"`, `a\b`},
		{`"中"`, "中"},
		{`"😀"`, "😀"},
		{`"\ud83d\ude00"`, "😀"},
		{`"<>&"`, "<>&"},
		{`"\u003c\u003e\u0026"`, "<>&"},
		{`"<>&"`, "<>&"},
		{`"<b>&"`, "<b>&"},
		{`"😊"`, "😊"},
		{`"  "`, "  "},
		{`"\u2028\u2029"`, "  "},
		{`"  "`, "  "},
		{`"\u0000\u0001\n"`, "\x00\x01\n"},
		{`"😀"`, "😀"},
		{`"\ud83d"`, "�"},
		{`"\ude00"`, "�"},
		{`"x\ud83dy"`, "x�y"},
	}
	for _, tc := range cases {
		var decoded string
		if err := json.Unmarshal([]byte(tc.raw), &decoded); err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if decoded != tc.decoded {
			t.Fatalf("%s: json.Unmarshal = %q, fixture wants %q", tc.raw, decoded, tc.decoded)
		}
		n, nonBlank, sum, err := scanJSONContent([]byte(tc.raw), context.Background())
		if err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		wantBlank := strings.TrimSpace(decoded) == ""
		if n != len(decoded) || nonBlank == wantBlank || sum != contentFingerprint(decoded) {
			t.Fatalf("%s: got length=%d nonBlank=%v sum=%d; want length=%d nonBlank=%v sum=%d",
				tc.raw, n, nonBlank, sum, len(decoded), !wantBlank, contentFingerprint(decoded))
		}
	}
}

func TestTagItemsHTMLContentFingerprintStable(t *testing.T) {
	reply := `{"items":[{"id":"docs/html","importance":"P2","relevance":80}]}`
	m := &tagReplyModel{fn: func(_ context.Context, _, _ string, out any) error {
		return json.Unmarshal([]byte(reply), out)
	}}
	e := testEngine(t, m)
	if err := e.Store.PutItem(&Item{Kind: KindDoc, ID: "html", Title: "HTML", Content: "<b>& plain text"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.TagItems(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if m.calls != 1 {
		t.Fatalf("model calls = %d, want 1", m.calls)
	}
	cur, ok := e.Store.Item(KindDoc, "html")
	if !ok || cur.TaggedAt.IsZero() {
		t.Fatalf("item was not tagged after the HTML body compared equal: %+v", cur)
	}
	if _, err := e.TagItems(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if m.calls != 1 {
		t.Fatalf("second TagItems called the model again (%d total); the first result was discarded", m.calls)
	}
}

func TestMetadataWritePreservesConcurrentBodyUpdate(t *testing.T) {
	st := metaCacheTestStore(t)
	it := metaCacheTestItem(KindDoc, "concurrent-body")
	it.BodyHash = "hash-v1"
	it.Revision = 1
	if err := st.PutItem(it); err != nil {
		t.Fatal(err)
	}
	listed := st.Items(KindDoc)[0]

	fresh, ok := st.Item(KindDoc, it.ID)
	if !ok {
		t.Fatal("full item missing")
	}
	fresh.Content = "a much longer concurrent body"
	fresh.BodyBytes = 0 // let normalization record the new content's length
	fresh.BodyHash = "hash-v2"
	fresh.Revision = 9
	fresh.BodyState = kbwire.BodyComplete
	if err := st.PutItem(fresh); err != nil {
		t.Fatal(err)
	}

	listed.Title = "metadata-only title edit"
	if err := st.PutItem(listed); err != nil {
		t.Fatal(err)
	}
	got, ok := st.Item(KindDoc, it.ID)
	if !ok {
		t.Fatal("item disappeared")
	}
	if got.Title != "metadata-only title edit" || got.Content != fresh.Content || got.BodyHash != "hash-v2" ||
		got.Revision != 9 || got.BodyBytes != len(fresh.Content) || got.BodyState != kbwire.BodyComplete {
		t.Fatalf("stale list write mixed body revisions: title=%q content=%q hash=%q revision=%d bytes=%d state=%q",
			got.Title, got.Content, got.BodyHash, got.Revision, got.BodyBytes, got.BodyState)
	}
}

func TestItemMetaCacheConfiguredBounds(t *testing.T) {
	st := metaCacheTestStore(t)
	st.SetItemMetaCacheLimits(64, 1<<20)
	for i := range 80 {
		if err := st.PutItem(metaCacheTestItem(KindDoc, fmt.Sprintf("bounded-%02d", i))); err != nil {
			t.Fatal(err)
		}
	}
	if got := st.Items(KindDoc); len(got) != 80 {
		t.Fatalf("listed %d items, want 80", len(got))
	}
	entries, bytes := 0, int64(0)
	for i := range itemMetaCacheShards {
		sh := &st.itemMeta.shards[i]
		sh.mu.Lock()
		entries += len(sh.entries)
		bytes += sh.bytes
		if sh.order != nil && sh.order.Len() != len(sh.entries) {
			t.Fatalf("shard %d order length %d != entries %d", i, sh.order.Len(), len(sh.entries))
		}
		sh.mu.Unlock()
	}
	if entries > 64 {
		t.Fatalf("cache holds %d entries, configured maximum 64", entries)
	}
	if bytes > 1<<20 {
		t.Fatalf("cache holds %d estimated bytes, configured maximum %d", bytes, 1<<20)
	}
}

func TestBodylessItemsUsesSkippedContentPresence(t *testing.T) {
	st := metaCacheTestStore(t)
	blank := metaCacheTestItem(KindDoc, "blank")
	blank.Content = " \n\t"
	blank.BodyHash = ""
	if err := st.PutItem(blank); err != nil {
		t.Fatal(err)
	}
	empty := metaCacheTestItem(KindDoc, "empty")
	empty.Content = ""
	empty.BodyHash = ""
	if err := st.PutItem(empty); err != nil {
		t.Fatal(err)
	}
	full := metaCacheTestItem(KindDoc, "full")
	full.BodyHash = ""
	if err := st.PutItem(full); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	for _, it := range st.Items(KindDoc) {
		t.Logf("listed %s url=%q source=%q hash=%q bytes=%d omitted=%v content=%q",
			it.ID, it.URL, it.Source, it.BodyHash, it.BodyBytes, it.contentOmitted, it.Content)
	}
	got := e.BodylessItems([]string{KindDoc}, "", 10)
	ids := map[string]bool{}
	for _, it := range got {
		ids[it.ID] = true
	}
	if len(got) != 2 || !ids[blank.ID] || !ids[empty.ID] || ids[full.ID] {
		var gotIDs []string
		for _, it := range got {
			gotIDs = append(gotIDs, it.ID)
		}
		t.Fatalf("bodyless ids = %v, want %s and %s only", gotIDs, blank.ID, empty.ID)
	}
}
