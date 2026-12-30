package channelpace

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ChannelSendTimeout is how long one channel gets for what is sent to it, the
// hub's retries included (extmgr/channels_extension.go).
const ChannelSendTimeout = 30 * time.Second

// TurnOver says whether the conversation's last turn ended (its result unseen
// or already seen) and nothing is being opened: no turn to stop. An interrupt
// there would only press Escape into an idle agent's terminal and the owner
// would be told a turn was stopped that had already finished. A state that
// cannot be told is not over: the owner asked to stop, so it is tried.
func TurnOver(s proto.Session) bool {
	return !s.Starting && (s.State == proto.StateUnread || s.State == proto.StateIdle)
}

// FeatureOn reports whether the channel view exposes the named feature and it
// is switched on.
func FeatureOn(v channel.View, id string) bool {
	for _, f := range v.Features {
		if f.ID == id {
			return f.On
		}
	}
	return false
}

// SameAskOccurrence reports whether ask a and interaction ix name the same
// occurrence: a missing timestamp on either side keeps the legacy ID-only
// identity.
func SameAskOccurrence(a *channel.Ask, ix proto.Interaction) bool {
	return a.ID == ix.ID && (a.CreatedAt.IsZero() || ix.CreatedAt.IsZero() || a.CreatedAt.Equal(ix.CreatedAt))
}

// RewindLastAnswer undoes the answer ReadAnswer just took on the last question
// of a question ask, so a reply re-sent after a failed resolve answers that
// question again (and the answers given before it are kept). Other ask kinds
// record no per-question progress.
func RewindLastAnswer(a *channel.Ask) {
	if a.Kind != proto.IxQuestion || a.Step <= 0 || a.Step > len(a.Questions) {
		return
	}
	delete(a.Answers, a.Questions[a.Step-1].Question)
	a.Step--
}

// takeBack puts back what an answer changes on a, for one that is not kept. Which card a is for stays unwritten: whoever
// dropped a reads that without the lock.
func takeBack(a *channel.Ask) (undo func()) {
	gen := a.OwnerGeneration
	answers, step, at, text, message := maps.Clone(a.Answers), a.Step, a.At, a.Text, a.MessageID
	return func() {
		a.OwnerGeneration = gen
		a.Answers, a.Step, a.At, a.Text, a.MessageID = answers, step, at, text, message
	}
}

// LastBaseCursor picks the tail cursor for a conversation. When the runtime
// reports a valid committed_to_seq below to_seq (an active synthetic
// projection whose live steps may shrink on export), it anchors at the
// committed cursor; otherwise it uses to_seq.
func LastBaseCursor(toSeq int, committedToSeq *int) (seq int, committed bool) {
	if committedToSeq != nil && *committedToSeq >= 0 && *committedToSeq < toSeq {
		return *committedToSeq, true
	}
	return toSeq, false
}

// EndedAskStale reports whether an incoming terminal ask is older than the
// previously recorded ended ask, so a delayed terminal event must not replace
// a newer occurrence's late-answer marker. A nil ask or a zero timestamp on
// either side means age cannot be compared and the incoming one is kept.
func EndedAskStale(previous, current *channel.Ask) bool {
	return previous != nil && current != nil &&
		!current.CreatedAt.IsZero() && !previous.CreatedAt.IsZero() &&
		current.CreatedAt.Before(previous.CreatedAt)
}

// ApplySessionBase pins the run's tail cursor and history generation. When the
// runtime reports a lower committed_to_seq than to_seq (an active synthetic
// projection whose live steps may shrink on export), the base anchors at
// committed_to_seq so queued channel turns stay ahead of Base without
// rescanning from seq 0.
func ApplySessionBase(r *channel.Run, seq int, history string, committed bool) {
	r.Base, r.BaseHistory = seq, history
	if committed && len(r.MsgIDs) > 0 {
		// Anchored before an active synthetic turn on a runtime that echoes
		// client_msg_id: drop the text probe so the active turn cannot
		// false-match before this message lands.
		r.Probe = ""
	}
}

// ClipContext leaves out the context blocks of a message (what the user wrote
// is after them); a clipped block left open at the start of a line ends it,
// while inline literal tag mentions in the user's own words stay intact.
func ClipContext(s string) string {
	s = compat.StripContextBlocks(s, "", false)
	if loc := clippedContextOpenRe.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	return strings.TrimSpace(s)
}

// clippedContextOpenRe matches an unclosed context block truncated at line
// start (either followed immediately by a newline after '>' or cut off before
// '>'), never inline user prose like "请修 <persona-context> 问题".
var clippedContextOpenRe = lazyre.New(`(?:^|\n)<` + compat.ContextPattern() + `(?:\b[^<>]*(?:>\r?\n|$)|$)`)

// FanOut calls send for every id at once, each with its own
// ChannelSendTimeout derived from parent, and returns when all are done: a
// channel program that hangs uses up only its own time, never the next
// channel's.
func FanOut(parent context.Context, ids []string, send func(ctx context.Context, id string)) {
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(parent, ChannelSendTimeout)
			defer cancel()
			send(ctx, id)
		})
	}
	wg.Wait()
}

// Unreachable reports whether the call did not reach the hub, or did not come
// back (worth trying again).
func Unreachable(err error) bool {
	return errors.Is(err, bus.ErrOffline) || errors.Is(err, rpc.ErrClosed) || errors.Is(err, context.DeadlineExceeded)
}

// ConnectedIM are the connected chat app channels among list that plugins contribute, each as fill returns it.
func ConnectedIM(list []channel.View, fill func(channel.View) channel.View) (out []channel.View) {
	for _, v := range list {
		if v.Source == channel.SourcePlugin && v.Kind == channel.KindIM && v.State == channel.StateConnected {
			out = append(out, fill(v))
		}
	}
	return out
}
