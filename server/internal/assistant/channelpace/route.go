package channelpace

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Target is where a channel message goes. It is the channelpace-side value of the root's resolvedTarget; its fields
// are unexported and the root adapter converts it back to the root type at the boundary.
type Target struct {
	machine     string
	machineName string
	label       string
	session     proto.Session
	main        bool
	isNew       bool
}

// NewTarget builds a Target from its parts.
func NewTarget(machine, machineName, label string, session proto.Session, main, isNew bool) Target {
	return Target{machine: machine, machineName: machineName, label: label, session: session, main: main, isNew: isNew}
}

// Machine is the destination machine id.
func (t Target) Machine() string { return t.machine }

// MachineName is the destination machine's display name.
func (t Target) MachineName() string { return t.machineName }

// Label is the conversation label shown in the channel.
func (t Target) Label() string { return t.label }

// Session is the resolved conversation row.
func (t Target) Session() proto.Session { return t.session }

// Main reports the main conversation.
func (t Target) Main() bool { return t.main }

// IsNew reports the message starts a conversation that does not exist yet.
func (t Target) IsNew() bool { return t.isNew }

// RoutePort is what target/route resolution asks of the root. The hub-call encodings stay in the root adapter (no
// map[string]any crosses into this package).
type RoutePort interface {
	// PrefTarget reads the channel's persisted explicit target under the book lock.
	PrefTarget(ctx context.Context, id string) (channel.Target, bool)
	// NewTarget resolves a brand-new conversation target for the message.
	NewTarget(ctx context.Context, id string, m channel.Message) (Target, error)
	// MainTarget resolves the channel's default main-chat bot target.
	MainTarget(ctx context.Context) (Target, error)
	// DeviceName resolves a machine id to its canonical id and display name.
	DeviceName(ctx context.Context, machine string) (canonical, name string, ok bool)
	// Session reads a conversation row from the hub/store.
	Session(ctx context.Context, machine, session string) (proto.Session, bool)
	// MainSetting is the configured main conversation id.
	MainSetting(ctx context.Context) string
	// ConversationLabel renders a conversation's label for its main setting.
	ConversationLabel(sess proto.Session, main string) string
	// ThreadSessionGet asks the hub for one thread-bound session; ok is the hub's own ok flag.
	ThreadSessionGet(ctx context.Context, machine, session string) (sess proto.Session, ok bool, err error)
	// ThreadBinding returns the active thread binding's machine/session for the ref.
	ThreadBinding(b Binding) (machine, session string, ok bool)
	// BotLang is the owner language.
	BotLang(ctx context.Context) i18n.Lang
	// Waiting reports the answers/questions the channel waits on.
	Waiting(id string) channel.Waiting
}

// Binding is the channelpace view of a threadBindingRef.
type Binding struct {
	channel           string
	topic             string
	channelGeneration uint64
	generation        uint64
	idleTTL           time.Duration
}

// NewBinding builds a Binding.
func NewBinding(channelName, topic string, channelGeneration, generation uint64, idleTTL time.Duration) Binding {
	return Binding{channel: channelName, topic: topic, channelGeneration: channelGeneration, generation: generation, idleTTL: idleTTL}
}

// Channel is the channel id.
func (b Binding) Channel() string { return b.channel }

// Topic is the thread topic id ("" for the channel's main thread).
func (b Binding) Topic() string { return b.topic }

// IsThread reports the ref is a per-thread binding.
func (b Binding) IsThread() bool { return b.topic != "" }

// ChannelGeneration is the binding's channel generation.
func (b Binding) ChannelGeneration() uint64 { return b.channelGeneration }

// Generation is the binding entity generation.
func (b Binding) Generation() uint64 { return b.generation }

// IdleTTL is the binding's idle lifetime.
func (b Binding) IdleTTL() time.Duration { return b.idleTTL }

// TargetFor resolves the channel's configured target for a non-thread message (moved body of channelTargetFor minus
// the locked preference read, which the port performs).
func TargetFor(ctx context.Context, p RoutePort, id string, v channel.View, m channel.Message) (Target, error) {
	t := channel.Target{Kind: channel.TargetMain}
	if v.Kind == channel.KindMention {
		t.Kind = channel.TargetNew
	}
	if pref, ok := p.PrefTarget(ctx, id); ok {
		t = pref
	}
	l := p.BotLang(ctx)
	switch t.Kind {
	case channel.TargetNew:
		return p.NewTarget(ctx, id, m)
	case channel.TargetConversation:
		dID, dName, ok := p.DeviceName(ctx, t.MachineID)
		if !ok {
			return Target{}, errors.New(i18n.T(l, "assistant-channels_plugin.machine_gone"))
		}
		sess, ok := p.Session(ctx, dID, t.SessionID)
		if !ok {
			return Target{}, errors.New(i18n.T(l, "assistant-channels_plugin.chat_gone"))
		}
		sess.SessionID, sess.MachineID = t.SessionID, dID
		main := p.MainSetting(ctx)
		return NewTarget(dID, dName, p.ConversationLabel(sess, main), sess, t.SessionID == main, false), nil
	}
	return p.MainTarget(ctx)
}

// Route resolves where an accepted message goes: its thread's conversation when the channel keeps one per thread (a
// new one for the thread's first message, or when the thread's is gone), else the channel's target. Moved body of
// channelRoute.
func Route(ctx context.Context, p RoutePort, b Binding, v channel.View, m channel.Message) (Target, error) {
	if !b.IsThread() {
		return TargetFor(ctx, p, b.Channel(), v, m)
	}
	if machine, session, ok := p.ThreadBinding(b); ok {
		if dID, dName, dok := p.DeviceName(ctx, machine); dok {
			sess, ok, err := p.ThreadSessionGet(ctx, dID, session)
			if err != nil {
				return Target{}, err
			}
			if ok {
				sess.SessionID, sess.MachineID = session, dID
				main := p.MainSetting(ctx)
				return NewTarget(dID, dName, p.ConversationLabel(sess, main), sess, session == main, false), nil
			}
		}
	}
	return p.NewTarget(ctx, b.Channel(), m)
}

// StatusText renders the /status reply for a channel (moved body of channelStatusText).
func StatusText(ctx context.Context, p RoutePort, b Binding, v channel.View) string {
	l := p.BotLang(ctx)
	where := i18n.T(l, "assistant-channels_plugin.main_chat")
	if rt, err := Route(ctx, p, b, v, channel.Message{}); err == nil {
		switch {
		case rt.IsNew() && !rt.Main():
			where = i18n.T(l, "assistant-channels_plugin.next_new_chat")
		case !rt.Main():
			where = rt.Label()
		}
	}
	w := p.Waiting(b.Channel())
	out := i18n.T(l, "assistant-channels_plugin.status_to", i18n.Args{"target": where})
	if w.Answers > 0 {
		out += i18n.T(l, "assistant-channels_plugin.status_answers", i18n.Args{"count": w.Answers})
	}
	if w.Asks > 0 {
		out += i18n.T(l, "assistant-channels_plugin.status_asks", i18n.Args{"count": w.Asks})
	}
	return out
}
