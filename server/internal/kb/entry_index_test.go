package kb

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestEntryIndexInvalidationAndPageIsolation(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	for _, kind := range []string{KindPerson, KindProject} {
		t.Run(kind, func(t *testing.T) {
			put := func(id, name string, sensitive bool) {
				tags := Tagging{Tags: []string{"common", id}}
				if sensitive {
					tags.SensitiveCategories = []string{"finance"}
				}
				var err error
				if kind == KindPerson {
					err = s.PutPerson(&Person{ID: id, Name: name, Tagging: tags})
				} else {
					err = s.PutProject(&Project{Slug: id, Name: name, OneLine: name, Tagging: tags})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			put("a", "first", false)
			put("b", "second", true)
			rows, err := e.indexedEntries(t.Context(), kind)
			if err != nil || len(rows) != 2 {
				t.Fatalf("list %v %v", rows, err)
			}
			next, _ := e.indexedEntries(t.Context(), kind)
			if next[0] != rows[0] || next[1] != rows[1] {
				t.Fatal("unchanged entries rebuilt")
			}
			read := func(hide bool, want int) {
				page, tags, total, err := e.ListPage(t.Context(), kind, "common", false, nil, time.Time{}, time.Time{}, 0, 1, func(sensitive bool, _ string) bool { return hide && sensitive })
				if err != nil || total != want || len(page) != min(want, 1) || hide && slices.Contains(tags, "b") {
					t.Fatalf("page %+v tags %v total %d err %v", page, tags, total, err)
				}
				if len(page) > 0 {
					page[0].Tags[0] = "mutated"
					if f := page[0].Freshness; f != nil {
						clear(f.Fields)
					}
				}
			}
			read(true, 1)
			read(false, 2)
			for _, en := range e.List(kind, "") {
				if en.Tags[0] != "common" || kind == KindProject && len(en.Freshness.Fields) == 0 {
					t.Fatal("page mutated index")
				}
			}
			put("a", "edited", true)
			read(true, 0)
			if err := os.RemoveAll(s.path(kind, "a")); err != nil {
				t.Fatal(err)
			}
			put("renamed", "new", false)
			read(true, 1)
			if all := e.List(kind, "renamed"); len(all) != 1 || all[0].Name != "new" {
				t.Fatal(all)
			}
			if err := os.RemoveAll(s.path(kind, "renamed")); err != nil {
				t.Fatal(err)
			}
			read(true, 0)
		})
	}
}

func TestProjectIndexTracksEvidenceWithoutBodyReads(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	item := metaCacheTestItem(KindDoc, "guide")
	if err := s.PutChat(&Chat{ID: "thread", Name: "Thread"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(item); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		if err := s.PutProject(&Project{Slug: fmt.Sprint("book", i), Items: []string{KindDoc + "/guide"}, Chats: []string{"thread"}}); err != nil {
			t.Fatal(err)
		}
	}
	before := s.itemFullReads.Load()
	reads := s.itemMeta.reads.Load()
	for range 2 {
		if got := len(e.List(KindProject, "")); got != 40 {
			t.Fatal(got)
		}
	}
	if s.itemFullReads.Load() != before || s.itemMeta.reads.Load()-reads > 1 {
		t.Fatal("repeated document reads")
	}
	if err := s.AppendLog("book0", time.Now(), "user", "updated"); err != nil {
		t.Fatal(err)
	}
	first, _ := projectViews(t, e, "book0")
	if err := s.PutSummary(KindChat, "thread", "changed"); err != nil {
		t.Fatal(err)
	}
	second, _ := projectViews(t, e, "book0")
	if len(first.Freshness.Evidence) == len(second.Freshness.Evidence) {
		t.Fatal("stale chat evidence")
	}
}

func TestEntryIndexConcurrentReaders(t *testing.T) {
	e := testEngine(t, nil)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for j := range 10 {
				if i == 0 {
					if err := e.Store.PutPerson(&Person{ID: "writer", Name: fmt.Sprint(j)}); err != nil {
						t.Error(err)
					}
					if err := e.Store.PutProject(&Project{Slug: "writer", OneLine: fmt.Sprint(j)}); err != nil {
						t.Error(err)
					}
				} else {
					for _, kind := range []string{KindPerson, KindProject} {
						if _, _, _, err := e.ListPage(context.Background(), kind, "", false, nil, time.Time{}, time.Time{}, 0, 10, nil); err != nil {
							t.Error(err)
						}
					}
				}
			}
		})
	}
	wg.Wait()
}
