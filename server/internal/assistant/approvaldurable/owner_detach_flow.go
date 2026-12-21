// Persona: layer application

package approvaldurable

// ownerDetachCandidate is one unanswered Detachable card collected for an
// owner-message detach scan. The exported alias follows the application record
// convention (no exported struct with exported fields).
type ownerDetachCandidate struct {
	card      ClarifyCard
	machineID string
	gen       uint64
}

// OwnerDetachCandidate is the root-facing alias of ownerDetachCandidate.
type OwnerDetachCandidate = ownerDetachCandidate

// DetachPendingOnOwnerMessage moves any unanswered Detachable approval card for
// (machine, session) out of its initial synchronous wait into the retained
// waiting window so the blocked tool call releases the turn promptly for the
// owner's new message. The card stays pending in the UI and is never cancelled;
// non-detachable cards and scheduled conversations are untouched. Runs
// asynchronously so owner sends never block or fail on storage.
//
// Verbatim move of the root detachPendingApprovalsOnOwnerMessage behind the
// SessionCardsLocked/SameMachine seams.
func (f ClarifyFlow) DetachPendingOnOwnerMessage(p ClarifyPort, machine, session string) {
	if machine == "" || session == "" {
		return
	}
	var candidates []OwnerDetachCandidate
	p.SessionCardsLocked(session, func(card ClarifyCard) {
		a := card.Prepared()
		if a == nil {
			return
		}
		ix := card.IxPtr()
		if !ix.Detachable {
			return
		}
		if a.Terminal || card.Claimed() || a.Clarified || a.Paused || card.Orphaned() || a.Caller.Err() != nil {
			return
		}
		candidates = append(candidates, OwnerDetachCandidate{card: card, machineID: ix.MachineID, gen: a.DecisionGen})
	})
	if len(candidates) == 0 {
		return
	}
	var ready []OwnerDetachCandidate
	for _, c := range candidates {
		if c.machineID != machine && !p.SameMachine(c.machineID, machine) {
			continue
		}
		if c.gen == 0 {
			// Registration (record/announce) has not reached startPreparedTimer yet.
			// Re-check under fleet.mu so startPreparedTimer detaches once recorded.
			p.FleetLock()
			a := c.card.Prepared()
			live := a != nil && p.CardCurrent(c.card) && !a.Terminal && !c.card.Claimed() &&
				!a.Clarified && !a.Paused && !c.card.Orphaned() && a.Caller.Err() == nil
			if live {
				if a.DecisionGen == 0 {
					a.OwnerSpoke = true
				} else {
					c.gen = a.DecisionGen
					ready = append(ready, c)
				}
			}
			p.FleetUnlock()
			continue
		}
		ready = append(ready, c)
	}
	if len(ready) == 0 {
		return
	}
	for _, c := range ready {
		go f.DetachPreparedGen(p, c.card, c.gen, false)
	}
}
