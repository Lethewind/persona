package workspaceboard

import (
	"maps"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// #19323: the manager keeps one consistent native pin order per computer, whatever its catalog was merged from.
func TestNumberNativePins(t *testing.T) {
	order := func(rows []proto.Workspace, kept map[string]bool) map[string]int {
		NumberNativePins(rows, kept)
		got := map[string]int{}
		for _, w := range rows {
			if w.PinOrder != 0 {
				got[w.ID] = w.PinOrder
			}
		}
		return got
	}
	// A current node's numbers stand as they are: numbering again changes nothing.
	current := []proto.Workspace{{ID: "a", PinOrder: 2}, {ID: "b"}, {ID: "c", PinOrder: 1, PinnedAt: "2026-11-15T10:00:00Z"}}
	if got := order(current, nil); !maps.Equal(got, map[string]int{"c": 1, "a": 2}) {
		t.Errorf("a current node's order: %v", got)
	}
	if got := order(current, nil); !maps.Equal(got, map[string]int{"c": 1, "a": 2}) {
		t.Errorf("numbering twice: %v", got)
	}
	// An older node gives Paseo's pins only a time: numbered newest first; an invalid time is no pin.
	legacy := []proto.Workspace{{ID: "old", PinnedAt: "2026-11-15T10:00:00Z"}, {ID: "bad", PinnedAt: "soon"},
		{ID: "new", PinnedAt: "2026-11-16T10:00:00Z"}, {ID: "negative", PinOrder: -3}}
	if got := order(legacy, nil); !maps.Equal(got, map[string]int{"new": 1, "old": 2}) {
		t.Errorf("an older node's pins: %v", got)
	}
	// The rows a failed source kept from the snapshot follow the rows listed now, each keeping its order, without a
	// number twice.
	merged := []proto.Workspace{{ID: "paseo", PinOrder: 1}, {ID: "orca-b", PinOrder: 2}, {ID: "orca-a", PinOrder: 1},
		{ID: "paseo-legacy", PinnedAt: "2026-11-16T10:00:00Z"}}
	got := order(merged, map[string]bool{"orca-a": true, "orca-b": true})
	if want := map[string]int{"paseo": 1, "paseo-legacy": 2, "orca-a": 3, "orca-b": 4}; !maps.Equal(got, want) {
		t.Errorf("kept rows: %v, want %v", got, want)
	}
}
