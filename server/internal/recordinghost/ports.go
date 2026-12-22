package recordinghost

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/transcribejob"
)

// The Host is segmented by domain into narrow ports (Wave A PR-A5, #34532) so a caller that needs one domain names
// only that port; the composed Host stays the one seam the composition root hands the module. The module's own
// internal/modules/recording.Host is the same ports by the same names; modules/all checks the two align.

// RuntimePort is logging, route registration, the service's life and its event feed.
type RuntimePort interface {
	Logf(format string, args ...any)
	Handle(pattern string, fn http.HandlerFunc)
	RunCtx() context.Context
	Hello(ctx context.Context) assistantwire.Hello
	Event(ctx context.Context, ev map[string]any)
}

// ContextPort is the owner and the place the module runs in: language, zone, name, web base, the main conversation
// and the meeting policy.
type ContextPort interface {
	Lang(ctx context.Context) i18n.Lang
	AppLang(ctx context.Context, lang string) i18n.Lang
	Location(ctx context.Context) *time.Location
	Owner(ctx context.Context) string
	WebBase(ctx context.Context) string
	MainSession(ctx context.Context) (machine, session string)
	// MeetingPolicy is the owner's meeting policy in one read: the glossary, the guard reminders (#22603: quiet delay,
	// limit, and whether a quiet meeting nobody answered ends by itself), live-room WebFetch and the speaker-turns
	// import switch.
	MeetingPolicy(ctx context.Context) recordingwire.MeetingPolicy
	// RoomWorkTools returns the authoritative list of extra non-meeting work tools permitted for a meeting room.
	RoomWorkTools() []RoomWorkTool
}

// KBPort is the knowledge base the manager has open.
type KBPort interface {
	MeetingStore(ctx context.Context) (recordingwire.MeetingStore, error)
	KBWake()
	KBReadOnly(ctx context.Context) bool
	KBConnected() bool
}

// SettingsPort is the manager's settings rows (nil store: none written, none read).
type SettingsPort interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// NotifyPort is pushes, cards and channels.
type NotifyPort interface {
	Notify(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error)
	NoteCard(ctx context.Context, source string, n assistantwire.Notification, result assistantwire.NotifyResult)
	ChannelsPushed(machine, session, title, body string)
	FeishuPushKeyed(ctx context.Context, machine, session, title, body, key string) error
	ChannelPushTo(ctx context.Context, machine, session, title, body, ref string, took func(id string) bool) (map[string]error, error)
}

// TodoPort is to-dos made of action items (minutes and day recaps).
type TodoPort interface {
	ActionTodos(ctx context.Context, list []recordingwire.MinutesAction, actions []string, kind, recording string, version int,
		note func(recordingwire.MinutesAction) string) (out []any, made, byTask map[string]string, err error)
	ActionTodo(ctx context.Context, todoID string) string
}

// ModelPort is the models the module asks for.
type ModelPort interface {
	MeetingAnswerModel() recordingwire.Model
	ApplyModel(ctx context.Context, purpose string, params map[string]any) error
}

// FleetPort is the computers and their conversations.
type FleetPort interface {
	Call(ctx context.Context, device, method string, params, out any) error
	SendOnce(ctx context.Context, machine string, params map[string]any) error
	SendParams(ctx context.Context, p assistantwire.SendParams) (map[string]any, error)
	Start(ctx context.Context, p assistantwire.StartParams) (proto.Session, error)
	StartSignedIn(ctx context.Context, p assistantwire.StartParams) (proto.Session, error)
	UserSpoke(ctx context.Context, r assistantwire.SessionRef)
	MissingAssistantMachine(ctx context.Context) error
	BeginAssistantStart(machine string) func()
	TitleFixed(machine, id string, started time.Time, kind, topic string)
	CanonicalMachine(machine string) string
	SameMachine(a, b string) bool
	AttendeeMachine(ctx context.Context, machine string) (ours, online bool)
	AttendeeRow(ctx context.Context, machine, id string) (proto.Session, bool, error)
	TurnSettling(machine, id string, now time.Time) bool
	Session(ctx context.Context, machine, id string) (proto.Session, bool)
	SessionsChanged(machine string)
	IsMainOn(ctx context.Context, machine, session string) bool
	LastSeq(ctx context.Context, machine, sid string) int
}

// OriginPort is the conversations' origins. Guest and room membership lives in SessionPort, the one session-domain
// port.
type OriginPort interface {
	ConversationOrigins() (map[string]Origin, bool)
	OriginsOf(ctx context.Context, origin string) []Origin
	OriginSet(ctx context.Context, machine, id, origin, ref, ext string)
	OriginDrop(ctx context.Context, id string)
}

// TranscriptionPort is the meeting transcription the owner chose (the core's transcription seam).
type TranscriptionPort interface {
	TranscriptionTarget(ctx context.Context) (ref, choice string, err error)
	TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error)
	DialJob(ctx context.Context, ref string) (*transcribejob.Conn, error)
	TranscriptionReadyAwait() bool
}

// SpacePort is recordings saved into a track (the core's tracks).
type SpacePort interface {
	InSpaceRecording(ctx context.Context, rawID string) bool
	// PutSpaceRecordingRoute answers the upload u of a recording saved into a track; clean is the module's check of an
	// upload, run where the knowledge base's own upload runs it.
	PutSpaceRecordingRoute(w http.ResponseWriter, r *http.Request, u recordingwire.RecordingUpload, clean recordingwire.UploadCleaner)
	DeleteSpaceRecording(w http.ResponseWriter, r *http.Request, id string) bool
	SpaceRecordingStates(ctx context.Context) (kept []recordingwire.RecordingState, deleted []string)
}

// SessionPort is the authoritative in-process meeting-session book the core owns (internal/meetingsession): turns,
// Just-me marks, guests and rooms all reach the one resident service the assistant wires, so the core and the module
// share a single state instance. Calls are local (no RPC, no serialization). The stopped row stays the core-neutral
// proto session row the module already names.
type SessionPort interface {
	// SessionTurnSent marks a meeting batch about to start in machine's session and returns the mark time; a book
	// that cannot be read fails the send. domain is the linked recording id.
	SessionTurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error)
	// SessionTurnUnsent takes back a mark sent at when the send was refused and the turn never started.
	SessionTurnUnsent(machine, session string, at time.Time)
	// SessionTurnStopped applies a shown stopped session row to an open mark; reports whether it ended a turn.
	SessionTurnStopped(machine, session string, row proto.Session, restarted bool) bool
	// SessionTurnRunning reports whether a meeting turn may be open now; a read error asks for conservative refusal.
	SessionTurnRunning(ctx context.Context, machine, session string) (bool, error)
	// SessionTurnAgentRunning reports whether an open non-Persona Agent turn runs on machine.
	SessionTurnAgentRunning(ctx context.Context, machine string) (bool, error)
	// SessionJustMeMark marks a provisional Just-me turn and returns the rollback the send path runs when it did not
	// deliver and the turn never started.
	SessionJustMeMark(machine, session string) func()
	// GuestOf reports machine's session is a guest and returns its granted tools; an unreadable book errors.
	GuestOf(ctx context.Context, machine, session string) ([]string, bool, error)
	// RoomOf returns the recording whose room machine's session is; false when it is no room, an error when unreadable.
	RoomOf(ctx context.Context, machine, session string) (string, bool, error)
	// GuestSetRoom registers machine's session as recording's room with the given tools; no tools means the host's
	// default room tool list.
	GuestSetRoom(ctx context.Context, machine, id, recording string, tools ...string) error
	// GuestDrop forgets a guest or room conversation and its runtime mirrors.
	GuestDrop(ctx context.Context, id string) error
	// IsRoom reports whether session is a meeting room on any machine; what cannot be told is no room.
	IsRoom(session string) bool
}

// Host is what the recording module asks of the core: the same methods as the module's own Host, segmented by domain.
type Host interface {
	RuntimePort
	ContextPort
	KBPort
	SettingsPort
	NotifyPort
	TodoPort
	ModelPort
	FleetPort
	OriginPort
	TranscriptionPort
	SpacePort
	SessionPort
}
