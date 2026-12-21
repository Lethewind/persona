//go:build !node_shard || node_t3codebridge

package node

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestT3CodeHistoryAcrossReadBudget(t *testing.T) {
	// Two pages cover four of the five positions. Position 4 (one-based) is a hidden checkpoint.
	old := t3codeReadPages
	t3codeReadPages = 2
	syncT3Knobs()
	t.Cleanup(func() { t3codeReadPages = old; syncT3Knobs() })
	b := t3codeTestBridge(t, newFakeT3Code(t))
	check := func(before, after *int, to int, more bool, want ...int) {
		t.Helper()
		raw, err := b.SessionItemsForTest(t.Context(), "thr-1", 50, before, after)
		if err != nil {
			t.Fatal(err)
		}
		page := raw.(map[string]any)
		var seqs []int
		for _, it := range page["items"].([]proto.Item) {
			seqs = append(seqs, it.Seq)
		}
		if !slices.Equal(seqs, want) || page["to_seq"] != to || page["has_more"] != more {
			t.Fatalf("got %v through %v, more=%v, want %v through %d, more=%v", seqs, page["to_seq"], page["has_more"], want, to, more)
		}
	}
	check(nil, nil, 5, true, 2, 3, 5)
	check(ptr(2), nil, 5, false, 1)
	check(nil, ptr(0), 4, false, 1, 2, 3)
	check(nil, ptr(4), 5, false, 5)
}
