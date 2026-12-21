package channelpace

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
)

// ErrStateUnread is returned when the channels state could not be loaded. It is
// the same sentinel the root package exposes as errChannelsUnread.
var ErrStateUnread = errors.New("the channels' state could not be read")

// ForgetTimeout bounds the durable state write an unbind performs.
const ForgetTimeout = 10 * time.Second

// ForgetHost is the root surface ForgetTurns sequences. The adapter owns the
// book lock, the channel-admission store assertion, the JSON state payload
// (including the map[string]any encoding) and the frozen channelsBook fields;
// this package never names those root types.
//
// Lock/Unlock bracket the whole read-plan-write-commit phase; the store write
// runs with the lock held, matching the root original.
type ForgetHost interface {
	Lock()
	Unlock()
	LoadState(ctx context.Context)
	StateLoaded() bool
	RunSlotsLocked() []*channel.Run
	Asks() []*channel.Ask
	AnchorLocked() channelroute.Anchors
	// SaveForget writes the planned state under the book lock and, only on a
	// successful write, commits it to the book and clears the per-channel cache.
	// The adapter builds the root state value and its map payload; a nil store is
	// a no-op success followed by the same commit.
	SaveForget(ctx context.Context, id string, runs []*channel.Run, asks []*channel.Ask, anchors channelroute.Anchors) error
	NotifyMCPChanges()
	ChannelsChanged()
}

// ForgetTurns drops everything channel id waits on (an unbind). It reproduces
// the root forgetChannelTurns order: lock and load; refuse an unreadable state;
// plan the removal; persist and commit under the lock; unlock; only then notify
// MCP discovery when a conversation anchor went away and emit channelsChanged.
func ForgetTurns(ctx context.Context, h ForgetHost, id string) error {
	h.Lock()
	h.LoadState(ctx)
	if !h.StateLoaded() {
		h.Unlock()
		return ErrStateUnread
	}
	runs, asks, anchors, removedConversation := ForgetPlan(h.RunSlotsLocked(), h.Asks(), h.AnchorLocked(), id)
	if err := h.SaveForget(ctx, id, runs, asks, anchors); err != nil {
		h.Unlock()
		return err
	}
	h.Unlock()
	if removedConversation {
		h.NotifyMCPChanges()
	}
	h.ChannelsChanged()
	return nil
}

// StartHost is the root surface StartRun sequences. The adapter owns the book
// lock, the persisted state and the detached live-watcher map; the folded run
// set and the opaque detached handle cross back to the root follow step.
type StartHost interface {
	Logf(format string, args ...any)
	Lock()
	Unlock()
	LoadState(ctx context.Context)
	RunSlotsLocked() []*channel.Run
	AnsweringLocked() map[string]bool
	// CommitStart publishes the next run slots, detaches the folded live
	// watchers and persists. It returns the detached watchers as an opaque
	// handle the root follow step understands.
	CommitStart(next []*channel.Run, folded []*channel.Run) any
	// FollowRun runs the post-unlock follow/fan-out, including the goroutine
	// that watches the new run.
	FollowRun(r *channel.Run, folded []*channel.Run, gone any)
}

// StartRun records a run and folds earlier unanswered runs into it. bindingValid
// reports whether the sending binding is still current; it is invoked while the
// book lock is held. A nil binding (the non-binding lifecycle) is always valid.
//
// The sequence is the original startChannelRunForBinding: reject a run with no
// conversation, lock/load, abort on a stale binding, fold and publish the run
// slots, detach the folded live watchers, persist, unlock, then follow.
func StartRun(ctx context.Context, h StartHost, r *channel.Run, bindingValid func() bool) {
	if r.MachineID == "" || r.SessionID == "" {
		h.Logf("channels: %s: no conversation to follow", r.ID)
		return
	}
	h.Lock()
	h.LoadState(ctx)
	if !bindingValid() {
		h.Unlock()
		return
	}
	nextRuns, folded := FoldRuns(r, h.RunSlotsLocked(), h.AnsweringLocked())
	gone := h.CommitStart(nextRuns, folded)
	h.Unlock()
	h.FollowRun(r, folded, gone)
}
