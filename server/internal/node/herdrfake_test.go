//go:build !node_shard || node_host

package node

import (
	"testing"
	"time"
)

// ---- Node adapters ----------------------------------------------------------------------------------------------
//
// The tests drive the node through its request handler (what the hub calls) and see herdr only through the fake.
// Everything below touches node internals; when herdr moves behind a host interface, this block is what changes.

// withSuggestReads shortens when the screen is read for a suggestion after a turn.
func withSuggestReads(t *testing.T, at ...time.Duration) {
	old := suggestReads
	suggestReads = at
	t.Cleanup(func() { suggestReads = old })
}

// rememberStarted is what the hub's state store says after a node restart: Persona started this session.
func rememberStarted(n *Node, id string) { n.state.put(id, sessionState{Launcher: "claude"}) }
