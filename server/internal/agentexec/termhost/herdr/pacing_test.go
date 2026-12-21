package herdr

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// The list is rebuilt at most every ListEvery on events, but a card's change
// (into or out of blocked) goes after settle alone, also when it comes while an
// ordinary change waits. This lives in the core package so it overrides the
// LIVE core var ListEvery that Pace/NextChange read; a node copy of the var
// would not be an alias and the override would be silently ignored.
func TestACardSkipsThePacing(t *testing.T) {
	old := ListEvery
	ListEvery = 600 * time.Millisecond
	t.Cleanup(func() { ListEvery = old })

	sig := NewWatcherSignals()
	sigs := map[string]*WatcherSignals{host.Herdr: sig}
	took := func(listed time.Time) time.Duration {
		start := time.Now()
		if kicked, ok := NextChange(context.Background(), nil, sigs, listed); !ok || !kicked[host.Herdr] {
			t.Fatalf("kicked %v", kicked)
		}
		return time.Since(start)
	}
	sig.Poke(false)
	if d := took(time.Now()); d < 500*time.Millisecond {
		t.Fatalf("an ordinary change went after %v, inside the pacing", d)
	}
	sig.Poke(true)
	if d := took(time.Now()); d < Settle || d > 300*time.Millisecond {
		t.Fatalf("a card's change went after %v", d)
	}
	if sig.Urgent() {
		t.Fatal("the urgent mark outlived its snapshot")
	}
	sig.Poke(false)
	time.AfterFunc(100*time.Millisecond, func() { sig.Poke(true) })
	if d := took(time.Now()); d > 400*time.Millisecond {
		t.Fatalf("a card's change during the pacing went after %v", d)
	}
	if sig.Drained() {
		t.Fatal("the change during the pacing was left for another snapshot")
	}
}
