package channelpace

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ReceiveBook is the answer of a pending ask plus the command effects Receive needs. The delivery-specific
// note/route/forward effects arrive as hooks because they name the root's delivery.
type ReceiveBook interface {
	// AnswerAsk takes the message as the answer to what waits in the channel (AnswerAsk).
	AnswerAsk(ctx context.Context, binding Binding, m channel.Message, text, action string, reply func(string)) (bool, error)
	CommandPort
	// PluginView loads the channel plugin view once for this message (the root caches the error alongside).
	PluginView(ctx context.Context, id string) (channel.View, bool, error)
}

// ReceiveHooks are the delivery-bound effects the root keeps: the note sink / delivery notice, and the command
// route/checkpoint/reply callbacks. A nil checkpoint means no delivery is in flight. The fields are unexported because this is an application-layer callback bag assembled by
// the root adapter through NewReceiveHooks.
type ReceiveHooks struct {
	inDelivery        bool
	reply             func(text string)
	commandReply      func(text string)
	applyRoute        func(target channel.Target) (Binding, error)
	commandCheckpoint func() error
	forward           func(m channel.Message, v channel.View) (*channel.Run, error)
}

// NewReceiveHooks assembles the delivery-bound receive/command callbacks.
func NewReceiveHooks(inDelivery bool, reply, commandReply func(text string), applyRoute func(target channel.Target) (Binding, error),
	commandCheckpoint func() error, forward func(m channel.Message, v channel.View) (*channel.Run, error)) ReceiveHooks {
	return ReceiveHooks{
		inDelivery:        inDelivery,
		reply:             reply,
		commandReply:      commandReply,
		applyRoute:        applyRoute,
		commandCheckpoint: commandCheckpoint,
		forward:           forward,
	}
}

// errPluginAway: the channel's plugin is not in the list now (it reloads, or was turned off or removed). It is retried as
// a list that cannot be read is.
var errPluginAway = errors.New("the channel's plugin is not listed")

// Receive runs one owner message through the command, pending-ask and ordinary-turn stages in the exact order the
// root receiver used to. It returns the run the ordinary path started (nil when the message was consumed) and handled
// reports whether a command or answer consumed it. AdmissionChanged maps to the root sentinel by the caller.
func Receive(ctx context.Context, b ReceiveBook, data botcard.CommandData, binding Binding, m channel.Message, action string, hooks ReceiveHooks) (run *channel.Run, handled bool, err error) {
	if !b.ThreadBindingCurrent(binding) {
		return nil, false, ErrAdmissionChanged
	}
	id := binding.Channel()
	var pluginErr error
	plugin := sync.OnceValue(func() channel.View {
		v, found, e := b.PluginView(ctx, id)
		if pluginErr = e; e == nil && !found {
			pluginErr = errPluginAway
		}
		return v
	})
	// Only the owner's message may run a command, answer a card or start a turn. A mention channel sits in other people's
	// chats, so there the message has to say it is the owner's. Until its plugin is listed again the kind is unknown: the
	// message waits, so a private chat loses nothing.
	refused := notOwners(m)
	if m.Owner == nil && !refused {
		refused = plugin().Kind != channel.KindIM || strings.HasPrefix(strings.TrimSpace(m.Text), "/")
		if pluginErr != nil {
			return nil, false, NewRetry(pluginErr)
		}
	}
	if refused {
		return nil, false, errors.New(i18n.T(b.BotLang(ctx), "assistant-channels_plugin.mention_owner_required"))
	}
	// Older IM plugins may deliver ordinary text without an attestation.
	// Never consume that text as an owner command or an answer to a pending card.
	if !m.VerifiedOwner() {
		run, err := hooks.forward(m, plugin())
		return run, false, err
	}
	group := (m.ChatKind == channel.ChatKindGroup || m.ChatKind == channel.ChatKindTopic) && botport.ChannelHold(id, 0) != nil
	text := strings.TrimSpace(m.Text)
	if group {
		if !binding.IsThread() || m.TargetOverride != nil {
			return nil, false, ErrAdmissionChanged
		}
		if strings.HasPrefix(text, "/") {
			switch strings.ToLower(strings.Fields(text)[0]) {
			case "/new", "/stop", "/status", "/help":
			default:
				hooks.commandReply(i18n.T(b.BotLang(ctx), "http-status.unavailable"))
				return nil, true, nil
			}
		}
	}
	if strings.HasPrefix(text, "/") && len(m.Images) == 0 && len(m.Files) == 0 {
		cmd := &pluginMessage{p: b, binding: binding, message: m, hooks: hooks, plugin: func() (channel.View, error) { return plugin(), pluginErr }}
		cmdHandled, rest, cmdErr := botcard.RunCommand(ctx, b.BotLang(ctx), pluginCommands, data, cmd, m.ID, text)
		binding = cmd.binding
		if cmdHandled {
			if pluginErr != nil && cmdErr == nil {
				return nil, false, NewRetry(pluginErr)
			}
			var retry *Retry
			if errors.As(cmdErr, &retry) {
				return nil, false, cmdErr
			}
			return nil, true, cmdErr
		}
		// What a command did not take ("/new help me…") goes on without its name: answering a pending ask must not
		// read "/new" as part of the answer. An unknown command returns the text unchanged, so non-command paths are
		// identical.
		text = strings.TrimSpace(rest)
		m.Text = text
	}
	if !b.ThreadBindingCurrent(binding) {
		return nil, false, ErrAdmissionChanged
	}
	if !group {
		answered, aerr := b.AnswerAsk(ctx, binding, m, text, action, hooks.reply)
		if aerr != nil {
			return nil, false, aerr
		}
		if answered {
			return nil, true, nil
		}
	}
	v := plugin()
	if pluginErr != nil {
		return nil, false, NewRetry(pluginErr)
	}
	run, ferr := hooks.forward(m, v)
	return run, false, ferr
}
