package sessionlist

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

var agentRoots = Options{AgentsOnly: true, Roots: true, CrossMachineHierarchy: true, Summary: true}

// countsBenchIndex holds rows spread evenly over the machines' batches, which it returns to push again.
func countsBenchIndex(rows, machines int) (*Index, [][]Item) {
	states := [...]string{"working", "needs_you", "idle", "unread", "offline", "idle"}
	batches := make([][]Item, machines)
	for n := range rows {
		m := n % machines
		item := testItem(fmt.Sprintf("m%d/s%05d", m, n), n)
		item.Machine, item.Project, item.Group = fmt.Sprintf("machine-%d", m), fmt.Sprintf("repo-%d", n%max(1, rows/20)), fmt.Sprintf("space-%d", n%8)
		item.State, item.PaneSource, item.Assistant = states[n%len(states)], "terminal", n%5 == 0
		item.Fold = &Fold{State: item.State}
		raw := json.RawMessage(fmt.Sprintf(`{"id":%q}`, item.ID))
		item.Full, item.Summary = raw, raw
		batches[m] = append(batches[m], item)
	}
	var i Index
	for m, batch := range batches {
		i.Replace(fmt.Sprint(m), batch)
	}
	return &i, batches
}

// BenchmarkOneRowPushThenRead is a push that changes one row, then the read a list makes of it.
func BenchmarkOneRowPushThenRead(b *testing.B) {
	needs := agentRoots
	needs.State = "needs_you"
	for _, read := range []struct {
		name  string
		o     Options
		delta bool
	}{{"delta", agentRoots, true}, {"page", agentRoots, false}, {"needs", needs, false}} {
		for _, rows := range []int{300, 1000, 5000} {
			b.Run(fmt.Sprintf("%s/rows=%d", read.name, rows), func(b *testing.B) {
				i, batches := countsBenchIndex(rows, 8)
				o, n := read.o, 0
				b.ReportAllocs()
				for b.Loop() {
					if read.delta {
						o.Since = i.Revision()
					}
					n++
					batches[0][3].UpdatedAt = testTime.Add(time.Duration(n) * time.Hour)
					i.Replace("0", batches[0])
					if _, err := i.Query(o); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkCountsWithoutCarry times only the counts, where the last ones are of little or no use: half the rows
// changed since, one row changed in each of many revisions, or the filter is new.
func BenchmarkCountsWithoutCarry(b *testing.B) {
	for _, shape := range []string{"half-changed", "many-revisions", "new-filter"} {
		b.Run(shape, func(b *testing.B) {
			i, batches := countsBenchIndex(1000, 2)
			o, n := agentRoots, 0
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				n++
				switch shape {
				case "half-changed":
					for k := range batches[0] {
						batches[0][k].UpdatedAt = testTime.Add(time.Duration(n) * time.Hour)
					}
					i.Replace("0", batches[0])
				case "many-revisions":
					for k := range 600 {
						i.Replace("hot", []Item{testItem("hot", n*600+k)})
					}
				case "new-filter":
					o.Q = fmt.Sprintf("title m%d/s%05d", n%2, n)
				}
				b.StartTimer()
				if _, err := i.Counts(o); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
