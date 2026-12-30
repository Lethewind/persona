package channelpace

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/channelimages"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// purposeLarkAgent mirrors models.PurposeLarkAgent ("lark.agent"); channelpace cannot import models because models imports this package.
const purposeLarkAgent = "lark.agent"

// TurnPort is the turn-plan builder's view of the root service. The hub parameter map is assembled in the root
// adapter, so this port returns typed values only.
type TurnPort interface {
	RoutePort
	ThreadBindingCurrent(Binding) bool
	Hello(ctx context.Context) (locale, owner, assistantName string)
	AnswerLanguage(locale string) string
	LocalRoot(ctx context.Context, machine string) channelimages.Root
	MentionBlock(ctx context.Context, public bool, channelID, chatKind, chatID string, members int) (string, proto.ToneCardRef)
	OwnerToneCard(ctx context.Context, machine, session string) bool
	FitImage(ctx context.Context, data []byte, max int) (dataOut []byte, mime string, err error)
	UploadFile(ctx context.Context, machine, name string, data []byte) (string, error)
	StartModel(ctx context.Context, id, machine, tier string) any
	LastBase(ctx context.Context, machine, session string) (seq int, history string, committed bool)
	UserSpoke(ctx context.Context, machine, session string)
}

// StartTurn is the first-turn payload for a brand-new conversation.
type StartTurn struct {
	text          string
	images        []proto.Image
	main          bool
	public        bool
	defaultTags   []string
	pick          any
	purpose       string
	modelOverride *wire.ChannelModelOverride
}

func NewStartTurn(text string, images []proto.Image, main, public bool, defaultTags []string, pick any, purpose string, modelOverride *wire.ChannelModelOverride) *StartTurn {
	return &StartTurn{text: text, images: images, main: main, public: public, defaultTags: defaultTags, pick: pick, purpose: purpose, modelOverride: modelOverride}
}
func (s *StartTurn) Text() string                              { return s.text }
func (s *StartTurn) Images() []proto.Image                     { return s.images }
func (s *StartTurn) Main() bool                                { return s.main }
func (s *StartTurn) Public() bool                              { return s.public }
func (s *StartTurn) DefaultTags() []string                     { return s.defaultTags }
func (s *StartTurn) Pick() any                                 { return s.pick }
func (s *StartTurn) Purpose() string                           { return s.purpose }
func (s *StartTurn) ModelOverride() *wire.ChannelModelOverride { return s.modelOverride }

// SendSpec is the typed source of the session.send parameter map the root adapter encodes.
type SendSpec struct {
	sessionID     string
	text          string
	clientMsgID   string
	public        bool
	images        []proto.Image
	modelOverride *wire.ChannelModelOverride
}

func NewSendSpec(sessionID, text, clientMsgID string, public bool, images []proto.Image, modelOverride *wire.ChannelModelOverride) *SendSpec {
	return &SendSpec{sessionID: sessionID, text: text, clientMsgID: clientMsgID, public: public, images: images, modelOverride: modelOverride}
}
func (s *SendSpec) SessionID() string     { return s.sessionID }
func (s *SendSpec) Text() string          { return s.text }
func (s *SendSpec) ClientMsgID() string   { return s.clientMsgID }
func (s *SendSpec) Public() bool          { return s.public }
func (s *SendSpec) Images() []proto.Image { return s.images }

// ModelParams are the model parameters of session.send that the message's override sets.
func (s *SendSpec) ModelParams() map[string]any {
	params := map[string]any{}
	if o := s.modelOverride; o != nil {
		for name, value := range map[string]string{"launcher": o.Launcher, "runtime": o.Runtime, "model": o.Model, "effort": o.Effort, "channel": o.Channel} {
			if value != "" {
				params[name] = value
			}
		}
	}
	return params
}

// Turn is a prepared channel turn: the run identity always, and either a StartTurn (new conversation) or a SendSpec
// (an existing one). A nil Turn means the message carried nothing renderable.
type Turn struct {
	run             channel.Run
	start           *StartTurn
	send            *SendSpec
	transientTarget bool
}

func (t *Turn) Run() channel.Run      { return t.run }
func (t *Turn) Start() *StartTurn     { return t.start }
func (t *Turn) Send() *SendSpec       { return t.send }
func (t *Turn) TransientTarget() bool { return t.transientTarget }

// BuildChannelTurn pins the destination and renders the input before any node write. Recovery uses the same execution
// identity and the original target.
func BuildChannelTurn(ctx context.Context, p TurnPort, binding Binding, v channel.View, m channel.Message) (*Turn, error) {
	if !p.ThreadBindingCurrent(binding) {
		return nil, ErrAdmissionChanged
	}
	id := binding.Channel()
	if v.ID == "" {
		return nil, fmt.Errorf("no channel %s", id)
	}
	if notOwners(m) || v.Kind == channel.KindMention && !m.VerifiedOwner() {
		return nil, errors.New(i18n.T(p.BotLang(ctx), "assistant-channels_plugin.mention_owner_required"))
	}
	caps := v.Capabilities.Normalized()
	rt, err := Route(ctx, p, binding, v, m)
	if err != nil {
		return nil, err
	}
	watchContext(ctx, rt.Machine())
	locale, owner, assistantName := p.Hello(ctx)
	lang := i18n.Lang(locale)
	// Files are offered where an answer's are read: in a private reply, from a conversation in the assistant directory
	// (a new one starts there).
	ext, root := m.PluginRunExt(v), p.LocalRoot(ctx, rt.Machine())
	privateLocal := channel.PrivateReply(ext) && root.Reads() && (rt.IsNew() || root.IsDir(rt.Session().Cwd))
	local := caps.ImagesOut && privateLocal
	localFiles := caps.FilesOut && privateLocal
	public := ext["public"] != ""
	toneBlock, toneCard := p.MentionBlock(ctx, public, v.ID, string(m.ChatKind), m.ChatID, m.ChatMembers)
	in := prompts.ChannelMessage{Persona: true, Name: v.Name, Owner: strings.TrimSpace(owner), Assistant: assistantName, Plain: caps.Format == channel.FormatPlain,
		Asks: caps.Asks != channel.AsksNone, ImagesOut: caps.ImagesOut, LocalImages: local, LocalFiles: localFiles, Public: public,
		OwnerReply: prompts.OwnerReplyFor(id, v.OwnerReply), SendTools: slices.Clone(v.SendTools), Language: p.AnswerLanguage(locale),
		Chat: m.Chat, Topic: m.Topic, Context: m.Context, Text: strings.TrimSpace(m.Text), Quote: m.Quote, Forward: m.Forward, Anchor: channelroute.AnchorID(id, m.ID),
		Unsupported: slices.Clone(m.Unsupported), ToneCard: toneBlock}
	if in.Public && !rt.IsNew() { // the main chat's card for the owner stays in its system layer: say it is not for this reply
		in.OwnerToneCard = p.OwnerToneCard(ctx, rt.Machine(), rt.Session().SessionID)
	}
	var images []proto.Image
	for _, img := range m.Images {
		if len(images) >= channel.ImagesMost {
			in.Unsupported = append(in.Unsupported, i18n.T(lang, "assistant-channels_plugin.extra_images"))
			continue
		}
		data, mime := img.Data, img.MIME
		if len(data) > channel.ImageMost { // a photo sent as the original: scaled down to fit, not dropped (#11985)
			fit, fitType, fitErr := p.FitImage(ctx, data, channel.ImageMost)
			if fitErr != nil {
				in.Unsupported = append(in.Unsupported, i18n.T(lang, "assistant-channels_plugin.image_too_large"))
				continue
			}
			data, mime = fit, fitType
		}
		if !strings.HasPrefix(mime, "image/") {
			mime = http.DetectContentType(data)
		}
		images = append(images, proto.Image{Mime: mime, Data: base64.StdEncoding.EncodeToString(data)})
	}
	for _, f := range m.Files {
		if !caps.FilesIn || len(f.Data) > channel.FileMost || rt.Machine() == "" {
			name := textfmt.FirstNonEmpty(f.Name, i18n.T(lang, "assistant-channels_plugin.unnamed"))
			in.Unsupported = append(in.Unsupported, i18n.T(lang, "assistant-channels_plugin.unsupported_file", i18n.Args{"name": i18n.Verbatim(name)}))
			continue
		}
		path, err := p.UploadFile(ctx, rt.Machine(), textfmt.FirstNonEmpty(f.Name, "file"), f.Data)
		if err != nil {
			return nil, fmt.Errorf("%s%w", i18n.T(p.BotLang(ctx), "assistant-channels_plugin.save_file", i18n.Args{"machine": rt.MachineName()}), err)
		}
		in.Files = append(in.Files, path)
	}
	in.Unsupported = slices.Compact(in.Unsupported)
	if m.Empty() && len(images) == 0 {
		return nil, nil
	}
	text := prompts.RenderChannelMessage(in)
	run := channel.Run{ID: id + "_" + m.ID, Channel: id, ReplyTo: m.ID, MachineID: rt.Machine(), TargetKind: channel.TargetConversation, Label: rt.Label(), Ext: ext,
		Started: time.Now().UTC(), Probe: channel.Probe(in.Text, append(slices.Clone(in.Files), in.Forward, in.Quote)...), ToneCard: toneCard}
	transientTarget := m.TargetOverride != nil &&
		(m.TargetOverride.Kind == channel.TargetMain ||
			m.TargetOverride.Kind == channel.TargetConversation ||
			(m.TargetOverride.Kind == channel.TargetNew && !binding.IsThread()))
	override := channel.NormalizedModelOverride(m.ModelOverride)
	if rt.IsNew() {
		var pick any
		purpose := ""
		if !rt.Main() {
			pick = p.StartModel(ctx, id, rt.Machine(), strings.TrimSpace(m.Tier))
			if mp := strings.TrimSpace(m.Purpose); mp != "" && channel.AllowedChannelPurpose(mp) {
				purpose = mp
			} else if dp := v.EffectiveDefaultPurpose(); dp != "" {
				purpose = dp
			}
		}
		start := NewStartTurn(text, images, rt.Main(), public, m.DefaultTags, pick, purpose, override)
		return &Turn{run: run, start: start, transientTarget: transientTarget}, nil
	}
	sid := rt.Session().SessionID
	run.SessionID = sid
	cid := channel.ClientMsgID(id, m.ID)
	run.MsgIDs = []string{cid}
	seq, history, committed := p.LastBase(ctx, rt.Machine(), sid)
	ApplySessionBase(&run, seq, history, committed)
	if !p.ThreadBindingCurrent(binding) {
		return nil, ErrAdmissionChanged
	}
	if m.VerifiedOwner() {
		p.UserSpoke(ctx, rt.Machine(), sid) // unarchived, and its title the user's to keep
	}
	send := NewSendSpec(sid, text, cid, public, images, override)
	return &Turn{run: run, send: send, transientTarget: transientTarget}, nil
}
