package hub

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"
)

func BenchmarkMeshViewRoutes(b *testing.B) {
	for _, size := range []int{8, 128, 512} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			records := make(map[string]*hubRecord, size)
			for i := range size {
				id := strconv.Itoa(i)
				record := &hubRecord{HubID: id}
				for _, offset := range []int{-3, -1, 1, 3} {
					record.Neighbors = append(record.Neighbors, recNeighbor{HubID: strconv.Itoa((i + offset + size) % size), RTTMS: 2})
				}
				records[id] = record
			}
			for b.Loop() {
				if !computeView(records["0"], records).reachable("4") {
					b.Fatal("lost a reachable hub")
				}
			}
		})
	}
}

// Exhaust every simple path on small graphs. A cheap partially measured prefix
// can win after an unknown tail even when it lost to a fully measured prefix (M09).
func TestMeshRoutesAgainstSimplePaths(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 2026))
	for trial := range 96 {
		const size = 5
		records := map[string]*hubRecord{}
		for i := range size {
			id := strconv.Itoa(i)
			records[id] = &hubRecord{HubID: id}
		}
		for i := range size {
			for j := range size {
				if i == j || rng.IntN(4) == 0 {
					continue
				}
				records[strconv.Itoa(i)].Neighbors = append(records[strconv.Itoa(i)].Neighbors, recNeighbor{HubID: strconv.Itoa(j), RTTMS: rng.IntN(4)})
			}
		}
		type path struct {
			hops, sum int
			missing   bool
			next      string
		}
		less := func(a, b path) bool {
			if a.hops != b.hops {
				return a.hops < b.hops
			}
			if a.missing != b.missing {
				return !a.missing
			}
			if a.sum != b.sum {
				return a.sum < b.sum
			}
			return a.next < b.next
		}
		want := make(map[string]path)
		visited := make(map[string]bool)
		var walk func(string, path)
		walk = func(id string, p path) {
			if old, ok := want[id]; !ok || less(p, old) {
				want[id] = p
			}
			visited[id] = true
			defer delete(visited, id)
			for _, n := range records[id].Neighbors {
				if visited[n.HubID] {
					continue
				}
				back, ok := recordLists(records[n.HubID], id)
				if !ok {
					continue
				}
				weight := n.RTTMS + back.RTTMS
				if n.RTTMS > 0 && back.RTTMS > 0 {
					weight /= 2
				}
				step := path{p.hops + 1, p.sum + weight, p.missing || weight == 0, p.next}
				if p.hops == 0 {
					step.next = n.HubID
				}
				walk(n.HubID, step)
			}
		}
		walk("0", path{})
		view := computeView(records["0"], records)
		for id, got := range view.hubs {
			w, ok := want[id]
			rtt := w.sum
			if w.missing {
				rtt = -1
			}
			if got.reachable != ok || ok && (got.hops != w.hops || got.next != w.next || got.rtt != rtt) {
				t.Fatalf("trial %d hub %s: %+v, want %+v reachable %v", trial, id, got, w, ok)
			}
		}
	}
	records := map[string]*hubRecord{"a": {HubID: "a", Neighbors: []recNeighbor{{HubID: "b", RTTMS: math.MaxInt}}}, "b": {HubID: "b", Neighbors: []recNeighbor{{HubID: "a", RTTMS: math.MaxInt}, {HubID: "c", RTTMS: math.MaxInt}}}, "c": {HubID: "c", Neighbors: []recNeighbor{{HubID: "b", RTTMS: math.MaxInt}}}}
	v := computeView(records["a"], records)
	if v.rttTo("b") != math.MaxInt || v.rttTo("c") != math.MaxInt {
		t.Fatal("overflowed a measured RTT")
	}
}

type historySnapshotStore struct {
	*meshStore
	writes int
	fail   bool
}

func (s *historySnapshotStore) UpdatePeerSeen(ctx context.Context, id, name string, eps []string) error {
	s.writes++
	return s.meshStore.UpdatePeerSeen(ctx, id, name, eps)
}
func (s *historySnapshotStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == "mesh.records" && s.fail {
		return errors.New("busy")
	}
	return s.meshStore.PutSetting(ctx, key, value)
}

func TestMeshSeenAndSnapshotRetention(t *testing.T) {
	s := &historySnapshotStore{meshStore: newMeshStore()}
	h := historyHub("self", s)
	p := h.mesh.peers["other"]
	meshNoError(t, s.SavePeer(t.Context(), p))
	for i := range 64 {
		r := &hubRecord{HubID: "other", Name: "office", Rev: int64(i), Neighbors: []recNeighbor{{HubID: "self", RTTMS: 1 + i%3}}, Endpoints: []string{"https://office.example.test"}}
		h.meshRecord(nil, r)
		h.flushPeerSeen(t.Context())
	}
	meshEqual(t, "peer metadata writes", s.writes, 1)
	// R17: a removal survives a failed save and an idle retry. Pairing persists independently.
	h.mesh.records["old"] = &hubRecord{HubID: "old"}
	h.mesh.seenAt["old"] = time.Now().Add(-meshRecordKeep - time.Second)
	h.mesh.seenAt["orphan"] = h.mesh.seenAt["old"]
	s.fail = true
	h.meshPersist(false)
	if !h.mesh.dirty {
		t.Fatal("failed write cleared pending snapshot")
	}
	s.fail = false
	h.meshPersist(false)
	var kept map[string]keptRecord
	ok, err := s.Setting(t.Context(), "mesh.records", &kept)
	if err != nil || !ok || kept["other"].Record == nil || h.mesh.records["old"] != nil || kept["old"].Record != nil || !h.mesh.seenAt["old"].IsZero() || !h.mesh.seenAt["orphan"].IsZero() {
		t.Fatalf("retention after retry: %+v, err %v", kept, err)
	}
	if _, ok := h.pairedWith("other"); !ok {
		t.Fatal("pruning removed pairing")
	}
}
