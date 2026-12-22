//go:build !race

package signals

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
)

// Structural allocation probe: pre-builds ~12 MiB of folded items and checks
// monotonic TotalAlloc delta across gather() (non-race builds, since the race
// detector drops sync.Pool entries inside encoding/json).
func TestGatherFoldBytesBoundedAllocation(t *testing.T) {
	day := "2026-08-15"
	at := func(sec int) time.Time {
		return time.Date(2026, 8, 15, 9, 0, sec, 0, time.UTC)
	}
	bigText := strings.Repeat("bakery-oven-calibration-log-entry-", 720) // ~24.5 KiB
	items := make([]hubapi.Item, 500)
	for i := range items {
		items[i] = hubapi.Item{
			ID:   fmt.Sprintf("a-%d", i+1),
			Seq:  i + 1,
			At:   at(i + 1),
			Kind: kAgent,
			Text: bigText,
		}
	}
	rawRef, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	wantBytes := len(rawRef)
	rawRef = nil

	hub := &preBuiltItemsHub{
		sessions: []hubapi.Session{{Machine: "m1", ID: "s-big-fold", Started: at(0), Updated: at(600)}},
		folded:   map[string][]hubapi.Item{"s-big-fold": items},
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	g, err := gather(context.Background(), Options{Hub: hub, Loc: time.UTC}, day, &side{})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	if g.FoldBytes != wantBytes {
		t.Fatalf("FoldBytes = %d, want %d", g.FoldBytes, wantBytes)
	}
	allocDelta := after.TotalAlloc - before.TotalAlloc
	const maxAlloc = 4 << 20 // 4 MiB ceiling (full-slice json.Marshal allocates ~24-36 MiB; streaming <1 MiB)
	if allocDelta > maxAlloc {
		t.Fatalf("gather TotalAlloc delta = %.2f MiB (want <= %.2f MiB): full-slice json.Marshal buffer allocated",
			float64(allocDelta)/(1024*1024), float64(maxAlloc)/(1024*1024))
	}
}

// Structural allocation probe: pre-builds ~12 MiB of unfolded segment items
// and checks monotonic TotalAlloc delta across ask() (non-race builds).
func TestDigSegmentBytesBoundedAllocation(t *testing.T) {
	day := "2026-08-15"
	at := func(sec int) time.Time {
		return time.Date(2026, 8, 15, 9, 0, sec, 0, time.UTC)
	}
	bigThought := strings.Repeat("carpentry-lathe-spindle-notes-", 800) // ~24 KiB
	seg := make([]hubapi.Item, 0, 502)
	seg = append(seg,
		hubapi.Item{ID: "tu-1", Seq: 1, At: at(1), Kind: kToolUse, Tool: "Bash", Call: "c1", Text: `{"cmd":"echo ok"}`},
		hubapi.Item{ID: "tr-2", Seq: 2, At: at(2), Kind: kToolResult, Call: "c1", Text: "ok"},
	)
	for i := 3; i <= 502; i++ {
		seg = append(seg, hubapi.Item{
			ID:   fmt.Sprintf("th-%d", i),
			Seq:  i,
			At:   at(i),
			Kind: hubapi.KindThinking,
			Text: bigThought,
		})
	}
	rawRef, err := json.Marshal(seg)
	if err != nil {
		t.Fatal(err)
	}
	wantBytes := len(rawRef)
	rawRef = nil

	hub := &preBuiltItemsHub{
		segments: map[string][]hubapi.Item{"s-big-seg": seg},
	}
	sess := &session{
		Session: hubapi.Session{Machine: "m1", ID: "s-big-seg", Title: "Carpentry Shop", Started: at(0), Updated: at(600)},
		Ref:     "agents/m1/s-big-seg",
		Source:  entry.SrcAgent,
		Items: []hubapi.Item{
			{ID: "u-0", Seq: 0, At: at(0), Kind: kUser, Text: "Check lathe belt"},
		},
		start: time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC),
		end:   time.Date(2026, 8, 16, 0, 0, 0, 0, time.UTC),
	}
	rec := &entry.Dig{ID: "d-big-seg", Signal: entry.SigRetry, Ref: sess.Ref, Day: day, HitSeq: 1, FromSeq: 1, ThruSeq: 502}
	h := hit{Signal: entry.SigRetry, Ref: sess.Ref, sess: sess, Seq: 1, What: "1 error"}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := ask(context.Background(), &Options{Hub: hub, Model: noopMineModel{}, Lang: "en", Loc: time.UTC}, sess, h, rec)
	runtime.ReadMemStats(&after)
	if got.err != nil {
		t.Fatalf("ask: %v", got.err)
	}
	if got.bytes != wantBytes {
		t.Fatalf("ask bytes = %d, want %d", got.bytes, wantBytes)
	}
	allocDelta := after.TotalAlloc - before.TotalAlloc
	const maxAlloc = 4 << 20 // 4 MiB ceiling (full-segment json.Marshal allocates ~24-36 MiB; streaming <1 MiB)
	if allocDelta > maxAlloc {
		t.Fatalf("ask TotalAlloc delta = %.2f MiB (want <= %.2f MiB): full-segment json.Marshal buffer allocated",
			float64(allocDelta)/(1024*1024), float64(maxAlloc)/(1024*1024))
	}
}
