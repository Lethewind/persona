//go:build !race

package hubapi

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Structural allocation probe: FoldWork must not copy non-edit/write tool_use
// input text into []byte when scanning for edited file paths.
func TestFoldWorkSkipsInputAllocForNonEditTools(t *testing.T) {
	base := time.Date(2026, 8, 15, 11, 0, 0, 0, time.UTC)
	bigInput := strings.Repeat("orchard-bash-command-argument-block-", 680) // ~24.5 KiB

	items := make([]Item, 0, 501)
	for i := 1; i <= 500; i++ {
		items = append(items, Item{
			ID:   fmt.Sprintf("tu-%d", i),
			Seq:  i,
			At:   base.Add(time.Duration(i) * time.Second),
			Kind: KindToolUse,
			Tool: "Bash",
			Text: bigInput,
			Call: fmt.Sprintf("c-%d", i),
		})
	}
	items = append(items, Item{
		ID:   "tu-501",
		Seq:  501,
		At:   base.Add(501 * time.Second),
		Kind: KindToolUse,
		Tool: "Edit",
		Text: `{"file_path":"/orchard/trellis.go"}`,
		Call: "c-501",
	})

	var folded []Item
	allocs := testing.AllocsPerRun(5, func() {
		folded = FoldWork(items, true)
	})
	if len(folded) != 1 || folded[0].Kind != KindFold || folded[0].Fold == nil {
		t.Fatalf("expected single KindFold, got %+v", folded)
	}
	f := folded[0].Fold
	if folded[0].ID != "fold:tu-1" || folded[0].Seq != 1 ||
		f.From != 1 || f.To != 501 || f.Calls != 501 || !f.Known ||
		strings.Join(f.Files, ",") != "/orchard/trellis.go" ||
		strings.Join(f.Tools, ",") != "Bash,Edit" {
		t.Fatalf("unexpected fold summary: id=%q seq=%d fold=%+v", folded[0].ID, folded[0].Seq, f)
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_ = FoldWork(items, true)
	runtime.ReadMemStats(&after)
	allocDelta := after.TotalAlloc - before.TotalAlloc

	const (
		maxAllocs = 50        // unguarded []byte(it.Text) triggers >500 allocs
		maxBytes  = 128 << 10 // 128 KiB (unguarded []byte(it.Text) allocates ~12 MiB)
	)
	if allocs > maxAllocs || allocDelta > maxBytes {
		t.Fatalf("FoldWork allocated %.0f allocs / %.2f KiB for 500 non-edit tool_use items (want <= %d allocs and <= %.0f KiB)",
			allocs, float64(allocDelta)/1024, maxAllocs, float64(maxBytes)/1024)
	}
}
