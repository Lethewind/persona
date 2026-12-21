// Persona: layer application

package approvaldurable

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// PauseLocked preserves the remaining decision time and publishes the actual
// cumulative-pause deadline. Repeated questions while paused change neither.
// The caller holds the fleet mutex. budget is supplied by the root (its mutable
// test-overridable clarificationPauseBudget).
func (f ClarifyFlow) PauseLocked(p ClarifyPort, card ClarifyCard, budget time.Duration) bool {
	a := card.Prepared()
	expiry, ok := a.PauseLocked(card.IxPtr().ExpiresAt, time.Now(), budget)
	if !ok {
		return false
	}
	card.IxPtr().ExpiresAt = expiry
	f.armPauseBudgetLocked(p, card, budget)
	return true
}

func (f ClarifyFlow) armPauseBudgetLocked(p ClarifyPort, card ClarifyCard, budget time.Duration) {
	card.Prepared().ArmPauseBudgetLocked(budget, func() {
		p.EndPreparedIf(card, "expired", "", "", func(a *Prepared) bool {
			return a.Paused && a.PausedTotal+time.Since(a.PauseStarted) >= budget
		})
	})
}

// ResumeLocked is called when the turn covering every accepted question has
// committed its answer (and every required channel run has finished). A stale
// timer callback cannot resume a new pause. The returned card tells clients the
// resumed decision deadline without another arrival or push. The caller holds
// the fleet mutex.
func (f ClarifyFlow) ResumeLocked(p ClarifyPort, card ClarifyCard) (proto.Interaction, bool) {
	if card.Claimed() || !p.CardCurrent(card) {
		return proto.Interaction{}, false
	}
	deadline, ok := card.Prepared().ResumeLocked(time.Now(), func(gen uint64) {
		f.ExpirePreparedGen(p, card, gen)
	})
	if !ok {
		return proto.Interaction{}, false
	}
	card.IxPtr().ExpiresAt = deadline
	return *card.IxPtr(), true
}
