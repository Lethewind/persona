package driver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

func tickPathBenchID(i int) string { return fmt.Sprintf("0199aaaa-bbbb-7ccc-8ddd-%012x", i) }

// tickPathBenchDriver returns a driver over n rollouts of about 80 KB each,
// spread over day directories.
func tickPathBenchDriver(b *testing.B, n int) *Driver {
	b.Helper()
	home := b.TempDir()
	output := strings.Repeat("line of output with some text\\n", 50)
	for i := range n {
		var s strings.Builder
		s.WriteString(metaLine(tickPathBenchID(i)) + "\n")
		for turn := range 40 {
			fmt.Fprintf(&s, `{"timestamp":"2026-01-01T00:00:00Z","type":"response_item","payload":{"type":"message","id":"u%d","role":"user","content":[{"type":"input_text","text":"fix issue %d"}]}}`+"\n", turn, turn)
			fmt.Fprintf(&s, `{"timestamp":"2026-01-01T00:00:00Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c%d","output":"%s"}}`+"\n", turn, output)
			fmt.Fprintf(&s, `{"timestamp":"2026-01-01T00:00:00Z","type":"response_item","payload":{"type":"message","id":"a%d","role":"assistant","content":[{"type":"output_text","text":"done %d"}]}}`+"\n", turn, turn)
		}
		dir := filepath.Join(home, "sessions", "2026", fmt.Sprintf("%02d", 1+i/28%12), fmt.Sprintf("%02d", 1+i%28))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		name := "rollout-2026-01-01T00-00-00-" + tickPathBenchID(i) + ".jsonl"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s.String()), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	return &Driver{
		home:     home,
		store:    traexstore.New(home),
		identity: loadIdentity(home),
		turns:    newTurnTracker(),
		sessions: map[string]*sessionState{},
		watches:  map[string]watchState{},
	}
}

// BenchmarkTickPathIdle is one watcher tick over unchanged rollouts.
func BenchmarkTickPathIdle(b *testing.B) {
	for _, n := range []int{1, 20, 200} {
		d := tickPathBenchDriver(b, n)
		tick := func(b *testing.B) {
			sessions, err := d.store.Scan()
			if err != nil || len(d.projectSessions(sessions)) != n {
				b.Fatalf("scan: %d sessions, err %v", len(sessions), err)
			}
			d.tailDisk(context.Background(), sessions)
		}
		tick(b)
		b.Run(fmt.Sprintf("sessions=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				tick(b)
			}
		})
	}
}

// BenchmarkTickPathLive is the catch-up that runs before every live item.
func BenchmarkTickPathLive(b *testing.B) {
	for _, n := range []int{1, 200} {
		d := tickPathBenchDriver(b, n)
		id := tickPathBenchID(n / 2)
		st := d.stateFor(id)
		d.syncDisk(st, id, id)
		b.Run(fmt.Sprintf("sessions=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				d.syncDisk(st, id, id)
			}
		})
	}
}
