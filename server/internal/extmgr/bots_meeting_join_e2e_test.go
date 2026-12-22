package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// joinE2ERecordingHost is the recording module's host for the join end-to-end test: a real knowledge base, the
// module's routes on a mux, nothing else (recordinghost.Host's other methods are not reached by these flows).
type joinE2ERecordingHost struct {
	recordinghost.Host
	t      *testing.T
	runCtx context.Context
	eng    *kb.Engine
	mux    *http.ServeMux
	knobs  *recordingwire.Knobs
}

func newJoinE2ERecordingHost(t *testing.T, runCtx context.Context, mux *http.ServeMux) *joinE2ERecordingHost {
	return &joinE2ERecordingHost{
		t: t, runCtx: runCtx, mux: mux,
		knobs: recordingwire.NewKnobs(map[string]time.Duration{"stopGrace": 150 * time.Millisecond}, nil, nil, nil),
	}
}

func (h *joinE2ERecordingHost) Logf(format string, args ...any) { h.t.Logf(format, args...) }
func (h *joinE2ERecordingHost) Handle(pattern string, fn http.HandlerFunc) {
	h.mux.HandleFunc(pattern, fn)
}
func (h *joinE2ERecordingHost) RunCtx() context.Context { return h.runCtx }
func (h *joinE2ERecordingHost) Hello(context.Context) assistantwire.Hello {
	return assistantwire.Hello{}
}
func (h *joinE2ERecordingHost) Event(context.Context, map[string]any)     {}
func (h *joinE2ERecordingHost) Lang(context.Context) i18n.Lang            { return i18n.En }
func (h *joinE2ERecordingHost) AppLang(context.Context, string) i18n.Lang { return i18n.En }
func (h *joinE2ERecordingHost) Location(context.Context) *time.Location   { return time.UTC }
func (h *joinE2ERecordingHost) Owner(context.Context) string              { return "Alex" }
func (h *joinE2ERecordingHost) WebBase(context.Context) string            { return "https://example.com" }
func (h *joinE2ERecordingHost) MainSession(context.Context) (string, string) {
	return "box", "main"
}
func (h *joinE2ERecordingHost) AttendeeMachine(context.Context, string) (bool, bool) {
	return false, false
}
func (h *joinE2ERecordingHost) MeetingPolicy(context.Context) recordingwire.MeetingPolicy {
	return recordingwire.MeetingPolicy{}
}
func (h *joinE2ERecordingHost) MeetingStore(context.Context) (recordingwire.MeetingStore, error) {
	return h.eng, nil
}
func (h *joinE2ERecordingHost) KBWake()                                            {}
func (h *joinE2ERecordingHost) KBReadOnly(context.Context) bool                    { return false }
func (h *joinE2ERecordingHost) KBConnected() bool                                  { return true }
func (h *joinE2ERecordingHost) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (h *joinE2ERecordingHost) PutSetting(context.Context, string, any) error      { return nil }
func (h *joinE2ERecordingHost) Notify(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{}, nil
}
func (h *joinE2ERecordingHost) NoteCard(context.Context, string, assistantwire.Notification, assistantwire.NotifyResult) {
}
func (h *joinE2ERecordingHost) ChannelsPushed(string, string, string, string) {}
func (h *joinE2ERecordingHost) FeishuPushKeyed(context.Context, string, string, string, string, string) error {
	return nil
}
func (h *joinE2ERecordingHost) MeetingAnswerModel() recordingwire.Model   { return nil }
func (h *joinE2ERecordingHost) ActionTodo(context.Context, string) string { return "" }
func (h *joinE2ERecordingHost) TranscriptionReadyAwait() bool             { return false }
func (h *joinE2ERecordingHost) TranscriptionInfo(context.Context, string) (extwire.TranscriptionInfo, error) {
	return extwire.TranscriptionInfo{}, errors.New("no transcription service in this test")
}
func (h *joinE2ERecordingHost) TranscriptionTarget(context.Context) (string, string, error) {
	return "", "", errors.New("no transcription service in this test")
}

// joinE2EMeetings is the fake open platform's meeting side: bots/join answers 121014 until the meeting starts, then the
// live meeting id; the meeting runs with nothing said.
type joinE2EMeetings struct {
	mu        sync.Mutex
	started   map[string]bool // by meeting number
	joins     []map[string]any
	messages  int
	meetingID string
	// gate, when set, holds the next join until it is closed; asked is closed once that join arrived.
	gate, asked chan struct{}
}

func (m *joinE2EMeetings) handle(w http.ResponseWriter, r *http.Request, body []byte) bool {
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && p == "/open-apis/vc/v1/bots/join":
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		ident, _ := in["join_identify"].(map[string]any)
		no, _ := ident["meeting_no"].(string)
		m.mu.Lock()
		m.joins = append(m.joins, in)
		gate, asked := m.gate, m.asked
		m.gate, m.asked = nil, nil
		m.mu.Unlock()
		if gate != nil {
			close(asked)
			<-gate
		}
		m.mu.Lock()
		started := m.started[no]
		m.mu.Unlock()
		if !started {
			w.WriteHeader(http.StatusBadRequest)
			reply(map[string]any{"code": 121014, "msg": "meeting not started"})
			return true
		}
		reply(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"id": m.meetingID}}})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/open-apis/vc/v1/meetings/"):
		reply(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"id": m.meetingID, "topic": "Planning",
			"status":       int(larkmeetingwire.MeetingStatusInProgress),
			"participants": []any{map[string]any{"id": map[string]any{"open_id": "ou_me"}, "user_name": "Alex", "status": 2}}}}})
	case r.Method == http.MethodGet && p == "/open-apis/vc/v1/bots/events":
		reply(map[string]any{"code": 0, "data": map[string]any{"events": []any{}, "has_more": false}})
	case r.Method == http.MethodPost && p == "/open-apis/vc/v1/bots/message":
		m.mu.Lock()
		m.messages++
		m.mu.Unlock()
		reply(map[string]any{"code": 0, "data": map[string]any{}})
	case r.Method == http.MethodPost && p == "/open-apis/vc/v1/bots/leave":
		reply(map[string]any{"code": 0, "data": map[string]any{}})
	default:
		return false
	}
	return true
}

func (m *joinE2EMeetings) start(no string) {
	m.mu.Lock()
	m.started[no] = true
	m.mu.Unlock()
}

func (m *joinE2EMeetings) joinsOf(no string) []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []map[string]any
	for _, j := range m.joins {
		if ident, _ := j["join_identify"].(map[string]any); ident["meeting_no"] == no {
			out = append(out, j)
		}
	}
	return out
}

// joinE2EHub is one run of the manager on the shared database and data directory, with the bot paired, Join online
// meetings on, the real meeting service and the real recording module behind it.
type joinE2EHub struct {
	w      *botWorld
	stop   context.CancelFunc
	routes *http.ServeMux
}

// newJoinE2EHub starts a manager on database and dir over the fake platform api and the recording layer; pair: pair
// the bot and turn meetings on (a first run), else they are as the database keeps them.
func newJoinE2EHub(t *testing.T, database *db.DB, dir string, api *fakeOpenAPI, layer recordinghost.Layer, pair bool) *joinE2EHub {
	t.Helper()
	h := newTestManager(t)
	h.cfg.dir, h.opts.Dir = dir, dir
	h.secret = secretkey.NewWithFallback(filepath.Join(dir, "secret.key"))
	h.store = database
	h.opts.RecordingCapture = layer.Capture
	a := withAssistant(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	mux := http.NewServeMux()
	h.botRoutes(mux)
	w := &botWorld{h: h, st: newBotStore(), api: api, a: a, mux: mux, ctx: ctx}
	if pair {
		if code, out := w.do(t, "PUT", "/api/v1/bots/feishu",
			fmt.Sprintf(`{"enabled":true,"app_id":"cli_test","app_secret":"s3cret","domain":%q,"features":{"main":true,"cards":true}}`, api.srv.URL)); code != 200 {
			t.Fatalf("enable: %d %v", code, out)
		}
		w.botStarted(t)
		w.pair(t)
		if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"meetings":true}}`); code != http.StatusOK {
			t.Fatalf("meetings on: %d %v", code, out)
		}
	} else {
		w.botStarted(t)
	}
	if !h.larkMeetingJoinOn() {
		t.Fatal("the bot cannot join meetings on this run")
	}
	routes := http.NewServeMux()
	h.larkMeetingJoinRoutes(routes)
	svc := h.larkMeeting()
	tuner, ok := svc.(interface{ SetJoinRetry(time.Duration) })
	if !ok {
		t.Fatalf("the meeting service is %T, not the lark module's", svc)
	}
	tuner.SetJoinRetry(30 * time.Millisecond)
	h.larkMeetingStart(ctx)
	return &joinE2EHub{w: w, stop: cancel, routes: routes}
}

func (e *joinE2EHub) do(t *testing.T, method, path, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	e.routes.ServeHTTP(rec, req.WithContext(withPrincipal(req.Context(), ownApp)))
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// keptJoinsRaw is bots.feishu.meeting_joins as Postgres holds it.
func keptJoinsRaw(t *testing.T, database *db.DB) []map[string]any {
	t.Helper()
	var kept []map[string]any
	if _, err := database.Setting(t.Context(), larkmeetingwire.SettingMeetingJoins, &kept); err != nil {
		t.Fatal(err)
	}
	return kept
}

// The whole path with the real parts (S8): a pick of a meeting that has not started waits, kept in Postgres with its
// password sealed; the manager's key is rotated (db.ResealSecrets re-seals it); a new manager on the same database
// opens it and joins with the password once the meeting starts; the bot's recording is stopped, and another wait
// cancelled, through the real recording module's POST /api/v1/recordings/{id}/stop.
func TestLarkMeetingJoinEndToEndWithPostgresAndKeyRotation(t *testing.T) {
	needsLarkModule(t)
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, cleanup, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	database, err := db.Open(ctx, url, db.ManagerSet, db.WithLogf(t.Logf))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)

	// The real recording module on a real knowledge base.
	runCtx, stopRecording := context.WithCancel(context.Background())
	st, err := kb.NewStore(filepath.Join(t.TempDir(), "kb"))
	if err != nil {
		t.Fatal(err)
	}
	recMux := http.NewServeMux()
	recHost := newJoinE2ERecordingHost(t, runCtx, recMux)
	layer, ok := recordinghost.New(moduleswitch.Set{}, recHost, recHost.knobs)
	if !ok {
		t.Skip("the recording module is not in this build")
	}
	eng := &kb.Engine{Store: st, Logf: t.Logf, TranscriptionReady: func() bool { return false }, ModelFor: func(string) kb.Model { return nil }}
	recHost.eng = eng
	eng.HookRecording(layer.Hook)
	layer.Routes(func(http.ResponseWriter, *http.Request) recordingwire.SyncStore { return eng })
	t.Cleanup(func() {
		stopRecording()
		wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = layer.Wait(wctx)
	})
	stopRoute := func(id string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		recMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/recordings/"+id+"/stop", nil))
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	api := newFakeOpenAPI(t)
	meetings := &joinE2EMeetings{started: map[string]bool{}, meetingID: "7000555666777"}
	api.mu.Lock()
	api.extra = meetings.handle
	api.mu.Unlock()
	dir := shortTempDir(t)

	// First run: the pick waits, kept with its password sealed.
	first := newJoinE2EHub(t, database, dir, api, layer, true)
	code, out := first.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"123 456 789","password":"2468"}`)
	if code != http.StatusOK || out["state"] != "waiting" {
		t.Fatalf("join: %d %v", code, out)
	}
	waiting, _ := out["recording_id"].(string)
	kept := keptJoinsRaw(t, database)
	if len(kept) != 1 || kept[0]["recording"] != waiting || kept[0]["owner"] != "ou_me" {
		t.Fatalf("kept = %v", kept)
	}
	sealed, _ := kept[0]["password_enc"].(string)
	raw, _ := json.Marshal(kept)
	if sealed == "" || strings.Contains(string(raw), "2468") {
		t.Fatalf("the password is not kept sealed: %s", raw)
	}
	first.stop()

	// The manager's key is rotated: every sealed place, the kept join's password among them, is re-sealed.
	keyPath := filepath.Join(dir, "secret.key")
	oldKey, err := secretkey.ReadKey(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	newKey, err := secretkey.Fresh()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ResealSecrets(ctx, func(v db.SealedValue) (string, db.ResealOutcome, error) {
		if _, err := secretkey.OpenWithAAD(newKey, v.Sealed, v.AAD); err == nil {
			return v.Sealed, db.ResealKept, nil
		}
		p, err := secretkey.OpenWithAAD(oldKey, v.Sealed, v.AAD)
		if err != nil {
			return v.Sealed, db.ResealUnreadable, nil
		}
		s, err := secretkey.SealWithAAD(newKey, p, v.AAD)
		return s, db.ResealDone, err
	}, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := secretkey.WriteKeys(keyPath, newKey); err != nil {
		t.Fatal(err)
	}
	if again := keptJoinsRaw(t, database); len(again) != 1 || again[0]["password_enc"] == sealed {
		t.Fatalf("the kept password was not re-sealed: %v", again)
	}

	// A new manager on the same database waits again, joins with the password once the meeting starts.
	second := newJoinE2EHub(t, database, dir, api, layer, false)
	meetings.start("123456789")
	eventually(t, 10*time.Second, "the join after the restart", func() bool {
		_, st := second.do(t, "GET", "/api/v1/meetings/lark/join/"+waiting, "")
		return st["state"] == "joined"
	})
	joins := meetings.joinsOf("123456789")
	if last := joins[len(joins)-1]; last["password"] != "2468" {
		t.Fatalf("the join after the restart = %v, want it with the password", last)
	}
	if _, found := st.Recording(waiting); !found {
		t.Fatal("the bot's recording is not in the knowledge base under the waiting join's id")
	}

	// The meeting the bot is in is stopped through the same route: its recording ends.
	if code, out := stopRoute(waiting); code != http.StatusOK || out["state"] != "ended" {
		t.Fatalf("stop of the bot's recording: %d %v", code, out)
	}
	if r, found := st.Recording(waiting); !found || !r.Stopped() {
		t.Fatalf("the bot's recording is not stopped: %+v", r)
	}

	// Another pick waits once the bot left that meeting (it is in one meeting at a time: until then the pick answers
	// bot_busy); the owner cancels it through the real recording route.
	eventually(t, 10*time.Second, "the bot is free for another pick", func() bool {
		code, out = second.do(t, "POST", "/api/v1/meetings/lark/join", `{"meeting_no":"987654321"}`)
		return out["reason"] != string(larkmeetingwire.LarkMeetingJoinReasonBotBusy)
	})
	if code != http.StatusOK || out["state"] != "waiting" {
		t.Fatalf("second join: %d %v", code, out)
	}
	other, _ := out["recording_id"].(string)
	if code, out := stopRoute(other); code != http.StatusOK || out["state"] != "ended" {
		t.Fatalf("stop of the waiting join: %d %v", code, out)
	}
	if _, st := second.do(t, "GET", "/api/v1/meetings/lark/join/"+other, ""); st["state"] != "cancelled" {
		t.Fatalf("the cancelled join's status: %v", st)
	}
	for _, k := range keptJoinsRaw(t, database) {
		if k["recording"] == other {
			t.Fatalf("the cancelled wait is still kept: %v", k)
		}
	}
	second.stop()
}
