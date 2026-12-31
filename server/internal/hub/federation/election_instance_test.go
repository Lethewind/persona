package federation

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

const promotedTerm = 1 + db.DRPromoteEpochBump

func newDRElectionPeer(id, inst string, st *recordingElectionStore, rs RecordStore) (*Peer, *boundaryDRHost) {
	h := newBoundaryDRHost(id, inst, st, rs)
	return NewPeer(h, &TunnelState{}, nil, h), h
}

func linkDRElectionPeer(t *testing.T, p *Peer, other string) *Link {
	t.Helper()
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(nil) })
	l := &Link{H: p, HubID: other, Credential: "cred", Ctx: ctx, Cancel: cancel, Out: make(chan peerOut, 64)}
	p.SetPeerAndLink(db.Peer{HubID: other, Name: other, CredentialID: "cred"}, l)
	p.SetCommittedPeers(map[string]string{other: "cred"})
	return l
}

// replacedCenter is the record a member keeps of hub-c from before its DR promotion.
func replacedCenter() *Record {
	return &Record{HubID: "hub-c", Name: "C", Center: "hub-c", Term: 1, Instance: "inst-old", CenterInstance: "inst-old", Epoch: 1, Rev: 1}
}

// memberOf is hub-a, linked to hub-c and still holding its replaced record.
func memberOf(t *testing.T) (*Peer, *Link) {
	t.Helper()
	p, _ := newDRElectionPeer("hub-a", "inst-a", newRecordingElectionStore(), newStateOwnerRecordStore())
	p.StartState(t.Context())
	p.SetGroupState(Group{Center: "hub-c", Term: 1})
	l := linkDRElectionPeer(t, p, "hub-c")
	p.MeshRecord(nil, replacedCenter())
	sent(l) // that record, passed on
	return p, l
}

// adoptPromoted takes the promoted center's hello, which comes before any of its records.
func adoptPromoted(t *testing.T, p *Peer, l *Link) {
	t.Helper()
	l.Info = Hello{HubID: wireids.HubID("hub-c"), Center: wireids.HubID("hub-c"), Term: promotedTerm, Instance: "inst-new"}
	if err := p.ApplyDRPeerHello(l); err != nil {
		t.Fatal(err)
	}
}

func sent(l *Link) []*Record {
	var out []*Record
	for {
		select {
		case rec := <-l.Out:
			out = append(out, rec)
		default:
			return out
		}
	}
}

func deliver(t *testing.T, recs []*Record, p *Peer, l *Link) {
	t.Helper()
	for _, rec := range recs {
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		p.ReceivePeerRecord(l, raw)
	}
}

func TestPromotedCenterIsNotFencedByAMemberThatAdoptsIt(t *testing.T) {
	member, toCenter := memberOf(t)
	adoptPromoted(t, member, toCenter)
	if g := member.Group(); g.Center != "hub-c" || g.Term != promotedTerm {
		t.Fatalf("the member did not adopt the promoted center: %+v", g)
	}
	recs := sent(toCenter)
	if len(recs) == 0 {
		t.Fatal("the member published nothing after the election")
	}

	promoted, host := newDRElectionPeer("hub-c", "inst-new", newRecordingElectionStore(), newStateOwnerRecordStore())
	promoted.StartState(t.Context())
	promoted.SetGroupState(Group{Center: "hub-c", Term: promotedTerm})
	deliver(t, recs, promoted, linkDRElectionPeer(t, promoted, "hub-a"))
	if host.fenced.Load() {
		t.Fatalf("the promoted center fenced itself on the record of a member that had just adopted it: %+v", recs[len(recs)-1])
	}

	// The hub it replaced, back from the dead, still does.
	replaced, host := newDRElectionPeer("hub-c", "inst-old", newRecordingElectionStore(), newStateOwnerRecordStore())
	replaced.StartState(t.Context())
	replaced.SetGroupState(Group{Center: "hub-c", Term: 1})
	deliver(t, recs, replaced, linkDRElectionPeer(t, replaced, "hub-a"))
	if !host.fenced.Load() {
		t.Fatal("the replaced center did not fence itself on the record of a member of the promoted one")
	}
}

// The election is stored at once and the records at most once a minute: a member that stops in between comes back with
// the new term and the record of the replaced hub.
func TestAMemberRestartedAfterAdoptingAPromotedCenterDoesNotFenceIt(t *testing.T) {
	st, rs := newRecordingElectionStore(), newStateOwnerRecordStore()
	st.group = Group{Center: "hub-c", Term: 1}
	st.peers["hub-c"] = db.Peer{HubID: "hub-c", Name: "hub-c", CredentialID: "cred"}
	kept := map[string]KeptRecord{"hub-c": {Record: replacedCenter(), Seen: time.Now()}}
	if err := rs.PutSetting(t.Context(), "mesh.records", kept); err != nil {
		t.Fatal(err)
	}
	start := func() *Peer {
		p, _ := newDRElectionPeer("hub-a", "inst-a", st, rs)
		p.StartState(t.Context())
		p.Bootstrap(t.Context())
		return p
	}
	first := start()
	adoptPromoted(t, first, linkDRElectionPeer(t, first, "hub-c"))

	hello := start().peerHello()
	if hello.Center != wireids.HubID("hub-c") || hello.Term != promotedTerm {
		t.Fatalf("the election was not kept: %+v", hello)
	}
	if res := onPromoted(hello); res.Action() == DRFenceSelfFence {
		t.Fatalf("the hello of a restarted member (instance %q) fences the promoted center: %s", hello.Instance, res.Reason())
	}
}

// onPromoted is what the promoted center decides on a member's hello.
func onPromoted(hello Hello) DRFenceResult {
	return EvaluateDRFence("hub-c", "inst-new", Group{Center: "hub-c", Term: promotedTerm}, false, "hub-a",
		string(hello.Center), hello.Term, hello.Instance)
}

func TestAMemberNamesTheInstanceOfTheCenterItFollows(t *testing.T) {
	promoted := func() *Record {
		return &Record{HubID: "hub-c", Name: "C", Center: "hub-c", Term: promotedTerm, Instance: "inst-new", CenterInstance: "inst-new", Epoch: 9, Rev: 1}
	}
	for _, tc := range []struct {
		name string
		do   func(t *testing.T, p *Peer, l *Link)
		term int64
		want string
	}{
		{"before any promotion", func(*testing.T, *Peer, *Link) {}, 1, "inst-old"},
		{"after an ordinary election", func(_ *testing.T, p *Peer, l *Link) {
			p.AdoptPeerGroupInstance(l, Group{Center: "hub-c", Term: 2}, "inst-old", "peer hello")
		}, 2, "inst-old"},
		{"promoted, its record not here yet", func(t *testing.T, p *Peer, l *Link) { adoptPromoted(t, p, l) }, promotedTerm, ""},
		{"promoted from a backup that missed elections", func(t *testing.T, p *Peer, l *Link) {
			p.AdoptPeerGroupInstance(l, Group{Center: "hub-c", Term: 5}, "inst-old", "peer hello")
			rec := replacedCenter()
			rec.Term, rec.Rev = 5, 2
			p.MeshRecord(l, rec)
			adoptPromoted(t, p, l)
		}, promotedTerm, ""},
		{"paired with the promoted center again", func(t *testing.T, p *Peer, _ *Link) {
			p.rememberDRCenterInstance("hub-c", "inst-new")
			if err := p.SavePeer(t.Context(), db.Peer{HubID: "hub-c", Name: "C", CredentialID: "cred2"}, Group{Center: "hub-c", Term: promotedTerm}); err != nil {
				t.Fatal(err)
			}
		}, promotedTerm + 1, ""},
		{"a late record of the replaced center", func(t *testing.T, p *Peer, l *Link) {
			adoptPromoted(t, p, l)
			rec := replacedCenter()
			rec.Rev = 7
			p.MeshRecord(nil, rec)
		}, promotedTerm, ""},
		{"promoted, its record here", func(t *testing.T, p *Peer, l *Link) {
			adoptPromoted(t, p, l)
			p.MeshRecord(l, promoted())
		}, promotedTerm, "inst-new"},
		// Then the replaced hub is the one to fence itself.
		{"the replaced center back with a higher term", func(t *testing.T, p *Peer, l *Link) {
			adoptPromoted(t, p, l)
			p.MeshRecord(l, promoted())
			p.rememberDRCenterInstance("hub-c", "inst-old")
			p.AdoptPeerGroupInstance(l, Group{Center: "hub-c", Term: promotedTerm + 2}, "inst-old", "peer hello")
		}, promotedTerm + 2, "inst-new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member, toCenter := memberOf(t)
			tc.do(t, member, toCenter)
			sent(toCenter)
			hello, info := member.peerHello(), member.selfPeerInfo()
			if hello.Term != tc.term || hello.Instance != tc.want {
				t.Errorf("hello: term %d, instance %q, want %d, %q", hello.Term, hello.Instance, tc.term, tc.want)
			}
			if info.Term != tc.term || info.Instance != tc.want {
				t.Errorf("pairing: term %d, instance %q, want %d, %q", info.Term, info.Instance, tc.term, tc.want)
			}
			member.MeshPublish(true)
			if rec := member.RecordOf("hub-a"); rec.Term != tc.term || rec.CenterInstance != tc.want {
				t.Errorf("record: term %d, instance %q, want %d, %q", rec.Term, rec.CenterInstance, tc.term, tc.want)
			}
			if res := onPromoted(hello); tc.term >= promotedTerm && res.Action() == DRFenceSelfFence {
				t.Errorf("the promoted center fences itself: %s", res.Reason())
			}
		})
	}
}

// A record is built from several reads, and an election may come between them.
func TestARecordBuiltAcrossAnElectionDoesNotNameTheReplacedCenter(t *testing.T) {
	member, toCenter := memberOf(t)
	adopted := false
	member.MeshPublishRecord(true, func() *Record {
		rec := &Record{HubID: "hub-a", CenterInstance: member.DRCenterInstance()}
		if !adopted {
			adopted = true
			adoptPromoted(t, member, toCenter)
		}
		rec.Neighbors, rec.Center, rec.Term = member.RecordHeader()
		return rec
	})
	recs := sent(toCenter)
	if len(recs) == 0 {
		t.Fatal("nothing was published")
	}
	for _, rec := range recs {
		if rec.Term != promotedTerm || rec.CenterInstance != "" {
			t.Errorf("sent term %d, instance %q, want the new term and no instance", rec.Term, rec.CenterInstance)
		}
	}
}
