//go:build !node_shard || node_session

package node

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestSessionsExistsMatchesFreshRuntimeAndHostAliases(t *testing.T) {
	n := &Node{}
	runtimeRow := proto.Session{SessionID: "runtime-current", SourceKind: "runtime"}
	runtimeRow.SetAliases([]string{"runtime-alias", "shared-fork"})
	hostRow := proto.Session{SessionID: "host-current", PaneID: "host-pane"}
	hostRow.SetAliases([]string{"host-alias", "shared-fork"})
	n.rememberSessionProbeList([]proto.Session{runtimeRow, hostRow}, false)

	for _, id := range []string{"runtime-current", "runtime-alias", "host-current", "host-alias", "shared-fork"} {
		got, err := n.sessionsExists(t.Context(), devicewire.SessionsExistsParams{SessionID: wireID(id)})
		if err != nil || !got.Exists {
			t.Fatalf("sessionsExists(%q) = %+v, %v; want present", id, got, err)
		}
	}
	got, err := n.sessionsExists(t.Context(), devicewire.SessionsExistsParams{SessionID: "gone"})
	if err != nil || got.Exists {
		t.Fatalf("sessionsExists(gone) = %+v, %v; want confirmed absent", got, err)
	}
}

func TestSessionsExistsRegisteredWithoutRebuildingInventory(t *testing.T) {
	n := &Node{}
	row := proto.Session{SessionID: "listed"}
	row.SetAliases([]string{"listed-alias"})
	n.rememberSessionProbeList([]proto.Session{row}, false)
	raw, err := n.handle(t.Context(), devicewire.MethodSessionsExists, json.RawMessage(`{"session_id":"listed-alias"}`))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := raw.(devicewire.SessionsExistsReply)
	if !ok || !got.Exists {
		t.Fatalf("registered sessions.exists response = %#v", raw)
	}
	if !slices.Contains((&Node{}).capabilities(), nodeproto.SessionExists) {
		t.Fatal("node does not announce session_exists_v1")
	}
}

func TestSessionsExistsUnavailableOrCancelledFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		node *Node
		id   string
		ctx  func() context.Context
	}{
		{name: "empty id", node: &Node{}, id: ""},
		{name: "no completed inventory", node: &Node{}, id: "worker"},
		{name: "stale inventory", node: staleSessionProbeNode(), id: "worker"},
		{name: "cancelled", node: freshSessionProbeNode(), id: "worker", ctx: cancelledContext},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.ctx != nil {
				ctx = tc.ctx()
			}
			got, err := tc.node.sessionsExists(ctx, devicewire.SessionsExistsParams{SessionID: wireID(tc.id)})
			if err == nil || got.Exists {
				t.Fatalf("sessionsExists = %+v, %v; want an error and no presence claim", got, err)
			}
		})
	}
}

func freshSessionProbeNode() *Node {
	n := &Node{}
	n.rememberSessionProbeList([]proto.Session{{SessionID: "other"}}, false)
	return n
}

func staleSessionProbeNode() *Node {
	n := freshSessionProbeNode()
	n.mu.Lock()
	n.sessionProbeAt = time.Now().Add(-sessionProbeInventoryMaxAge - time.Second)
	n.mu.Unlock()
	return n
}

func cancelledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func wireID(id string) wireids.SessionID { return wireids.SessionID(id) }

func TestPartialInventoryInvalidatesPresenceUntilNextCompletePublish(t *testing.T) {
	n := &Node{}
	n.eng.botmuxSaid.Store(true)
	id := devicewire.SessionsExistsParams{SessionID: wireID("present")}
	rows := []proto.Session{{SessionID: "present", Status: proto.StatusWorking}}
	n.rememberSessionProbeList(rows, false)
	n.publish(nil, true)
	if _, err := n.sessionsExists(t.Context(), id); err == nil {
		t.Fatal("a timed out scan refreshed the absence cache")
	}
	n.publish(rows, false)
	if got, err := n.sessionsExists(t.Context(), id); err != nil || !got.Exists {
		t.Fatalf("complete recovery not published: %+v %v", got, err)
	}
	n.outsideListGen.Add(1)
	n.publishGen(nil, 0, true)
	if got, err := n.sessionsExists(t.Context(), id); err != nil || !got.Exists {
		t.Fatal("a discarded generation replaced a newer result")
	}
}
