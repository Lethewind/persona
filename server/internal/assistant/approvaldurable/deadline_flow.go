// Persona: layer application

package approvaldurable

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// NudgeDeadline returns the live effective deadline for a card the Lark sweep is
// about to nudge. A question pauses that deadline; completed pauses have already
// moved the published deadline by their cumulative duration. Reading the
// prepared interaction here also follows an implementation that extends its
// window. Verbatim move of the root approvalNudgeDeadline.
func (f ClarifyFlow) NudgeDeadline(p ClarifyPort, ix proto.Interaction) (time.Time, bool) {
	p.FleetLock()
	defer p.FleetUnlock()
	card := p.CardByID(ix.ID)
	if card == nil {
		// The hub lookup immediately before this check is authoritative for an
		// ordinary interaction that has no process-local prepared approval.
		return ix.ExpiresAt, true
	}
	if card.Claimed() || card.Resolution() != nil {
		return time.Time{}, false
	}
	a := card.Prepared()
	if a == nil {
		return card.IxPtr().ExpiresAt, true
	}
	if a.Terminal || a.Paused {
		return time.Time{}, false
	}
	return card.IxPtr().ExpiresAt, true
}

// ChannelEnded resumes expiry after this Lark answer has either been delivered
// or its failure has been reported. Other overlapping answers keep their own
// entries and continue to hold the pause. Verbatim move of the root
// clarificationChannelEnded.
func (f ClarifyFlow) ChannelEnded(p ClarifyPort, id, runID string) {
	p.FleetLock()
	card := p.CardByID(id)
	if card == nil || card.Prepared() == nil {
		p.FleetUnlock()
		return
	}
	delete(card.Prepared().ChannelRuns, runID)
	ix, tell := p.ResumePreparedLocked(card)
	p.FleetUnlock()
	if tell {
		p.ShowCard(ix)
	}
}
