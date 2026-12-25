package kb

import (
	"strings"
	"testing"
	"time"
)

func TestHybridHitDuringBuild(t *testing.T) {
	e, d := tierTestEngine(t)
	for _, id := range []string{"cold", "hot"} {
		tierWrite(t, d, "projects/"+id+"/summary.md", "lilac tide "+id+"\n")
	}
	if err := ageFiles(d, time.Hour); err != nil {
		t.Fatal(err)
	}
	read := func(id string, filters ...func(string) bool) string {
		r := &Engine{Store: e.Store}
		text, _, _, _, _ := r.SearchCoverage("lilac tide", "", true, 10, func(rel string) bool { return !strings.Contains(rel, "/"+id+"/") }, filters...)
		return text
	}
	want := read("hot")
	if !strings.Contains(want, "lilac tide hot") {
		t.Fatal(want)
	}

	// Occupy one slot and hold a different reader in the other build.
	c := &e.Store.search.hybrid
	c.mu.Lock()
	ticket, _, _ := c.reserve(v2MaxFiles + 1)
	c.mu.Unlock()
	if ticket == nil {
		t.Fatal("unexpected build")
	}
	defer c.finish(ticket)
	entered, release := make(chan struct{}), make(chan struct{})
	cold := make(chan string, 1)
	go func() {
		first := true
		cold <- read("cold", func(string) bool {
			if first {
				first = false
				close(entered)
				<-release
			}
			return false
		})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("cold reader did not reach the line filter")
	}
	hot := make(chan string, 1)
	go func() { hot <- read("hot") }()
	select {
	case got := <-hot:
		if got != want {
			t.Error(got)
		}
	case <-time.After(5 * time.Second):
		t.Error("a cached view waited for build capacity")
	}
	close(release)
	if got := <-cold; !strings.Contains(got, "lilac tide cold") || strings.Contains(got, "lilac tide hot") {
		t.Error(got)
	}
}

// Queued same-key readers must release their foreground scan slot while waiting
// on an in-flight build so a third reader (hot hit or unrelated scope) is never
// starved behind foregroundSearchSlots=2.
func TestHybridQueuedReaderReleasesForegroundSlot(t *testing.T) {
	e, d := tierTestEngine(t)
	for _, id := range []string{"cold", "hot"} {
		tierWrite(t, d, "projects/"+id+"/summary.md", "amber harbor "+id+"\n")
	}
	if err := ageFiles(d, time.Hour); err != nil {
		t.Fatal(err)
	}
	read := func(id string, filters ...func(string) bool) string {
		r := &Engine{Store: e.Store}
		text, _, _, _, _ := r.SearchCoverage("amber harbor", "", true, 10, func(rel string) bool { return !strings.Contains(rel, "/"+id+"/") }, filters...)
		return text
	}
	wantHot := read("hot")
	if !strings.Contains(wantHot, "amber harbor hot") {
		t.Fatal(wantHot)
	}
	// Hold one cold builder in its line predicate (key = -1 because of custom skipLine).
	entered, release := make(chan struct{}), make(chan struct{})
	cold1 := make(chan string, 1)
	go func() {
		first := true
		cold1 <- read("cold", func(string) bool {
			if first {
				first = false
				close(entered)
				<-release
			}
			return false
		})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("first cold builder did not block")
	}
	// Launch two more same-key readers that park inside v2Cache waiting for cold1.
	// Without slot release, one of them would occupy the 2nd foreground slot and
	// block hot reads until cold1 finishes.
	cold2 := make(chan string, 1)
	cold3 := make(chan string, 1)
	noop := func(string) bool { return false }
	go func() { cold2 <- read("cold", noop) }()
	go func() { cold3 <- read("cold", noop) }()
	// Wait until both waiters have entered the foreground gate (SearchActive stays true).
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(2 * time.Second)
	defer timeout.Stop()
	for e.searchGateState().active.Load() < 3 {
		select {
		case <-ticker.C:
		case <-timeout.C:
			close(release)
			t.Fatal("queued cold readers did not enter foreground search gate")
		}
	}
	hot := make(chan string, 1)
	go func() { hot <- read("hot") }()
	select {
	case got := <-hot:
		if got != wantHot {
			t.Errorf("hot hit mismatch: %q vs %q", got, wantHot)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("hot hit starved behind queued cold-build waiters")
	}
	close(release)
	for i, ch := range []chan string{cold1, cold2, cold3} {
		select {
		case got := <-ch:
			if !strings.Contains(got, "amber harbor cold") || strings.Contains(got, "amber harbor hot") {
				t.Errorf("cold%d: %q", i+1, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("cold%d did not finish", i+1)
		}
	}
	if e.SearchActive() {
		t.Fatal("foreground search active count leaked")
	}
}
