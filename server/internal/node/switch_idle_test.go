package node

import "testing"

func TestSwitchRejectsMissingAuthorityAndUnlistedRuntime(t *testing.T) {
	n := new(Node)
	if n.verifySwitchIdle(t.Context()) {
		t.Fatal("missing sources declared idle")
	}
	b := &runtimeRegistry{conns: map[int]*runtimeConn{1: {ready: true}}}
	if b.switchPeers() != nil {
		t.Fatal("unlisted runtime declared idle")
	}
	b.conns = nil
	turn := &agyCompanionTurn{inFlight: 1}
	b.agyWork = map[string]*agyCompanionTurn{"conversation": turn}
	if b.switchPeers() != nil {
		t.Fatal("unlisted AGY turn did not block")
	}
	turn.inFlight = 0
	turn.active = true
	if b.switchPeers() != nil {
		t.Fatal("settling AGY turn did not block")
	}
	turn.active = false
	if b.switchPeers() == nil {
		t.Fatal("settled turn still blocking")
	}
}

func TestSwitchIgnoresOnlyQuiescentPackageOnlyConnections(t *testing.T) {
	c := newPipeRuntimeConn(t, nil)
	b := &runtimeRegistry{conns: map[int]*runtimeConn{1: c}}
	c.updateOnly = true
	if p := b.switchPeers(); p == nil || len(p) != 0 {
		t.Fatal("package-only companion required a list")
	}
	c.updateOnly = false
	c.ready, c.sessionsListed = true, true
	if b.switchPeers() != nil {
		t.Fatal("unannounced probe allowed")
	}
	c.hello.Caps.CheckIdle = true
	if p := b.switchPeers(); len(p) != 1 || p[c] != c.peer {
		t.Fatal("ready peer omitted")
	}
}
