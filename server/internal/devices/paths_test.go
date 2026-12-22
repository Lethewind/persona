package devices

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Regrouping while the last regroup's ids are still being saved: the saved map is a copy (go test -race), and the
// newest ids are the ones kept.
func TestFleetRegroupSavesMachineIDsWhileRegrouping(t *testing.T) {
	st := newMemStore()
	// No context: the members' computers are made but not run.
	d := New(Options{Hub: &fakeHost{}, Store: st})
	members := func(round int) {
		var ms []devicewire.RecMachine
		for i := range 4 {
			ms = append(ms, devicewire.RecMachine{ID: fmt.Sprintf("c%d-%d", round, i), Kind: "ssh", Cfg: json.RawMessage(`{}`)})
		}
		d.mu.Lock()
		d.cfg = devicewire.Config{HubID: "hub-test", HubName: "test", Mesh: &devicewire.Mesh{
			Members: []devicewire.MemberRecord{{HubID: "member", Machines: ms}}}}
		d.mu.Unlock()
	}
	for round := range 200 {
		members(round)
		d.fleetRegroup()
	}
	d.fleet.mu.Lock()
	want := maps.Clone(d.fleet.ids)
	d.fleet.mu.Unlock()
	if len(want) != 4 {
		t.Fatalf("ids: %v", want)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var saved map[string]string
		_, _ = st.Setting(context.Background(), "mesh.machine_ids", &saved)
		if maps.Equal(saved, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("saved %v, want the last regroup's %v", saved, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPathSwitchRechecksMembership(t *testing.T) {
	for _, beforeDial := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			attempt, proceed := make(chan struct{}), make(chan struct{})
			d := New(Options{Hub: &fakeHost{}, Logf: func(format string, _ ...any) {
				if beforeDial && strings.Contains(format, "trying a better path") {
					close(attempt)
					<-proceed
				}
			}})
			m := newMachine(d, MachineConfig{ID: "owner", Kind: "ssh"})
			alt := newMachine(d, MachineConfig{ID: "candidate", Kind: "local"})
			d.addEntry(m)
			d.addEntry(alt)
			d.learnUID(cfgPath(m), "shared")
			d.learnUID(cfgPath(alt), "shared")
			n := &testNode{}
			var dials atomic.Int32
			alt.dialNode = func(ctx context.Context) (net.Conn, error) {
				dials.Add(1)
				if !beforeDial {
					close(attempt)
					<-proceed
				}
				return n.dial(ctx)
			}
			ctx, cancel := context.WithCancel(t.Context())
			c := &nodeConn{ctx: ctx, path: cfgPath(m), peer: rpc.New("current", io.Discard)}
			defer c.peer.Close(nil)
			go m.watchPaths(ctx, ctx, c)
			<-attempt
			d.learnUID(cfgPath(alt), "reassigned")
			close(proceed)
			synctest.Wait()
			cancel()
			if next := m.takeNext(); next != nil {
				next.close()
				t.Fatal("installed a reassigned candidate")
			}
			if c.switching || c.peer.Err() != nil || beforeDial && dials.Load() != 0 || !beforeDial && dials.Load() != 1 {
				t.Fatalf("before dial=%t: switching %t, peer error %v, dials %d", beforeDial, c.switching, c.peer.Err(), dials.Load())
			}
			if peer := n.current(); peer != nil && peer.Err() == nil {
				t.Error("discarded candidate remained open")
			}
		})
	}
}

func TestPathRTTBelongsToProbedConnection(t *testing.T) {
	peer := rpc.New("first", io.Discard)
	defer peer.Close(nil)
	d, m := pingMachine(t, peer)
	probe := m.pathProbe()
	d.pathConnected(probe.path) // new generation on the very same path
	m.recordPathRTT(probe, 999)
	if got := d.fleet.health[probe.path.key].rtt; got != 0 {
		t.Fatalf("older generation recorded %d on the new connection", got)
	}
	current := m.pathProbe()
	m.recordPathRTT(current, 25)
	replacement := rpc.New("second", io.Discard)
	defer replacement.Close(nil)
	m.mu.Lock()
	m.peer = replacement
	m.mu.Unlock()
	m.recordPathRTT(current, 800)
	d.fleet.mu.Lock()
	defer d.fleet.mu.Unlock()
	if got := d.fleet.health[probe.path.key].rtt; got != 25 {
		t.Fatalf("same-key replacement took stale RTT %d", got)
	}
}

func TestPathOrdersLongRTTsWithoutOverflow(t *testing.T) {
	d := newTestDevices(t)
	cfg := devicewire.Config{Mesh: &devicewire.Mesh{Hubs: map[string]devicewire.MeshHub{"member": {Reachable: true, RTTMS: 80000}}}}
	p := &nodePath{hub: "member", via: viaHub, rec: devicewire.RecMachine{Avail: true, RTTMS: 1000000}}
	q := *p
	q.rec.RTTMS += 40000
	if !pathBefore(p, d.pathStateWithCfg(cfg, p), &q, d.pathStateWithCfg(cfg, &q)) {
		t.Fatal("different member RTTs tied")
	}
	q.rec.RTTMS = math.MaxInt
	slow := d.pathStateWithCfg(cfg, &q)
	if slow.rtt != math.MaxInt || !clearlyBetter(p, pathState{rtt: math.MaxInt / 2}, &q, slow) ||
		clearlyBetter(p, pathState{rtt: math.MaxInt - 100}, &q, slow) {
		t.Errorf("overflowed ordering with RTT %d", slow.rtt)
	}
}

func BenchmarkMachineByIDDerived1024(b *testing.B) {
	d := New(Options{Hub: &fakeHost{}})
	recs := make([]devicewire.RecMachine, 1024)
	for i := range recs {
		recs[i] = devicewire.RecMachine{ID: fmt.Sprintf("derived-%04d", i), Kind: "ssh", Avail: true, Cfg: json.RawMessage(`{}`)}
	}
	d.mu.Lock()
	d.cfg = devicewire.Config{
		HubID:   "hub-center",
		HubName: "center",
		Mesh:    &devicewire.Mesh{Members: []devicewire.MemberRecord{{HubID: "member-1", Machines: recs}}},
	}
	d.mu.Unlock()
	d.fleetRegroup()

	b.ReportAllocs()
	for b.Loop() {
		if d.machineByID("derived-1023") == nil {
			b.Fatal("derived-1023 not found")
		}
	}
}

func BenchmarkBetterPathSteady(b *testing.B) {
	d := New(Options{Hub: &fakeHost{}})
	m := newMachine(d, MachineConfig{ID: "box-local", Name: "Box", Kind: "local"})
	alt := newMachine(d, MachineConfig{ID: "box-ssh", Name: "Box SSH", Kind: "ssh"})
	d.addEntry(m)
	d.addEntry(alt)
	d.learnUID(cfgPath(m), "uid-1")
	d.learnUID(cfgPath(alt), "uid-1")
	ps := d.pathsOf(m)
	cur := ps[0]
	since := map[string]time.Time{}

	b.ReportAllocs()
	for b.Loop() {
		if d.betterPathIn(ps, cur, since) != nil {
			b.Fatal("unexpected switch from local path")
		}
	}
}

// A link entry that reaches the hub's own computer (its node reports the local node's machine_uid) is that computer:
// HubOwn, though it is listed under the link entry hub.json names first. A link entry elsewhere is not (#36529).
func TestSummaryHubOwnFollowsTheLocalPath(t *testing.T) {
	d := New(Options{Hub: &fakeHost{}})
	link := newMachine(d, MachineConfig{ID: "box", Kind: "link"})
	local := newMachine(d, MachineConfig{ID: "box-local", Kind: "local"})
	other := newMachine(d, MachineConfig{ID: "mac", Kind: "link"})
	d.addEntry(link)
	d.addEntry(local)
	d.addEntry(other)
	hubOwn := func(id string) (string, bool) {
		s, ok := d.Summary(id)
		if !ok {
			t.Fatalf("no summary for %s", id)
		}
		return s.Kind, s.HubOwn
	}
	// Before any node said which computer it is: only the local entry is the hub's own.
	for id, want := range map[string]bool{"box": false, "box-local": true, "mac": false} {
		if _, got := hubOwn(id); got != want {
			t.Fatalf("before the uids: %s HubOwn %v, want %v", id, got, want)
		}
	}
	d.learnUID(cfgPath(link), "uid-hub")
	d.learnUID(cfgPath(local), "uid-hub")
	d.learnUID(cfgPath(other), "uid-mac")
	for id, want := range map[string]bool{"box": true, "box-local": true, "mac": false} {
		kind, got := hubOwn(id)
		if got != want {
			t.Fatalf("merged: %s (kind %s) HubOwn %v, want %v", id, kind, got, want)
		}
		if id != "mac" && kind != "link" {
			t.Fatalf("merged: %s is listed as kind %q, want the first entry's (link)", id, kind)
		}
	}
	var listed []string
	for _, s := range d.List() {
		listed = append(listed, fmt.Sprintf("%s:%v", s.ID, s.HubOwn))
	}
	if got := strings.Join(listed, ","); got != "box:true,mac:false" {
		t.Fatalf("List: %s", got)
	}
}

// An entry that waits to be confirmed stays a computer of its own whatever uid its node reports, and its card carries
// no uid: merged, its connection would carry a confirmed computer's calls, and the hub lists one card a uid, so the
// apps would have none to confirm it on. It merges once the handover no longer lists it.
func TestFleetRegroupKeepsAPendingEntryApart(t *testing.T) {
	d := New(Options{Hub: &fakeHost{}})
	old := newMachine(d, MachineConfig{ID: "old", Kind: "link"})
	added := newMachine(d, MachineConfig{ID: "added", Kind: "link"})
	d.addEntry(old)
	d.addEntry(added)
	handover := func(pending ...string) {
		d.mu.Lock()
		d.cfg.Pending = pending
		d.mu.Unlock()
		d.fleetRegroup()
	}
	// What the hub is told: each listed machine's uid, and the entries another one absorbed.
	reported := func() string {
		st, cards := d.states(), map[string]string{}
		for _, s := range st.Machines {
			cards[s.Machine.ID] = s.Machine.MachineUID
		}
		return fmt.Sprint(cards, st.Absorbed)
	}
	apart, merged := "map[added: old:shared] map[]", "map[old:shared] map[added:old]"

	handover("added")
	d.learnUID(cfgPath(old), "shared")
	d.learnUID(cfgPath(added), "shared")
	if got := d.machineByID("added"); got != added || reported() != apart || len(d.pathsOf(old)) != 1 {
		t.Fatalf("pending: stands for %q, reported %s, %d paths to the confirmed computer", got.cfg.ID, reported(), len(d.pathsOf(old)))
	}
	handover() // confirmed
	if got := d.machineByID("added"); got != old || reported() != merged || len(d.pathsOf(old)) != 2 {
		t.Fatalf("confirmed: stands for %q, reported %s, %d paths to the computer", got.cfg.ID, reported(), len(d.pathsOf(old)))
	}
	handover("added") // pending after all: the hub could not say at first
	if got := d.machineByID("added"); got != added || reported() != apart || len(d.pathsOf(old)) != 1 {
		t.Fatalf("pending again: stands for %q, reported %s, %d paths to the confirmed computer", got.cfg.ID, reported(), len(d.pathsOf(old)))
	}
}
