package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type cappedZeroTSDevices struct {
	ports.Devices
	pages int
}

func (d *cappedZeroTSDevices) CallNode(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method != assistantwire.DeviceSessionItems {
		return json.RawMessage(`{}`), nil
	}
	var p struct {
		BeforeSeq int `json:"before_seq"`
	}
	_ = json.Unmarshal(raw, &p)
	d.pages++
	seq := 10000 - d.pages*10
	if p.BeforeSeq > 0 {
		seq = p.BeforeSeq - 1
	}
	// Return a zero-timestamp item at index 0 with has_more=true so readBack hits its page cap
	// with whole=false and items[0].TS.IsZero().
	return json.Marshal(map[string]any{
		"history":  "h1",
		"has_more": true,
		"items": []proto.Item{
			{ID: fmt.Sprintf("sys-%d#0", seq), Seq: seq, Role: "system", Kind: proto.KindText, Text: "event"},
		},
	})
}

type zeroTSHost struct {
	fakeHost
	devs ports.Devices
}

func (h zeroTSHost) PhysicalDevices() ports.Devices { return h.devs }

type noopLocker struct{}

func (noopLocker) Lock()   {}
func (noopLocker) Unlock() {}

func TestGoneMessagesZeroTimestampOnTruncatedReadFailsClosed(t *testing.T) {
	base := platformtest.NewBase(t)
	devs := &cappedZeroTSDevices{}
	c := New(zeroTSHost{fakeHost{base}, devs}, WithRewound(
		noopLocker{},
		func(context.Context, string, json.RawMessage, time.Time) bool { return true },
		func(context.Context, string, string, string, time.Time) bool { return true },
	))
	r := unsettledRewind{
		Machine: "server",
		Asked:   time.Now().UTC().Add(-time.Minute),
		Messages: []relayedMessage{
			{ID: "relay-still-there", From: "peer", At: time.Now().UTC().Add(-time.Hour)},
		},
	}
	gone, err := c.goneMessages(t.Context(), "chat", r)
	if !errors.Is(err, errRewoundUnread) {
		t.Fatalf("goneMessages with zero-TS truncated read returned gone=%v err=%v, want errRewoundUnread", gone, err)
	}
}

type memSettingsHost struct {
	fakeHost
	store platform.Store
}

func (h memSettingsHost) Store() platform.Store { return h.store }

func TestSettleRewindsHandlesEmptyMessagesEntryWithoutPanic(t *testing.T) {
	base := platformtest.NewBase(t)
	st := base.MemStore()
	if err := st.PutSetting(t.Context(), rewindsKey, map[string]unsettledRewind{
		"corrupt-empty": {
			Machine:  "server",
			Asked:    time.Now().UTC().Add(-time.Minute),
			Messages: nil,
		},
	}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	c := New(memSettingsHost{fakeHost{base}, st}, WithRewound(
		&mu,
		func(context.Context, string, json.RawMessage, time.Time) bool { return true },
		func(context.Context, string, string, string, time.Time) bool { return true },
	))
	// Must not panic on empty r.Messages and should prune the corrupt empty entry.
	c.SettleRewinds(t.Context())
	var remaining map[string]unsettledRewind
	if _, err := st.Setting(t.Context(), rewindsKey, &remaining); err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 0 {
		t.Fatalf("empty rewind entry was not cleaned up: %+v", remaining)
	}
}

func TestNoteToldEvictionDeterministicForTiedTimestamps(t *testing.T) {
	at := time.Now().UTC()
	signals := make(map[string]json.RawMessage, toldMax+40)
	for i := range toldMax + 40 {
		signals[fmt.Sprintf("slot-%04d", i)] = json.RawMessage(`"sig"`)
	}
	run := func() []string {
		base := platformtest.NewBase(t)
		st := base.MemStore()
		c := New(memSettingsHost{fakeHost{base}, st})
		c.NoteTold(t.Context(), "chat", "msg-1", at, signals)
		var stored map[string]toldSignal
		if _, err := st.Setting(t.Context(), toldKey, &stored); err != nil {
			t.Fatal(err)
		}
		if len(stored) != toldMax {
			t.Fatalf("stored %d signals, want %d", len(stored), toldMax)
		}
		return slices.Sorted(maps.Keys(stored))
	}
	first := run()
	for i := range 10 {
		if got := run(); !slices.Equal(got, first) {
			t.Fatalf("run %d evicted different tied-timestamp slots: %v vs %v", i, got[:5], first[:5])
		}
	}
}

func TestRapidNoteToldBoundsAndDeterminism(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now().UTC()
		n := rapid.IntRange(1, 30).Draw(rt, "n")
		signals := make(map[string]json.RawMessage, n)
		for i := range n {
			slot := fmt.Sprintf("slot-%02d", rapid.IntRange(0, 40).Draw(rt, fmt.Sprintf("slot_%d", i)))
			signals[slot] = json.RawMessage(`"sig"`)
		}
		ageDays := rapid.IntRange(0, 40).Draw(rt, "ageDays")
		at := now.Add(-time.Duration(ageDays) * 24 * time.Hour)

		runOnce := func() []string {
			base := platformtest.NewBase(t)
			st := base.MemStore()
			c := New(memSettingsHost{fakeHost{base}, st})
			c.NoteTold(t.Context(), "chat", "msg-1", at, signals)
			var stored map[string]toldSignal
			if _, err := st.Setting(t.Context(), toldKey, &stored); err != nil {
				rt.Fatal(err)
			}
			if len(stored) > toldMax {
				rt.Fatalf("NoteTold exceeded cap: %d > %d", len(stored), toldMax)
			}
			return slices.Sorted(maps.Keys(stored))
		}
		first := runOnce()
		second := runOnce()
		if !slices.Equal(first, second) {
			rt.Fatalf("NoteTold retention non-deterministic: %v vs %v", first, second)
		}
		if ageDays > 30 && len(first) != 0 {
			rt.Fatalf("expired signals older than 30d were retained: %v", first)
		}
	})
}
