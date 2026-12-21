package kb

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Start with a segment large enough that one edit stays below the normal merge threshold.
func TestSearchIndexRoutineEdits(t *testing.T) {
	for _, kind := range []string{"document", "category", "reaction"} {
		t.Run(kind, func(t *testing.T) {
			e := dayArchive(t, 16)
			indexSizesFor(t, func() { indexSizes.logFiles = 8 })
			now := time.Now().UTC()
			e.Store.zone = time.UTC
			src := &bytesDownloadSource{named: "chat"}
			sc := SourceChat{ID: "updates", Name: "Updates", Kind: "group"}
			rel := "docs/weekly.json"
			category := ""
			if kind == "category" {
				category = "health"
			}
			if kind == "reaction" {
				rel = filepath.ToSlash(filepath.Join(KindChat, ChatID(src.Name(), sc.ID), "messages", now.Format(time.DateOnly)+".md"))
				if _, err := e.Ingest(t.Context(), src, sc, []SourceMessage{{ID: "note", SenderName: "Sender", Mine: true, Text: "A note", At: now}}); err != nil {
					t.Fatal(err)
				}
			}
			write := func(word string) {
				t.Helper()
				if kind == "reaction" {
					_, err := e.Ingest(t.Context(), src, sc, []SourceMessage{{ID: "note", Mine: true, Text: "A note\n[Reactions] Reader: " + word, ReactionsUpdated: true, At: now}})
					if err != nil {
						t.Fatal(err)
					}
				} else if _, err := e.PutUserDoc(DocWrite{ID: "weekly", Title: "Weekly", Category: category, Body: word}, now); err != nil {
					t.Fatal(err)
				}
			}
			write("zqprevious")
			if err := ageFiles(e.Store.Dir, time.Hour); err != nil {
				t.Fatal(err)
			}
			updateIndex(t, e)
			key := wordClause("zqprevious").all[0]
			if !indexEverHolds(t, e.Store.Dir, rel, key) || len(e.Search("zqprevious", true, 10)) != 1 {
				t.Fatal("missing initial indexed hit")
			}
			write("newrevision")
			check := func() {
				t.Helper()
				if hits := e.Search("newrevision", true, 10); len(hits) != 1 || filepath.ToSlash(hits[0].Path) != rel {
					t.Fatalf("new hits: %+v", hits)
				}
				if hits := e.Search("zqprevious", true, 10); len(hits) != 0 {
					t.Fatalf("stale hits: %+v", hits)
				}
			}
			check()
			if e.Store.SearchIndexWanted() {
				t.Fatal("ordinary edit requested a purge")
			}
			at := now.Add(-time.Minute)
			if err := os.Chtimes(filepath.Join(e.Store.Dir, rel), at, at); err != nil {
				t.Fatal(err)
			}
			if stats := updateIndex(t, e); stats.Merged || stats.Read != 1 || !indexEverHolds(t, e.Store.Dir, rel, key) {
				t.Fatalf("expected an incremental update: %+v", stats)
			}
			check()
			if kind != "reaction" {
				if _, err := e.PutUserDoc(DocWrite{ID: "weekly", Title: "Weekly", Body: "private", Category: "finance"}, now); err != nil {
					t.Fatal(err)
				}
			} else if _, err := e.ForgetSource(src.Name()); err != nil {
				t.Fatal(err)
			}
			if !e.Store.search.purge.Load() || !updateIndex(t, e).Merged || indexEverHolds(t, e.Store.Dir, rel, key) || indexEverHolds(t, e.Store.Dir, rel, wordClause("newrevision").all[0]) {
				t.Fatal("restricted or forgotten content remained on disk")
			}
		})
	}
}

func TestSearchIndexMomentRetention(t *testing.T) {
	e := dayArchive(t, 12)
	indexSizesFor(t, func() { indexSizes.logFiles = 8 })
	now := time.Now().UTC()
	post := &MomentPost{ID: "example", Text: "zqretention", At: now.Add(-time.Hour)}
	if err := e.Store.PutMomentPost(post, nil); err != nil {
		t.Fatal(err)
	}
	if err := ageFiles(e.Store.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	updateIndex(t, e)
	const rel = "moments/posts/example.md"
	key := wordClause("zqretention").all[0]
	if !indexEverHolds(t, e.Store.Dir, rel, key) {
		t.Fatal("missing indexed post")
	}
	post.Reactions++
	if err := e.Store.PutMomentPost(post, []MomentComment{}); err != nil || e.Store.search.purge.Load() {
		t.Fatalf("post update: %v", err)
	}
	if e.Store.PruneMoments(now) != 1 || !e.Store.search.purge.Load() || !updateIndex(t, e).Merged || indexEverHolds(t, e.Store.Dir, rel, key) {
		t.Fatal("retention left the post in the index")
	}
}
