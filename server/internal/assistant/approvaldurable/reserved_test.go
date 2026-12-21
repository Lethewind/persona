package approvaldurable

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReservedCardNamespaceIsReservedForNodes(t *testing.T) {
	// A node-supplied card that copies an authoritative operation's display-copy ID is reserved.
	mirror := proto.Interaction{ID: proto.ApprovalMirrorID("ix_some_other_approval")}
	if !ReservedCard(mirror) {
		t.Fatal("a node-controlled card entered the display-copy ID namespace")
	}

	// The privileged tool names are reserved regardless of the ID.
	for _, tool := range []string{proto.SecretRunTool, proto.SecretHandoffTool, proto.CommandInputTool} {
		if !ReservedCard(proto.Interaction{ToolName: tool, ID: "ix_ordinary"}) {
			t.Fatalf("tool %q must be reserved", tool)
		}
	}

	// An ordinary authoritative card (a Bash write fixture) is not reserved by the universal rule;
	// host-specific settings prefixes are composed by the root caller.
	if ReservedCard(proto.Interaction{ToolName: "Bash", ID: "ix_authoritative"}) {
		t.Fatal("an ordinary authoritative ID was rejected")
	}
}
