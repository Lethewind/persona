// Persona: layer application

package approvaldurable

import "github.com/nwverse/persona/server/internal/proto"

// TurnStarted associates the new turn with questions accepted before it
// started. The original approval turn does not count. Verbatim move of the root
// clarificationTurnStarted behind the TurnCardsLocked enumeration seam.
func (f ClarifyFlow) TurnStarted(p ClarifyPort, machine, session string) {
	p.TurnCardsLocked(machine, session, func(card ClarifyCard) {
		a := card.Prepared()
		if a == nil || a.Terminal {
			return
		}
		if a.Attempt != nil && a.Attempt.Sending && a.AnsweredSeq == a.AcceptedSeq {
			a.Attempt.TurnStarted = true
			a.Attempt.TurnEnded = false
		}
		if !a.Clarified || a.AcceptedSeq == a.AnsweredSeq {
			return
		}
		a.TurnActive = true
		a.TurnSeq = a.AcceptedSeq
	})
}

// TurnEndedSync closes the turn and resumes any paused card, returning the
// interactions whose deadline changed so the root can push them.
func (f ClarifyFlow) TurnEndedSync(p ClarifyPort, machine, session string) []proto.Interaction {
	var tells []proto.Interaction
	p.TurnCardsLocked(machine, session, func(card ClarifyCard) {
		a := card.Prepared()
		if a == nil || a.Terminal {
			return
		}
		if a.Attempt != nil && a.Attempt.Sending && a.Attempt.TurnStarted {
			a.Attempt.TurnEnded = true
		}
		if !a.Clarified || !a.TurnActive {
			return
		}
		a.TurnActive = false
		a.AnsweredSeq = max(a.AnsweredSeq, a.TurnSeq)
		if ix, ok := p.ResumePreparedLocked(card); ok {
			tells = append(tells, ix)
		}
	})
	return tells
}

// TurnEnded closes the turn and pushes every resumed card.
func (f ClarifyFlow) TurnEnded(p ClarifyPort, machine, session string) {
	for _, ix := range f.TurnEndedSync(p, machine, session) {
		p.ShowCard(ix)
	}
}
