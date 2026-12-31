package node

import (
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyDesktopHubPIDsOf is swapped by unit tests to inject deterministic desktop host PIDs without touching disk.
var agyDesktopHubPIDsOf = readAgyDesktopHubPIDs

func (n *Node) agyDesktopHostPIDs() []int {
	if n == nil || agyDesktopHubPIDsOf == nil {
		return nil
	}
	if n.home == "" && strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")) == "" {
		return nil
	}
	return agyDesktopHubPIDsOf(n.home)
}

func agyDesktopFileOwnedByCurrentUser(info os.FileInfo) bool {
	return agy.DesktopFileOwnedByCurrentUser(info)
}

func readAgyDesktopHubPIDs(home string) []int {
	return agy.ReadDesktopHubPIDs(home, agyDesktopHubAlive)
}

// boundQuietAgyAssistantsIn drops from rows the Antigravity assistant conversations that are quiet (a compaction in
// flight is not: the row shows its status from before it), not kept, and older than offlineWindow or past the newest
// maxAssistantOffline quiet ones; every other row stays, in its order. Uses the list pass's path resolutions and
// guest-directory memo (nil for fresh checks).
func (n *Node) boundQuietAgyAssistantsIn(rows []proto.Session, now time.Time, pass *listRound) []proto.Session {
	kept := n.listPolicy.KeepSnapshot()
	return agy.BoundQuietAssistants(rows, now, agyAgent, offlineWindow, maxAssistantOffline, func(s *proto.Session) bool {
		return !kept[s.SessionID] && n.runtimes.activeCompaction(s.SessionID) == nil && n.runtimeAssistantIn(s.SessionID, pass)
	}, n.agySwarmWorks)
}

// Constructors for the aliased AGY transcript read-model types. The model
// structs keep exported type names but unexported fields, so composite literals
// go through these constructors and the generated setters.
func newAgyStep() *agyStep                 { return agytranscript.NewAgyStep() }
func newAgyToolCall() *agyToolCall         { return agytranscript.NewAgyToolCall() }
func newAgyHistory() *agyHistory           { return agytranscript.NewAgyHistory() }
func newAgyRevision() *agyRevision         { return agytranscript.NewAgyRevision() }
func newAgyMedia() *agyMedia               { return agytranscript.NewAgyMedia() }
func newAgyPreview() *agyPreview           { return agytranscript.NewAgyPreview() }
func newAgyTurnEvidence() *agyTurnEvidence { return agytranscript.NewAgyTurnEvidence() }

// applyAgyActivity puts the newest landed tool call on the row as its activity (#26900).
func (n *Node) applyAgyActivity(s *proto.Session, turn agyTurnEvidence) {
	agytranscript.ApplyActivity(s, turn, n.liveBook.AgyOff())
}

// applyAgyTurnEvidence annotates the engine state for readers. The engine still supplies the control state.
func (n *Node) applyAgyTurnEvidence(s *proto.Session, conversation string, turn agyTurnEvidence) {
	if conversation == "" || n.agyConversation(s.SessionID, s.PaneID) != conversation {
		return
	}
	r := n.panes.View().AgyReport(s.PaneID)
	agytranscript.ApplyTurnEvidence(s, conversation, turn, n.liveBook.AgyOff(), agytranscript.TurnReport{
		Conversation:    r.Conversation(),
		Event:           r.Event(),
		PromptDigest:    r.PromptDigest(),
		InvocationSteps: r.InvocationSteps(),
		Settled:         r.Settled(),
		At:              r.At(),
	})
}
