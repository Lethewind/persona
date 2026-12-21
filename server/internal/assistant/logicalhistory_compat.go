package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stage 2 (LOGICAL-1, #34788) name-compatibility surface for the logical core converged into
// internal/assistant/logicalhistory. The root's white-box suite and the not-yet-moved LOGICAL-2 call/switch paths
// keep the old short names; these aliases and forwarders are the single seam the later cut removes. They add no
// behavior: each is one identity alias or one delegation to the component.
type (
	logicalConversationStore   = logicalhistory.LogicalConversationStore
	logicalSwitchStore         = logicalhistory.LogicalSwitchStore
	logicalDeliveryStore       = logicalhistory.LogicalDeliveryStore
	logicalInteractionStore    = logicalhistory.LogicalInteractionStore
	logicalSegmentInputStore   = logicalhistory.LogicalSegmentInputStore
	logicalDevices             = logicalhistory.LogicalDevices
	heldLease                  = logicalhistory.HeldLease
	logicalAuthenticated       = logicalhistory.LogicalAuthenticated
	logicalAuthenticatedKey    = logicalhistory.LogicalAuthenticatedKey
	logicalQueuedReply         = logicalhistory.LogicalQueuedReply
	logicalOwnerActionReply    = logicalhistory.LogicalOwnerActionReply
	directionClearIntent       = logicalhistory.DirectionClearIntent
	directionClearOperation    = logicalhistory.DirectionClearOperation
	directionClearFirstTurnKey = logicalhistory.DirectionClearFirstTurnKey
)

const (
	physicalSessionProbeBudget = logicalhistory.PhysicalSessionProbeBudget
	logicalDeliveredLater      = logicalhistory.LogicalDeliveredLater
	clearNotLoggedIn           = logicalhistory.ClearNotLoggedIn
)

func logicalDeliveryState(row proto.Session) string { return logicalhistory.LogicalDeliveryState(row) }

func (s *Service) logicalChanged() { s.logicalHistory().LogicalChanged() }
