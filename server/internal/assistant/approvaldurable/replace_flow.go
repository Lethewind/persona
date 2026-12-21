// Persona: layer application

package approvaldurable

import (
	"fmt"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReplaceClarifiedProposal marks an older clarified proposal superseded by a
// newer one carrying the same replacement token in the same conversation. The
// caller holds the fleet mutex and passes the current card set so the scan stays
// lock-free here (the same locked-map iteration the root used). It returns the
// replaced card, or the in-flight attempt that blocks replacement.
func (f ClarifyFlow) ReplaceClarifiedProposal(cards []ClarifyCard, ix proto.Interaction, replacement string) (ClarifyCard, *ClarifyAttempt) {
	if replacement == "" {
		return nil, nil
	}
	for _, old := range cards {
		a := old.Prepared()
		oldIx := old.IxPtr()
		if a == nil || !a.Clarified || old.Claimed() || a.Terminal ||
			a.Op.Replacement != replacement || oldIx.MachineID != ix.MachineID || oldIx.SessionID != ix.SessionID {
			continue
		}
		if a.Attempt != nil {
			return nil, a.Attempt
		}
		old.SetClaimed(true)
		a.Terminal = true
		a.ReportStatus = "replaced"
		a.FinalStatus = "cancelled"
		a.Outcome = approvalops.Outcome{Text: fmt.Sprintf("Newer approval %s replaced this proposal. Nothing changed; a decision on the fresh card is required.", ix.ID)}
		a.Result = proto.Resolution{Dismiss: true, Reason: "replaced"}
		old.SetResolution(&a.Result)
		if old.Resolved() == nil {
			old.SetResolved(make(chan struct{}))
		}
		a.StopTimersLocked()
		return old, nil
	}
	return nil, nil
}
