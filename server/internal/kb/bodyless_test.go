package kb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestBodylessItemsFilterUsesMetadataAndMemo(t *testing.T) {
	st := metaCacheTestStore(t)
	for _, id := range []string{"one", "two", "hidden"} {
		it := metaCacheTestItem(KindDoc, id)
		it.Content = ""
		it.BodyHash = ""
		it.BodyState = ""
		it.BodyBytes = 0
		it.SensitiveCategories = nil
		it.URL = "https://example.com/" + id
		it.Source = "example"
		if id == "hidden" {
			it.SensitiveCategories = []string{"health"}
		}
		if err := st.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	st.itemFullReads.Store(0)
	e := &Engine{Store: st}
	hideCalls := 0
	hide := func(sensitive bool, category string) bool {
		hideCalls++
		return sensitive && category == "health"
	}
	ctx := context.Background()
	got, err := e.BodylessItemsFiltered(ctx, []string{KindDoc}, "", 10, time.Time{}, hide)
	if err != nil || len(got) != 2 {
		t.Fatalf("visible bodyless items = %d, err = %v; want 2", len(got), err)
	}
	if reads := st.itemFullReads.Load(); reads != 0 {
		t.Fatalf("BodylessItemsFiltered made %d full Store.Item reads, want 0", reads)
	}
	if hideCalls != 3 {
		t.Fatalf("hide calls = %d, want one per candidate", hideCalls)
	}

	st.itemFullReads.Store(0)
	page, total, err := e.BodylessEntriesPage(ctx, []string{KindDoc}, "", time.Time{}, hide, 0, 10)
	if err != nil || total != 2 || len(page) != 2 {
		t.Fatalf("entries page = %d, total %d, err %v; want 2, 2", len(page), total, err)
	}
	if reads := st.itemFullReads.Load(); reads != 0 {
		t.Fatalf("BodylessEntriesPage made %d full Store.Item reads, want 0", reads)
	}
	empty, total, err := e.BodylessEntriesPage(ctx, []string{KindDoc}, "", time.Time{}, hide, -10, 0)
	if err != nil || total != 2 || len(empty) != 0 {
		t.Fatalf("zero-limit page = %d, total %d, err %v; want no rows and total 2", len(empty), total, err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := e.BodylessEntriesPage(canceled, []string{KindDoc}, "", time.Time{}, hide, 0, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled page error = %v, want context.Canceled", err)
	}

	// Repeated evaluation of one request's kind/id reuses its memoized visibility decision.
	var memo VisibilityMemo
	calls := 0
	filter := bodylessFilter{hide: func(bool, string) bool {
		calls++
		return false
	}}
	it := &Item{Kind: KindDoc, ID: "one"}
	if !filter.allows(KindDoc, it, &memo) || !filter.allows(KindDoc, it, &memo) {
		t.Fatal("item unexpectedly hidden")
	}
	if calls != 1 || memo.Len() != 1 {
		t.Fatalf("memo hide calls = %d, entries = %d; want 1 and 1", calls, memo.Len())
	}
}

func TestBodylessEntriesPageFallsBackToDirectoryKind(t *testing.T) {
	st := metaCacheTestStore(t)
	if err := writeJSON(st.entityPath(KindDoc, "no-kind"), &Item{
		ID: "no-kind", URL: "https://example.com/no-kind", Source: "example", Seen: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	page, total, err := e.BodylessEntriesPage(context.Background(), []string{KindDoc}, "", time.Time{}, nil, 0, 10)
	if err != nil || total != 1 || len(page) != 1 || page[0].Kind != KindDoc {
		t.Fatalf("page = %+v, total %d, err %v; want directory kind %q", page, total, err, KindDoc)
	}
}

func TestObservedSinceRepeatedLinkAndBatch(t *testing.T) {
	ctx := context.Background()
	st := metaCacheTestStore(t)
	e := &Engine{Store: st}
	first := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cut := first.Add(time.Nanosecond)
	chat := &Chat{ID: "thread", Connector: "example"}
	doc := kbwire.Item{Kind: KindDoc, ID: "link", URL: "https://example.com/link", At: first.Add(-time.Hour), Where: chat.ID, Seen: first}
	stub := ItemFromWire(doc)
	stub.Source = chat.Connector
	if err := st.PutItem(&stub); err != nil {
		t.Fatal(err)
	}
	stat := func() os.FileInfo {
		t.Helper()
		info, err := os.Stat(st.entityPath(KindDoc, doc.ID))
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	check := func(since, updated time.Time, want int) {
		t.Helper()
		st.itemFullReads.Store(0)
		page, total, err := e.BodylessEntriesPage(ctx, []string{KindDoc}, "", since, nil, 0, 1)
		ordinary := FilterObservedSince(e.List(KindDoc, "", true), since)
		if err != nil || total != want || len(page) != want || len(ordinary) != want {
			t.Fatalf("since %s: page %d, total %d, ordinary %d, error %v, want %d", since, len(page), total, len(ordinary), err, want)
		}
		for _, en := range append(page, ordinary...) {
			if en.ID != doc.ID || !en.Seen.Equal(first) || !en.Updated.Equal(updated) {
				t.Fatalf("unexpected entry %+v", en)
			}
		}
		if n := st.itemFullReads.Load(); n != 0 {
			t.Fatalf("list made %d full reads", n)
		}
	}
	before := stat()
	e.noteDoc(doc.URL, chat, cut.Add(time.Hour))
	check(cut, doc.At, 0)
	check(first, doc.At, 1)
	check(time.Time{}, doc.At, 1)

	doc.Seen = cut.Add(time.Hour) // a connector cannot advance the stored discovery time
	ingest := func(want ingestItemsResult) {
		t.Helper()
		got, err := e.IngestItems(ctx, chat.Connector, []kbwire.Item{doc})
		if err != nil || got != want {
			t.Fatalf("ingest = %+v, %v, want %+v", got, err, want)
		}
	}
	ingest(ingestItemsResult{Skipped: 1})
	if !os.SameFile(before, stat()) {
		t.Fatal("repeated link or unchanged batch replaced the file")
	}
	doc.Title = "New title"
	ingest(ingestItemsResult{Updated: 1})
	check(cut, doc.At, 0)
	check(time.Time{}, doc.At, 1)
	doc.At = cut
	ingest(ingestItemsResult{Updated: 1})
	check(cut, doc.At, 1)
	check(cut.Add(time.Nanosecond), doc.At, 0)
}

func TestObservedSinceMetadataReads(t *testing.T) {
	st := metaCacheTestStore(t)
	e := &Engine{Store: st}
	chat := &Chat{ID: "thread", Connector: "example"}
	if err := st.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	const count = 256
	since := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := range count {
		id := fmt.Sprintf("link-%d", i)
		if err := st.PutItem(&Item{Kind: KindDoc, ID: id, Where: chat.ID, URL: "https://example.com/" + id, Seen: since}); err != nil {
			t.Fatal(err)
		}
	}
	path := st.path(KindChat, chat.ID, "meta.json")
	st.meta.drop(path)
	st.meta.misses.Store(0)
	st.itemFullReads.Store(0)
	st.itemMeta.reads.Store(0)
	// Evict the shared chat after each visibility decision to expose repeated owner lookups.
	hide := func(bool, string) bool { st.meta.drop(path); return false }
	check := func(exclude string, want int, misses int64) {
		t.Helper()
		page, total, err := e.BodylessEntriesPage(context.Background(), []string{KindDoc}, exclude, since, hide, 0, 3)
		if err != nil || total != want || len(page) != min(3, want) {
			t.Fatalf("exclude %q: page %d, total %d, error %v", exclude, len(page), total, err)
		}
		if n := st.meta.misses.Swap(0); n != misses {
			t.Fatalf("chat reads = %d, want %d", n, misses)
		}
		if n := st.itemFullReads.Load(); n != 0 {
			t.Fatalf("full reads = %d", n)
		}
	}
	check("", count, 0)
	if n := st.itemMeta.reads.Load(); n > count {
		t.Fatalf("metadata reads = %d, want at most %d", n, count)
	}
	check("other", count, 1)
	sel := Defaults()
	sel.SetItem(SelectionItem{Source: chat.Connector, Kind: ItemDoc, ID: "link-0", Read: false})
	e.Selection = func() *Selection { return &sel }
	check("", count-1, 1)
	check(chat.Connector, 0, 1)
}

func TestObservedSinceMissingTimes(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	rows := []Entry{{ID: "unknown"}, {ID: "event", Updated: at}, {ID: "discovery", Seen: at}}
	got := FilterObservedSince(rows, at)
	if len(got) != 2 || got[0].ID != "event" || got[1].ID != "discovery" || rows[0].ID != "unknown" {
		t.Fatalf("filtered %v, original %v", got, rows)
	}
	if len(FilterObservedSince(rows, time.Time{})) != 3 {
		t.Fatal("zero cutoff removed unknown times")
	}
}
