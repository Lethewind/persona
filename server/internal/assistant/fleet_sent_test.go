//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// toldLists are the fleet.sessions values the hub was told, in order.
func toldLists(h *lineHub) []rpc.Marshaled {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []rpc.Marshaled
	for i, e := range h.events {
		if e == assistantwire.EventFleetSessions {
			out = append(out, h.values[i].(rpc.Marshaled))
		}
	}
	return out
}

// A hub reconnect tells every machine's list, even unchanged, and each once.
func TestFleetUpTellsEveryListAgain(t *testing.T) {
	s, _, h, ids, _ := sentFleet(t, 20, 10)
	for _, stage := range []string{"initial", "unchanged"} {
		for _, id := range ids {
			s.publishSessions(id)
		}
		if n := h.toldOf(assistantwire.EventFleetSessions); n != len(ids) {
			t.Fatalf("%s lists: told %d in total, want %d", stage, n, len(ids))
		}
	}
	s.FleetUp(context.Background())
	got := toldLists(h)
	if len(got) != 2*len(ids) {
		t.Fatalf("after a reconnect told %d lists, want %d", len(got), 2*len(ids))
	}
	if !slices.EqualFunc(got[:len(ids)], got[len(ids):], func(a, b rpc.Marshaled) bool { return bytes.Equal(a, b) }) {
		t.Fatal("a reconnect changed the bytes or order of the lists")
	}
}

func TestFleetSessionsPatchTold(t *testing.T) {
	s, d, h, _, lists := sentFleet(t, 2, 300)
	h.Hub.(*fakeHub).setHello(func(p *Hello) { p.SessionsPatch, p.ArchivedApart = true, true })
	const machine, other = "box00", "box01"
	whole, patch := assistantwire.EventFleetSessions, assistantwire.EventFleetSessionsPatch
	count := func() int { return h.toldOf(whole) + h.toldOf(patch) }
	last := func(want string, total int) assistantwire.FleetSessionsPatch {
		t.Helper()
		h.mu.Lock()
		defer h.mu.Unlock()
		var event string
		var payload rpc.Marshaled
		n := 0
		for i, e := range h.events {
			if e == whole || e == patch {
				n++
				event, payload = e, h.values[i].(rpc.Marshaled)
			}
		}
		if n != total || event != want {
			t.Fatalf("told %d list events ending with %q, want %d ending with %q", n, event, total, want)
		}
		var p assistantwire.FleetSessionsPatch
		if event == patch {
			if err := json.Unmarshal(payload, &p); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	s.publishSessions(machine)
	last(whole, 1)
	s.publishSessions(other)
	last(whole, 2)

	update := func(id string, k int) {
		list := slices.Clone(lists[id][k])
		if k == 1 {
			list[150] = lists[id][0][150]
			list[150].Title = "a <b>changed</b> & more" // same size, different bytes
		}
		d.setSessions(id, list)
		s.publishSessions(id)
	}
	update(machine, 1)
	if p := last(patch, 3); p.MachineID != machine || p.Base == nil || *p.Base != 0 || len(p.Rows) != 1 {
		t.Fatalf("first patch: %+v", p)
	}
	s.publishSessions(machine)
	if got := count(); got != 3 {
		t.Fatalf("unchanged list sent again: %d list events", got)
	}

	update(machine, 2)
	if p := last(patch, 4); p.Base == nil || *p.Base != 1 || p.Order == nil {
		t.Fatalf("removal after one patch: %+v", p)
	}
	// A resync causes an immediate whole list despite identical bytes, and is scoped to the named machine.
	if !s.FleetEvent(t.Context(), assistantwire.EventFleetSessionsResync, json.RawMessage(`{"machine_id":"box00"}`)) {
		t.Fatal("resync was unhandled")
	}
	last(whole, 5)
	update(other, 1)
	last(patch, 6)
	update(machine, 1)
	if p := last(patch, 7); p.Base == nil || *p.Base != 0 {
		t.Fatalf("first patch after resync: %+v", p)
	}

	// onHello runs before the new bus peer becomes writable. Simulate a publish that beats FleetUp to the peer.
	b := NewBusHub(BusOptions{})
	b.svc, b.ctx = s, t.Context()
	_, hello := b.client.OnConnecting()
	if err := hello(json.RawMessage(`{"sessions_patch":true}`)); err != nil {
		t.Fatal(err)
	}
	s.publishSessions(machine)
	last(whole, 8)
	s.fleetUpReset(t.Context(), false)
	last(whole, 9) // the other machine has yet to publish to this connection
	s.publishSessions(machine)
	if got := count(); got != 9 {
		t.Fatalf("handshake/FleetUp sent a duplicate list: %d events", got)
	}
	if err := b.event(t.Context(), busEvent{
		conn: b.conns.Load() + 1, name: assistantwire.EventFleetSessionsResync, params: json.RawMessage(`{"machine_id":"box00"}`),
	}); err != nil || count() != 9 {
		t.Fatalf("a resync from another connection affected this stream: %v, %d events", err, count())
	}
	d.mu.Lock()
	d.machines[machine].generation = new(byte)
	d.mu.Unlock()
	s.publishSessions(machine)
	last(whole, 10)
}

func TestFleetSessionsPatchFailedWriteStartsWhole(t *testing.T) {
	_, d, h, _, lists := sentFleet(t, 1, 12)
	h.Hub.(*fakeHub).setHello(func(p *Hello) { p.SessionsPatch = true })
	fail := true // the next sessions patch written fails
	s := New(Options{Hub: &hubOver{Hub: h.Hub, tell: func(event string, params any) error {
		if event == assistantwire.EventFleetSessionsPatch && fail {
			fail = false
			return errors.New("write failed")
		}
		return h.tell(event, params)
	}}, Logf: func(string, ...any) {}, Devices: d})
	s.publishSessions("box00")
	d.setSessions("box00", slices.Clone(lists["box00"][1]))
	s.publishSessions("box00")
	s.publishSessions("box00")
	if fail || h.toldOf(assistantwire.EventFleetSessions) != 2 || h.toldOf(assistantwire.EventFleetSessionsPatch) != 0 {
		t.Fatal("the same list after a failed patch write must be sent whole")
	}
}
