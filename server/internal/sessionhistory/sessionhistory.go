// Package sessionhistory orders and merges Agent sessions across sources on a node and across machines on the hub.
// Times are Unix milliseconds, the precision JavaScript runtimes and the SDK's rt.history share. The name breaks
// ties by source, runtime and session id on a node, with the machine id prepended on the hub.
//
//persona:layer core
package sessionhistory

import (
	"cmp"
	"slices"
)

// Key is a row's place in the order. The zero Key is at the Unix epoch with an empty name.
type Key struct {
	Millis int64
	Name   string
}

// NewKey places the named row at its activity time in Unix milliseconds.
func NewKey(ms int64, name string) Key { return Key{Millis: ms, Name: name} }

// Before reports whether a comes before b: newer, or as new with the smaller name.
func (a Key) Before(b Key) bool { return compare(a, b) < 0 }

func compare(a, b Key) int {
	if c := cmp.Compare(b.Millis, a.Millis); c != 0 {
		return c
	}
	return cmp.Compare(a.Name, b.Name)
}

// Item is a row and its key. The zero Item is the zero value at the zero key.
type Item[T any] struct {
	Key Key
	V   T
}

// NewItem associates a row with its ordering key.
func NewItem[T any](key Key, v T) Item[T] { return Item[T]{Key: key, V: v} }

// Part is what one source gave towards a page: its rows after the cursor in order, and whether it has more beyond
// the last of them. Reached, when set, is how far the source read: rows it left out (a blocked folder's) can lie past
// its last item, and a page goes on from there rather than from that item. The zero Part is an exhausted source with no rows.
type Part[T any] struct {
	Items   []Item[T]
	More    bool
	Reached *Key
}

// Sorted puts items in order.
func Sorted[T any](items []Item[T]) []Item[T] {
	slices.SortStableFunc(items, func(a, b Item[T]) int { return compare(a.Key, b.Key) })
	return items
}

// After makes a part from the items that come after the cursor's key (all of them for none), in place.
func After[T any](items []Item[T], after *Key) Part[T] {
	if after == nil {
		return Part[T]{Items: items}
	}
	out := items[:0]
	for _, it := range items {
		if after.Before(it.Key) {
			out = append(out, it)
		}
	}
	return Part[T]{Items: out}
}

// Merge takes one page of up to limit items from the parts, and the key the next page continues after (nil: this is
// the last). A part with more stops the page at its last item: what it has beyond may come before another part's
// later items.
func Merge[T any](parts []Part[T], limit int) ([]Item[T], *Key) {
	if limit <= 0 {
		return nil, nil
	}
	var all []Item[T]
	var stop *Key
	more := false
	for _, p := range parts {
		all = append(all, p.Items...)
		if p.More {
			more = true
			last := p.Reached
			if last == nil && len(p.Items) > 0 {
				last = &p.Items[len(p.Items)-1].Key
			}
			if last != nil && (stop == nil || last.Before(*stop)) {
				stop = last
			}
		}
	}
	all = Sorted(all)
	if stop != nil {
		n := 0
		for n < len(all) && !stop.Before(all[n].Key) {
			n++
		}
		all = all[:n]
	}
	if len(all) > limit {
		all, more = all[:limit], true
	}
	if !more {
		return all, nil
	}
	if len(all) == 0 {
		// Every row read up to the stop was left out: an empty page that goes on after it, so the rows past it are
		// neither skipped nor taken for the end. No stop known: the last page, as before.
		if stop == nil {
			return all, nil
		}
		next := *stop
		return all, &next
	}
	next := all[len(all)-1].Key
	return all, &next
}
