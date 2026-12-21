// Persona: layer application

package approvaldurable

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// WaitPort is the small seam the prepared-card waiter needs beyond ClarifyPort:
// handing the card to the root's pending-book finalizer.
type WaitPort interface {
	ClarifyPort
	FinishPending(card ClarifyCard)
}

// AwaitPrepared releases only the original tool call on clarification. Final
// resolution, expiry and replacement still finish the interaction normally.
// Every waiter listens to the broadcast, never the one-shot p.done: a snapshot
// waiter cannot steal the original caller's terminal result. An auxiliary
// snapshot waiter's cancellation detaches only that waiter; the original
// caller owns the prepared operation's cancellation lifecycle.
//
// It is a verbatim move of the root awaitPrepared behind WaitPort.
func (f ResolveFlow) AwaitPrepared(p WaitPort, ctx context.Context, card ClarifyCard, auxiliary bool) (proto.Resolution, error) {
	p.FleetLock()
	if card.Resolved() == nil {
		card.SetResolved(make(chan struct{}))
	}
	resolved := card.Resolved()
	p.FleetUnlock()
	terminal := func() (proto.Resolution, error) {
		p.FleetLock()
		r := card.Prepared().Result
		p.FleetUnlock()
		p.FinishPending(card)
		return r, nil
	}
	// Prefer an already published terminal result over a clarification release
	// left closed by an earlier question (a snapshot can attach after both).
	select {
	case <-resolved:
		return terminal()
	default:
	}
	select {
	case <-resolved:
		return terminal()
	case <-card.Prepared().Release:
		select {
		case <-resolved:
			return terminal()
		default:
		}
		return proto.Resolution{}, ErrApprovalClarifying
	case <-ctx.Done():
		p.FleetLock()
		a := card.Prepared()
		ix := *card.IxPtr()
		settled := card.Claimed() || a.Terminal
		orphaned := false
		if !settled && !auxiliary && ix.Resumable && a.Durable == nil && p.CardCurrent(card) {
			orphaned = p.OrphanLocked(card)
		}
		p.FleetUnlock()
		if settled {
			// A final claim made concurrently with the disconnect wins, exactly as
			// in the ordinary waiter. Wait for its outcome rather than orphaning a
			// card that has already finished.
			<-resolved
			return terminal()
		}
		if auxiliary {
			// The snapshot stopped asking for this card. Its auxiliary waiter
			// leaves, but the original operation and owner card remain pending.
			return proto.Resolution{Dismiss: true}, nil
		}
		if orphaned {
			// Match the ordinary hook waiter: a transient disconnect does not
			// cancel a resumable card while its reconnect grace is running.
			return proto.Resolution{Dismiss: true}, nil
		}
		p.EndPreparedIf(card, "cancelled", "caller_gone", "The approval was cancelled before the owner answered; nothing changed.", nil)
		return proto.Resolution{}, ctx.Err()
	}
}
