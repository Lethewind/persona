package channelpace

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// HandlerHost is the typed effect port for the channel handler flows that used
// to live as bodies on the root Service. The root adapter (handlerHost in the
// assistant package) owns the book lock, the hub JSON boundary and every
// concrete module call; this package only sequences the decisions.
type HandlerHost interface {
	// Catch-up: the hub interaction snapshot fetch stays a root map boundary.
	FetchInteractions(ctx context.Context) ([]proto.Interaction, error)
	LogWaiting(err error)
	// CatchUpReconcile runs under the channel book lock and returns the plan.
	CatchUpReconcile(interactions []proto.Interaction) CatchUpResult
	TodoReport(ctx context.Context) *assistantwire.TodoReport
	Reannounce(ctx context.Context, ix proto.Interaction)
	AsksCatchUp(ctx context.Context, pending map[string]proto.Interaction)

	// Reconnect: re-follow the tracked conversations and refresh module state.
	AskFollow(ctx context.Context, machine, session string)
	ForgetChannelList()
	ForgetStatus()
	ChatStatus(ctx context.Context) error
	Logf(format string, args ...any)
	RecoverAdmissions(ctx context.Context)

	// Interaction ended: wording and the three terminal effects.
	BackgroundLang() i18n.Lang
	ResolutionHow(l i18n.Lang, ix proto.Interaction, r proto.Resolution) string
	EndedChannel(ix proto.Interaction, how string, inChat, away bool)
	BoardChanged()
}

// CatchUpFlow runs channelsCatchUp after the root has fetched the snapshot:
// reconcile the book, build the quiet-task set, dispatch missed/gone cards and
// hand the pending snapshot to the Lark module. The fetch and the locked
// reconcile are host calls so the JSON/map boundary and the lock stay in root.
func CatchUpFlow(ctx context.Context, h HandlerHost) {
	interactions, err := h.FetchInteractions(ctx)
	if err != nil {
		h.LogWaiting(err)
		return
	}
	plan := h.CatchUpReconcile(interactions)
	missed, gone, pending := plan.Missed(), plan.Gone(), plan.Pending()
	var quiet map[[2]string]bool
	if len(missed) > 0 {
		quiet = QuietFromReport(h.TodoReport(ctx))
	}
	CatchUpDispatch(ctx, missed, gone, quiet, h.Reannounce, func(ix proto.Interaction) {
		h.EndedChannel(ix, EndedHow(h.BackgroundLang(), ix, nil, nil), false, false) // how it was answered is not known here
	})
	h.AsksCatchUp(ctx, pending)
}

// ReconnectedFollowups re-asks every followed conversation and refreshes the
// channel list, the Feishu status and admissions after a new hub connection.
// The key collection and the async run sweep / catch-up remain in the root
// shell (the lock snapshot and the goroutine launches are root ownership).
func ReconnectedFollowups(ctx context.Context, h HandlerHost, keys [][2]string) {
	for _, key := range keys {
		h.AskFollow(ctx, key[0], key[1]) // a failure is asked again by the run's watcher
	}
	h.ForgetChannelList()
	h.ForgetStatus()
	if err := h.ChatStatus(ctx); err != nil { // the pairing as it is now (feishuReconcile)
		h.Logf("channels: the Feishu bot's status: %v", err)
	}
	h.RecoverAdmissions(ctx)
}

// EndedDispatch selects the closed-card wording and in-chat flag, then runs
// the channel and board effects in their original order.
func EndedDispatch(h HandlerHost, ix proto.Interaction, resolution *proto.Resolution) {
	language := h.BackgroundLang()
	how := EndedHow(language, ix, resolution, h.ResolutionHow)
	inChat := InChatResolution(resolution)
	h.EndedChannel(ix, how, inChat, resolution != nil && resolution.Dismiss && resolution.Reason == proto.DismissedUnreadable)
	h.BoardChanged()
}
