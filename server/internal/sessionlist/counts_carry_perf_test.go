package sessionlist

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"
)

// recounted is o's counts in a new index of the same rows, which has no earlier counts to carry forward.
func recounted(t *testing.T, batches map[string][]Item, owners map[string]string, o Options) Counts {
	t.Helper()
	var fresh Index
	for source, batch := range batches {
		fresh.ReplaceOwned(source, owners[source], batch)
	}
	c, err := fresh.Counts(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func requireCounts(t *testing.T, i *Index, o Options, want Counts) {
	t.Helper()
	got, err := i.Counts(o)
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != i.Revision() {
		t.Fatalf("revision = %s, want %s", got.Revision, i.Revision())
	}
	got.Revision, want.Revision = "", ""
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("counts of %+v\n got %+v, bots %+v\nwant %+v, bots %+v", o, got, got.BotHomes, want, want.BotHomes)
	}
}

func TestCarriedCountsMatchRecount(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pick := func(of ...string) string { return of[rng.Intn(len(of))] }
	flip := func() bool { return rng.Intn(4) == 0 }
	state := func() string { return pick("working", "needs_you", "idle", "unread", "offline") }
	row := func(source string, k int) Item {
		v := testItem(fmt.Sprintf("%s/%d", source, k), rng.Intn(50))
		v.Machine, v.Project, v.Group = "machine-"+source, pick("p", "q", ""), pick("g", "h")
		v.State, v.PaneSource, v.SearchText = state(), pick("terminal", "feishu", ""), pick("abc", "xyz")
		v.Private, v.HiddenByDirectory, v.Assistant, v.Subagent = flip(), flip(), flip(), flip()
		v.BackgroundWaiting, v.JustFinished, v.AgentIntroduced = flip(), flip(), flip()
		if !flip() {
			v.Fold = &Fold{Root: pick("", "", "r"), RootMachine: pick("", "machine-b"), State: pick("", state()), Todo: pick("", "todo"),
				HasLegacyFold: flip(), LegacyState: state(), BackgroundWaiting: flip(), BackgroundUnread: flip(), BackgroundUnreadSet: flip(),
				ListedInAgents: flip(), HiddenInAgents: flip(), BotHome: flip()}
		}
		return v
	}
	views := []Options{{}, agentRoots, {AgentsOnly: true}, {Roots: true}, {Roots: true, State: "needs_you"}, {Machine: "machine-a"},
		{Manager: "boss"}, {NoPrivate: true}, {IncludeHidden: true}, {Q: "abc"}, {Waiting: "1"}, {ProjectUnread: true}, {Todo: TodoNone},
		{AgentsOnly: true, ExcludePaneSource: "terminal"}, {Under: "r", UnderMachine: "machine-b"}}

	var i Index
	batches, owners := map[string][]Item{}, map[string]string{}
	carried := 0
	for range 1500 {
		source := pick("a", "b", "c", "d")
		batch := append([]Item(nil), batches[source]...)
		switch n := rng.Intn(20); {
		case n == 0:
			batch = nil
		case n == 1:
			owners[source] = pick("", "boss")
		case n < 5 || len(batch) == 0:
			batch = nil
			for k := range rng.Intn(12) {
				batch = append(batch, row(source, k))
			}
		default:
			k := rng.Intn(len(batch))
			batch[k] = row(source, k)
		}
		batches[source] = batch
		i.ReplaceOwned(source, owners[source], batch)
		for range rng.Intn(4) {
			o := views[rng.Intn(len(views))]
			if _, ok := i.carriedCounts(o.filters()); ok {
				carried++
			}
			requireCounts(t, &i, o, recounted(t, batches, owners, o))
		}
	}
	if carried < 500 {
		t.Fatalf("only %d counts were carried forward", carried)
	}
}

// The last counts can be carried over as many revisions as the journal holds, and are counted again after one more.
func TestCarriedCountsEndWithTheJournal(t *testing.T) {
	var i Index
	o := Options{State: "needs_you"}
	rest := make([]Item, 2*maxJournalRevisions)
	for n := range rest {
		rest[n] = testItem(fmt.Sprintf("s%05d", n), n)
	}
	batches := map[string][]Item{"rest": rest}
	i.Replace("rest", rest)
	n := 0
	push := func(times int) {
		for range times {
			n++
			hot := testItem("hot", n)
			hot.State = [...]string{"needs_you", "idle", "needs_you"}[n%3]
			batches["hot"] = []Item{hot}
			i.Replace("hot", batches["hot"])
		}
	}
	for _, c := range []struct {
		revisions int
		carried   bool
	}{{1, true}, {maxJournalRevisions, true}, {maxJournalRevisions + 1, false}, {1, true}} {
		requireCounts(t, &i, o, recounted(t, batches, nil, o))
		push(c.revisions)
		if _, ok := i.carriedCounts(o.filters()); ok != c.carried {
			t.Fatalf("after %d revisions carried = %t", c.revisions, ok)
		}
		requireCounts(t, &i, o, recounted(t, batches, nil, o))
	}
}

// The journal also ends by its number of changes, after far fewer revisions than it may hold.
func TestCarriedCountsEndWithTheJournalsChanges(t *testing.T) {
	var i Index
	batch := make([]Item, maxJournalChanges+1)
	for range 2 {
		for n := range batch {
			batch[n] = testItem(fmt.Sprint("s", n), n+int(i.revision))
		}
		i.Replace("batch", batch)
		requireCounts(t, &i, agentRoots, recounted(t, map[string][]Item{"batch": batch}, nil, agentRoots))
	}
}

// A change is matched twice, so past half the rows counting them again is less work.
func TestCarriedCountsStopAtHalfTheRows(t *testing.T) {
	batch := []Item{testItem("a", 1), testItem("b", 2), testItem("c", 3), testItem("d", 4)}
	for changes, carried := range []bool{true, true, true, false} {
		var i Index
		i.Replace("batch", batch)
		requireCounts(t, &i, agentRoots, recounted(t, map[string][]Item{"batch": batch}, nil, agentRoots))
		for n := range changes {
			batch[0].UpdatedAt = batch[0].UpdatedAt.AddDate(0, 0, n+1)
			i.Replace("batch", batch)
		}
		if _, ok := i.carriedCounts(agentRoots.filters()); ok != carried {
			t.Fatalf("after %d changes to 4 rows carried = %t", changes, ok)
		}
	}
}

func TestCarriedCountsLeaveEarlierViewsAlone(t *testing.T) {
	var i Index
	bot := testItem("bot", 1)
	bot.PaneSource, bot.Fold = "terminal", &Fold{BotHome: true, Todo: "todo"}
	batch := []Item{bot, testItem("a", 2), testItem("b", 3), testItem("c", 4)}
	i.Replace("batch", batch)
	o := Options{Roots: true, Limit: 1}
	frozen := o
	frozen.Cursor = mustQuery(t, &i, o).NextCursor
	want, err := i.Counts(frozen)
	if err != nil {
		t.Fatal(err)
	}
	moved := testItem("bot", 5)
	moved.Machine, moved.Project, moved.Group, moved.State = "machine-b", "project-b", "group-b", "idle"
	batch[0] = moved
	i.Replace("batch", batch)
	requireCounts(t, &i, o, recounted(t, map[string][]Item{"batch": batch}, nil, o))
	if got, err := i.Counts(frozen); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("frozen counts = %+v, %v, want %+v", got, err, want)
	}
}

// Up to maxCache filters are all carried. Past that the map is emptied, so some are counted again, and it never holds
// more than maxCache.
func TestCountedFiltersAreBounded(t *testing.T) {
	var i Index
	batch := []Item{testItem("a", 1), testItem("b", 2), testItem("c", 3)}
	for round, filters := range []int{maxCache, maxCache, 2 * maxCache} {
		batch[0].UpdatedAt = testTime.AddDate(0, 0, round)
		i.Replace("batch", batch)
		for n := range filters {
			o := Options{Q: fmt.Sprint("title ", n)}
			if _, ok := i.carriedCounts(o.filters()); round == 1 && !ok {
				t.Fatalf("filter %d of %d is counted again", n, filters)
			}
			requireCounts(t, &i, o, recounted(t, map[string][]Item{"batch": batch}, nil, o))
			if len(i.counted) > maxCache {
				t.Fatalf("%d filters kept", len(i.counted))
			}
		}
	}
}
