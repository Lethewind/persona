package sessionhistory_test

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/sessionhistory"
)

func item(src string, minute int, id string) sessionhistory.Item[string] {
	return sessionhistory.NewItem(sessionhistory.NewKey(-int64(minute)*60000, src+"\x00"+id), src+"/"+id)
}

func TestHistoryStableOrder(t *testing.T) {
	key := sessionhistory.NewKey(100, "b")
	a := sessionhistory.After([]sessionhistory.Item[string]{
		sessionhistory.NewItem(key, "first"),
		sessionhistory.NewItem(key, "second"),
	}, nil)
	b := sessionhistory.After([]sessionhistory.Item[string]{
		sessionhistory.NewItem(sessionhistory.NewKey(101, "z"), "newer"),
		sessionhistory.NewItem(sessionhistory.NewKey(100, "a"), "smaller"),
		sessionhistory.NewItem(key, "third"),
	}, nil)
	got, next := sessionhistory.Merge([]sessionhistory.Part[string]{a, b}, 5)
	if len(got) != 5 || next != nil {
		t.Fatalf("got %v next %v", got, next)
	}
	for i, want := range []string{"newer", "smaller", "first", "second", "third"} {
		if got[i].V != want {
			t.Fatalf("at %d: got %q, want %q", i, got[i].V, want)
		}
	}
}

// A source with more stops the merged page at its last item: what it has beyond may be newer than another source's.
func TestHistoryMergeStopsAtAPartWithMore(t *testing.T) {
	a := sessionhistory.After([]sessionhistory.Item[string]{item("a", 1, "1"), item("a", 5, "2")}, nil)
	a.More = true
	b := sessionhistory.After([]sessionhistory.Item[string]{item("b", 2, "1"), item("b", 6, "2"), item("b", 9, "3")}, nil)
	items, next := sessionhistory.Merge([]sessionhistory.Part[string]{a, b}, 10)
	if len(items) != 3 || items[2].V != "a/2" || next == nil || *next != items[2].Key {
		t.Fatalf("got %v next %v", items, next)
	}
	items, next = sessionhistory.Merge([]sessionhistory.Part[string]{b}, 10)
	if len(items) != 3 || next != nil {
		t.Fatalf("all of a part without more, no next: %v %v", items, next)
	}
}

// A source whose rows read so far were all left out (Reached past its last item, or no item at all) stops the merged
// page at how far it read: another source's older rows wait, and an empty page still carries the cursor on.
func TestHistoryMergeStopsWhereAPartWithMoreReached(t *testing.T) {
	reached := item("a", 4, "x").Key
	var a sessionhistory.Part[string]
	a.More, a.Reached = true, &reached
	b := sessionhistory.After([]sessionhistory.Item[string]{item("b", 2, "1"), item("b", 6, "2")}, nil)
	items, next := sessionhistory.Merge([]sessionhistory.Part[string]{a, b}, 10)
	if len(items) != 1 || items[0].V != "b/1" || next == nil || *next != items[0].Key {
		t.Fatalf("stopped at a's reach: got %v next %v", items, next)
	}
	items, next = sessionhistory.Merge([]sessionhistory.Part[string]{a}, 10)
	if len(items) != 0 || next == nil || *next != reached {
		t.Fatalf("an empty page goes on from where a reached: %v %v", items, next)
	}
}

func TestHistoryMergeNonPositiveLimit(t *testing.T) {
	reached := item("a", 2, "x").Key
	partMoreItems := sessionhistory.After([]sessionhistory.Item[string]{item("a", 1, "1")}, nil)
	partMoreItems.More = true

	var partMoreReachedOnly sessionhistory.Part[string]
	partMoreReachedOnly.More = true
	partMoreReachedOnly.Reached = &reached

	partMoreReachedItems := sessionhistory.After([]sessionhistory.Item[string]{item("a", 1, "1")}, nil)
	partMoreReachedItems.More = true
	partMoreReachedItems.Reached = &reached

	cases := []struct {
		name  string
		parts []sessionhistory.Part[string]
	}{
		{
			name:  "nil_parts",
			parts: nil,
		},
		{
			name:  "empty_parts",
			parts: []sessionhistory.Part[string]{},
		},
		{
			name: "non_empty_more_false",
			parts: []sessionhistory.Part[string]{
				sessionhistory.After([]sessionhistory.Item[string]{item("a", 1, "1"), item("a", 2, "2")}, nil),
			},
		},
		{
			name:  "non_empty_more_true",
			parts: []sessionhistory.Part[string]{partMoreItems},
		},
		{
			name:  "more_true_with_reached_only",
			parts: []sessionhistory.Part[string]{partMoreReachedOnly},
		},
		{
			name: "more_true_with_reached_and_items",
			parts: []sessionhistory.Part[string]{
				partMoreReachedItems,
				sessionhistory.After([]sessionhistory.Item[string]{item("b", 1, "1"), item("b", 3, "2")}, nil),
			},
		},
	}

	for _, limit := range []int{0, -1, -100} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("limit_%d/%s", limit, tc.name), func(t *testing.T) {
				got, next := sessionhistory.Merge(tc.parts, limit)
				if got != nil || next != nil {
					t.Fatalf("Merge(limit=%d) = (%v, %v), want (nil, nil)", limit, got, next)
				}
			})
		}
	}
}
