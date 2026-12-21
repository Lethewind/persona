package channelpace

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// CommandPort is the channel command orchestration's view of the root service. It reuses RoutePort for target
// resolution and adds the few state/hub effects /stop needs. Delivery-aware routing and checkpointing stay in root
// closures because they name the frozen channelDelivery type.
type CommandPort interface {
	RoutePort
	ThreadBindingCurrent(Binding) bool
	InterruptSession(ctx context.Context, machine, session string) error
	StopMatchingRun(ctx context.Context, b Binding, id, session string) error
	ChannelsChanged()
	Typing(ctx context.Context, id string, on bool)
}

// HandleCommand runs one of the commands every channel has; false (and the text to send on) for one it does not know:
// it may be the conversation's own (/compact). reply delivers localized text to the note sink or the delivery notice;
// applyRoute performs the main/new route switch for the active delivery or direct target; checkpoint persists a
// single-use checkpoint for /stop when a delivery is in flight. inDelivery reports a checkpointed admission delivery,
// whose route failures are returned rather than announced as a note.
func HandleCommand(ctx context.Context, p CommandPort, b Binding, messageID, text string, plugin func() channel.View, inDelivery bool,
	reply func(string), applyRoute func(target string) error, checkpoint func() error) (bool, string, error) {
	id := b.Channel()
	name, rest, _ := strings.Cut(text, " ")
	rest = strings.TrimSpace(rest)
	l := p.BotLang(ctx)
	routeFailed := func(err error) (bool, string, error) {
		if !inDelivery {
			reply(i18n.T(l, "http-status.unavailable"))
		}
		return true, "", err
	}
	switch strings.ToLower(name) {
	case "/help", "/帮助": // i18n-ignore: command alias typed by the user
		reply(i18n.T(l, "assistant-channels_plugin.help"))
	case "/main", "/主对话": // i18n-ignore: command alias typed by the user
		if err := applyRoute(channel.TargetMain); err != nil {
			return routeFailed(err)
		}
		reply(i18n.T(l, "assistant-channels_plugin.now_to_main"))
	case "/new", "/新对话": // i18n-ignore: command alias typed by the user
		// In a thread it starts the thread over; the channel's target stays where it is.
		threaded := b.IsThread()
		if err := applyRoute(channel.TargetNew); err != nil {
			return routeFailed(err)
		}
		if rest == "" {
			if threaded {
				reply(i18n.T(l, "assistant-channels_plugin.thread_next_is_new"))
			} else {
				reply(i18n.T(l, "assistant-channels_plugin.next_is_new"))
			}
			return true, "", nil
		}
		return false, rest, nil // "/new help me…": the rest starts it
	case "/stop", "/停": // i18n-ignore: command alias typed by the user
		rt, err := Route(ctx, p, b, plugin(), channel.Message{})
		if !p.ThreadBindingCurrent(b) {
			return true, "", ErrAdmissionChanged
		}
		switch {
		case err != nil:
			reply(i18n.T(l, "assistant-channels_plugin.not_stopped", i18n.Args{"error": err.Error()}))
			return true, "", err
		case rt.IsNew():
			reply(i18n.T(l, "assistant-channels_plugin.nothing_running"))
		default:
			if checkpoint != nil {
				if err := checkpoint(); err != nil {
					return true, "", err
				}
			}
			if err := p.InterruptSession(ctx, rt.Machine(), rt.Session().SessionID); err != nil {
				reply(i18n.T(l, "assistant-channels_plugin.not_stopped", i18n.Args{"error": textfmt.Clip(textfmt.OneLine(err.Error()), 200)}))
				return true, "", err
			}
			if err := p.StopMatchingRun(ctx, b, id, rt.Session().SessionID); err != nil {
				return true, "", err
			}
			p.ChannelsChanged()
			p.Typing(ctx, id, false)
			reply(i18n.T(l, "assistant-channels_plugin.stopped"))
		}
	case "/status", "/状态": // i18n-ignore: command alias typed by the user
		reply(StatusText(ctx, p, b, plugin()))
	default:
		return false, text, nil
	}
	return true, "", nil
}
