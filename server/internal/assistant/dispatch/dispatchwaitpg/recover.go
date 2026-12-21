package dispatchwaitpg

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
)

// RecoverAndRelay runs one restart/sweep recovery pass over the durable store and then relays all
// committed outbox wakes to sink. The hub calls this once at startup and from its existing
// supervision/minute tick. The durable hit transition plus the same-transaction outbox row make
// recovery deliver at most one wake per condition; relay is at-least-once and the sink dedupes on
// Wake.EventID.
func RecoverAndRelay(ctx context.Context, svc *dispatchwait.Service, store *Store, sink WakeSink, batch int) (recovered int, delivered int, err error) {
	wakes, rerr := svc.Recover(ctx)
	recovered = len(wakes)
	if rerr != nil {
		return recovered, 0, rerr
	}
	if sink == nil {
		return recovered, 0, nil
	}
	n, derr := store.DeliverPending(ctx, sink, batch)
	return recovered, n, derr
}
