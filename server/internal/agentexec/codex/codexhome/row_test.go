package codexhome

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestUnavailableRowWithBlockedPaneAndServer(t *testing.T) {
	previous := proto.Session{SessionID: "thread", Agent: "codex", SourceKind: "codex_history", PaneID: "w1:p1", Status: proto.StatusBlocked}
	for _, test := range []struct {
		name, pane, status, parent string
		wantTerminal               bool
	}{
		{"same blocked terminal", "w1:p1", proto.StatusBlocked, "", true},
		{"unconfirmed status", "w1:p1", "", "", false},
		{"different terminal", "w2:p1", proto.StatusBlocked, "", false},
		{"child thread", "w1:p1", proto.StatusBlocked, "parent", false},
		{"missing terminal", "", "", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := UnavailableRow(previous, NewRowPorts(func(string) (AgentSnapshot, bool) {
				return NewAgentSnapshot("codex", test.pane, "", "", test.status), test.pane != ""
			}, func(string) (OwnerSnapshot, bool) {
				return NewOwnerSnapshot("server", proto.StatusIdle, test.parent, "", "", "", "", "", false, nil, nil), true
			}, func(string) []wireids.ClientMsgID { return nil }, func() *proto.SessionCapabilities {
				return &proto.SessionCapabilities{Terminal: true, Approve: true, Interrupt: true}
			}))
			if row.Capabilities.Terminal != test.wantTerminal || (row.Status == proto.StatusBlocked) != test.wantTerminal {
				t.Fatalf("terminal=%v status=%q, want blocked terminal=%v", row.Capabilities.Terminal, row.Status, test.wantTerminal)
			}
			if row.SourceInstanceID != "server" || row.Capabilities.Approve || row.Capabilities.Interrupt {
				t.Fatal("a pane cannot grant app-server operation authority")
			}
		})
	}
}
