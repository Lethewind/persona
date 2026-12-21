package federation

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestEvaluateDRFenceMatrix(t *testing.T) {
	const (
		self = "hub-primary"
		peer = "hub-member"
		inst = "inst-old-aaa"
	)
	cur := Group{Center: self, Term: 5}

	cases := []struct {
		name           string
		cur            Group
		selfFenced     bool
		proposalCenter string
		proposalTerm   int64
		proposalInst   string
		wantAction     DRFenceAction
		wantReason     string
	}{
		{
			name:           "same_hub_higher_term_different_instance_self_fences",
			cur:            cur,
			proposalCenter: self,
			proposalTerm:   105,
			proposalInst:   "inst-new-bbb",
			wantAction:     DRFenceSelfFence,
			wantReason:     "observed_higher_term_different_instance_same_hub_id",
		},
		{
			name:           "same_hub_higher_term_same_instance_adopts_on_pairing_or_set_center",
			cur:            Group{Center: self, Term: 0},
			proposalCenter: self,
			proposalTerm:   1,
			proposalInst:   inst,
			wantAction:     DRFenceAdopt,
			wantReason:     "observed_higher_term_same_instance",
		},
		{
			name:           "same_hub_remote_set_center_from_member_role_adopts",
			cur:            Group{Center: peer, Term: 2},
			proposalCenter: self,
			proposalTerm:   3,
			proposalInst:   inst,
			wantAction:     DRFenceAdopt,
			wantReason:     "observed_higher_term_same_instance",
		},
		{
			name:           "n_minus_1_fresh_pairing_plus_one_never_false_fences",
			cur:            Group{Center: self, Term: 0},
			proposalCenter: self,
			proposalTerm:   1,
			proposalInst:   "",
			wantAction:     DRFenceAdopt,
			wantReason:     "observed_higher_term_n_minus_1_peer",
		},
		{
			name:           "n_minus_1_remote_set_center_while_member_never_false_fences",
			cur:            Group{Center: peer, Term: 2},
			proposalCenter: self,
			proposalTerm:   105,
			proposalInst:   "",
			wantAction:     DRFenceAdopt,
			wantReason:     "observed_higher_term_n_minus_1_peer",
		},
		{
			name:           "n_minus_1_dr_epoch_jump_plus_100_self_fences",
			cur:            cur,
			proposalCenter: self,
			proposalTerm:   cur.Term + db.DRPromoteEpochBump,
			proposalInst:   "",
			wantAction:     DRFenceSelfFence,
			wantReason:     "observed_dr_epoch_jump_same_hub_id",
		},
		{
			name:           "same_hub_same_term_different_instance_self_fences",
			cur:            cur,
			proposalCenter: self,
			proposalTerm:   5,
			proposalInst:   "inst-new-bbb",
			wantAction:     DRFenceSelfFence,
			wantReason:     "observed_different_instance_same_hub_id",
		},
		{
			name:           "same_hub_same_term_same_instance_ignored",
			cur:            cur,
			proposalCenter: self,
			proposalTerm:   5,
			proposalInst:   inst,
			wantAction:     DRFenceIgnore,
		},
		{
			name:           "same_hub_same_term_n_minus_1_empty_instance_ignored",
			cur:            cur,
			proposalCenter: self,
			proposalTerm:   5,
			proposalInst:   "",
			wantAction:     DRFenceIgnore,
		},
		{
			name:           "same_hub_lower_term_lagging_stale_primary_ignored",
			cur:            Group{Center: self, Term: 105},
			proposalCenter: self,
			proposalTerm:   5,
			proposalInst:   "inst-old-stale",
			wantAction:     DRFenceIgnore,
		},
		{
			name:           "n_minus_1_empty_center_ignored",
			cur:            cur,
			proposalCenter: "",
			proposalTerm:   0,
			proposalInst:   "",
			wantAction:     DRFenceIgnore,
		},
		{
			name:           "different_hub_higher_term_demotes_cleanly",
			cur:            cur,
			proposalCenter: peer,
			proposalTerm:   6,
			proposalInst:   "inst-member",
			wantAction:     DRFenceDemote,
			wantReason:     "observed_newer_other_center",
		},
		{
			name:           "different_hub_tie_smaller_id_demotes_cleanly",
			cur:            cur,
			proposalCenter: "hub-aaa",
			proposalTerm:   5,
			wantAction:     DRFenceDemote,
			wantReason:     "observed_newer_other_center",
		},
		{
			name:           "different_hub_tie_larger_id_ignored",
			cur:            cur,
			proposalCenter: "hub-zzz",
			proposalTerm:   5,
			wantAction:     DRFenceIgnore,
		},
		{
			name:           "already_self_fenced_stays_fenced",
			cur:            cur,
			selfFenced:     true,
			proposalCenter: peer,
			proposalTerm:   999,
			wantAction:     DRFenceIgnore,
			wantReason:     "already_self_fenced",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateDRFence(self, inst, tc.cur, tc.selfFenced, peer, tc.proposalCenter, tc.proposalTerm, tc.proposalInst)
			if got.Action() != tc.wantAction {
				t.Fatalf("action=%s, want %s (reason=%q)", got.Action(), tc.wantAction, got.Reason())
			}
			if tc.wantReason != "" && got.Reason() != tc.wantReason {
				t.Fatalf("reason=%q, want %q", got.Reason(), tc.wantReason)
			}
			if tc.wantAction == DRFenceSelfFence {
				if got.LocalTerm() != tc.cur.Term || got.ObservedTerm() != tc.proposalTerm || got.ObservedFrom() != peer {
					t.Fatalf("unexpected fence metadata: local=%d observed=%d from=%q", got.LocalTerm(), got.ObservedTerm(), got.ObservedFrom())
				}
			}
		})
	}
}

func TestEvaluateDRRecordFence(t *testing.T) {
	const (
		self = "hub-primary"
		inst = "inst-old"
	)
	cur := Group{Center: self, Term: 5}

	// Relayed record for selfHubID from a DR-promoted primary (different instance, same term).
	if got := EvaluateDRRecordFence(self, inst, cur, false, "hub-member", &Record{
		HubID: self, Center: self, Term: 5, Instance: "inst-new",
	}); got.Action() != DRFenceSelfFence {
		t.Fatalf("relayed self record with different instance: got %s, want self_fence", got.Action())
	}

	// Relayed N-1 record authored by another incarnation of selfHubID at higher term (+1): MUST self-fence.
	if got := EvaluateDRRecordFence(self, inst, cur, false, "hub-member", &Record{
		HubID: self, Center: self, Term: 6, Instance: "",
	}); got.Action() != DRFenceSelfFence {
		t.Fatalf("relayed N-1 self record with higher term: got %s, want self_fence", got.Action())
	}

	// Relayed record for selfHubID with higher term & distinct instance.
	if got := EvaluateDRRecordFence(self, inst, cur, false, "hub-member", &Record{
		HubID: self, Center: self, Term: 105, Instance: "inst-new",
	}); got.Action() != DRFenceSelfFence {
		t.Fatalf("relayed self record with higher term: got %s, want self_fence", got.Action())
	}

	// Member's own record carries member's own Instance (distinct from center's) at the same term: MUST NOT false-positive.
	if got := EvaluateDRRecordFence(self, inst, cur, false, "hub-member", &Record{
		HubID: "hub-member", Center: self, Term: 5, Instance: "inst-member-xyz", CenterInstance: inst,
	}); got.Action() != DRFenceIgnore {
		t.Fatalf("healthy member record must not trigger self-fence, got %s", got.Action())
	}

	// Member's own record reporting remote setCenter(self) with matching CenterInstance: adopts cleanly.
	if got := EvaluateDRRecordFence(self, inst, Group{Center: "hub-member", Term: 5}, false, "hub-member", &Record{
		HubID: "hub-member", Center: self, Term: 6, Instance: "inst-member-xyz", CenterInstance: inst,
	}); got.Action() != DRFenceAdopt {
		t.Fatalf("remote setCenter(self) with matching CenterInstance: got %s, want adopt", got.Action())
	}

	// Member's own record reporting self as center with distinct CenterInstance (DR-promoted clone): MUST self-fence.
	if got := EvaluateDRRecordFence(self, inst, cur, false, "hub-member", &Record{
		HubID: "hub-member", Center: self, Term: 105, Instance: "inst-member-xyz", CenterInstance: "inst-new",
	}); got.Action() != DRFenceSelfFence {
		t.Fatalf("member record reporting higher term for self: got %s, want self_fence", got.Action())
	}
}

type drFenceTestHost struct {
	Host
	selfID         string
	selfInstance   string
	group          Group
	selfFenced     bool
	fencedObserved int64
	fencedFrom     string
	fencedReason   string
}

func (h *drFenceTestHost) HubID() string                        { return h.selfID }
func (h *drFenceTestHost) HubName() string                      { return "Primary" }
func (h *drFenceTestHost) Version() string                      { return "test" }
func (h *drFenceTestHost) Group() Group                         { return h.group }
func (h *drFenceTestHost) DRSelfFenced() bool                   { return h.selfFenced }
func (h *drFenceTestHost) DRCenterInstance() string             { return h.selfInstance }
func (h *drFenceTestHost) RememberDRCenterInstance(_, _ string) {}
func (h *drFenceTestHost) CheckDRPeerHello(peerHubID string, hello Hello) error {
	res := EvaluateDRFence(h.selfID, h.selfInstance, h.group, h.selfFenced, peerHubID, string(hello.Center), hello.Term, hello.Instance)
	if res.Action() == DRFenceSelfFence {
		h.selfFenced = true
		h.fencedObserved = res.ObservedTerm()
		h.fencedFrom = res.ObservedFrom()
		h.fencedReason = res.Reason()
		return ErrDRSelfFenced
	}
	return nil
}
func (h *drFenceTestHost) ApplyDRPeerHello(_ *Link) error { return nil }

func TestPeerHelloFirstFrameTriggersSelfFence(t *testing.T) {
	var epoch int64 = 1
	host := &drFenceTestHost{
		selfID:       "hub-primary",
		selfInstance: "inst-old",
		group:        Group{Center: "hub-primary", Term: 3},
	}
	p := NewPeer(host, &Mesh{Mu: new(sync.Mutex), Epoch: &epoch}, nil, nil)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	l := &Link{HubID: "hub-member", Ctx: ctx, Cancel: cancel}

	// 1. N-1 peer hello (no center/term/instance) succeeds and returns local hello carrying Center/Term/Instance.
	nMinus1, _ := json.Marshal(Hello{HubID: wireids.HubID("hub-member"), Name: "Member", Epoch: 1})
	reply, err := p.PeerRequest(t.Context(), l, PeerMethodHello, nMinus1)
	if err != nil {
		t.Fatalf("N-1 peerHello failed: %v", err)
	}
	gotHello, ok := reply.(Hello)
	if !ok || string(gotHello.Center) != "hub-primary" || gotHello.Term != 3 || gotHello.Instance != "inst-old" {
		t.Fatalf("unexpected local peerHello reply: %+v", reply)
	}
	if host.selfFenced {
		t.Fatal("N-1 peerHello must not self-fence")
	}

	// 2. Peer hello advertising same hub_id with higher term immediately self-fences on the first frame.
	higherTerm, _ := json.Marshal(Hello{
		HubID: wireids.HubID("hub-member"), Name: "Member", Epoch: 2,
		Center: wireids.HubID("hub-primary"), Term: 103, Instance: "inst-new",
	})
	_, err = p.PeerRequest(t.Context(), l, PeerMethodHello, higherTerm)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeDRSelfFenced {
		t.Fatalf("expected rpc error %s, got %v", assistantwire.CodeDRSelfFenced, err)
	}
	if !host.selfFenced || host.fencedObserved != 103 || host.fencedFrom != "hub-member" {
		t.Fatalf("stale primary did not self-fence properly: fenced=%t observed=%d from=%q", host.selfFenced, host.fencedObserved, host.fencedFrom)
	}
	if host.group.Term != 3 {
		t.Fatalf("stale primary must never bump its local term; got %d, want 3", host.group.Term)
	}
}

func TestFencePeerLinksClosesLinksAndCancelsDialers(t *testing.T) {
	running := true
	linkCtx, linkCancel := context.WithCancelCause(t.Context())
	defer linkCancel(nil)
	dialCtx, dialCancel := context.WithCancel(t.Context())
	defer dialCancel()

	links := map[string]*Link{"hub-peer": {HubID: "hub-peer", Ctx: linkCtx, Cancel: linkCancel}}
	dialers := map[string]*Dialer{"hub-peer": {credential: "cred-1", cancel: dialCancel, Done: make(chan struct{})}}
	peers := map[string]db.Peer{"hub-peer": {HubID: "hub-peer", CredentialID: "cred-1"}}
	host := &drFenceTestHost{selfID: "hub-primary", selfInstance: "inst-old", selfFenced: true}
	p := NewPeer(host, &Mesh{
		Mu:      new(sync.Mutex),
		Running: &running,
		Links:   &links,
		Dialers: &dialers,
		Peers:   &peers,
	}, nil, nil)

	p.FencePeerLinks()
	if len(links) != 0 || len(dialers) != 0 {
		t.Fatalf("FencePeerLinks must clear live links and dialers: links=%d dialers=%d", len(links), len(dialers))
	}
	if len(peers) != 1 {
		t.Fatalf("FencePeerLinks must retain configured peers for post-unquarantine recovery, got %d", len(peers))
	}
	if linkCtx.Err() == nil || dialCtx.Err() == nil {
		t.Fatalf("FencePeerLinks must cancel both link and dialer contexts: link=%v dial=%v", linkCtx.Err(), dialCtx.Err())
	}

	// While self-fenced, startPairedDialer, ResumePeerDialers, and RegisterLink all reject under ms.Mu.
	ctx := t.Context()
	p.Mesh.Ctx = &ctx
	committed := map[string]string{"hub-peer": "cred-1"}
	p.Mesh.CommittedPeers = &committed
	p.StartPairedDialer(peers["hub-peer"])
	p.ResumePeerDialers()
	if len(dialers) != 0 {
		t.Fatalf("dialers must not start while self-fenced, got %d", len(dialers))
	}
	if err := p.RegisterLink(&Link{HubID: "hub-peer", Credential: "cred-1"}); !errors.Is(err, ErrDRSelfFenced) {
		t.Fatalf("RegisterLink while self-fenced: got %v, want ErrDRSelfFenced", err)
	}
	if len(links) != 0 {
		t.Fatalf("RegisterLink must not install link while self-fenced, got %d", len(links))
	}
}
