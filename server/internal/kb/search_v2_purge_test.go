package kb

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
)

func TestHybridPurgeWakesQueuedReaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := tierTestEngine(t)
		const query = "orchid stem"
		if err := e.Store.PutItem(&Item{Kind: KindDoc, ID: "ash", Title: query, Source: "marsh"}); err != nil {
			t.Fatal(err)
		}
		e.Store.SearchIndexPurge()
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		const n = 7
		entered := make(chan struct{}, n+2)
		leader := make(chan bool, 1)
		queued := make(chan bool, n)
		read := func(out chan<- bool) {
			other := &Engine{Store: e.Store}
			hold := sync.OnceFunc(func() { entered <- struct{}{}; <-release })
			gate := func(line string) bool {
				if strings.Contains(line, query) {
					hold()
				}
				return false
			}
			// Below foreground admission, which runs two scans at a time: the
			// wakeup under test is for readers queued inside the view cache.
			c := &searchCoverage{maxCount: 500, ids: []string{}}
			r := other.searchTieredCovered(context.Background(), c, query, KindDoc, true, 1, nil, gate)
			out <- len(r.Hits) > 0 || c.total != 0 || len(c.ids) > 0 || r.AliasExpanded
		}
		// Wait for a real build to block in the line predicate. All other
		// readers use the same lane and must park without entering it.
		go read(leader)
		synctest.Wait()
		if len(entered) != 1 || len(leader) != 0 {
			t.Fatal("builder did not block")
		}
		for range n {
			go read(queued)
		}
		synctest.Wait()
		if len(entered) != 1 || len(queued) != 0 {
			t.Fatal("readers did not queue")
		}

		check := func(want int) {
			t.Helper()
			synctest.Wait()
			if len(queued) != want || len(leader) != 0 {
				t.Fatalf("returned before release: queued=%d want=%d builder=%d", len(queued), want, len(leader))
			}
			for range want {
				if <-queued {
					t.Fatal("queued reader returned stale data")
				}
			}
		}
		cache := &e.Store.search.hybrid
		checkCache := func(want int) {
			t.Helper()
			active := 0
			for _, b := range cache.builds {
				if b.done != nil {
					active++
				}
			}
			if active != want || cache.slots != [4]*v2Snapshot{} || len(cache.sources) != 0 || cache.bytes != 0 {
				t.Fatalf("active builds=%d want=%d or stale cache", active, want)
			}
		}
		if _, err := e.ForgetSource("marsh"); err != nil {
			t.Fatal(err)
		}
		check(n)
		checkCache(1)
		// A new generation must not inherit the previous wakeup or steal
		// the outstanding ticket. Another purge must wake it independently.
		go read(queued)
		check(0)
		e.Store.SearchIndexPurge()
		check(1)
		e.Store.SearchIndexPurge()
		checkCache(1)
		unblock()
		synctest.Wait()
		if len(leader) != 1 || <-leader {
			t.Fatal("stale or stuck builder")
		}
		checkCache(0)
		if text := e.SearchKindText(query, KindDoc, true, 1, nil); text != "" {
			t.Fatal("forgotten result")
		}
		if err := e.Store.PutItem(&Item{Kind: KindDoc, ID: "oak", Title: "fresh blossom", Source: "hill"}); err != nil {
			t.Fatal(err)
		}
		if text := e.SearchKindText("fresh blossom", KindDoc, true, 1, nil); !strings.Contains(text, "fresh blossom") {
			t.Fatal("new search did not recover")
		}
	})
}
