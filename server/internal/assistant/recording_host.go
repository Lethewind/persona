package assistant

// What the recording module asks of the core (internal/recordinghost.Host): recordingHost hands each on to the
// Service, and holds the parts of the core's work that are only the module's question (attendeeMachine, attendeeRow,
// turnSettling).

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/transcribejob"
)

// attendeeMachine says whether machine is one this manager carries, and whether its node can be reached now: the
// devices' own list when the manager has them (the fleet), else the hub's.
func (s *Service) attendeeMachine(ctx context.Context, machine string) (ours, online bool) {
	if s.devs == nil {
		d, ok := s.device(ctx, machine)
		return ok, d.Online && d.Reachable
	}
	for _, d := range s.devs.List() {
		if d.ID == machine {
			return true, d.Online && d.Reachable
		}
	}
	return false, false
}

// attendeeRow is machine's session as the apps get it (its state, cards and origin decorated), and whether it is
// listed there.
func (s *Service) attendeeRow(ctx context.Context, machine, id string) (proto.Session, bool, error) {
	if s.fleetOn() {
		if _, ok := s.fleetMachine(machine); !ok {
			return proto.Session{}, false, nil
		}
		sess, ok := s.decoratedSession(machine, id)
		return sess, ok, nil
	}
	list, err := s.sessions(ctx, machine)
	if errors.Is(err, ErrNoDevice) {
		return proto.Session{}, false, nil
	}
	if err != nil {
		return proto.Session{}, false, err
	}
	for _, c := range list {
		if c.SessionID == id {
			return c, true, nil
		}
	}
	return proto.Session{}, false, nil
}

// turnSettling: machine's session's last turn ended less than its push's delay ago (and a little more) and is still
// followed: its push and the hooks of its end are decided against the session as it is then, so a batch waits.
func (s *Service) turnSettling(machine, id string, now time.Time) bool {
	ended, ok := s.turnsBook().EndedAt(machine + "/" + id)
	return ok && now.Sub(ended) < s.notifyTimings().doneDelay()+15*time.Second
}

// kbOwnerLanguage is the owner's language (kb.Engine.OwnerLanguage): what the minutes, summary and recap of a
// recording that says no language of its own are written in.
func (s *Service) kbOwnerLanguage() i18n.Lang { return s.lang(s.runCtx()) }

// recordingHost is the core as the recording module reaches it (recordinghost.Host), with the resident book's SessionPort embedded.
type recordingHost struct {
	s *Service
	meetingbook.Port
}

var _ recordinghost.Host = recordingHost{}

func (h recordingHost) Logf(format string, args ...any)            { h.s.logf(format, args...) }
func (h recordingHost) Handle(pattern string, fn http.HandlerFunc) { h.s.handle(pattern, fn) }
func (h recordingHost) RunCtx() context.Context                    { return h.s.runCtx() }
func (h recordingHost) Hello(ctx context.Context) Hello            { return h.s.hello(ctx) }
func (h recordingHost) Event(ctx context.Context, ev map[string]any) {
	h.s.event(ctx, ev)
}
func (h recordingHost) Lang(ctx context.Context) i18n.Lang { return h.s.lang(ctx) }
func (h recordingHost) AppLang(ctx context.Context, lang string) i18n.Lang {
	return h.s.appLang(ctx, lang)
}
func (h recordingHost) Location(ctx context.Context) *time.Location { return h.s.location(ctx) }
func (h recordingHost) Owner(ctx context.Context) string            { return h.s.owner(ctx) }
func (h recordingHost) WebBase(ctx context.Context) string          { return h.s.webBase(ctx) }
func (h recordingHost) MainSession(ctx context.Context) (machine, session string) {
	set := h.s.settings(ctx)
	return set.MachineID, set.Main
}
func (h recordingHost) MeetingPolicy(ctx context.Context) recordingwire.MeetingPolicy {
	v := h.s.settings(ctx)
	return recordingwire.MeetingPolicy{
		Glossary:           meetingGlossaryOf(v),
		GuardQuiet:         time.Duration(meetingQuietMinutesOf(v)) * time.Minute,
		GuardLimit:         time.Duration(meetingLimitMinutesOf(v)) * time.Minute,
		GuardAutoEnd:       meetingQuietAutoEndOf(v),
		RoomWebRead:        meetingRoomWebReadOf(v),
		SpeakerTurnsImport: h.s.speakerTurnsImport.Load(),
	}
}
func (h recordingHost) RoomWorkTools() []recordinghost.RoomWorkTool {
	return meetingtools.RoomWorkTools()
}

func (h recordingHost) MeetingStore(ctx context.Context) (recordingwire.MeetingStore, error) {
	e, err := h.s.knowledge.Get(ctx)
	if err != nil {
		return nil, err
	}
	return e, nil
}
func (h recordingHost) KBWake()                             { h.s.knowledge.Wake() }
func (h recordingHost) KBReadOnly(ctx context.Context) bool { return h.s.knowledge.ReadOnly(ctx) }
func (h recordingHost) KBConnected() bool                   { return h.s.knowledge.Connected() }

// Setting and PutSetting read and write the manager's settings rows; without a store none is read or written.
func (h recordingHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	if st := h.s.store(); st != nil {
		return st.Setting(ctx, key, out)
	}
	return false, nil
}
func (h recordingHost) PutSetting(ctx context.Context, key string, v any) error {
	if st := h.s.store(); st != nil {
		return st.PutSetting(ctx, key, v)
	}
	return nil
}

func (h recordingHost) Notify(ctx context.Context, n Notification) error {
	res, err := h.s.hub.NotifyRequest(ctx, NotifyRequest{Notification: n})
	if err == nil && n.ID != "" {
		h.s.rememberNotifyHeld(n.ID, res)
	}
	return err
}
func (h recordingHost) NoteCard(ctx context.Context, source string, n Notification) {
	h.s.noteCardResult(ctx, source, n, h.s.consumeNotifyHeld(n.ID))
}

func (h recordingHost) ChannelsPushed(machine, session, title, body string) {
	h.s.channelsPushed(machine, session, title, body)
}
func (h recordingHost) FeishuPushKeyed(ctx context.Context, machine, session, title, body, key string) error {
	return h.s.feishuPushKeyed(ctx, machine, session, title, body, key)
}
func (h recordingHost) ChannelPushTo(ctx context.Context, machine, session, title, body, ref string, took func(id string) bool) (map[string]error, error) {
	return h.s.channelPushTo(ctx, machine, session, title, body, ref, took)
}

// ActionTodos makes the to-dos of actions of list (kind: the minutes' or a day recap's, which names their ids).
func (h recordingHost) ActionTodos(ctx context.Context, list []recordingwire.MinutesAction, actions []string, kind, recording string, version int,
	note func(recordingwire.MinutesAction) string) ([]any, map[string]string, map[string]string, error) {
	todoID := func(aid string) string { return minutesTodoID(recording, version, aid) }
	if kind == todosOfRecap {
		todoID = func(aid string) string { return dayRecapTodoID(recording, version, aid) }
	}
	todos, made, byTask, err := h.s.actionTodos(ctx, list, actions, todoID, note)
	if todos == nil {
		return nil, made, byTask, err
	}
	out := make([]any, len(todos))
	for i, t := range todos {
		out[i] = t
	}
	return out, made, byTask, err
}
func (h recordingHost) ActionTodo(ctx context.Context, todoID string) string {
	return h.s.actionTodo(ctx, todoID)
}

// MeetingAnswerModel uses the configured meeting.answer model unless a test supplied one.
func (h recordingHost) MeetingAnswerModel() recordingwire.Model {
	if h.s.meetingModel != nil {
		return h.s.meetingModel
	}
	return h.s.models().PurposeModel(purposeMeetingAnswer)
}
func (h recordingHost) ApplyModel(ctx context.Context, purpose string, params map[string]any) error {
	return h.s.models().ApplyModel(ctx, purpose, params)
}

func (h recordingHost) Call(ctx context.Context, device, method string, params, out any) error {
	return h.s.call(ctx, device, method, params, out)
}
func (h recordingHost) SendOnce(ctx context.Context, machine string, params map[string]any) error {
	return h.s.sendOnce(ctx, machine, params)
}
func (h recordingHost) SendParams(ctx context.Context, p SendParams) (map[string]any, error) {
	return h.s.SendParams(ctx, p)
}
func (h recordingHost) Start(ctx context.Context, p StartParams) (proto.Session, error) {
	return h.s.start(ctx, p)
}
func (h recordingHost) StartSignedIn(ctx context.Context, p StartParams) (proto.Session, error) {
	return h.s.startSignedIn(ctx, p)
}
func (h recordingHost) UserSpoke(ctx context.Context, r SessionRef) { h.s.UserSpoke(ctx, r) }
func (h recordingHost) MissingAssistantMachine(ctx context.Context) error {
	return h.s.missingAssistantMachine(ctx)
}
func (h recordingHost) BeginAssistantStart(machine string) func() {
	return h.s.beginAssistantStart(machine)
}
func (h recordingHost) TitleFixed(machine, id string, started time.Time, kind, topic string) {
	h.s.titleFixed(machine, id, started, kind, topic)
}

// CanonicalMachine is machine as the devices name it (an id another one absorbed: that one).
func (h recordingHost) CanonicalMachine(machine string) string {
	if h.s.devs != nil {
		return h.s.devs.Canonical(machine)
	}
	return machine
}
func (h recordingHost) SameMachine(a, b string) bool { return h.s.sameMachine(a, b) }
func (h recordingHost) AttendeeMachine(ctx context.Context, machine string) (ours, online bool) {
	return h.s.attendeeMachine(ctx, machine)
}
func (h recordingHost) AttendeeRow(ctx context.Context, machine, id string) (proto.Session, bool, error) {
	return h.s.attendeeRow(ctx, machine, id)
}
func (h recordingHost) TurnSettling(machine, id string, now time.Time) bool {
	return h.s.turnSettling(machine, id, now)
}
func (h recordingHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return h.s.session(ctx, machine, id)
}
func (h recordingHost) SessionsChanged(machine string) { h.s.sessionsChanged(machine) }
func (h recordingHost) IsMainOn(ctx context.Context, machine, session string) bool {
	return h.s.isMainOn(ctx, machine, session)
}
func (h recordingHost) LastSeq(ctx context.Context, machine, sid string) int {
	return h.s.lastSeq(ctx, machine, sid)
}

func (h recordingHost) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return h.s.guestOf(ctx, machine, session)
}
func (h recordingHost) RoomOf(ctx context.Context, machine, session string) (string, bool, error) {
	return h.s.roomOf(ctx, machine, session)
}
func (h recordingHost) GuestSetRoom(ctx context.Context, machine, id, recording string, tools ...string) error {
	return h.s.guestSetRoom(ctx, machine, id, recording, tools...)
}
func (h recordingHost) GuestDrop(ctx context.Context, id string) error { return h.s.guestDrop(ctx, id) }
func (h recordingHost) IsRoom(session string) bool                     { return h.s.isRoom(session) }
func (h recordingHost) ConversationOrigins() (map[string]recordinghost.Origin, bool) {
	m, ok := h.s.conversationOrigins()
	if !ok {
		return nil, false
	}
	out := make(map[string]recordinghost.Origin, len(m))
	for id, o := range m {
		out[id] = recordinghost.Origin{Origin: o.origin, Ref: o.ref, Machine: o.machine, Ext: o.ext}
	}
	return out, true
}
func (h recordingHost) OriginsOf(ctx context.Context, origin string) []recordinghost.Origin {
	var out []recordinghost.Origin
	for _, o := range h.s.originsOf(ctx, origin) {
		out = append(out, recordinghost.Origin{Origin: origin, Ref: o.ref, Machine: o.machine, Session: o.session})
	}
	return out
}
func (h recordingHost) OriginSet(ctx context.Context, machine, id, origin, ref, ext string) {
	h.s.originSet(ctx, machine, id, origin, ref, ext)
}
func (h recordingHost) OriginDrop(ctx context.Context, id string) { h.s.originDrop(ctx, id) }

func (h recordingHost) TranscriptionTarget(ctx context.Context) (ref, choice string, err error) {
	return h.s.transcriptionTarget(ctx)
}

// TranscriptionInfo is contribution ref's info; transcribejob.ErrNoTranscribers without an extensions layer.
func (h recordingHost) TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error) {
	if h.s.trans == nil {
		return extwire.TranscriptionInfo{}, transcribejob.ErrNoTranscribers
	}
	return h.s.trans.TranscriptionInfo(ctx, ref)
}
func (h recordingHost) DialJob(ctx context.Context, ref string) (*transcribejob.Conn, error) {
	return h.s.dialJob(ctx, ref)
}
func (h recordingHost) TranscriptionReadyAwait() bool { return h.s.transcriptionReadyAwait() }

func (h recordingHost) InSpaceRecording(ctx context.Context, rawID string) bool {
	return h.s.inSpaceRecording(ctx, rawID)
}
func (h recordingHost) PutSpaceRecordingRoute(w http.ResponseWriter, r *http.Request, u recordingwire.RecordingUpload, clean recordingwire.UploadCleaner) {
	h.s.putSpaceRecordingRoute(w, r, u, clean)
}

// DeleteSpaceRecording answers DELETE /api/v1/recordings/{id} for recording id when it was saved into a track
// (space_recordings.go); false, having answered nothing, for any other.
func (h recordingHost) DeleteSpaceRecording(w http.ResponseWriter, r *http.Request, id string) bool {
	row, ok := h.s.spaceRecordingOf(r.Context(), id)
	if !ok {
		return false
	}
	deleted, err := h.s.deleteSpaceRecording(r.Context(), row, time.Now())
	if err != nil {
		writeSpaceRecordingError(w, err)
		return true
	}
	apierr.WriteJSON(w, map[string]any{"deleted": deleted})
	return true
}
func (h recordingHost) SpaceRecordingStates(ctx context.Context) (kept []recordingwire.RecordingState, deleted []string) {
	return h.s.spaceRecordingStates(ctx)
}

// todosOfRecap names a day recap's action items to ActionTodos (the module's todosOfRecap).
const todosOfRecap = "recap"
