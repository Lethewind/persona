package kb

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// Forget must invalidate the complete projection, even in another engine
// sharing the same Store, before the next disk-index maintenance pass.
func TestForgetPrivateHybrid(t *testing.T) {
	e, dir := tierTestEngine(t)
	if err := e.Store.PutItem(&Item{Kind: KindDoc, ID: "bridge", Source: "forgetme", Title: "Crimson aka Azurite", Content: "rollback"}); err != nil {
		t.Fatal(err)
	}
	tierWrite(t, dir, "projects/public/summary.md", "Azurite bulletin")
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(t.Context()); err != nil {
		t.Fatal(err)
	}
	reader := &Engine{Store: e.Store}
	check := func(want bool) {
		t.Helper()
		for _, q := range []string{"Crimson", "rollback", "Crimson 进展"} {
			got := reader.SearchTieredText(q, true, 10, nil)
			if (got != "") != want {
				t.Fatalf("%s: want presence %v, got %q", q, want, got)
			}
		}
	}
	check(true)
	before := e.Store.search.hybrid.slots[0]
	if before == nil || len(before.graph.rank("crimson")) == 0 {
		t.Fatal("missing positive control for graph")
	}
	if _, err := e.ForgetSource("forgetme"); err != nil {
		t.Fatal(err)
	}
	if e.Store.search.hybrid.slots[0] != nil {
		t.Fatal("forgotten projection retained")
	}
	check(false)
	if _, err := e.UpdateSearchIndex(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestHybridConcurrentScopeIsolation(t *testing.T) {
	e, dir := tierTestEngine(t)
	for i := range 2 {
		tierWrite(t, dir, fmt.Sprintf("projects/p%d/summary.md", i), fmt.Sprintf("Orion aka Quartz%d\n部署 Quartz%d", i, i))
	}
	var wg sync.WaitGroup
	for worker := range 6 {
		wg.Go(func() {
			for round := range 8 {
				id := (worker + round) % 2
				deny := fmt.Sprintf("p%d/", 1-id)
				got := e.SearchTieredText("Orion deploy", true, 10, func(rel string) bool { return strings.Contains(rel, deny) })
				if !strings.Contains(got, fmt.Sprintf("p%d/", id)) || strings.Contains(got, deny) {
					t.Errorf("worker %d round %d: %q", worker, round, got)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestHybridPurgeDuringSearch(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "projects/one/summary.md", "Raven 部署")
	var purge sync.Once
	text, n, ids, _ := e.SearchCoverageText("Raven 部署", "", true, 10, nil, func(line string) bool {
		purge.Do(e.Store.SearchIndexPurge)
		return false
	})
	if text != "" || n != 0 || len(ids) > 0 || e.Store.search.hybrid.slots[0] != nil {
		t.Fatal(text, n, ids)
	}
}

func TestHybridProjectAliases(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "projects/night/meta.json", "{\n\"name\":\"Violet\",\n\"aliases\":[\"Ulna\"]\n}")
	tierWrite(t, dir, "chats/c/meta.json", `{"kind":"group"}`)
	tierWrite(t, dir, "chats/c/messages/2026-01-01.md", "Violet bulletin")
	for _, blocked := range []bool{false, true, false} {
		text := e.SearchTieredText("Ulna", true, 10, nil, func(line string) bool { return blocked && strings.Contains(line, "aliases") })
		if strings.Contains(text, "Violet bulletin") == blocked {
			t.Fatal(blocked, text)
		}
	}
}
