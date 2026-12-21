package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The root's fake hub and Service for the schedule tests that moved here from the root's schedule_*_test.go files
// (#7891): what those tests read of the hub (its hello's locale, its machines and their sessions, a conversation's
// items, the pushes it took) and how the Service answered the schedule's Host for them, with no hub, Postgres or
// settings of its own beyond what each test sets. Each answer below is the root's, for what these tests set up; a Host
// method none of them reaches is the nil Host's (serviceHostStub), and panics.

// settingsL4 is what these tests set of the root's Settings: the time zone, the root's location (zone.go).
type settingsL4 struct{ Timezone string }

// hubL4 is the root's fakeHub (fake_test.go) as these tests use it. It outlives a Service: a test that restarts makes
// a second one on the same hub, which sees the same sessions and items and adds to the same pushes.
type hubL4 struct {
	mu sync.Mutex
	// hello is the hub's manager.hello answer; its locale is the user's language.
	hello assistantwire.Hello
	// settings, when set before the Service is made, are its own (withSettings).
	settings *settingsL4
	// sessions are each machine's sessions; its keys are the hub's machines, each named by its ID, online and reachable
	// (the root fake's devices.list with no machine down).
	sessions map[string][]proto.Session
	// devices, when set, are what the hub lists of its machines instead (the root fake's devices), to every Service on
	// it from then on; the machines' sessions and calls stay those of sessions.
	devices []assistantwire.Device
	// items are what session.items answers; with pageTurns, only the last turns the node pages; page, when set, pages
	// a real transcript instead.
	items     []proto.Item
	pageTurns bool
	page      func(turns int) []proto.Item
	// failNotify is how many pushes fail before the hub takes one again.
	failNotify int
	pushes     []assistantwire.Notification
	// runRetry is the Service's runRetry, which a test sets on it.
	runRetry time.Duration
	// conclusionRelay is assistant.schedule_conclusion_relay in effect; kept are the notices kept for a conversation.
	conclusionRelay               bool
	mainBackgroundToNotifications bool
	refuseKeep                    bool
	kept                          []keptL4
	// bases are the platform bases of the Services made on the hub, each told what the hub says now.
	bases []*platformtest.FakeBase
}

// keptL4 is one notice the root's keepNoticeLater kept for conversation to (relay_later.go, wake: false).
type keptL4 struct{ to, src, title, text, onceID string }

// newFakeHubL4 is the root's newFakeHub: no machine, nothing pushed.
func newFakeHubL4() *hubL4 { return &hubL4{sessions: map[string][]proto.Session{}} }

// withMachine adds the assistant's machine "server" (no sessions yet).
func (f *hubL4) withMachine() *hubL4 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions["server"] = nil
	f.hello.Assistant.MachineID = "server"
	f.syncLocked()
	return f
}

// setLocale sets the hub hello's locale.
func (f *hubL4) setLocale(locale string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hello.Locale = locale
	f.syncLocked()
}

func (f *hubL4) setSessions(machine string, list ...proto.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[machine] = slices.Clone(list)
	f.syncLocked()
}

func (f *hubL4) setItems(items ...proto.Item) {
	f.mu.Lock()
	f.items = items
	f.mu.Unlock()
}

func (f *hubL4) pushed() []assistantwire.Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]assistantwire.Notification(nil), f.pushes...)
}

// syncLocked tells each Service's base the hub's hello, machines and sessions, as the root's Service read them of
// the hub.
func (f *hubL4) syncLocked() {
	for _, b := range f.bases {
		f.applyLocked(b)
	}
}

func (f *hubL4) applyLocked(b *platformtest.FakeBase) {
	b.SetHello(f.hello)
	var devices []assistantwire.Device
	for _, id := range slices.Sorted(maps.Keys(f.sessions)) {
		devices = append(devices, assistantwire.Device{ID: id, Name: id, Online: true, Reachable: true})
		b.SetSessions(id, f.sessions[id]...)
	}
	if f.devices != nil {
		devices = f.devices
	}
	b.SetDevices(devices...)
}

// call is the root fake's DeviceCall for what these tests' code calls: session.items. A machine the hub does not
// have is no device.
func (f *hubL4) call(_ context.Context, device, method string, params any) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sessions[device]; !ok {
		return nil, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, device)
	}
	if method != assistantwire.DeviceSessionItems {
		panic(fmt.Sprintf("hubL4: no answer for %s on %s", method, device))
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var a map[string]any
	_ = json.Unmarshal(raw, &a)
	// The root's after_seq paging (itemsPage) and the items a conversation was sent (sentItems) are not set by any test
	// here.
	items := f.items
	if n, _ := a["turns"].(float64); f.pageTurns && n > 0 {
		items = lastTurns(items, int(n))
	}
	if f.page != nil { // a real transcript pages (transcriptChat)
		n, _ := a["turns"].(float64)
		items = f.page(max(int(n), 1))
		if limit, _ := a["limit"].(float64); limit > 0 && len(items) > int(limit) {
			items = items[len(items)-int(limit):]
		}
	}
	return map[string]any{"items": items}, nil
}

// hostL4 is the schedule's Host as the root's Service (schedule_wire.go's scheduleHost) answered it on hub f: its base
// is the Service's own (its store, location and log), the rest the hub's.
type hostL4 struct {
	serviceHostStub
	*platformtest.FakeBase
	f      *hubL4
	models *models.Component
}

// newServiceOnL4 is the root's newServiceOn: the schedule of a Service on f with st as its database (nil: none), the
// time zone f's settings name (else this machine's own, zoneOf), and the models component on the same store.
func newServiceOnL4(t testing.TB, f *hubL4, st platform.Store) *Component {
	t.Helper()
	b := platformtest.NewBase(t)
	b.SetStore(st)
	loc := time.Local
	if f.settings != nil && f.settings.Timezone != "" {
		if z, err := time.LoadLocation(f.settings.Timezone); err == nil {
			loc = z
		}
	}
	b.SetLocation(loc)
	b.HandleCalls(f.call)
	f.mu.Lock()
	f.applyLocked(b)
	f.bases = append(f.bases, b)
	f.mu.Unlock()
	host := &hostL4{FakeBase: b, f: f, models: models.New(&modelsTestHost{base: b})}
	return NewWithFeatures(host, nil, nil, host.PushRoutine)
}

// newStorelessL4 is the root's newStorelessService (and New on a hub with no settings): no database.
func newStorelessL4(t testing.TB, f *hubL4) *Component {
	t.Helper()
	return newServiceOnL4(t, f, nil)
}

// Models is the root's models component, on the Service's store.
func (h *hostL4) Models() *models.Component { return h.models }

// PushRoutine is the root's pushRoutine through pushResult to the hub (NotifyRequest): a push of its own kind and ID,
// refused while the hub fails pushes. What the root also set on it (the card's gate class, a track's level, the to-do
// attention) and the notification it recorded, nothing here reads.
func (h *hostL4) PushRoutine(_ context.Context, _ string, n assistantwire.Notification, _, _, _ string, _ assistantwire.NotificationRunStatus, _ string, _ bool) error {
	n.Kind = assistantwire.NotifyPush
	if n.CardID != "" {
		n.ID = "card:" + n.CardID
	} else if n.ID == "" {
		n.ID = "ntf_" + randomHex(8)
	}
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if h.f.failNotify > 0 {
		h.f.failNotify--
		return errors.New("the hub is away")
	}
	h.f.pushes = append(h.f.pushes, n)
	return nil
}

// LastTurnItems is the root's lastTurnItems: the conversation's last turn, of a one-turn session.items page.
func (h *hostL4) LastTurnItems(ctx context.Context, machine, sid string) ([]proto.Item, bool) {
	var res struct {
		Items []proto.Item `json:"items"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := h.Call(cctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "turns": 1}, &res); err != nil {
		return nil, false
	}
	_, items := splitLastTurn(res.Items)
	return items, true
}

// RunRetry is the Service's runRetry.
func (h *hostL4) RunRetry() time.Duration {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	return h.f.runRetry
}

// ListScopeIncludes is the root's listScopeIncludes (conversations.go).
func (h *hostL4) ListScopeIncludes(scope spaceprofile.ListScope, raw string) bool {
	slug, f := kitoutcome.Unpack(spaceprofileadapt.SlugOf(raw))
	return f == nil && scope.Includes(slug)
}

// KeepWorkoutReceipt is the workout uploads' KeepReceipt (assistant/workouts).
func (h *hostL4) KeepWorkoutReceipt(ctx context.Context, t Task) error {
	if t.WorkoutID == "" {
		return nil
	}
	st := h.Store()
	if st == nil {
		return errors.New("workout storage unavailable")
	}
	return st.PutSetting(ctx, "health.workout.receipt."+t.WorkoutID, true)
}

// The root's answers with no main conversation, space, mute, relay, supervised to-do or session work saved or set,
// as none of these tests has: nothing is redacted, muted or denied; a failure notice goes to the owner's push
// (scheduleFailureTarget); no owner is present (ownersPresent of an empty relay); transient-error triage is on (its
// default); no session has work recorded or a transient turn error. Each is fixed: a test moved here later that saves
// or sets what the root method reads must give this host the root's logic for it.

// ScheduleConclusionRelay is the root's guided tier with assistant.schedule_conclusion_relay stored on when a test turns
// it on, else unset.
func (h *hostL4) ScheduleConclusionRelay(context.Context) (string, *bool) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if !h.f.conclusionRelay {
		return "", nil
	}
	return "", new(true)
}

func (h *hostL4) MainBackgroundToNotifications(context.Context) bool {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	return h.f.mainBackgroundToNotifications
}

// ConversationLink is the root's openLink: the hub here has no web address, so there is none.
func (h *hostL4) ConversationLink(context.Context, string, string) (string, string) { return "", "" }

// KeepNoticeLater is the root's keepNoticeLater: the notice is kept for conversation to, which never refuses here.
func (h *hostL4) KeepNoticeLater(to, src, title, text string) (int, bool) {
	return h.KeepConclusionLater(to, src, title, text, "")
}

func (h *hostL4) KeepConclusionLater(to, src, title, text, onceID string) (int, bool) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if h.f.refuseKeep {
		return 0, false
	}
	h.f.kept = append(h.f.kept, keptL4{to: to, src: src, title: title, text: text, onceID: onceID})
	return len(h.f.kept), true
}

// ExitRedact is the root's exitRedact (the exit policy of the conversation's track); no track is set.
func (h *hostL4) ExitRedact(context.Context, string, string, string) bool { return false }

// Muted is the root's muted (the user's mutes); nothing is muted.
func (h *hostL4) Muted(string, string) bool { return false }

// CrossSpaceDenied is the root's crossSpaceDenied (a target space's track policy); no track is set.
func (h *hostL4) CrossSpaceDenied(context.Context, string, string) bool { return false }

// ScheduleFailureTarget is the root's scheduleFailureTarget (the settings' main and leader conversations, a supervised
// to-do of the task's conversation); none is set.
func (h *hostL4) ScheduleFailureTarget(context.Context, Task) (string, bool) { return "", false }

func (h *hostL4) OwnerHold(time.Time) func(Task, time.Time) time.Duration { return noOwnerHold }

func noOwnerHold(Task, time.Time) time.Duration { return 0 }

// TransientTriageOn is the root's transientTriageOn (the triage switches); none is saved, so its default.
func (h *hostL4) TransientTriageOn(context.Context) bool { return true }

// WorkEntry is the root's workEntry (the Service's session work); none is recorded.
func (h *hostL4) WorkEntry([2]string) (db.SessionWork, bool) { return db.SessionWork{}, false }

// IsStopping is the root's isStopping; no Service here is stopped.
func (h *hostL4) IsStopping() bool { return false }

// What the root did with these is the Service's own (its snapshot, a report's turn, a lost writer lease, which a memory
// store never reports): nothing a test here reads.

func (h *hostL4) SnapshotOld() {}

func (h *hostL4) NoteReportTurn(string) {}

func (h *hostL4) ObserveStoreWriteErr(error) {}

// The root's test helpers (testkit_schedule_test.go, fake_test.go) the moved tests use. The root keeps its own for the
// tests that stay.

func scheduleState(c *Component) ([]Task, []ScheduleRun) {
	sc := c.LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	return append([]Task{}, sc.Tasks...), append([]ScheduleRun{}, sc.Runs...)
}

// scheduleStore is a Postgres database (dbtest, main_test.go) without the schedule an earlier test in the process
// saved. The root also cleared its own settings there and gave the database the to-do state machine: neither is read
// by the schedule.
func scheduleStore(t *testing.T) *db.DB {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set (scripts/test/test-server.sh runs this on the hub machine)")
	}
	database, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	for _, k := range []string{TasksKey, RoutinesKey, FollowupsKey, RunsKey} {
		if err := database.PutSetting(context.Background(), k, nil); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

// lastTurns is the last n turns of items, as the node pages a transcript (transcript.File.PageTurns): a turn opens
// with a prompt the node counts (nodePagePrompt), so the page also holds the turns before it that opened with an
// injected prompt (a scheduled run's, a wake, a supervision prompt). Counting those as turns made the page of a reused
// scheduled chat hold only the current run, which is how #8874 got past the tests.
func lastTurns(items []proto.Item, n int) []proto.Item {
	start := len(items)
	for seen := 0; start > 0 && seen < n; {
		start--
		if nodePagePrompt(items[start]) {
			seen++
		}
	}
	return items[start:]
}

// nodePagePrompt is transcript.pagePrompt (not exported): a user question, not a turn Persona woke. TestLastTurnsPagesLikeTheNode
// holds the two together on a real transcript.
func nodePagePrompt(it proto.Item) bool {
	if it.Role != "user" || it.Kind != proto.KindText || it.Queued || it.Wake || it.Injected != nil {
		return false
	}
	return it.ClientMsgID != "" || it.From != "" || prompts.ParseInjected(it.Text) == nil
}

// transcriptChat is a conversation's transcript file in one of the two formats the nodes read, paged by the real
// transcript.File.PageTurns (so also by the real injected-prompt recognition) instead of the fake hub's own paging.
// The run key tests (schedule_state_set, the watcher's commit) look for the latest scheduled prompt in the last
// taskStateTurns turns of that page, which start at prompts the node counts as a user's: a scheduled prompt is not
// one, so the page reaches back past it (#8874, #8935).
type transcriptChat struct {
	t     *testing.T
	codex bool
	file  *transcript.File
	path  string
	mu    sync.Mutex
	n     int
}

func newTranscriptChat(t *testing.T, codex bool) *transcriptChat {
	t.Helper()
	c := &transcriptChat{t: t, codex: codex, path: filepath.Join(t.TempDir(), "chat.jsonl")}
	c.file = transcript.NewFile(c.path)
	if codex {
		c.write(`{"timestamp":"2026-10-28T08:42:16.027Z","ordinal":0,"type":"session_meta","payload":{"session_id":"01a1","id":"01a1","cwd":"/r/fake","originator":"traex-tui","cli_version":"0.210.1"}}`)
	}
	return c
}

func (c *transcriptChat) write(line string) {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	f, err := os.OpenFile(c.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		c.t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.file.Refresh(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *transcriptChat) id(prefix string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return fmt.Sprintf("%s%d", prefix, c.n)
}

func quoteJSON(text string) string {
	b, _ := json.Marshal(text)
	return string(b)
}

// user is a message that opens a turn: the scheduled run's prompt (an injected one) or the user's own.
func (c *transcriptChat) user(text string) {
	c.t.Helper()
	id := c.id("u")
	if c.codex {
		c.write(fmt.Sprintf(`{"timestamp":"2026-10-28T08:42:48.954Z","ordinal":%s,"type":"history_mutation","payload":{"display_completions":[{"turn_id":"t","item":{"type":"UserMessage","id":%q,"content":[{"type":"text","text":%s,"text_elements":[]}]}}],"version":1,"operation":"append","items":[]}}`, id[1:], id, quoteJSON(text)))
		return
	}
	c.write(fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"role":"user","content":%s}}`, id, quoteJSON(text)))
}

func (c *transcriptChat) assistant(text string) {
	c.t.Helper()
	id := c.id("a")
	if c.codex {
		c.write(fmt.Sprintf(`{"timestamp":"2026-10-28T08:43:50.000Z","ordinal":%s,"type":"history_mutation","payload":{"display_completions":[{"turn_id":"t","item":{"type":"AgentMessage","id":%q,"content":[{"type":"Text","text":%s}],"phase":"final_answer"}}]}}`, id[1:], id, quoteJSON(text)))
		return
	}
	c.write(fmt.Sprintf(`{"type":"assistant","uuid":%q,"message":{"role":"assistant","content":[{"type":"text","text":%s}]}}`, id, quoteJSON(text)))
}

// toolCall is a tool call and its result (Claude's transcript carries the result as a user line).
func (c *transcriptChat) toolCall(result string) {
	c.t.Helper()
	call, line := c.id("tu"), c.id("r")
	c.write(fmt.Sprintf(`{"type":"assistant","uuid":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":"ls"}}]}}`, c.id("a"), call))
	c.write(fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%s}]}}`, line, call, quoteJSON(result)))
}

// queued is a message the user sent while the agent worked (Claude's queued_command; Codex does not log one).
func (c *transcriptChat) queued(text string) {
	c.t.Helper()
	c.write(fmt.Sprintf(`{"type":"attachment","uuid":%q,"attachment":{"type":"queued_command","prompt":%s,"commandMode":"prompt","origin":{"kind":"human"}}}`, c.id("q"), quoteJSON(text)))
}

func (c *transcriptChat) page(turns int) []proto.Item {
	c.mu.Lock()
	defer c.mu.Unlock()
	items, _, _ := c.file.PageTurns(0, turns, 2000)
	return items
}

// routesL4 is the schedule on hub f with st as its database (nil: none) and its task routes, as the root's Service
// served them (tagsTestHost answers the route-only Host methods, briefingOwnerHost the owner's requests), and a request
// to one of them.
func routesL4(t *testing.T, f *hubL4, st platform.Store) (*Component, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	c := newServiceOnL4(t, f, st)
	base := c.host.(*hostL4).FakeBase
	c.host.(*hostL4).models = models.New(&tagsModelHost{&modelsTestHost{base: base}})
	c.host = &briefingOwnerHost{&tagsTestHost{c.host.(*hostL4)}}
	c.ScheduleRoutes()
	return c, func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		pattern := method + " " + path
		if id, ok := strings.CutPrefix(path, "/api/v1/assistant/tasks/"); ok {
			r.SetPathValue("id", id)
			pattern = method + " /api/v1/assistant/tasks/{id}"
		}
		rec := httptest.NewRecorder()
		base.Route(pattern)(rec, r)
		return rec
	}
}
