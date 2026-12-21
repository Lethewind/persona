package channelpace

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// Foldable reports whether earlier run o may be folded into the incoming run
// r: one answer covers both only when both go to the same place, neither is
// answering/recalled/receipt-pending, they share a reply destination, neither
// is a clarify exchange, and neither is a /read answered under its own
// message alone.
func Foldable(r, o *channel.Run, answering map[string]bool) bool {
	return o.Channel == r.Channel && o.MachineID == r.MachineID && o.SessionID == r.SessionID &&
		!answering[o.ID] && !o.Recalled && !o.ReceiptPending &&
		r.SharesReplyDestination(o) && o.Ext["clarify"] == "" && r.Ext["clarify"] == "" &&
		o.Ext[assistantwire.FeishuReadChatKey] == "" && r.Ext[assistantwire.FeishuReadChatKey] == ""
}

// FoldRuns stages r into runs, folding every eligible earlier run into r via
// channel.Run.Fold. It returns the retained runs (r appended last) and the
// folded runs, without touching live watcher state.
func FoldRuns(r *channel.Run, runs []*channel.Run, answering map[string]bool) (keep []*channel.Run, folded []*channel.Run) {
	keep = make([]*channel.Run, 0, len(runs)+1)
	for _, o := range runs {
		if Foldable(r, o, answering) {
			folded = append(folded, o)
			r.Fold(o)
			continue
		}
		keep = append(keep, o)
	}
	return append(keep, r), folded
}

// InterruptCurrent is the locked recheck for a stop after target resolution
// yielded to a finish, recall or replacement. present and liveSame encode the
// object-identity checks against the book and progress map; the remaining
// arguments are the current lifecycle observations.
func InterruptCurrent(
	run *channel.Run,
	session proto.Session,
	present bool,
	liveSame bool,
	match func(*channel.Run) bool,
	answering bool,
	finished bool,
	failing time.Time,
) bool {
	return present && liveSame && match(run) &&
		!run.Recalled && !run.ReceiptPending && !answering && !finished && failing.IsZero() &&
		(!TurnOver(session) || !run.Seen && !run.Held)
}

// SelectInterruptible returns the first run in runs that is not receipt-pending
// and matches, or -1 when none qualifies.
func SelectInterruptible(runs []*channel.Run, match func(*channel.Run) bool) int {
	for i, r := range runs {
		if !r.ReceiptPending && match(r) {
			return i
		}
	}
	return -1
}

// RemoveMatchingRuns drops the runs of channel id on session, preserving the
// order of the rest.
func RemoveMatchingRuns(runs []*channel.Run, id, session string) []*channel.Run {
	return slices.DeleteFunc(runs, func(r *channel.Run) bool {
		return r.Channel == id && r.SessionID == session
	})
}
