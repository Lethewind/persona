// Reserved card classification shared by approval admission and mirror identity (#34788, Stage 2 APPR-1).
// These are pure rules over a value interaction; host-specific settings-card prefixes stay in the root
// Service because they name another cluster's card families.
//
//persona:layer application
package approvaldurable

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ReservedCard reports whether ix calls itself one of the hub's own privileged cards: the password card,
// the hand-off card, a command-input card, or an authoritative operation inside the display-copy ID
// namespace. It refuses a node-supplied card that tries to occupy one of those identities.
func ReservedCard(ix proto.Interaction) bool {
	return ix.ToolName == proto.SecretRunTool || ix.ToolName == proto.SecretHandoffTool || ix.ToolName == proto.CommandInputTool ||
		strings.HasPrefix(ix.ID, proto.ApprovalMirrorIDPrefix)
}
