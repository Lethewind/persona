//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// A session the node's session host runs is exempt from the Hub update whatever else the node advertises: session_host_v1
// alone is enough, with or without node_update (resident), an edge slot, or node updates switched on. Regression for the
// case where a current node that could not self-update held its long-lived conversations as busy for hours.
func TestUpdateBusySessionHostExemptsWithoutResidency(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	for _, resident := range []bool{false, true} {
		for _, slots := range []bool{false, true} {
			for _, auto := range []bool{false, true} {
				h, m, _, _ := updatingHub(t, p, "release")
				h.cfg.AutoUpdateNodes = auto
				if slots {
					h.slot = &hubedge.Slot{}
				}
				m.mu.Lock()
				m.info.NodeUpdate = resident
				m.info.Protocol = nodeproto.Version
				m.info.Capabilities = []string{nodeproto.SessionHost}
				m.mu.Unlock()
				setSessions(m,
					proto.Session{SessionID: "long-running-task", Status: proto.StatusWorking},
					proto.Session{SessionID: "scheduled-check", Status: proto.StatusIdle, State: proto.StateNeedsYou})
				if busy := h.updateBusy(); len(busy) != 0 {
					t.Fatalf("resident=%v slot=%v auto=%v: session_host_v1 sessions held the update: %+v", resident, slots, auto, busy)
				}
			}
		}
	}
}

// Without a hosting capability, or on a pre-handshake peer, the same sessions still block the update.
func TestUpdateBusySessionHostNeedsHandshake(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, p, "release")
	h.slot = &hubedge.Slot{}
	setSessions(m, proto.Session{SessionID: "long-running-task", Status: proto.StatusWorking})
	m.mu.Lock()
	m.info.NodeUpdate = false // a resident node would take the Hub-only exemption on its own, which is not under test here
	m.info.Protocol = 0
	m.info.Capabilities = []string{nodeproto.SessionHost}
	m.mu.Unlock()
	if len(h.updateBusy()) != 1 {
		t.Fatal("a pre-handshake session_host_v1 peer was trusted")
	}
}

// Each busy item carries a code from the closed set of docs/assistant/manager-handover.md §11.
func TestUpdateBusyItemsCarryClosedCodes(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, p, "release")
	setSessions(m,
		proto.Session{SessionID: "working", Status: proto.StatusWorking, State: proto.StateNeedsYou},
		proto.Session{SessionID: "waiting", Status: proto.StatusIdle, State: proto.StateNeedsYou})
	got := map[string]string{}
	for _, b := range h.updateBusy() {
		got[b.SessionID] = b.Code
	}
	if got["working"] != busyConversationTurn || got["waiting"] != busyConversationNeedsYou || len(got) != 2 {
		t.Fatalf("session codes: %+v", got)
	}
	setSessions(m)
	m.mu.Lock()
	m.snap = &proto.Machine{Deploying: true}
	m.mu.Unlock()
	busy := h.updateBusy()
	if len(busy) != 1 || busy[0].Code != busyMachineRedeploying {
		t.Fatalf("redeploy code: %+v", busy)
	}
	for _, c := range []string{busyConversationTurn, busyConversationNeedsYou, busyMachineRedeploying} {
		if c == "" || c == "other" {
			t.Fatalf("code %q outside the closed set", c)
		}
	}
}

// The wait is capped for automatic updates too: past the ceiling the update gives up this round with the busy notice
// instead of waiting forever. A manual update already did this.
func TestUpdateWaitCeilingAppliesToAutomaticUpdates(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, execs := updatingHub(t, p, "release")
	h.upd.manualIdle, h.upd.idleEvery = 100*time.Millisecond, 10*time.Millisecond
	setSessions(m, proto.Session{SessionID: "forever", Status: proto.StatusWorking})
	ctx := context.Background()
	if _, err := h.upd.check(ctx); err != nil {
		t.Fatal(err)
	}
	go h.upd.install(ctx, true)
	waitFor(t, "automatic update gives up at the ceiling", func() bool {
		v := h.upd.view()
		return v.State == "failed" && v.Error != ""
	})
	if n := len(execs()); n != 0 {
		t.Fatalf("automatic update restarted past the ceiling: %d execs", n)
	}
}
