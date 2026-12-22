// Package botport is what the core (internal/extmgr) needs of the chat bot's client: the open platform's REST calls,
// the long connection that delivers its events, and the device-code registration that creates an app
// (docs/architecture/core-and-modules.md "Provider seams", #13404).
//
// The core declares it here in its own terms, with the pure types of internal/botcard; the composition root
// (internal/modules/all) provides it in the init of the lark module's file, under the module's build constraint. With
// the module left out of the build nothing is provided: Available reports false, the bot cannot be bound or started,
// and everything else of the hub runs as before.
//
// Everything is provided while the program initializes, before main runs, and only read afterwards.
package botport

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/moduleswitch"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkcommentwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Client makes the app's REST calls with a tenant access token it keeps fresh.
type Client interface {
	AppID() string
	Domain() string
	BotInfo(ctx context.Context) (botcard.BotInfo, error)
	AutoConfigure(ctx context.Context) botcard.ConfigureReport
	ConfigureMeeting(ctx context.Context) botcard.ConfigureReport

	Send(ctx context.Context, idType, id, msgType, content, uuid string) (string, error)
	SendUser(ctx context.Context, openID, msgType, content, uuid string) (messageID, chatID string, err error)
	Reply(ctx context.Context, messageID, msgType, content, uuid string, inThread bool) (string, error)
	ReadDocumentComment(ctx context.Context, target larkcommentwire.Target, replyID larkcommentwire.ReplyID) (larkcommentwire.Comment, error)
	ReplyDocumentComment(ctx context.Context, target larkcommentwire.Target, text string) (string, error)
	AnswerContent(ctx context.Context, text string) (msgType, content string, err error)
	UploadImage(ctx context.Context, filename string, data []byte) (string, error)
	React(ctx context.Context, messageID, emoji string) (string, error)
	Unreact(ctx context.Context, messageID, reactionID string) error
	Pin(ctx context.Context, messageID string) error
	Unpin(ctx context.Context, messageID string) error
	Pins(ctx context.Context, chatID string) ([]botcard.Pin, error)
	// ChatKind is a group chat's chat_mode and group_message_type (GET /open-apis/im/v1/chats/:chat_id): "topic" /
	// "thread" for a topic group chat.
	ChatKind(ctx context.Context, chatID string) (chatMode, groupMessageType string, err error)
	// InChat checks membership as the bot itself. Reading chat metadata alone does not prove membership.
	InChat(ctx context.Context, chatID string) (bool, error)
	Recall(ctx context.Context, messageID string) error
	UpdateCard(ctx context.Context, messageID, card string) error
	Message(ctx context.Context, messageID string) ([]botcard.Item, error)
	UserName(ctx context.Context, openID string) (string, error)
	Resource(ctx context.Context, messageID, key, kind string, limit int64) ([]byte, string, error)

	CardCreate(ctx context.Context, card string) (string, error)
	CardUpdate(ctx context.Context, id, card string, seq int64) error
	CardStream(ctx context.Context, id, element, text string, seq int64) error
	CardSettings(ctx context.Context, id string, streaming bool, seq int64) error

	CotCreate(ctx context.Context, chatID, replyTo string, inThread bool) (cotID, messageID string, err error)
	CotAppend(ctx context.Context, cotID, messageID string, events []botcard.CotEvent) error
	CotComplete(ctx context.Context, cotID, messageID, reason string) error

	BotJoin(ctx context.Context, meetingNo, callID string) (string, error)
	BotLeave(ctx context.Context, meetingID string) error
	BotEvents(ctx context.Context, meetingID, pageToken string, pageSize int) (larkmeetingwire.EventsPage, error)
	MeetingGet(ctx context.Context, meetingID string) (larkmeetingwire.MeetingInfo, error)
	RealtimeEndpoint(ctx context.Context, meetingID string) (larkmeetingwire.RealtimeEndpoint, error)
	ReadSharedDoc(ctx context.Context, rawURL string, objType larkmeetingwire.DocObjType, token larkmeetingwire.DocToken) (larkmeetingwire.SharedDoc, error)
}

// Conn is the long connection that delivers the app's events to a handler.
type Conn interface {
	State() botcard.ConnState
	Run(ctx context.Context)
}

// Registrar creates an app in one authorization through a cloud's accounts site.
type Registrar interface {
	Begin(ctx context.Context, region, name string) (botcard.RegisterChallenge, error)
	Poll(ctx context.Context, region, deviceCode string) (botcard.RegisterTicket, error)
	// BeginWith is Begin that also asks for user scopes (the user sync, larksyncwire.RegisterOptions), and adds them to
	// an existing app instead of creating one when opts.AppID is set.
	BeginWith(ctx context.Context, region, name string, opts larksyncwire.RegisterOptions) (botcard.RegisterChallenge, error)
}

// SyncRegistrar is the app-registration subset the user sync needs from the manager's registrar (an unnamed interface
// alias so internal/modules/lark/larksync can declare the same Host without importing botport).
type SyncRegistrar = interface {
	BeginWith(ctx context.Context, region, name string, opts larksyncwire.RegisterOptions) (botcard.RegisterChallenge, error)
	Poll(ctx context.Context, region, deviceCode string) (botcard.RegisterTicket, error)
}

// SyncHost is what the Lark user sync service (internal/modules/lark/larksync) asks of the extension manager.
type SyncHost interface {
	HasSettings() bool
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
	SyncStore() larksyncwire.Store
	SealSecret(plain string) (string, error)
	OpenSecret(sealed string) (string, error)
	PrimaryApp(ctx context.Context) (appID, secret, domain string)
	// PrimaryTokens is the token source of the primary app when an extension supplies its tokens (secret is "" then),
	// nil when it uses its app secret.
	PrimaryTokens(ctx context.Context) larksyncwire.TokenSource
	Registrar() SyncRegistrar
	RegisteredDomain(region string) string
	CanWrite(r *http.Request) bool
	RunContext() context.Context
	Logf(format string, args ...any)
	BotLang(ctx context.Context) i18n.Lang
	UserLang() i18n.Lang
	Audit(ctx context.Context, action string, detail map[string]any)
	KBKick(connectorID string, scope connectorwire.Scope)
	EmitLarkMessages(binding string, msgs []larksyncwire.Message)
	PushLocalized(build func(i18n.Lang) map[string]any, collapseID string)
	IsMember() bool
}

// SyncService is the minimal interface the extension manager calls on the Lark user sync module (#13404).
type SyncService interface {
	Routes(api *http.ServeMux)
	Connector() connectorwire.Connector
	Loop(ctx context.Context)
	PrimaryTier(ctx context.Context) string
}

// MeetingClient is the subset of Client the meeting service needs (an unnamed interface alias so
// internal/modules/lark/meetingbot can declare the same Host without importing botport).
type MeetingClient = interface {
	AppID() string
	Domain() string
	BotInfo(ctx context.Context) (botcard.BotInfo, error)
	BotJoin(ctx context.Context, meetingNo, callID string) (string, error)
	BotLeave(ctx context.Context, meetingID string) error
	BotEvents(ctx context.Context, meetingID, pageToken string, pageSize int) (larkmeetingwire.EventsPage, error)
	MeetingGet(ctx context.Context, meetingID string) (larkmeetingwire.MeetingInfo, error)
	RealtimeEndpoint(ctx context.Context, meetingID string) (larkmeetingwire.RealtimeEndpoint, error)
	ReadSharedDoc(ctx context.Context, rawURL string, objType larkmeetingwire.DocObjType, token larkmeetingwire.DocToken) (larkmeetingwire.SharedDoc, error)
	Resource(ctx context.Context, messageID, key, kind string, limit int64) ([]byte, string, error)
	Send(ctx context.Context, idType, id, msgType, content, uuid string) (string, error)
	SendUser(ctx context.Context, openID, msgType, content, uuid string) (messageID, chatID string, err error)
	UpdateCard(ctx context.Context, messageID, card string) error
	UserName(ctx context.Context, openID string) (string, error)
}

// MeetingAudioConn is one manager-side stream connection to a meeting_audio extension contribution
// (an unnamed interface alias so internal/modules/lark/meetingbot can declare the same Host without importing botport).
type MeetingAudioConn = interface {
	Read(ctx context.Context) (isBinary bool, data []byte, err error)
	WriteText(ctx context.Context, data []byte) error
	WriteBinary(ctx context.Context, data []byte) error
	Close() error
}

// MeetingVoiceConn is one manager-side stream connection to the running voice extension (/ws),
// declared as an unnamed alias so internal/modules/lark/meetingbot never imports botport.
type MeetingVoiceConn = interface {
	Read(ctx context.Context) (isBinary bool, data []byte, err error)
	WriteText(ctx context.Context, data []byte) error
	WriteBinary(ctx context.Context, data []byte) error
	Close() error
}

// MeetingHost is what the Lark meeting service (internal/modules/lark/meetingbot) asks of the extension manager.
type MeetingHost interface {
	BotClient() (client MeetingClient, ownerOpenID, ownerChatID, botOpenID string, ok bool)
	MeetingsEnabled() bool
	Capture() recordingwire.Capture
	HasMeetingAudio(kind string) bool
	DialMeetingAudio(ctx context.Context, kind string) (MeetingAudioConn, error)
	DialVoice(ctx context.Context) (MeetingVoiceConn, error)
	MeetingPreferences(ctx context.Context) (transcription, attendance string)
	RunContext() context.Context
	Logf(format string, args ...any)
	UserLang() i18n.Lang
	UserLocation() *time.Location
	WebBase() string
	DecorateOwnerCard(ctx context.Context, cardJSON string) string
	Audit(ctx context.Context, action string, detail map[string]any)
	IsMember() bool
}

// MeetingService handles Feishu meeting invite and ended lifecycle events for the extension manager
// (modelled on SyncService). extmgr invokes OnInvite and OnEnded in separate goroutines so the
// long-connection event handler returns well within Feishu's 3-second delivery budget.
type MeetingService interface {
	Start(ctx context.Context)
	OnInvite(ctx context.Context, invite larkmeetingwire.Invite)
	OnEnded(ctx context.Context, ended larkmeetingwire.Ended)
	SetAttendance(ctx context.Context, recordingID, attendance string) (*botcard.CardResponse, error)

	// The meeting the owner picks in Persona (docs/protocol/protocol.md "Joining a Feishu meeting the owner picks"):
	// the bot joins that one by its number (POST /api/v1/meetings/lark/join), where it is (GET …/join/{id}), the
	// owner's Feishu meetings to pick from (GET /api/v1/meetings/lark/upcoming), and the one-tap authorization to read
	// their calendar (POST /api/v1/meetings/lark/calendar-grant). larkmeetingwire.ErrJoinOff: not here now.
	JoinByNumber(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest) (larkmeetingwire.LarkMeetingJoin, error)
	// JoinByNumberFor is JoinByNumber under the meetings layer's order (its JoinThrough holds the assistant for the
	// join, one meeting at a time across both routes): for the order's account and joining generation, the join taking
	// its join id as the recording id.
	JoinByNumberFor(ctx context.Context, req larkmeetingwire.LarkMeetingJoinRequest, order meetingwire.JoinOrder) (larkmeetingwire.LarkMeetingJoin, error)
	// WaitRestored waits until the service restored what it kept before a restart (its meeting provider can tell from
	// then on), or ctx ends; whether it has.
	WaitRestored(ctx context.Context) bool
	JoinStatus(ctx context.Context, id larkmeetingwire.LarkJoinRecordingID) (larkmeetingwire.LarkMeetingJoin, bool)
	Upcoming(ctx context.Context) (larkmeetingwire.LarkUpcomingMeetings, error)
	AskCalendarGrant(ctx context.Context) (larkmeetingwire.LarkCalendarGrant, error)
	// ForgetOwner ends every join the owner picked that the service keeps, and forgets what it cached of the owner,
	// telling nobody: the paired owner changed or left.
	ForgetOwner(ctx context.Context)
	// StopWaits ends every join still waiting for its meeting, telling nobody: joining meetings was switched off while
	// the owner stays paired. The meetings the bot is in already go on.
	StopWaits(ctx context.Context)
	// MeetingProvider is the bot as a meeting provider of the meetings layer (internal/meetings, the core's
	// meetingwire.Provider seam); nil when there is none.
	MeetingProvider() meetingwire.Provider
}

// Provider is what the lark module provides.
type Provider struct {
	// New is a client of the app on domain ("", "feishu", "lark" or a URL); httpClient replaces its HTTP client when
	// not nil (tests).
	New func(appID, appSecret, domain string, httpClient *http.Client) Client
	// NewWithTokens is a client of the app whose tokens come from tokens instead of an app secret
	// (docs/extensions/lark-token-providers.md); httpClient as New's.
	NewWithTokens func(appID string, tokens botcard.TokenSource, domain string, httpClient *http.Client) Client
	// NewConn is the long connection of a client New made, delivering events to handler.
	NewConn func(api Client, handler botcard.Handler, logf func(string, ...any)) Conn
	// NewRegistrar is a registrar of the clouds' accounts sites; host, when not "", replaces every region's (tests).
	NewRegistrar func(host string) Registrar
	// Sync is the user OAuth and the daily reader of the user sync (docs/extensions/bots.md "Reading as you: daily
	// sync").
	Sync larksyncwire.Provider
	// NewSyncService constructs the manager's user sync service (routes, connector, scheduler and state).
	NewSyncService func(host SyncHost) SyncService
	// NewMeetingService constructs the manager's meeting session service (nil falls back to NopMeetingService).
	NewMeetingService func(host MeetingHost) MeetingService
}

var provided *Provider

// Provide provides the bot's client (init only).
func Provide(module string, p Provider) {
	if provided != nil {
		panic("botport: provided twice")
	}
	provided = &p
	switched.Provide(module, struct{}{})
}

// switched keeps the module's id for the run-time switch (moduleswitch): Available asks it.
var switched = moduleswitch.NewPort[struct{}]("botport")

// InBuild reports whether this build has the bot (the lark module), whatever the switch.
func InBuild() bool { return provided != nil }

// Available reports whether this build has the bot and s has the lark module on: the one question the extension
// manager asks before it makes anything of the port (the constructors below are called only after it). A switched-off
// module is absent exactly as one built out.
func Available(s moduleswitch.Set) bool { return provided != nil && switched.On(s) }

// ErrUnavailable: this build has no bot client (the lark module is left out).
var ErrUnavailable = errors.New("the Feishu / Lark bot is not part of this build")

// New is a client of the app (Provider.New with the default HTTP client); nil when the build has none.
func New(appID, appSecret, domain string) Client {
	if provided == nil {
		return nil
	}
	return provided.New(appID, appSecret, domain, nil)
}

// NewWithHTTP is New with its HTTP client replaced (tests); nil when the build has none.
func NewWithHTTP(appID, appSecret, domain string, httpClient *http.Client) Client {
	if provided == nil {
		return nil
	}
	return provided.New(appID, appSecret, domain, httpClient)
}

// NewWithTokens is a client of the app whose tokens come from tokens (Provider.NewWithTokens); nil when the build has
// none. httpClient, when not nil, replaces its HTTP client (tests).
func NewWithTokens(appID string, tokens botcard.TokenSource, domain string, httpClient *http.Client) Client {
	if provided == nil {
		return nil
	}
	return provided.NewWithTokens(appID, tokens, domain, httpClient)
}

// NewConn is the long connection of api; nil when the build has none.
func NewConn(api Client, handler botcard.Handler, logf func(string, ...any)) Conn {
	if provided == nil {
		return nil
	}
	return provided.NewConn(api, handler, logf)
}

// NewRegistrar is a registrar; host, when not "", replaces every region's accounts site (tests). Nil when the build
// has none.
func NewRegistrar(host string) Registrar {
	if provided == nil {
		return nil
	}
	return provided.NewRegistrar(host)
}

// NewUserAuth is the user OAuth client (nil when the module is not provided); accounts and open, when not "", replace
// the accounts site and the open platform (tests).
func NewUserAuth(accounts, open string, httpClient *http.Client) larksyncwire.UserAuth {
	if provided == nil || provided.Sync.NewUserAuth == nil {
		return nil
	}
	return provided.Sync.NewUserAuth(accounts, open, httpClient)
}

// NewSyncer is one binding's reader of the user sync (nil when the module is not provided); now is the clock (nil:
// time.Now).
func NewSyncer(httpClient *http.Client, now func() time.Time) larksyncwire.Syncer {
	if provided == nil || provided.Sync.NewSyncer == nil {
		return nil
	}
	return provided.Sync.NewSyncer(httpClient, now)
}

// NewSyncService constructs the Lark user sync service for host (nil when the module is not provided).
func NewSyncService(host SyncHost) SyncService {
	if provided == nil || provided.NewSyncService == nil {
		return nil
	}
	return provided.NewSyncService(host)
}

type nopMeetingService struct{}

func (nopMeetingService) Start(context.Context)                            {}
func (nopMeetingService) OnInvite(context.Context, larkmeetingwire.Invite) {}
func (nopMeetingService) OnEnded(context.Context, larkmeetingwire.Ended)   {}
func (nopMeetingService) SetAttendance(context.Context, string, string) (*botcard.CardResponse, error) {
	return nil, nil
}
func (nopMeetingService) JoinByNumber(context.Context, larkmeetingwire.LarkMeetingJoinRequest) (larkmeetingwire.LarkMeetingJoin, error) {
	return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
}
func (nopMeetingService) JoinByNumberFor(context.Context, larkmeetingwire.LarkMeetingJoinRequest, meetingwire.JoinOrder) (larkmeetingwire.LarkMeetingJoin, error) {
	return larkmeetingwire.LarkMeetingJoin{}, larkmeetingwire.ErrJoinOff
}
func (nopMeetingService) WaitRestored(context.Context) bool { return true }
func (nopMeetingService) JoinStatus(context.Context, larkmeetingwire.LarkJoinRecordingID) (larkmeetingwire.LarkMeetingJoin, bool) {
	return larkmeetingwire.LarkMeetingJoin{}, false
}
func (nopMeetingService) Upcoming(context.Context) (larkmeetingwire.LarkUpcomingMeetings, error) {
	return larkmeetingwire.LarkUpcomingMeetings{}, larkmeetingwire.ErrJoinOff
}
func (nopMeetingService) AskCalendarGrant(context.Context) (larkmeetingwire.LarkCalendarGrant, error) {
	return larkmeetingwire.LarkCalendarGrant{}, larkmeetingwire.ErrJoinOff
}
func (nopMeetingService) ForgetOwner(context.Context)           {}
func (nopMeetingService) StopWaits(context.Context)             {}
func (nopMeetingService) MeetingProvider() meetingwire.Provider { return nil }

// NopMeetingService returns a no-op MeetingService used when no meeting session implementation is wired.
func NopMeetingService() MeetingService { return nopMeetingService{} }

// NewMeetingService constructs the Lark meeting service for host, falling back to NopMeetingService when none is provided.
func NewMeetingService(host MeetingHost) MeetingService {
	if provided == nil || provided.NewMeetingService == nil {
		return NopMeetingService()
	}
	if svc := provided.NewMeetingService(host); svc != nil {
		return svc
	}
	return NopMeetingService()
}
