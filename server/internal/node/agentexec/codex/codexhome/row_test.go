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

func TestUnavailableRowPreservesPersonaProvenanceAndConfirmedPanePlacement(t *testing.T) {
	reqModel := "gemini-4-neon"
	paneIndex := 0
	previous := proto.Session{
		SessionID:        "01a2c6af-2dfa-73b1-8b96-6b700766e7b3",
		Agent:            "codex",
		PaneID:           "w7:p3",
		TabID:            "w7:t3",
		WorkspaceID:      "w7",
		Host:             "herdr",
		SpaceKind:        "herdr",
		SpaceID:          "w7",
		SpaceName:        "dola",
		SpaceIndex:       2,
		SlotID:           "w7:t3",
		SlotIndex:        3,
		SlotName:         "Research task",
		PaneIndex:        &paneIndex,
		StartedByPersona: true,
		LastText:         "summary line",
		PermissionMode:   "plan",
		RequestedModel:   &reqModel,
		Efforts:          []string{"low", "high"},
		ServiceTier:      "priority",
		Status:           proto.StatusDone,
	}
	previous.SetCreationID("todo_eaac6170309dfb5a")
	previous.SetAgentIntroduced(true)

	t.Run("confirmed live herdr pane with app-server owner", func(t *testing.T) {
		row := UnavailableRow(previous, NewRowPorts(
			func(string) (AgentSnapshot, bool) {
				return NewAgentSnapshot("codex", "w7:p3", "w7:t3", "w7", proto.StatusDone), true
			},
			func(string) (OwnerSnapshot, bool) {
				return NewOwnerSnapshot("discovered-1", proto.StatusDone, "", "", "", "", "gemini-4-neon", "high", true, nil, nil), true
			},
			func(string) []wireids.ClientMsgID { return nil },
			func() *proto.SessionCapabilities {
				return &proto.SessionCapabilities{Read: true, Send: true, Terminal: true}
			},
		))
		if !row.StartedByPersona || row.CreationID() != "todo_eaac6170309dfb5a" || !row.AgentIntroduced() {
			t.Fatalf("provenance lost: started=%v creation=%q intro=%v",
				row.StartedByPersona, row.CreationID(), row.AgentIntroduced())
		}
		if row.Host != "herdr" || row.SpaceKind != "herdr" || row.SpaceID != "w7" || row.SpaceName != "dola" ||
			row.SpaceIndex != 2 || row.SlotID != "w7:t3" || row.SlotIndex != 3 || row.SlotName != "Research task" ||
			row.PaneIndex == nil || *row.PaneIndex != 0 {
			t.Fatalf("confirmed herdr placement lost: %+v", row)
		}
		if row.LastText != "summary line" || row.PermissionMode != "plan" || row.RequestedModel == nil || *row.RequestedModel != reqModel ||
			len(row.Efforts) != 2 || row.ServiceTier != "priority" {
			t.Fatalf("display metadata lost: %+v", row)
		}
	})

	t.Run("missing pane drops placement but keeps provenance", func(t *testing.T) {
		row := UnavailableRow(previous, NewRowPorts(
			func(string) (AgentSnapshot, bool) { return AgentSnapshot{}, false },
			func(string) (OwnerSnapshot, bool) { return OwnerSnapshot{}, false },
			func(string) []wireids.ClientMsgID { return nil },
			func() *proto.SessionCapabilities { return &proto.SessionCapabilities{Terminal: true} },
		))
		if !row.StartedByPersona || row.CreationID() != "todo_eaac6170309dfb5a" || !row.IsAgentIntroduced() {
			t.Fatalf("provenance lost when pane gone: started=%v creation=%q intro=%v",
				row.StartedByPersona, row.CreationID(), row.IsAgentIntroduced())
		}
		if row.PaneID != "" || row.Host != "" || row.SpaceID != "" || row.SlotID != "" || row.PaneIndex != nil {
			t.Fatalf("stale pane placement restored when pane gone: %+v", row)
		}
	})
}
