package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- the channels as the hub has them ----

// channelsNow is the hub's list of the channels (channels.list), kept a few seconds: for what looks often (a run's
// sink every second, every card and turn's end).
func (s *Service) channelsNow(ctx context.Context) ([]channel.View, error) {
	if list, fresh := s.channels().Listed(); fresh {
		return list, nil
	}
	list, err := s.channelsFresh(ctx)
	return list.Channels, err
}

type channelTransportList struct {
	Channels        []channel.View                     `json:"channels"`
	TargetOverrides map[string]*channel.TargetOverride `json:"target_overrides"`
}

// channelsFresh is the hub's list of the channels now (the app's pages: a switch just changed shows at once).
func (s *Service) channelsFresh(ctx context.Context) (channelTransportList, error) {
	started := time.Now()
	var res channelTransportList
	if err := s.appCall(ctx, AppChannels, ChannelsList, map[string]any{}, &res); err != nil {
		return channelTransportList{}, err
	}
	s.channels().KeepList(res.Channels, started)
	return res, nil
}

// pluginChannel is channel id when a plugin contributes it (false when there is no such channel now, or the hub
// could not be asked).
func (s *Service) pluginChannel(ctx context.Context, id string) (channel.View, bool) {
	v, ok, _ := s.pluginChannelNow(ctx, id)
	return v, ok
}

func (s *Service) pluginChannelNow(ctx context.Context, id string) (channel.View, bool, error) {
	v, err := s.messageChannel(ctx, id)
	if v.Source != channel.SourcePlugin {
		return channel.View{}, false, err
	}
	return v, true, nil
}

func (s *Service) messageChannel(ctx context.Context, id string) (channel.View, error) {
	list, err := s.channelsNow(ctx)
	for _, v := range list {
		if v.ID == id && (v.Kind == channel.KindIM || v.Kind == channel.KindMention) {
			return v, nil
		}
	}
	return channel.View{}, err
}

// botLang is the language of what the bots and the channels write: the request's when the context carries one (the
// app's request, withRequestLang), else the user's (docs/protocol/i18n.md "Protocol"), zh-Hans while no client has said one.
func (s *Service) botLang(ctx context.Context) i18n.Lang {
	if l := i18n.From(ctx); l != "" {
		return l
	}
	return i18n.Lang(s.hello(ctx).Locale).Or(i18n.Default)
}

// withRequestLang is r with its Accept-Language (the hub relays the app's headers) in its context, for botLang.
func withRequestLang(r *http.Request) *http.Request {
	if l := i18n.FromRequest(r); l != "" {
		return r.WithContext(i18n.With(r.Context(), l))
	}
	return r
}

// channelList is every channel as the app sees it: the hub's list with what is the assistant's filled in.
func (s *Service) channelList(ctx context.Context) (out []channel.View, err error) {
	s.channels().WhileSettled(func() {
		var list channelTransportList
		if list, err = s.channelsFresh(ctx); err != nil {
			return
		}
		out = make([]channel.View, len(list.Channels))
		for i, v := range list.Channels {
			if out[i], _, err = s.channelViewWithRevision(ctx, v); err != nil {
				out = nil
				return
			}
		}
	})
	return out, err
}

func (s *Service) channelViewWithRevision(ctx context.Context, v channel.View) (channel.View, channelbook.Settings, error) {
	set, read := s.channels().Settings(ctx, v.ID)
	if !read && !channelReadOnly(v) {
		return channel.View{}, channelbook.Settings{}, channelpace.ErrStateUnread
	}
	v = s.channelWithSettings(ctx, v, set)
	v.Revision = set.Revision(v)
	return v, set, nil
}

// filledChannel is v with its target, and a plugin channel's features.
func (s *Service) filledChannel(ctx context.Context, v channel.View) channel.View {
	set, _ := s.channels().Settings(ctx, v.ID)
	return s.channelWithSettings(ctx, v, set)
}

func (s *Service) channelWithSettings(ctx context.Context, v channel.View, set channelbook.Settings) channel.View {
	switch {
	case v.Source == channel.SourceBuiltin && v.Kind == channel.KindIM:
		t := s.feishuChannelTarget(ctx)
		v.Target = &t
	case v.Source == channel.SourcePlugin && (v.Kind == channel.KindIM || v.Kind == channel.KindMention) && v.Installed:
		t, chosen := set.Target()
		if !chosen {
			t = channel.Target{Kind: channel.TargetMain}
			if v.Kind == channel.KindMention {
				t.Kind = channel.TargetNew
			}
		}
		if t.Kind == channel.TargetConversation && t.Title == "" {
			t.Title = s.conversationTitle(ctx, t.MachineID, t.SessionID)
		}
		v.Target = &t
		v = set.Threads(v)
		if v.Kind == channel.KindIM {
			v.Features = channel.PluginFeatures(s.botLang(ctx), v.Capabilities, set.Features())
		}
	}
	return v
}

// conversationTitle is how a conversation is called in the channel's settings.
func (s *Service) conversationTitle(ctx context.Context, machine, session string) string {
	c, ok := s.session(ctx, machine, session)
	if !ok {
		return ""
	}
	return conversationName(c, s.settings(ctx).Main)
}

type channelRead struct {
	view      channel.View
	settings  channelbook.Settings
	overrides map[string]*channel.TargetOverride
}

func (s *Service) channelView(ctx context.Context, id string) (read channelRead, found bool, err error) {
	s.channels().WhileSettled(func() { read, found, err = s.channelViewSettled(ctx, id) })
	return read, found, err
}

// channelViewSettled reads the settings and override hints; it runs inside channelbook.Book.WhileSettled.
func (s *Service) channelViewSettled(ctx context.Context, id string) (channelRead, bool, error) {
	list, err := s.channelsFresh(ctx)
	if err != nil {
		return channelRead{}, false, err
	}
	for _, v := range list.Channels {
		if v.ID == id {
			view, set, err := s.channelViewWithRevision(ctx, v)
			return channelRead{view: view, settings: set, overrides: list.TargetOverrides}, true, err
		}
	}
	return channelRead{}, false, nil
}

func (s *Service) channelDetail(ctx context.Context, id string) (channel.Detail, bool, error) {
	read, ok, err := s.channelView(ctx, id)
	if err != nil || !ok {
		return channel.Detail{}, ok, err
	}
	return s.channelDetailFrom(ctx, read), true, nil
}

func channelSettingsURL(v channel.View) string {
	switch {
	case v.Source == channel.SourceBuiltin && v.Kind == channel.KindIM:
		return "settings/connectors/feishu-bot"
	case v.ID != channel.App && v.Source == channel.SourcePlugin && v.Plugin != "":
		return "settings/plugins/" + v.Plugin
	default:
		return ""
	}
}

func (s *Service) channelDetailFrom(ctx context.Context, read channelRead) channel.Detail {
	v := read.view
	d := channel.Detail{
		View:           v,
		Conversations:  read.settings.Recent(),
		TargetOverride: read.settings.TargetOverride(v, read.overrides),
		SettingsURL:    channelSettingsURL(v),
	}
	if v.ID != channel.App {
		d.Waiting = s.channels().Waiting(v.ID)
		if v.Source == channel.SourceBuiltin && v.Kind == channel.KindIM {
			d.Waiting.Asks = s.larkModule().CardsWaiting()
		}
	}
	for i := range d.Conversations {
		if t := s.conversationTitle(ctx, d.Conversations[i].MachineID, d.Conversations[i].SessionID); t != "" {
			d.Conversations[i].Title = t
		}
	}
	return d
}

// isAssistantConversation: session on machine is one of the assistant's conversations, as the hub lists it.
func (s *Service) isAssistantConversation(ctx context.Context, machine, session string) bool {
	if !s.fleetOn() {
		row, ok := s.session(ctx, machine, session)
		return ok && s.agentPrefs().VisibleAssistant(ctx, machine, session, row, s.deletionRows)
	}
	m, ok := s.fleetMachineByID(machine, false)
	if !ok || session == "" {
		return false
	}
	return s.agentPrefs().AssistantConversation(ctx, m.ID, session, func() (proto.Session, bool, error) {
		row, found, err := s.fleetSessionRow(ctx, m, session)
		if found && !row.Assistant {
			row.Assistant = s.backgroundMatcher(ctx, m.ID).matches(&row)
		}
		return row, found, err
	}, s.archivedRow, s.deletionRows)
}
