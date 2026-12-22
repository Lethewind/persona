package recording

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/transcribejob"
)

// Service stands in for the manager with settings, a fake hub, the recording
// storage contract and scripted transcription. The real knowledge base is
// exercised through the registered recording layer in modules/all.

// Settings are the assistant's settings the module reads (Host.MainSession, Host.MeetingGlossary and the meeting
// transcription's choice).
type Settings struct {
	MachineID, Main                 string
	MeetingGlossary                 *[]string
	MeetingTranscriptionExtension   *string
	MeetingTranscriptionInstall     *string
	RecordingDays                   *int
	Timezone                        string
	OwnerName                       string
	MeetingTranscriptionDefaultHub  bool
	MeetingTranscriptionUnavailable bool // the chosen contribution cannot transcribe live (readiness)
	// The reminders while a meeting records (Host.MeetingGuard): none unless a test sets them.
	MeetingQuiet, MeetingLimit time.Duration
	MeetingQuietAutoEnd        bool
	MeetingRoomWebRead         bool
}

// transcribers is the extensions' transcription contributions (the core's exttranscribe/meeting_transcribe_ext.go).
type transcribers interface {
	TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error)
	TranscriptionDial(ctx context.Context, ref string) (conn *websocket.Conn, done func(), err error)
	IsTranscriptionContribution(ref string) bool
	TranscriptionInstall(ref string) string
}

// Service is the fake core: the Host of the module state it embeds.
type Service struct {
	*Recordings
	t   testing.TB
	f   *fakeHub
	mux *http.ServeMux

	mu                sync.Mutex
	set               Settings
	st                *memStore         // the settings rows (Host.Setting)
	titles            map[string]string // TitleFixed's kinds, by session id
	origins           map[string]Origin // by session id
	cards             []string          // NoteCard's sources
	todos             map[string]string // ActionTodos' to-dos: id → title
	channelsPushedCnt int
	channelPushToCnt  int
	feishuPushCnt     int
	knobs             *recordingwire.Knobs

	trans        transcribers
	meetingModel recordingwire.Model
	minutesModel recordingwire.Model
	kbDir        string
	kbOff        bool
	data         memoryData
	eng          *memoryKB
	ctx          context.Context
	stop         context.CancelFunc
	logs         []string
	// session is the minimal in-memory SessionPort double the fake Host delegates to. It keeps only the open/closed
	// marks the module's call sites read and roll back; the authoritative state machine and its persistence live in
	// internal/meetingsession/meetingsessionapp, whose own tests cover them.
	session *sessionPortDouble
}

// newCore installs the module on a fresh host with scratch space for the writers.
func newCore(t testing.TB, f *fakeHub) *Service {
	t.Helper()
	return newServiceOn(t, f, &memStore{rows: map[string]json.RawMessage{}})
}

// memStore is the manager's settings rows (a database a restarted core reads again).
type memStore struct {
	mu   sync.Mutex
	rows map[string]json.RawMessage
}

// guestConv is a guest conversation: the tools it may call, a meeting room's recording.
type guestConv struct {
	MachineID string
	Tools     []string
	Kind      string
	Recording string
}

// newServiceOn is the fake core on the settings rows st (newCore's, or another core's: a restart).
func newServiceOn(t testing.TB, f *fakeHub, st *memStore) *Service {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	s := &Service{t: t, f: f, mux: http.NewServeMux(), st: st, origins: map[string]Origin{}, titles: map[string]string{},
		todos: map[string]string{}, kbDir: t.TempDir(), ctx: ctx, stop: stop,
		data:  memoryData{bytes: make(map[string][]byte), ids: make(map[recordingwire.ID]bool)},
		knobs: recordingwire.NewKnobs(nil, nil, nil, nil)}
	s.set.MachineID = "server"
	f.mu.Lock()
	if f.settings != nil {
		s.set = *f.settings
	}
	f.mu.Unlock()
	s.session = newSessionPortDouble(s.sessionClock)
	s.Recordings = New(s, s.knobs)
	s.Recordings.Routes(s.engineFor)
	// The production Core owns the read-only list beside these module routes; stand it in for the module's HTTP tests.
	s.mux.HandleFunc("GET /api/v1/recordings/{id}/photos", s.corePhotoList)
	t.Cleanup(func() {
		wctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.Recordings.Wait(wctx); err != nil {
			t.Errorf("the module's background work still runs after the test: %v", err)
		}
		stop()
	})
	return s
}

// corePhotoList is the fake Core's photo list, with the production route's authorization, errors and response.
func (s *Service) corePhotoList(w http.ResponseWriter, r *http.Request) {
	if !meetingCaller(w, r) {
		return
	}
	e, err := s.KB(r.Context())
	if err != nil {
		s.writeMeetingOpenError(w, err)
		return
	}
	photos, _, err := writersOf(e).Photos(r.PathValue("id"))
	if err != nil {
		writeMeetingError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"photos": photos})
}

// ServeHTTP serves the module's routes, as the assistant's mux does.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

// ServeSocket serves the audio socket, as the assistant's socket routes do.
func (s *Service) ServeSocket(w http.ResponseWriter, r *http.Request) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/recordings/{id}/audio", s.AudioSocket)
	mux.ServeHTTP(w, r)
}

// engineFor is the knowledge base for a route: 503 while it is off or cannot open.
func (s *Service) engineFor(w http.ResponseWriter, r *http.Request) recordingwire.SyncStore {
	e, err := s.KB(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return nil
	}
	return e
}

// setSettings changes the settings a test runs with.
func setSettings(t testing.TB, s *Service, fn func(*Settings)) {
	t.Helper()
	s.mu.Lock()
	fn(&s.set)
	s.mu.Unlock()
	s.Recordings.TranscriptionChanged()
}

// recTimings sets the module's times by name (the core's Options.RecordingTimings).
func recTimings(s *Service, one map[string]time.Duration, lists map[string][]time.Duration) {
	s.knobs.MergeTimings(one, lists)
}

// transcriptionReadinessChanged: the contributions changed (the core probes them again; here they are read anew).
func (s *Service) transcriptionReadinessChanged() { s.Recordings.TranscriptionChanged() }

// engine is the knowledge base, open.
func (s *Service) engine() *memoryKB {
	s.t.Helper()
	e, err := s.KB(context.Background())
	if err != nil {
		s.t.Fatalf("the knowledge base did not open: %v", err)
	}
	return e
}

func (s *Service) recordingLookup() recordingwire.RecordingLookup {
	return s.engine()
}

// ---- the Host ----

func (s *Service) Logf(format string, args ...any) {
	s.mu.Lock()
	s.logs = append(s.logs, fmt.Sprintf(format, args...))
	s.mu.Unlock()
	if os.Getenv("RECORDING_TEST_LOG") != "" {
		s.t.Logf(format, args...)
	}
}
func (s *Service) Handle(pattern string, fn http.HandlerFunc) { s.mux.HandleFunc(pattern, fn) }
func (s *Service) RunCtx() context.Context                    { return s.ctx }
func (s *Service) Hello(ctx context.Context) assistantwire.Hello {
	h, _ := s.f.Hello(ctx)
	return h
}
func (s *Service) Event(ctx context.Context, ev map[string]any) {
	raw, err := json.Marshal(ev)
	if err == nil {
		s.f.Broadcast(ctx, Broadcast{Message: raw})
	}
}
func (s *Service) Lang(context.Context) i18n.Lang {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return i18n.Lang(s.f.hello.Locale).Or(i18n.ZhHans)
}
func (s *Service) AppLang(ctx context.Context, lang string) i18n.Lang {
	return i18n.Lang(lang).Or(s.Lang(ctx))
}
func (s *Service) Location(context.Context) *time.Location {
	s.mu.Lock()
	tz := s.set.Timezone
	s.mu.Unlock()
	if loc, err := time.LoadLocation(tz); tz != "" && err == nil {
		return loc
	}
	return time.Local
}
func (s *Service) Owner(context.Context) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set.OwnerName
}
func (s *Service) WebBase(context.Context) string { return "" }
func (s *Service) MainSession(context.Context) (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set.MachineID, s.set.Main
}
func (s *Service) MeetingPolicy(context.Context) recordingwire.MeetingPolicy {
	s.mu.Lock()
	defer s.mu.Unlock()
	policy := recordingwire.MeetingPolicy{
		GuardQuiet:   s.set.MeetingQuiet,
		GuardLimit:   s.set.MeetingLimit,
		GuardAutoEnd: s.set.MeetingQuietAutoEnd,
		RoomWebRead:  s.set.MeetingRoomWebRead,
	}
	if s.set.MeetingGlossary != nil {
		policy.Glossary = slices.Clone(*s.set.MeetingGlossary)
	}
	return policy
}
func (s *Service) RoomWorkTools() []recordingwire.RoomWorkTool {
	return []recordingwire.RoomWorkTool{
		{Name: "kb_search", Legacy: true},
		{Name: "kb_list"},
		{Name: "kb_get"},
		{Name: "phone_calendar_events", Legacy: true},
		{Name: "phone_calendar_create_event", Write: true},
	}
}

func (s *Service) MeetingStore(ctx context.Context) (recordingwire.MeetingStore, error) {
	e, err := s.KB(ctx)
	if err != nil {
		return nil, err
	}
	return e, nil
}

// Reopening changes the provider, while the test's data survives the switch.
func (s *Service) KB(ctx context.Context) (*memoryKB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.Hello(ctx)
	if s.kbOff || h.KB != nil && h.KB.Off {
		return nil, kbwire.ErrKBOff
	}
	ro := h.KB != nil && h.KB.ReadOnly
	if s.eng == nil || s.eng.ReadOnly() != ro {
		e := &memoryKB{s: s, ro: ro, hooks: recordingwire.Hooks{Provider: recordingwire.NoProvider{}}}
		if !ro {
			e.hooks = s.Recordings.Hook(e, nil, nil)
		}
		s.eng = e
	}
	return s.eng, nil
}

func (s *Service) KBWake() {}
func (s *Service) KBReadOnly(ctx context.Context) bool {
	h := s.Hello(ctx)
	return h.KB != nil && h.KB.ReadOnly
}
func (s *Service) KBConnected() bool { return true }

func (s *Service) Setting(_ context.Context, key string, out any) (bool, error) {
	s.st.mu.Lock()
	raw, ok := s.st.rows[key]
	s.st.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}
func (s *Service) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.st.mu.Lock()
	s.st.rows[key] = raw
	s.st.mu.Unlock()
	return nil
}

// sessionClock follows the recording knobs test clock (recClock), else the real clock.
func (s *Service) sessionClock() time.Time {
	if now, _ := s.knobs.FeedClock(); now != nil {
		return now()
	}
	return time.Now()
}

// SessionPort delegates to the in-memory double the fake host owns.
func (s *Service) SessionTurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error) {
	return s.session.SessionTurnSent(ctx, machine, session, domain, persona)
}
func (s *Service) SessionTurnUnsent(machine, session string, at time.Time) {
	s.session.SessionTurnUnsent(machine, session, at)
}
func (s *Service) SessionTurnStopped(machine, session string, row proto.Session, restarted bool) bool {
	return s.session.SessionTurnStopped(machine, session, row, restarted)
}
func (s *Service) SessionTurnRunning(ctx context.Context, machine, session string) (bool, error) {
	return s.session.SessionTurnRunning(ctx, machine, session)
}
func (s *Service) SessionTurnAgentRunning(ctx context.Context, machine string) (bool, error) {
	return s.session.SessionTurnAgentRunning(ctx, machine)
}
func (s *Service) SessionJustMeMark(machine, session string) func() {
	return s.session.SessionJustMeMark(machine, session)
}

// sessionPortDouble is a minimal in-memory SessionPort for the recording module's own tests. It tracks only the
// open/closed meeting-turn marks, provisional Just-me marks and the guest/room book the module's call sites read,
// mark and roll back. It deliberately does not implement the meetingsession state machine, its time windows or its
// settings persistence: that authoritative behaviour is covered by internal/meetingsession/meetingsessionapp.
type sessionPortDouble struct {
	mu  sync.Mutex
	now func() time.Time

	turns  map[string]map[string]*doubleTurn // machine → session → mark
	justMe map[string]bool                   // "machine/session" with a provisional mark
	guests map[string]*guestConv             // guest conversations, by session id
	// runningErr makes SessionTurnRunning fail so a test can exercise the conservative tool refusal.
	runningErr error
}

type doubleTurn struct {
	sentAt  time.Time
	started bool
	ended   bool
	persona bool
}

func newSessionPortDouble(now func() time.Time) *sessionPortDouble {
	if now == nil {
		now = time.Now
	}
	return &sessionPortDouble{now: now, turns: map[string]map[string]*doubleTurn{}, justMe: map[string]bool{},
		guests: map[string]*guestConv{}}
}

var _ SessionPort = (*sessionPortDouble)(nil)

func sessionMarkKey(machine, session string) string { return machine + "/" + session }

// SessionPort implementation.

func (d *sessionPortDouble) SessionTurnSent(_ context.Context, machine, session, _ string, persona bool) (time.Time, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	at := d.now()
	d.turn(machine, session)[session] = &doubleTurn{sentAt: at, persona: persona}
	return at, nil
}

func (d *sessionPortDouble) SessionTurnUnsent(machine, session string, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.turns[machine][session]
	if t == nil || t.started || !t.sentAt.Equal(at) {
		return
	}
	delete(d.turns[machine], session)
}

func (d *sessionPortDouble) SessionTurnStopped(machine, session string, row proto.Session, restarted bool) bool {
	if !doubleTerminalStatus(row.Status) {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.turns[machine][session]
	// The core only ends a turn it saw start, still open, from a stop row at/after the send (or after a restart).
	if t == nil || !t.started || t.ended {
		return false
	}
	if !restarted && !t.sentAt.Before(row.UpdatedAt) {
		return false
	}
	t.ended = true
	return true
}

func (d *sessionPortDouble) SessionTurnRunning(_ context.Context, machine, session string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.runningErr != nil {
		return false, d.runningErr
	}
	t := d.turns[machine][session]
	return t != nil && !t.ended, nil
}

func (d *sessionPortDouble) SessionTurnAgentRunning(_ context.Context, machine string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.runningErr != nil {
		return false, d.runningErr
	}
	for _, t := range d.turns[machine] {
		if !t.persona && !t.ended {
			return true, nil
		}
	}
	return false, nil
}

func (d *sessionPortDouble) SessionJustMeMark(machine, session string) func() {
	d.mu.Lock()
	key := sessionMarkKey(machine, session)
	d.justMe[key] = true
	d.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			delete(d.justMe, key)
		})
	}
}

// GuestOf reports the guest's tools for the exact machine/session.
func (d *sessionPortDouble) GuestOf(_ context.Context, _, session string) ([]string, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	g, ok := d.guests[session]
	if !ok {
		return nil, false, nil
	}
	return slices.Clone(g.Tools), true, nil
}

// RoomOf reports the recording a room session belongs to.
func (d *sessionPortDouble) RoomOf(_ context.Context, _, session string) (string, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	g, ok := d.guests[session]
	if !ok || g.Recording == "" {
		return "", false, nil
	}
	return g.Recording, true, nil
}

// GuestSetRoom records a room guest, filling the module's default tool list when none were given.
func (d *sessionPortDouble) GuestSetRoom(ctx context.Context, machine, id, recording string, tools ...string) error {
	if len(tools) == 0 {
		tools = meetingRoomToolNames()
	}
	return d.guestPut(ctx, id, &guestConv{MachineID: machine, Tools: append([]string(nil), tools...), Kind: guestKindMeeting, Recording: recording})
}

// GuestDrop removes a guest or room.
func (d *sessionPortDouble) GuestDrop(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.guests, id)
	return nil
}

// IsRoom reports whether the session is a room.
func (d *sessionPortDouble) IsRoom(session string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	g, ok := d.guests[session]
	return ok && g.Recording != ""
}

// guestPut inserts a guest conversation (test control for older-room fixtures).
func (d *sessionPortDouble) guestPut(_ context.Context, id string, g *guestConv) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.guests[id] = g
	return nil
}

// turn returns the machine's session map, creating it when needed; callers hold d.mu.
func (d *sessionPortDouble) turn(machine, session string) map[string]*doubleTurn {
	m := d.turns[machine]
	if m == nil {
		m = map[string]*doubleTurn{}
		d.turns[machine] = m
	}
	return m
}

// Test controls simulate the core observing a turn start/stop. They are not part of SessionPort: the module never
// calls them, the resident service learns them from session events the assistant owns.

// markTurnStarted records the session's turn as seen working.
func (d *sessionPortDouble) markTurnStarted(machine, session string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.turn(machine, session)[session]
	if t == nil {
		t = &doubleTurn{sentAt: d.now()}
		d.turns[machine][session] = t
	}
	t.started = true
}

// markTurnEnded records the session's turn as stopped.
func (d *sessionPortDouble) markTurnEnded(machine, session string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.turn(machine, session)[session]
	if t == nil {
		t = &doubleTurn{sentAt: d.now()}
		d.turns[machine][session] = t
	}
	t.ended = true
}

// turnOpen reports whether a turn mark is open (sent and not ended), for test assertions.
func (d *sessionPortDouble) turnOpen(machine, session string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.turns[machine][session]
	return t != nil && !t.ended
}

// justMeActive reports whether a provisional Just-me mark stands for the session.
func (d *sessionPortDouble) justMeActive(machine, session string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.justMe[sessionMarkKey(machine, session)]
}

// justMeCount reports the number of standing Just-me marks.
func (d *sessionPortDouble) justMeCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.justMe)
}

// doubleTerminalStatus is the small terminal-status set the port's stop fallback acts on (the same four node statuses
// the core's StopStatusFromSessionStatus accepts).
func doubleTerminalStatus(status string) bool {
	switch status {
	case proto.StatusDone, proto.StatusIdle, proto.StatusInterrupted, proto.StatusOffline:
		return true
	}
	return false
}

func (s *Service) Notify(ctx context.Context, n assistantwire.Notification) (NotifyResult, error) {
	return s.f.NotifyRequest(ctx, NotifyRequest{Notification: n})
}
func (s *Service) NoteCard(_ context.Context, source string, _ assistantwire.Notification, _ NotifyResult) {
	s.mu.Lock()
	s.cards = append(s.cards, source)
	s.mu.Unlock()
}
func (s *Service) ChannelsPushed(machine, session, title, body string) {
	s.mu.Lock()
	s.channelsPushedCnt++
	s.mu.Unlock()
}
func (s *Service) FeishuPushKeyed(context.Context, string, string, string, string, string) error {
	s.mu.Lock()
	s.feishuPushCnt++
	s.mu.Unlock()
	return nil
}
func (s *Service) ChannelPushTo(context.Context, string, string, string, string, string, func(string) bool) (map[string]error, error) {
	s.mu.Lock()
	s.channelPushToCnt++
	s.mu.Unlock()
	return nil, nil
}

// ActionTodos makes a plain to-do of each action named (ids as the core makes them).
func (s *Service) ActionTodos(_ context.Context, list []recordingwire.MinutesAction, actions []string, kind, recording string, version int,
	note func(recordingwire.MinutesAction) string) ([]any, map[string]string, map[string]string, error) {
	made, byTask := map[string]string{}, map[string]string{}
	var out []any
	for _, aid := range actions {
		for _, a := range list {
			if a.ID != aid {
				continue
			}
			id := fmt.Sprintf("todo_%s_%s_%d_%s", kind, recording, version, aid)
			s.mu.Lock()
			s.todos[id] = a.What
			s.mu.Unlock()
			out, made[aid], byTask[recordingwire.MinutesTaskKey(a)] = append(out, map[string]any{"id": id, "title": a.What}), id, id
		}
	}
	return out, made, byTask, nil
}
func (s *Service) ActionTodo(_ context.Context, todoID string) string {
	if todoID == "" {
		return "suggestion"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.todos[todoID]; ok {
		return "open"
	}
	return ""
}

func (s *Service) MeetingAnswerModel() recordingwire.Model {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.meetingModel
}
func (s *Service) ApplyModel(context.Context, string, map[string]any) error {
	return nil
}

// Call is a call to a computer, through the fake hub (the core's call, without its conversation guards).
func (s *Service) Call(ctx context.Context, device, method string, params, out any) error {
	if p, ok := params.(map[string]any); ok && (method == DeviceAssistantSend || method == DeviceSessionSend || method == DeviceSessionSendOnce) {
		// What the core's call does to a message the tests read: its source in its text, and is_main for a send.
		if text, ok := p["text"].(string); ok {
			if src, _ := p["message_source"].(*proto.MessageSource); src != nil {
				p["text"] = prompts.MessageSourceText(text, src)
			}
		}
		if _, set := p["is_main"]; !set && method == DeviceAssistantSend {
			m, main := s.MainSession(ctx)
			id, _ := p["session_id"].(string)
			p["is_main"] = id != "" && id == main && device == m
		}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	res, err := s.f.DeviceCall(ctx, DeviceCall{Device: device, Method: method, Params: raw})
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}
func (s *Service) SendOnce(ctx context.Context, machine string, params map[string]any) error {
	return s.Call(ctx, machine, assistantwire.DeviceSessionSendOnce, params, nil)
}
func (s *Service) SendParams(ctx context.Context, p assistantwire.SendParams) (map[string]any, error) {
	if err := s.Recordings.roomRefusesSend(ctx, p.MachineID, p.SessionID, ""); err != nil {
		return nil, err
	}
	out := maps.Clone(p.Params)
	if out == nil {
		out = map[string]any{}
	}
	out["session_id"] = p.SessionID
	return out, nil
}

// Start starts a conversation through the fake hub's session.start (the core's start, without its placement).
func (s *Service) Start(ctx context.Context, p assistantwire.StartParams) (proto.Session, error) {
	machine := p.MachineID
	if machine == "" {
		machine, _ = s.MainSession(ctx)
	}
	params := map[string]any{"text": p.Text, "new_session_id": p.NewSessionID, "client_msg_id": p.ClientMsgID, "is_main": p.Main}
	if p.ConfigDir != "" {
		params["config_dir"] = p.ConfigDir
	}
	if len(p.Images) > 0 {
		params["images"] = p.Images
	}
	var res struct {
		SessionID string `json:"session_id"`
	}
	err := s.Call(ctx, machine, DeviceAssistantSend, params, &res)
	return proto.Session{MachineID: machine, SessionID: res.SessionID, Assistant: true}, err
}
func (s *Service) StartSignedIn(ctx context.Context, p assistantwire.StartParams) (proto.Session, error) {
	p.ConfigDir = meetingProfile
	return s.Start(ctx, p)
}
func (s *Service) UserSpoke(context.Context, assistantwire.SessionRef) {}
func (s *Service) MissingAssistantMachine(context.Context) error {
	return errors.New("no computer runs the assistant")
}
func (s *Service) BeginAssistantStart(string) func() { return func() {} }
func (s *Service) TitleFixed(_, id string, _ time.Time, kind, _ string) {
	s.mu.Lock()
	s.titles[id] = kind
	s.mu.Unlock()
}

// titleOf is who titled conversation id: the task (a kind TitleFixed fixed), else "".
func (s *Service) titleOf(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.titles[id]; ok {
		return titleByTask
	}
	return ""
}

// recClock gives the module the clock now (the core's Options.RecordingFeedNow).
func recClock(s *Service, now func() time.Time) {
	s.knobs.SetNow(now)
}

// guestPut notes guest conversation id in the SessionPort double.
func (s *Service) guestPut(ctx context.Context, id string, g *guestConv) error {
	return s.session.guestPut(ctx, id, g)
}
func (s *Service) CanonicalMachine(machine string) string { return machine }
func (s *Service) SameMachine(a, b string) bool           { return a == b }

// AttendeeMachine: a computer the fake hub lists (devices.list, else one per machine with sessions).
func (s *Service) AttendeeMachine(ctx context.Context, machine string) (bool, bool) {
	var list struct{ Devices []Device }
	if err := s.Call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &list); err != nil {
		return false, false
	}
	for _, d := range list.Devices {
		if d.ID == machine {
			return true, d.Online && d.Reachable
		}
	}
	return false, false
}
func (s *Service) AttendeeRow(ctx context.Context, machine, id string) (proto.Session, bool, error) {
	var listed struct{ Sessions []proto.Session }
	if err := s.Call(ctx, machine, DeviceSessionsList, map[string]any{}, &listed); err != nil {
		return proto.Session{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range listed.Sessions {
		if c.SessionID == id {
			if o, ok := s.origins[id]; ok {
				c.Origin = o.Origin
			}
			return c, true, nil
		}
	}
	return proto.Session{}, false, nil
}
func (s *Service) TurnSettling(string, string, time.Time) bool { return false }
func (s *Service) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	c, ok, _ := s.AttendeeRow(ctx, machine, id)
	return c, ok
}
func (s *Service) SessionsChanged(string) {}
func (s *Service) IsMainOn(_ context.Context, machine, session string) bool {
	m, main := s.MainSession(context.Background())
	return m == machine && main == session
}
func (s *Service) LastSeq(context.Context, string, string) int {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	n := 0
	for _, it := range s.f.items {
		n = max(n, it.Seq)
	}
	return n
}

// GuestOf delegates to the SessionPort double.
func (s *Service) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return s.session.GuestOf(ctx, machine, session)
}
func (s *Service) RoomOf(ctx context.Context, machine, session string) (string, bool, error) {
	return s.session.RoomOf(ctx, machine, session)
}
func (s *Service) GuestSetRoom(ctx context.Context, machine, id, recording string, tools ...string) error {
	return s.session.GuestSetRoom(ctx, machine, id, recording, tools...)
}
func (s *Service) GuestDrop(ctx context.Context, id string) error {
	return s.session.GuestDrop(ctx, id)
}
func (s *Service) IsRoom(session string) bool { return s.session.IsRoom(session) }
func (s *Service) ConversationOrigins() (map[string]Origin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.origins), true
}
func (s *Service) OriginsOf(_ context.Context, origin string) []Origin {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Origin
	for _, id := range slices.Sorted(maps.Keys(s.origins)) {
		if o := s.origins[id]; o.Origin == origin {
			out = append(out, o)
		}
	}
	return out
}
func (s *Service) OriginSet(_ context.Context, machine, id, origin, ref, ext string) {
	s.mu.Lock()
	s.origins[id] = Origin{Origin: origin, Ref: ref, Machine: machine, Session: id, Ext: ext}
	s.mu.Unlock()
}
func (s *Service) OriginDrop(_ context.Context, id string) {
	s.mu.Lock()
	delete(s.origins, id)
	s.mu.Unlock()
}

// TranscriptionTarget is the contribution the settings name ("" the built-in one) and the choice it is.
func (s *Service) TranscriptionTarget(context.Context) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := ""
	if s.set.MeetingTranscriptionExtension != nil {
		ref = *s.set.MeetingTranscriptionExtension
	}
	install := ""
	if s.set.MeetingTranscriptionInstall != nil {
		install = *s.set.MeetingTranscriptionInstall
		if s.trans == nil || s.trans.TranscriptionInstall(ref) != install {
			return ref, ref + "|" + install, errors.New("not chosen")
		}
	}
	return ref, ref + "|" + install, nil
}
func (s *Service) TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error) {
	s.mu.Lock()
	tr := s.trans
	s.mu.Unlock()
	if tr == nil {
		return extwire.TranscriptionInfo{}, transcribejob.ErrNoTranscribers
	}
	return tr.TranscriptionInfo(ctx, ref)
}
func (s *Service) DialJob(ctx context.Context, ref string) (*transcribejob.Conn, error) {
	s.mu.Lock()
	tr := s.trans
	s.mu.Unlock()
	if tr == nil {
		return nil, transcribejob.ErrNoTranscribers
	}
	c, done, err := tr.TranscriptionDial(ctx, ref)
	if err != nil {
		return nil, err
	}
	return transcribejob.New(c, done), nil
}

// transcriptionReady: the chosen contribution can transcribe live (the core's readiness rule, probed at once).
func (s *Service) transcriptionReady() bool {
	ref, _, err := s.TranscriptionTarget(context.Background())
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	info, err := s.TranscriptionInfo(ctx, ref)
	return err == nil && info.Protocol == extwire.TranscriptionProtocol && info.Setup == "" &&
		slices.Contains(info.Features, extwire.TranscriptionLive)
}
func (s *Service) TranscriptionReadyAwait() bool { return s.transcriptionReady() }

func (s *Service) InSpaceRecording(context.Context, string) bool { return false }
func (s *Service) PutSpaceRecordingRoute(w http.ResponseWriter, _ *http.Request, _ recordingwire.RecordingUpload, _ recordingwire.UploadCleaner) {
	http.Error(w, "no tracks in the module's tests", http.StatusBadRequest)
}
func (s *Service) DeleteSpaceRecording(http.ResponseWriter, *http.Request, string) bool { return false }
func (s *Service) SpaceRecordingStates(context.Context) ([]recordingwire.RecordingState, []string) {
	return nil, nil
}

var _ Host = (*Service)(nil)
