package channelpace

import (
	"context"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/channel"
)

// ReceiveBook is the locked ask book plus the command effects Receive needs. The root adapter owns every lock and
// hub/DB/map boundary; the delivery-specific note/checkpoint/route/forward effects arrive as hooks because they name
// the frozen root delivery type.
type ReceiveBook interface {
	AskBook
	CommandPort
	// PluginView loads the channel plugin view once for this message (the root caches the error alongside).
	PluginView(ctx context.Context, id string) (channel.View, bool, error)
}

// ReceiveHooks are the delivery-bound effects the root keeps: the note sink / delivery notice, the single-use
// checkpoint for an answered ask, and the command route/checkpoint/reply callbacks. A nil checkpoint means no
// delivery is in flight. The fields are unexported because this is an application-layer callback bag assembled by
// the root adapter through NewReceiveHooks; the accessors expose only the three callbacks the root's standalone
// command entry reuses.
type ReceiveHooks struct {
	inDelivery          bool
	reply               func(text string)
	singleUseCheckpoint func() error
	commandReply        func(text string)
	applyRoute          func(target string) (Binding, error)
	commandCheckpoint   func() error
	forward             func(m channel.Message, v channel.View) (*channel.Run, error)
}

// NewReceiveHooks assembles the delivery-bound receive/command callbacks.
func NewReceiveHooks(inDelivery bool, reply, commandReply func(text string), applyRoute func(target string) (Binding, error),
	singleUseCheckpoint, commandCheckpoint func() error, forward func(m channel.Message, v channel.View) (*channel.Run, error)) ReceiveHooks {
	return ReceiveHooks{
		inDelivery:          inDelivery,
		reply:               reply,
		singleUseCheckpoint: singleUseCheckpoint,
		commandReply:        commandReply,
		applyRoute:          applyRoute,
		commandCheckpoint:   commandCheckpoint,
		forward:             forward,
	}
}

// ApplyRouteHook returns the route-switch callback.
func (h ReceiveHooks) ApplyRouteHook() func(target string) (Binding, error) { return h.applyRoute }

// CommandReplyHook returns the command reply callback.
func (h ReceiveHooks) CommandReplyHook() func(text string) { return h.commandReply }

// CommandCheckpointHook returns the /stop checkpoint callback, nil outside a delivery.
func (h ReceiveHooks) CommandCheckpointHook() func() error { return h.commandCheckpoint }

// Receive runs one owner message through the command, pending-ask and ordinary-turn stages in the exact order the
// root receiver used to. It returns the run the ordinary path started (nil when the message was consumed) and handled
// reports whether a command or answer consumed it. AdmissionChanged maps to the root sentinel by the caller.
func Receive(ctx context.Context, b ReceiveBook, binding Binding, m channel.Message, action string, hooks ReceiveHooks) (run *channel.Run, handled bool, err error) {
	if !b.ThreadBindingCurrent(binding) {
		return nil, false, ErrAdmissionChanged
	}
	id := binding.Channel()
	var pluginErr error
	plugin := sync.OnceValue(func() channel.View {
		v, _, e := b.PluginView(ctx, id)
		pluginErr = e
		return v
	})
	text := strings.TrimSpace(m.Text)
	if strings.HasPrefix(text, "/") && len(m.Images) == 0 && len(m.Files) == 0 {
		// The route hook owns the root binding and may reset a thread generation; fold the refreshed value back into
		// this snapshot so the post-command currency check and the stages below see the same identity the root pointer
		// used to carry.
		applyRoute := func(target string) error {
			refreshed, err := hooks.applyRoute(target)
			if err != nil {
				return err
			}
			binding = refreshed
			return nil
		}
		cmdHandled, rest, cmdErr := HandleCommand(ctx, b, binding, m.ID, text, plugin, hooks.inDelivery,
			hooks.commandReply, applyRoute, hooks.commandCheckpoint)
		if cmdHandled {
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
	answered, aerr := AnswerAsk(ctx, b, binding, m, text, action, hooks.reply, hooks.singleUseCheckpoint)
	if aerr != nil {
		return nil, false, aerr
	}
	if answered {
		return nil, true, nil
	}
	v := plugin()
	if pluginErr != nil {
		return nil, false, NewRetry(pluginErr)
	}
	run, ferr := hooks.forward(m, v)
	return run, false, ferr
}
