package channelpace

import (
	"context"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// CatchUpDispatch replays the interactions that arrived while disconnected and
// closes the asks whose cards disappeared. quiet keys are [machine, session]
// pairs for quiet task conversations, whose cards are not posted to channels
// (they ask only in the main conversation). announce and close run the root's
// existing per-occurrence handlers, which own locking and goroutine fan-out.
func CatchUpDispatch(ctx context.Context, missed []proto.Interaction, gone []*channel.Ask, quiet map[[2]string]bool,
	announce func(context.Context, proto.Interaction), close func(proto.Interaction),
) {
	for _, ix := range missed {
		if !quiet[[2]string{ix.MachineID, ix.SessionID}] {
			announce(ctx, ix)
		}
	}
	for _, a := range gone {
		close(proto.Interaction{
			ID: a.ID, MachineID: a.MachineID, SessionID: a.SessionID, Kind: a.Kind, CreatedAt: a.CreatedAt,
		})
	}
}
