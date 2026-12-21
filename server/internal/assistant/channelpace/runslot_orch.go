package channelpace

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// SlotCallTimeout bounds one channel-side call made while following a run
// slot (resolving its sink or telling a folded progress card).
const SlotCallTimeout = 15 * time.Second

// PendingTurn reports whether a run sent to machine/session has not been seen
// working and is not receipt-pending. A /stop right after the message is the
// case this answers: the conversation may still read as quiet, so its state
// alone cannot say the turn is over.
func PendingTurn(runs []channel.Run, machine, session string) bool {
	for i := range runs {
		r := runs[i]
		if r.MachineID == machine && r.SessionID == session && !r.Seen && !r.ReceiptPending {
			return true
		}
	}
	return false
}

// HeldRunIDs returns the ids of held runs on machine/session, in slice order.
// The root finishes each through its own lifecycle so the answer/result rules
// stay in the assistant package.
func HeldRunIDs(runs []channel.Run, machine, session string) []string {
	var ids []string
	for i := range runs {
		r := runs[i]
		if r.Held && r.MachineID == machine && r.SessionID == session {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// WaitingFor counts the active answers and the asks channel id waits on.
func WaitingFor(runs []*channel.Run, asks []*channel.Ask, id string) channel.Waiting {
	w := channel.Waiting{Answers: channel.ActiveAnswers(runs, id)}
	for _, a := range asks {
		if a.Channel == id {
			w.Asks++
		}
	}
	return w
}

// RunSnapshots returns copies of the runs for id ("" is every channel's), in
// the stored order. The copies keep the root's value semantics for callers
// that read a snapshot without the book lock.
func RunSnapshots(runs []*channel.Run, id string) []channel.Run {
	var out []channel.Run
	for _, r := range runs {
		if id == "" || r.Channel == id {
			out = append(out, *r)
		}
	}
	return out
}

// FindRun returns the stored run with id, or nil when it is gone.
func FindRun(runs []*channel.Run, id string) *channel.Run {
	for _, r := range runs {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// ExtValues reads the named extension keys from r into a fresh map.
func ExtValues(r *channel.Run, keys ...string) map[string]string {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = r.Ext[k]
	}
	return out
}

// SetExt sets one extension value, allocating the run's extension map when
// needed.
func SetExt(r *channel.Run, key, value string) {
	if r.Ext == nil {
		r.Ext = map[string]string{}
	}
	r.Ext[key] = value
}

// CopyItems returns a detached copy of the run's process items.
func CopyItems(items []proto.Item) []proto.Item {
	return append([]proto.Item(nil), items...)
}

// CopyStrings returns a detached copy of the run's tool-call lines.
func CopyStrings(values []string) []string {
	return append([]string(nil), values...)
}

// LostRuns selects the runs with no live watcher. liveExists reports whether
// the id still has a chanLive entry; the root evaluates it under the book lock.
func LostRuns(runs []*channel.Run, liveExists func(id string) bool) []*channel.Run {
	var lost []*channel.Run
	for _, r := range runs {
		if !liveExists(r.ID) {
			lost = append(lost, r)
		}
	}
	return lost
}

// DispatchLost starts a watcher for every lost run whose channel sink is ready.
// ready is the root's sink readiness check and watch launches the root watch
// goroutine; both stay in the assistant package with the same per-run timing.
func DispatchLost(lost []*channel.Run, ready func(context.Context, string) bool, watch func(*channel.Run)) {
	if len(lost) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), SlotCallTimeout)
	defer cancel()
	for _, r := range lost {
		if ready(ctx, r.Channel) {
			watch(r)
		}
	}
}

// ForgetPlan builds the state after channel id is unbound: its runs and asks
// are removed (on clones, so the stored slices are untouched until committed)
// and its contribution is dropped from the anchor map. anchorRemoved reports
// whether the anchor map shrank, which drives the MCP change notice. The DB
// write/cancel and the post-commit bookkeeping stay in the root.
func ForgetPlan(runs []*channel.Run, asks []*channel.Ask, anchors channelroute.Anchors, id string) (
	nextRuns []*channel.Run, nextAsks []*channel.Ask, nextAnchors channelroute.Anchors, anchorRemoved bool,
) {
	nextRuns = slices.DeleteFunc(slices.Clone(runs), func(r *channel.Run) bool { return r.Channel == id })
	nextAsks = slices.DeleteFunc(slices.Clone(asks), func(a *channel.Ask) bool { return a.Channel == id })
	nextAnchors = anchors.Without(id)
	return nextRuns, nextAsks, nextAnchors, len(nextAnchors) < len(anchors)
}

// FoldFollow decides whether a folded run's progress message should be told it
// folded. progress reports whether the sink shows progress; hadLive reports
// whether a watcher owned the run; stopped is chanLive.stop's result (true when
// there was no live entry, which counts as ended). The stop itself and the
// sink call remain root side effects.
func FoldFollow(progress, hadLive, stopped bool) bool {
	ended := !hadLive || stopped
	return progress && ended
}

// StopNotice renders the /stop outcome for the Feishu command note or the
// progress-card toast. A non-nil error is the not-stopped message with the
// one-line, 200-rune-bounded cause; nil is the success message naming the
// target label. It returns the toast kind (success | error) and the message.
func StopNotice(lang i18n.Lang, label string, err error) (kind, message string) {
	if err != nil {
		return "error", i18n.T(lang, "assistant-feishu_cards.not_stopped",
			i18n.Args{"error": textfmt.Clip(textfmt.OneLine(err.Error()), 200)})
	}
	return "success", i18n.T(lang, "assistant-feishu_cards.stopped", i18n.Args{"label": label})
}
