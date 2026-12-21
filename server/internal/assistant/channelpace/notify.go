package channelpace

import (
	"cmp"
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/pushrefuse"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// NotifyPort is what the push / sync-mirror / interaction fan-out orchestration needs from the root. Every method is a
// narrow question or effect; the root's channels_channelpace_wire.go implements it over Service.
type NotifyPort interface {
	// ChannelsNow reports the plugin channels the hub currently lists (the push cluster probes it for reachability).
	ChannelsNow(ctx context.Context) ([]channel.View, error)
	// TextChannels are the connected IM plugin channels with their settings.
	TextChannels(ctx context.Context) []channel.View
	// Tell sends one line to a channel owner, logging a failure without returning it.
	Tell(ctx context.Context, id, replyTo, text, kind string) error
	// Send sends a named piece to a channel owner and returns the raw send error.
	Send(ctx context.Context, id, ref, text, kind, replyTo string) error
	// MarkPushed records a delivered notify_user copy for one channel/conversation.
	MarkPushed(ch, machine, session string)
	// PushedLately reports whether that copy arrived within the recent window.
	PushedLately(ch, machine, session string) bool
	// IsMainOn reports whether machine/session is the assistant's main conversation.
	IsMainOn(ctx context.Context, machine, session string) bool
	// TaskOfConversation names the scheduled task whose own conversation this is ("" when none).
	TaskOfConversation(ctx context.Context, machine, session string) string
	// QuietTaskTurn reports a quiet task agent's turn that must not reach channels.
	QuietTaskTurn(ctx context.Context, machine, session string) bool
	// Session reads one conversation row from the hub.
	Session(ctx context.Context, machine, session string) (proto.Session, bool)
	// MirrorRedact reports whether the session's track policy redacts channel mirrors.
	MirrorRedact(ctx context.Context, sess proto.Session) bool
	// TransientRetryTurn reports a transient retry turn that must not be mirrored.
	TransientRetryTurn(ctx context.Context, sess proto.Session) bool
	// LastTurn reads the conversation's last asked/answer pair and its turn identity.
	LastTurn(ctx context.Context, machine, session string) (asked, answer, turn string, ok bool)
	// BotLang is the owner's current language.
	BotLang(ctx context.Context) i18n.Lang
	// IxSensitive reports whether an interaction's card content is sensitive.
	IxSensitive(ctx context.Context, ix proto.Interaction) bool
	// Drives reports whether channel id targets or runs machine/session.
	Drives(ctx context.Context, id, machine, session string) bool
	// AskInChannel sends one interaction card as text to a channel.
	AskInChannel(ctx context.Context, id string, ix proto.Interaction)
	// Logf records a channel diagnostics line.
	Logf(format string, args ...any)
}

// PushTold sends a push to every eligible channel, reporting each copy to r. It is the moved body of the root
// channelPushTold, with the root effects behind p. The caller owns the parent timeout and the report's lifecycle.
func PushTold(parent context.Context, p NotifyPort, machine, session, title, body, ref string, took func(id string) bool,
	r *pushgrade.CopyReport) (map[string]error, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if _, err := p.ChannelsNow(ctx); err != nil && !pushrefuse.Answered(err) {
		r.Going()
		return nil, err
	}
	var to []string
	var copies []pushgrade.Copy
	for _, v := range p.TextChannels(ctx) {
		if v.Capabilities.Push && FeatureOn(v, channel.FeaturePushes) && (took == nil || !took(v.ID)) {
			to = append(to, v.ID)
			copies = append(copies, pushgrade.Copy{Channel: v.ID, Name: cmp.Or(v.Name, v.ID)})
		}
	}
	r.Going(copies...)
	text := strings.TrimSpace("🔔 " + title + "\n\n" + body)
	var mu sync.Mutex
	out := map[string]error{}
	FanOut(parent, to, func(ctx context.Context, id string) {
		var err error
		if ref == "" {
			err = p.Tell(ctx, id, "", text, channel.OutPush)
		} else if err = p.Send(ctx, id, ref+":"+id, text, channel.OutPush, ""); err != nil {
			p.Logf("channels: %s: send: %v", id, err)
		}
		if err == nil {
			p.MarkPushed(id, machine, session)
		}
		r.Went(id, err)
		mu.Lock()
		out[id] = err
		mu.Unlock()
	})
	return out, nil
}

// MirrorChecked sends a finished turn to the plugin channels whose sync/push feature is on, unless a push already
// reached them or the turn is the channel's own message. It is the moved body of extensionMirrorChecked.
func MirrorChecked(ctx context.Context, p NotifyPort, machine, session string, quietCleared bool) {
	parent := ctx // each channel's send gets its own time from the fan-out parent
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var to []channel.View
	for _, v := range p.TextChannels(ctx) {
		if v.Capabilities.Push && (FeatureOn(v, channel.FeatureSync) || FeatureOn(v, channel.FeaturePushes)) {
			to = append(to, v)
		}
	}
	if len(to) == 0 {
		return
	}
	main := p.IsMainOn(ctx, machine, session)
	task := p.TaskOfConversation(ctx, machine, session)
	if !main && task == "" {
		return
	}
	if !quietCleared && p.QuietTaskTurn(ctx, machine, session) {
		return
	}
	sess, ok := p.Session(ctx, machine, session)
	if !ok || sess.WokeByTask && !main || p.MirrorRedact(ctx, sess) {
		return // the runs of a space that redacts stay off the channels (health.go)
	}
	if p.TransientRetryTurn(ctx, sess) {
		return
	}
	asked, answer, _, ok := p.LastTurn(ctx, machine, session)
	if !ok {
		return
	}
	var ids []string
	for _, v := range to {
		switch {
		case FeatureOn(v, channel.FeaturePushes) && p.PushedLately(v.ID, machine, session):
			continue // its notify_user copy already reached this channel
		case strings.Contains(asked, `title="`+v.Name+`机器人"`): // i18n-ignore: matches the title prompts/channel/message.md writes
			continue // its own message: answered by the run
		case main && FeatureOn(v, channel.FeatureSync):
		case task != "" && FeatureOn(v, channel.FeaturePushes):
		default:
			continue
		}
		ids = append(ids, v.ID)
	}
	if len(ids) == 0 {
		return
	}
	l := p.BotLang(ctx)
	head := i18n.T(l, "assistant-channels_plugin.main_chat")
	if !main {
		head = i18n.T(l, "assistant-channels_plugin.scheduled_task", i18n.Args{"task": task})
	} else if asked != "" {
		head += i18n.T(l, "assistant-channels_plugin.asked_elsewhere", i18n.Args{"asked": textfmt.Clip(textfmt.OneLine(ClipContext(asked)), 80)})
	}
	FanOut(parent, ids, func(ctx context.Context, id string) {
		_ = p.Tell(ctx, id, "", head+"\n\n"+answer, channel.OutPush)
	})
}

// InteractionFanout decides the plugin channels that drive an interaction's conversation and asks each in text. It is
// the moved body of channelInteraction.
func InteractionFanout(ctx context.Context, p NotifyPort, ix proto.Interaction) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var to []string
	redacted, decided := false, false
	redacts := func() bool { // decided once for every channel, and only when one needs it
		if !decided {
			redacted, decided = p.IxSensitive(ctx, ix), true
		}
		return redacted
	}
	for _, v := range p.TextChannels(ctx) {
		if v.Capabilities.Asks != channel.AsksText || !FeatureOn(v, channel.FeatureAsks) {
			continue
		}
		if ix.Private {
			continue // a Just me turn's card: never in a channel (meeting_justme.go)
		}
		// "All questions" does not take a card that says something sensitive: only one the channel drives itself
		// (health.go, info_use.go).
		if !p.Drives(ctx, v.ID, ix.MachineID, ix.SessionID) && (!FeatureOn(v, channel.FeatureAllAsks) || redacts()) {
			continue
		}
		to = append(to, v.ID)
	}
	FanOut(context.Background(), to, func(ctx context.Context, id string) { p.AskInChannel(ctx, id, ix) })
}
