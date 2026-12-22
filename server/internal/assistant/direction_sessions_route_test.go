//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The owner's session filing book (#11391). These tests use the HTTP contract and the settings store, not the
// filing book's implementation, so an older manager fails at the missing routes rather than at future symbols.
const directionSessionsSettingKey = "assistant.direction_sessions"

// directionFilingAnswer: Direction and Previous are null when the book has no entry (#11458).
type directionFilingAnswer struct {
	Status    int     `json:"-"`
	Direction *string `json:"direction"`
	Previous  *string `json:"previous"`
	Changed   bool    `json:"changed"`
	Code      string  `json:"code"`
	Error     string  `json:"error"`
	Raw       string  `json:"-"`
}

// directionNull is how the answers' null is shown in the tests' messages.
const directionNull = "<null>"

// directionValue is a nullable answer field, directionNull for null.
func directionValue(v *string) string {
	if v == nil {
		return directionNull
	}
	return *v
}

type directionSessionView struct {
	MachineID string     `json:"machine_id"`
	SessionID string     `json:"session_id"`
	Title     string     `json:"title"`
	Source    string     `json:"source"`
	At        *time.Time `json:"at"`
	State     string     `json:"state"`
}

type directionEndedTaskView struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	State       string     `json:"state"`
	DoneAt      *time.Time `json:"done_at"`
	CancelledAt *time.Time `json:"cancelled_at"`
}

type directionReadAnswer struct {
	ID         string                   `json:"id"`
	Name       string                   `json:"name"`
	EndedAt    *time.Time               `json:"ended_at"`
	Notes      string                   `json:"notes"`
	NotesAt    *time.Time               `json:"notes_at"`
	Progress   *leaderProgress          `json:"progress"`
	Sessions   []directionSessionView   `json:"sessions"`
	EndedTasks []directionEndedTaskView `json:"ended_tasks"`
	More       bool                     `json:"more"`
	// SessionsUnavailable (#11458): what places sessions could not be read; the ended tasks are still there.
	SessionsUnavailable bool `json:"sessions_unavailable"`
}

func directionFilingPut(s *Service, role, lang, machine, session, direction string) directionFilingAnswer {
	body, _ := json.Marshal(map[string]string{"direction": direction})
	return directionFilingPutBody(s, role, lang, machine, session, string(body))
}

// directionFilingPutBody is the write with body as it is ({"direction":null} takes the entry out).
func directionFilingPutBody(s *Service, role, lang, machine, session, body string) directionFilingAnswer {
	r := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/sessions/"+machine+"/"+session+"/direction", strings.NewReader(body))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	if lang != "" {
		r.Header.Set("Accept-Language", lang)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var out directionFilingAnswer
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	out.Status, out.Raw = w.Code, w.Body.String()
	return out
}

func directionFilingMustPut(t *testing.T, s *Service, machine, session, direction string) directionFilingAnswer {
	t.Helper()
	out := directionFilingPut(s, roleFull, "", machine, session, direction)
	if out.Status != http.StatusOK {
		t.Fatalf("file %s/%s: got %d, want 200: %s", machine, session, out.Status, out.Raw)
	}
	if directionValue(out.Direction) != direction {
		t.Fatalf("file %s/%s: direction %q, want %q: %s", machine, session, directionValue(out.Direction), direction, out.Raw)
	}
	return out
}

// directionFilingMustRemove takes the session's entry out ({"direction":null}).
func directionFilingMustRemove(t *testing.T, s *Service, machine, session string) directionFilingAnswer {
	t.Helper()
	out := directionFilingPutBody(s, roleFull, "", machine, session, `{"direction":null}`)
	if out.Status != http.StatusOK || out.Direction != nil {
		t.Fatalf("remove %s/%s: got %d: %s", machine, session, out.Status, out.Raw)
	}
	return out
}

// directionUndo repeats the write with the answer's previous: null takes the entry out again.
func directionUndo(t *testing.T, s *Service, machine, session string, filed directionFilingAnswer) directionFilingAnswer {
	t.Helper()
	if filed.Previous == nil {
		return directionFilingMustRemove(t, s, machine, session)
	}
	return directionFilingMustPut(t, s, machine, session, *filed.Previous)
}

func directionReadGet(t *testing.T, s *Service, role, path string) (int, directionReadAnswer, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var out directionReadAnswer
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.String()
}

func directionMustRead(t *testing.T, s *Service, role, id string) directionReadAnswer {
	t.Helper()
	code, out, raw := directionReadGet(t, s, role, "/api/v1/assistant/directions/"+id)
	if code != http.StatusOK {
		t.Fatalf("read direction %s: %d %s", id, code, raw)
	}
	return out
}

func directionBookSnapshot(t *testing.T, s *Service) string {
	t.Helper()
	var raw json.RawMessage
	found, err := s.store().Setting(context.Background(), directionSessionsSettingKey, &raw)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		return ""
	}
	return string(raw)
}

func directionSessionIDs(list []directionSessionView) []string {
	out := make([]string, 0, len(list))
	for _, session := range list {
		out = append(out, session.SessionID)
	}
	slices.Sort(out)
	return out
}

func directionFindSession(t *testing.T, list []directionSessionView, id string) directionSessionView {
	t.Helper()
	for _, session := range list {
		if session.SessionID == id {
			return session
		}
	}
	t.Fatalf("session %s is not listed: %+v", id, list)
	return directionSessionView{}
}

// directionFilingFleetEnv uses an absorbed computer id on writes. The canonical id is what must reach the book and
// every later read, including after a restart.
func directionFilingFleetEnv(t *testing.T, st *fleetMem) *fleetTest {
	t.Helper()
	return directionFilingFleetEnvOn(t, st, st)
}

// directionFilingFleetEnvOn is directionFilingFleetEnv on store, which keeps its data in st (a wrapper of st that
// watches its writes).
func directionFilingFleetEnvOn(t *testing.T, store Store, st *fleetMem) *fleetTest {
	t.Helper()
	ft := newFleetTestOn(t, store)
	ft.st = st
	ft.s.devs = &aliasDevs{fleetDevs: ft.d, alias: map[string]string{"old-mac": "mac", "a-mac": "mac"}}
	ft.f.hello.Assistant.MachineID = "mac"
	ft.f.hello.Assistant.Machines = []string{"mac"}
	setSettings(t, ft.s, func(v *Settings) {
		v.MachineID, v.Main = "mac", treeMain
		v.Leaders = []string{"conv_lead_a", "conv_lead_b"}
	})
	convs := []proto.Session{
		{MachineID: "mac", SessionID: treeMain, Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		{MachineID: "mac", SessionID: "conv_lead_a", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Android parity"},
		{MachineID: "mac", SessionID: "conv_lead_b", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Push relay"},
		{MachineID: "mac", SessionID: "chat-a", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Original chat title"},
	}
	ft.sessions("mac", convs...)
	ft.f.setSessions("mac", convs...)
	ft.s.directionsSync(context.Background())
	return ft
}

func TestDirectionFilingPersistsMovesOnOwnAndUndoAcrossRestart(t *testing.T) {
	ft := directionFilingFleetEnv(t, newFleetMem())
	st := ft.st

	first := directionFilingMustPut(t, ft.s, "old-mac", "chat-a", "conv_lead_a")
	if first.Previous != nil || !first.Changed {
		t.Fatalf("first filing: %+v", first)
	}
	var book map[string]struct {
		Direction string    `json:"direction"`
		By        string    `json:"by"`
		At        time.Time `json:"at"`
		Title     string    `json:"title"`
	}
	found, err := st.Setting(context.Background(), directionSessionsSettingKey, &book)
	if err != nil || !found {
		t.Fatalf("filing book: found=%v err=%v", found, err)
	}
	record, ok := book[runtimeListID("mac", "chat-a")]
	if !ok || record.Direction != "conv_lead_a" || record.By != titleByUser || record.At.IsZero() || record.Title != "Original chat title" {
		t.Fatalf("canonical owner record: %+v, found=%v; book=%+v", record, ok, book)
	}
	if _, exists := book[runtimeListID("old-mac", "chat-a")]; exists {
		t.Fatalf("absorbed computer id was persisted: %+v", book)
	}

	// A restart reads the filing, not a cached decorated session row.
	ft = directionFilingFleetEnv(t, st)
	read := directionMustRead(t, ft.s, "readonly", "conv_lead_a")
	filed := directionFindSession(t, read.Sessions, "chat-a")
	if filed.MachineID != "mac" || filed.Title != "Original chat title" || filed.At == nil || filed.Source == "" {
		t.Fatalf("filed session after restart: %+v", filed)
	}

	moved := directionFilingMustPut(t, ft.s, "old-mac", "chat-a", "conv_lead_b")
	if directionValue(moved.Previous) != "conv_lead_a" || !moved.Changed {
		t.Fatalf("move: %+v", moved)
	}
	ft = directionFilingFleetEnv(t, st)
	if got := directionMustRead(t, ft.s, "", "conv_lead_b"); len(got.Sessions) != 1 || got.Sessions[0].SessionID != "chat-a" {
		t.Fatalf("move did not survive restart: %+v", got.Sessions)
	}

	// Undo is the same write with the previous effective placement.
	undo := directionUndo(t, ft.s, "old-mac", "chat-a", moved)
	if directionValue(undo.Direction) != "conv_lead_a" || directionValue(undo.Previous) != "conv_lead_b" || !undo.Changed {
		t.Fatalf("undo move: %+v", undo)
	}
	onOwn := directionFilingMustPut(t, ft.s, "old-mac", "chat-a", "")
	if directionValue(onOwn.Previous) != "conv_lead_a" || !onOwn.Changed {
		t.Fatalf("on its own: %+v", onOwn)
	}
	// Make the on-own choice observable: without that record this recorded origin would put the chat under A.
	ft.s.originSet(context.Background(), "mac", "chat-a", OriginSpawned, "conv_lead_a", "")
	ft = directionFilingFleetEnv(t, st)
	if got := directionMustRead(t, ft.s, "", "conv_lead_a"); slices.Contains(directionSessionIDs(got.Sessions), "chat-a") {
		t.Fatalf("on-own did not survive restart and override origin: %+v", got.Sessions)
	}
	restored := directionUndo(t, ft.s, "old-mac", "chat-a", onOwn)
	if directionValue(restored.Previous) != "" || !restored.Changed {
		t.Fatalf("undo on-own: %+v", restored)
	}
	if got := directionMustRead(t, ft.s, "", "conv_lead_a"); !slices.Contains(directionSessionIDs(got.Sessions), "chat-a") {
		t.Fatalf("undo did not restore the earlier placement: %+v", got.Sessions)
	}
}

func TestDirectionFilingWriteFailureIsAtomic(t *testing.T) {
	failWrites := false
	st := &memOver{memStore: &memStore{}}
	st.putSetting = func(ctx context.Context, key string, value any) error {
		if failWrites && key == directionSessionsSettingKey {
			return errors.New("synthetic direction book write failure")
		}
		return st.memStore.PutSetting(ctx, key, value)
	}
	e := directionFilingEnv(t, st)
	directionFilingMustPut(t, e.s, "server", "chat-a", "conv_lead_a")
	before := directionBookSnapshot(t, e.s)
	failWrites = true
	out := directionFilingPut(e.s, roleFull, "en", "server", "chat-a", "conv_lead_b")
	if out.Status != http.StatusInternalServerError && out.Status != http.StatusServiceUnavailable {
		t.Fatalf("failed save: got %d, want 500 or 503: %s", out.Status, out.Raw)
	}
	if out.Error == "" {
		t.Fatalf("failed save lacked an error: %s", out.Raw)
	}
	if got := directionBookSnapshot(t, e.s); got != before {
		t.Fatalf("failed save changed durable book:\nbefore %s\nafter  %s", before, got)
	}
	failWrites = false
	// The failed in-memory change must not survive the next lazy load.
	if got := directionMustRead(t, e.s, "", "conv_lead_a"); !slices.Contains(directionSessionIDs(got.Sessions), "chat-a") {
		t.Fatalf("failed save changed current placement: %+v", got.Sessions)
	}
	if got := directionMustRead(t, e.s, "", "conv_lead_b"); slices.Contains(directionSessionIDs(got.Sessions), "chat-a") {
		t.Fatalf("failed save leaked into the new direction: %+v", got.Sessions)
	}
	retry := directionFilingMustPut(t, e.s, "server", "chat-a", "conv_lead_b")
	if directionValue(retry.Previous) != "conv_lead_a" || !retry.Changed {
		t.Fatalf("retry after failed save: %+v", retry)
	}
}

func TestDirectionFilingLimitExcludesOnOwn(t *testing.T) {
	e := directionFilingEnv(t, nil)
	var extra []proto.Session
	ids := []string{"chat-on-own"}
	for i := range 51 {
		ids = append(ids, fmt.Sprintf("chat-limit-%02d", i))
	}
	for _, id := range ids {
		extra = append(extra, proto.Session{MachineID: "server", SessionID: id, Cwd: "/home/u/.persona/assistant", Assistant: true,
			Status: proto.StatusIdle, Title: id})
	}
	directionFilingSetSessions(e, extra...)
	directionFilingMustPut(t, e.s, "server", ids[0], "")
	for _, id := range ids[1:51] {
		directionFilingMustPut(t, e.s, "server", id, "conv_lead_a")
	}
	if got := directionMustRead(t, e.s, "", "conv_lead_a"); len(got.Sessions) != 50 {
		t.Fatalf("direction holds %d sessions, want 50", len(got.Sessions))
	}
	before := directionBookSnapshot(t, e.s)
	var code string
	reasons := map[string]string{}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		out := directionFilingPut(e.s, roleFull, lang, "server", ids[51], "conv_lead_a")
		if out.Status != http.StatusConflict {
			t.Fatalf("%s: 51st session: got %d, want 409: %s", lang, out.Status, out.Raw)
		}
		if out.Code == "" || out.Error == "" {
			t.Fatalf("%s: 51st session was not a coded refusal: %s", lang, out.Raw)
		}
		if code == "" {
			code = out.Code
		} else if out.Code != code {
			t.Fatalf("limit code changed by language: %q then %q", code, out.Code)
		}
		reasons[lang] = out.Error
		if got := directionBookSnapshot(t, e.s); got != before {
			t.Fatalf("%s: refused 51st session changed the book", lang)
		}
	}
	if len(reasons) != 3 || reasons["en"] == reasons["zh-Hans"] || reasons["en"] == reasons["ja"] || reasons["zh-Hans"] == reasons["ja"] {
		t.Fatalf("limit reason is not localized in en, zh-Hans and ja: %+v", reasons)
	}
}

func TestDirectionFilingRefusals(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		machine string
		session string
		target  string
		prepare func(*todoEventEnv)
	}{
		{name: "unknown computer", status: http.StatusNotFound, machine: "computer-missing", session: "chat-a", target: "conv_lead_a"},
		{name: "unknown session", status: http.StatusNotFound, machine: "server", session: "chat-missing", target: "conv_lead_a"},
		{name: "unknown direction", status: http.StatusNotFound, machine: "server", session: "chat-b", target: "direction-missing"},
		{name: "ended direction", status: http.StatusConflict, machine: "server", session: "chat-b", target: "conv_lead_b", prepare: func(e *todoEventEnv) {
			if code, _ := doRoute(t, e.s, http.MethodPost, "/api/v1/assistant/directions/conv_lead_b/end", "", roleFull); code != http.StatusOK {
				t.Fatalf("end direction: %d", code)
			}
			e.s.directionsSync(context.Background())
		}},
		{name: "agent on supervised open task", status: http.StatusConflict, machine: "box", session: "agent-supervised", target: "conv_lead_a", prepare: func(e *todoEventEnv) {
			e.f.setSessions("box", proto.Session{MachineID: "box", SessionID: "agent-supervised", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking})
			id := e.task("Supervised task", func(todo *Todo) {
				todo.Supervision = &Supervision{Supervisor: "conv_lead_a"}
				todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "agent-supervised"}}
			})
			e.s.todos.mu.Lock()
			e.s.todos.activeBySession[[2]string{"box", "agent-supervised"}] = id
			e.s.todos.mu.Unlock()
		}},
		{name: "main conversation", status: http.StatusConflict, machine: "server", session: treeMain, target: "conv_lead_a"},
		{name: "background supervisor", status: http.StatusConflict, machine: "server", session: "conv_background", target: "conv_lead_a"},
		{name: "direction leader conversation", status: http.StatusConflict, machine: "server", session: "conv_lead_b", target: "conv_lead_a"},
		{name: "cross-space chat", status: http.StatusConflict, machine: "server", session: "chat-health", target: "conv_lead_a"},
		{name: "session owned by another manager", status: http.StatusNotFound, machine: "server", session: "chat-other-manager", target: "conv_lead_a"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := directionFilingEnv(t, nil)
			// Every refusal must preserve both an existing filing and the rest of the book.
			directionFilingMustPut(t, e.s, "server", "chat-a", "conv_lead_a")
			if tc.prepare != nil {
				tc.prepare(e)
			}
			before := directionBookSnapshot(t, e.s)
			var code string
			reasons := map[string]string{}
			for _, lang := range []string{"en", "zh-Hans", "ja"} {
				out := directionFilingPut(e.s, roleFull, lang, tc.machine, tc.session, tc.target)
				if out.Status != tc.status {
					t.Fatalf("%s: got %d, want %d: %s", lang, out.Status, tc.status, out.Raw)
				}
				if out.Code == "" || out.Error == "" {
					t.Fatalf("%s: refusal has no code and localized reason: %s", lang, out.Raw)
				}
				if code == "" {
					code = out.Code
				} else if out.Code != code {
					t.Fatalf("code changed by language: %q then %q", code, out.Code)
				}
				reasons[lang] = out.Error
				if got := directionBookSnapshot(t, e.s); got != before {
					t.Fatalf("%s: refusal changed the book:\nbefore %s\nafter  %s", lang, before, got)
				}
			}
			if reasons["en"] == reasons["zh-Hans"] || reasons["en"] == reasons["ja"] || reasons["zh-Hans"] == reasons["ja"] {
				t.Fatalf("reason is not localized in en, zh-Hans and ja: %+v", reasons)
			}
		})
	}
}

func TestDirectionFilingRequiresWriterAndDirectionReadAllowsReadOnly(t *testing.T) {
	e := directionFilingEnv(t, nil)
	for _, role := range []string{"answer", "readonly"} {
		before := directionBookSnapshot(t, e.s)
		out := directionFilingPut(e.s, role, "", "server", "chat-a", "conv_lead_a")
		if out.Status != http.StatusForbidden {
			t.Fatalf("%s: got %d, want 403: %s", role, out.Status, out.Raw)
		}
		if got := directionBookSnapshot(t, e.s); got != before {
			t.Fatalf("%s changed the book", role)
		}
	}
	if got := directionMustRead(t, e.s, "readonly", "conv_lead_a"); got.ID != "conv_lead_a" {
		t.Fatalf("read-only current direction: %+v", got)
	}
	if code, _ := doRoute(t, e.s, http.MethodPost, "/api/v1/assistant/directions/conv_lead_a/end", "", roleFull); code != http.StatusOK {
		t.Fatalf("end: %d", code)
	}
	e.s.directionsSync(context.Background())
	ended := directionMustRead(t, e.s, "readonly", "conv_lead_a")
	if ended.EndedAt == nil {
		t.Fatalf("read-only ended direction has no ended_at: %+v", ended)
	}
}

func TestDirectionFilingHasNoModelSendOrWakeSideEffects(t *testing.T) {
	e := directionFilingEnv(t, nil)
	modelCalls := 0
	e.s.offers.ask = func(context.Context, string, string, any) error {
		modelCalls++
		return errors.New("filing must not call a model")
	}
	e.f.mu.Lock()
	sends, agentSends, onceSends := len(e.f.sends), len(e.f.agentSent), len(e.f.sentOnce)
	starts, pushes, asked := len(e.f.starts), len(e.f.pushes), len(e.f.asked)
	e.f.mu.Unlock()

	directionFilingMustPut(t, e.s, "server", "chat-a", "conv_lead_a")

	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	if modelCalls != 0 || len(e.f.asked) != asked {
		t.Fatalf("filing called a model: route=%d, gateway=%d", modelCalls, len(e.f.asked)-asked)
	}
	if len(e.f.sends) != sends || len(e.f.agentSent) != agentSends || len(e.f.sentOnce) != onceSends {
		t.Fatalf("filing sent to a conversation or Agent: assistant=%d agent=%d once=%d",
			len(e.f.sends)-sends, len(e.f.agentSent)-agentSends, len(e.f.sentOnce)-onceSends)
	}
	if len(e.f.starts) != starts || len(e.f.pushes) != pushes {
		t.Fatalf("filing started or woke someone: starts=%d pushes=%d", len(e.f.starts)-starts, len(e.f.pushes)-pushes)
	}
}

func TestDirectionFilingPreviousIgnoresNonDirectionOrigin(t *testing.T) {
	e := directionFilingEnv(t, nil)
	// conversation_new records any opener, not only a direction. An ordinary opener was not a direction placement.
	e.s.originSet(context.Background(), "server", "chat-opened", OriginSpawned, "chat-b", "")
	filed := directionFilingMustPut(t, e.s, "server", "chat-opened", "conv_lead_a")
	if filed.Previous != nil {
		t.Fatalf("ordinary opener became a previous direction: %s", filed.Raw)
	}
	undo := directionUndo(t, e.s, "server", "chat-opened", filed)
	if undo.Direction != nil || directionValue(undo.Previous) != "conv_lead_a" || !undo.Changed {
		t.Fatalf("undo did not restore the ordinary opener's placement: %s", undo.Raw)
	}
	if directionBookHas(t, e.s, "server", "chat-opened") {
		t.Fatalf("undo of a first filing left an entry: %s", directionBookSnapshot(t, e.s))
	}
}

// directionBookHas: the stored book has an entry for machine/session under its own key that places it. An entry taken
// out is kept, marked removed_at, only for its Undo (#11458): that is no entry.
func directionBookHas(t *testing.T, s *Service, machine, session string) bool {
	t.Helper()
	var book map[string]map[string]json.RawMessage
	if _, err := s.store().Setting(context.Background(), directionSessionsSettingKey, &book); err != nil {
		t.Fatal(err)
	}
	entry, ok := book[runtimeListID(machine, session)]
	_, removed := entry["removed_at"]
	return ok && !removed
}

func TestDirectionFilingAddsNoMCPToolAndSessionsChangeDoesNotFile(t *testing.T) {
	e := directionFilingEnv(t, nil, taskWorkspaceID)
	for _, tool := range append(e.s.Tools(context.Background()), e.s.AgentTools()...) {
		if strings.Contains(tool.Name, "direction") && tool.Name != "direction_name" && tool.Name != "direction_get" {
			t.Fatalf("filing gained an MCP tool or prompt: %s", tool.Name)
		}
	}
	before := directionBookSnapshot(t, e.s)
	e.s.SessionsChanged(context.Background(), DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		MachineID: "server", SessionID: "chat-never-automatic", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle,
	}}})
	if got := directionBookSnapshot(t, e.s); got != before {
		t.Fatalf("a computer report filed or refiled a session without the owner:\nbefore %s\nafter  %s", before, got)
	}
}

func TestDirectionFilingExtensionScopeAndSpaceIsolation(t *testing.T) {
	e := directionFilingEnv(t, nil)
	setSettings(t, e.s, func(v *Settings) {
		v.Leaders = []string{"conv_lead_a", "conv_lead_b", "conv_lead_health", "conv_lead_private", "conv_lead_offline_unknown"}
	})
	directionFilingSetSessions(e,
		proto.Session{MachineID: "server", SessionID: "conv_lead_health", Cwd: "/home/u/.persona/health", Assistant: true, Space: SpaceHealth, Status: proto.StatusIdle, Title: "Health lead"},
		proto.Session{MachineID: "server", SessionID: "conv_lead_private", Cwd: "/home/u/.persona/tracks/private-vault", Assistant: true, Space: "private-vault", Status: proto.StatusIdle, Title: "Private lead"},
		proto.Session{MachineID: "server", SessionID: "chat-private", Cwd: "/home/u/.persona/tracks/private-vault", Assistant: true, Space: "private-vault", Status: proto.StatusIdle, Title: "Private chat"},
		proto.Session{MachineID: "server", SessionID: "agent-public", Cwd: "/work/repo", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, Title: "Public agent"},
		proto.Session{MachineID: "server", SessionID: "agent-health-dir", Cwd: "/home/u/.persona/health/sub", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, Title: "Health subfolder agent"},
	)
	e.syncLeaders()

	// Scoped extension (leaders.write) can file, move, set on-own, and remove a visible session into a visible direction.
	filed := directionFilingPut(e.s, roleExtension, "en", "server", "agent-public", "conv_lead_a")
	if filed.Status != http.StatusOK || directionValue(filed.Direction) != "conv_lead_a" || filed.Previous != nil || !filed.Changed {
		t.Fatalf("extension file public agent: %+v", filed)
	}
	var book map[string]struct {
		Direction string `json:"direction"`
		By        string `json:"by"`
	}
	if found, err := e.s.store().Setting(context.Background(), directionSessionsSettingKey, &book); err != nil || !found {
		t.Fatalf("read book: found=%v err=%v", found, err)
	}
	if rec := book[runtimeListID("server", "agent-public")]; rec.Direction != "conv_lead_a" || rec.By != titleByUser {
		t.Fatalf("extension filing record = %+v, want by=%q", rec, titleByUser)
	}

	// Extension can read visible direction via GET /api/v1/assistant/directions/{id} (leaders.read).
	read := directionMustRead(t, e.s, roleExtension, "conv_lead_a")
	if !slices.Contains(directionSessionIDs(read.Sessions), "agent-public") {
		t.Fatalf("extension direction read missing filed public agent: %+v", read.Sessions)
	}

	// Extension can move, set on-own, and remove visible sessions.
	moved := directionFilingPut(e.s, roleExtension, "en", "server", "agent-public", "conv_lead_b")
	if moved.Status != http.StatusOK || directionValue(moved.Direction) != "conv_lead_b" || directionValue(moved.Previous) != "conv_lead_a" {
		t.Fatalf("extension move: %+v", moved)
	}
	onOwn := directionFilingPut(e.s, roleExtension, "en", "server", "agent-public", "")
	if onOwn.Status != http.StatusOK || directionValue(onOwn.Direction) != "" || directionValue(onOwn.Previous) != "conv_lead_b" {
		t.Fatalf("extension on-own: %+v", onOwn)
	}
	removed := directionFilingPutBody(e.s, roleExtension, "en", "server", "agent-public", `{"direction":null}`)
	if removed.Status != http.StatusOK || removed.Direction != nil || directionValue(removed.Previous) != "" {
		t.Fatalf("extension remove: %+v", removed)
	}

	// Owner files a health chat into the health direction, and a private chat into the private direction.
	directionFilingMustPut(t, e.s, "server", "chat-health", "conv_lead_health")
	directionFilingMustPut(t, e.s, "server", "chat-private", "conv_lead_private")
	before := directionBookSnapshot(t, e.s)

	// Extension must receive 404 on every protected-space read or write attempt.
	for _, hiddenDir := range []string{"conv_lead_health", "conv_lead_private", "conv_lead_offline_unknown"} {
		code, _, raw := directionReadGet(t, e.s, roleExtension, "/api/v1/assistant/directions/"+hiddenDir)
		if code != http.StatusNotFound || !strings.Contains(raw, `"direction_not_found"`) {
			t.Fatalf("extension read hidden direction %s: %d %s", hiddenDir, code, raw)
		}
		out := directionFilingPut(e.s, roleExtension, "en", "server", "agent-public", hiddenDir)
		if out.Status != http.StatusNotFound || out.Code != "direction_not_found" {
			t.Fatalf("extension file into hidden direction %s: %+v", hiddenDir, out)
		}
	}
	for _, hiddenSess := range []string{"chat-health", "chat-private", "agent-health-dir"} {
		for _, body := range []string{`{"direction":"conv_lead_a"}`, `{"direction":""}`, `{"direction":null}`} {
			out := directionFilingPutBody(e.s, roleExtension, "en", "server", hiddenSess, body)
			if out.Status != http.StatusNotFound || out.Code != "session_not_found" {
				t.Fatalf("extension write hidden session %s (%s): %+v", hiddenSess, body, out)
			}
		}
	}
	if got := directionBookSnapshot(t, e.s); got != before {
		t.Fatalf("refused extension writes mutated the book:\nbefore %s\nafter  %s", before, got)
	}

	// Hidden-space ended tasks and hidden-space sessions on an otherwise visible direction must be omitted for extensions.
	doneAt := time.Now().UTC()
	e.task("Visible done task", func(todo *Todo) {
		todo.DirectionID = "conv_lead_a"
		todo.Origin = "conv_lead_a"
		todo.Supervision = &Supervision{Supervisor: "conv_lead_a"}
		todo.DoneAt = &doneAt
	})
	e.task("Private health done task", func(todo *Todo) {
		todo.DirectionID = "conv_lead_a"
		todo.Origin = "chat-health"
		todo.Supervision = &Supervision{Supervisor: "conv_lead_a"}
		todo.DoneAt = &doneAt
	})
	directionFilingMustPut(t, e.s, "server", "agent-public", "conv_lead_a")
	directionFilingMustPut(t, e.s, "server", "agent-health-dir", "conv_lead_a")

	fullRead := directionMustRead(t, e.s, roleFull, "conv_lead_a")
	if len(fullRead.EndedTasks) != 2 || len(fullRead.Sessions) != 2 {
		t.Fatalf("full device read got %d ended tasks and %d sessions, want 2 and 2", len(fullRead.EndedTasks), len(fullRead.Sessions))
	}
	extRead := directionMustRead(t, e.s, roleExtension, "conv_lead_a")
	if len(extRead.EndedTasks) != 1 || extRead.EndedTasks[0].Title != "Visible done task" {
		t.Fatalf("extension read leaked hidden ended task: %+v", extRead.EndedTasks)
	}
	if ids := directionSessionIDs(extRead.Sessions); !slices.Equal(ids, []string{"agent-public"}) {
		t.Fatalf("extension read sessions = %v, want [agent-public]", ids)
	}
}

func TestDirectionFilingExtensionWorksOnOutsideDirection(t *testing.T) {
	e := outsideDirectionEnv(t, &memStore{})
	e.f.setSessions("box", proto.Session{SessionID: "agent-1", MachineID: "box", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, Title: "Outside worker"})
	dir := reportingDirection(t, e)
	e.syncLeaders()

	filed := directionFilingPut(e.s, roleExtension, "en", "box", "agent-1", dir)
	if filed.Status != http.StatusOK || directionValue(filed.Direction) != dir || !filed.Changed {
		t.Fatalf("extension file into outside direction: %+v", filed)
	}
	read := directionMustRead(t, e.s, roleExtension, dir)
	if ids := directionSessionIDs(read.Sessions); !slices.Equal(ids, []string{"agent-1"}) {
		t.Fatalf("extension read outside direction sessions = %v, want [agent-1]", ids)
	}
}

func TestDirectionFileNodeRequest(t *testing.T) {
	ft := directionFilingFleetEnv(t, newFleetMem())
	ft.sessions("mac",
		proto.Session{MachineID: "mac", SessionID: treeMain, Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		proto.Session{MachineID: "mac", SessionID: "conv_lead_a", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Android parity"},
		proto.Session{MachineID: "mac", SessionID: "conv_lead_b", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Push relay"},
		proto.Session{MachineID: "mac", SessionID: "ext-term-1", Cwd: "/work/app", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, Title: "Terminal work"},
	)

	// Omitting machine_id uses the calling node's canonical machine id, bypasses logical caller validation, and makes zero model calls.
	m := privacyRequest(t, ft.s, "old-mac", "direction.file", json.RawMessage(`{"session_id":"ext-term-1","direction":"conv_lead_a"}`)).(map[string]any)
	if m["status"] != "ok" || directionValue(m["direction"].(*string)) != "conv_lead_a" || m["previous"].(*string) != nil || m["changed"] != true {
		t.Fatalf("file reply: %+v", m)
	}
	if len(ft.f.modelCalls()) != 0 || len(ft.f.sends) != 0 || len(ft.f.agentSent) != 0 {
		t.Fatalf("direction.file triggered unexpected model/send side effects")
	}
	if got := directionMustRead(t, ft.s, roleFull, "conv_lead_a"); !slices.Contains(directionSessionIDs(got.Sessions), "ext-term-1") {
		t.Fatalf("direction read missing node-filed session: %+v", got.Sessions)
	}

	// Mark on own.
	om := privacyRequest(t, ft.s, "mac", "direction.file", json.RawMessage(`{"machine_id":"old-mac","session_id":"ext-term-1","direction":""}`)).(map[string]any)
	if om["status"] != "ok" || directionValue(om["direction"].(*string)) != "" || directionValue(om["previous"].(*string)) != "conv_lead_a" || om["changed"] != true {
		t.Fatalf("own reply: %+v", om)
	}

	// Remove filing.
	rm := privacyRequest(t, ft.s, "mac", "direction.file", json.RawMessage(`{"session_id":"ext-term-1","direction":null}`)).(map[string]any)
	if rm["status"] != "ok" || rm["direction"].(*string) != nil || directionValue(rm["previous"].(*string)) != "" || rm["changed"] != true {
		t.Fatalf("remove reply: %+v", rm)
	}

	// Missing direction key is invalid; unknown direction is failed with code.
	inv, handled, err := ft.s.NodeRequest(context.Background(), "mac", "direction.file", json.RawMessage(`{"session_id":"ext-term-1"}`))
	if !handled || err != nil || inv.(map[string]any)["status"] != "invalid" {
		t.Fatalf("missing direction reply: handled=%v reply=%+v err=%v", handled, inv, err)
	}
	fm := privacyRequest(t, ft.s, "mac", "direction.file", json.RawMessage(`{"session_id":"ext-term-1","direction":"dir_missing"}`)).(map[string]any)
	if fm["status"] != "failed" || fm["code"] != "direction_not_found" || fm["error"] == "" {
		t.Fatalf("unknown direction reply: %+v", fm)
	}
}

func TestDirectionFilingSessionInfoFallbackAndReadBack(t *testing.T) {
	ft := directionFilingFleetEnv(t, newFleetMem())
	ft.sessions("mac",
		proto.Session{MachineID: "mac", SessionID: treeMain, Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		proto.Session{MachineID: "mac", SessionID: "conv_lead_a", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Android parity"},
		proto.Session{MachineID: "mac", SessionID: "conv_lead_b", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Push relay"},
		proto.Session{MachineID: "mac", SessionID: "deleted-conv", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Deleted chat"},
	)

	// Record a deleted conversation (then drop it from sessions.list) and an open supervised task to verify fallback guards.
	if code, _ := doRoute(t, ft.s, http.MethodDelete, "/api/v1/assistant/conversations/deleted-conv", `{"machine_id":"mac"}`, roleFull); code != http.StatusOK {
		t.Fatalf("delete conversation: %d", code)
	}
	ft.sessions("mac",
		proto.Session{MachineID: "mac", SessionID: treeMain, Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		proto.Session{MachineID: "mac", SessionID: "conv_lead_a", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Android parity"},
		proto.Session{MachineID: "mac", SessionID: "conv_lead_b", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Push relay"},
	)
	ft.s.todos.mu.Lock()
	ft.s.todos.loaded = true
	ft.s.todos.todos["todo-open-1"] = &Todo{
		ID:          "todo-open-1",
		Title:       "Open supervised task",
		DirectionID: "conv_lead_b",
		Supervision: &Supervision{Supervisor: "conv_lead_b"},
	}
	ft.s.todos.mu.Unlock()

	ft.f.answerNode("session.info", func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		switch p.SessionID {
		case "agy-unlisted-1":
			return map[string]any{
				"session_id": "agy-unlisted-1",
				"agent":      "agy",
				"cwd":        "/work/demo-app",
				"model":      "demo-model",
				"title":      "Terminal session",
				"status":     proto.StatusWorking,
				"state":      proto.StateWorking,
			}, nil
		case "agy-unlisted-notitle":
			return map[string]any{
				"session_id": "agy-unlisted-notitle",
				"agent":      "agy",
				"cwd":        "/work/fallback-title",
				"model":      "demo-model",
			}, nil
		case "agy-health-unlisted":
			return map[string]any{
				"session_id": "agy-health-unlisted",
				"agent":      "agy",
				"cwd":        "/home/u/.persona/health/work",
				"model":      "demo-model",
			}, nil
		case "chat-health-unlisted":
			return map[string]any{
				"session_id": "chat-health-unlisted",
				"agent":      "claude",
				"cwd":        "/home/u/.persona/health",
				"assistant":  true,
			}, nil
		case "agy-task-unlisted":
			return map[string]any{
				"session_id": "agy-task-unlisted",
				"agent":      "agy",
				"cwd":        "/work/task-repo",
				"task_id":    "todo-open-1",
			}, nil
		case "deleted-conv":
			return map[string]any{
				"session_id": "deleted-conv",
				"agent":      "claude",
				"cwd":        "/home/u/.persona/assistant",
				"assistant":  true,
			}, nil
		case "agy-missing":
			return nil, errors.New("session not found")
		default:
			return map[string]any{}, nil
		}
	})

	// 1. Unlisted session verified via session.info can be filed by scoped extension HTTP PUT and read back cleanly.
	filed := directionFilingPut(ft.s, roleExtension, "en", "mac", "agy-unlisted-1", "conv_lead_a")
	if filed.Status != http.StatusOK || directionValue(filed.Direction) != "conv_lead_a" || !filed.Changed {
		t.Fatalf("extension file unlisted session: %+v", filed)
	}
	read := directionMustRead(t, ft.s, roleExtension, "conv_lead_a")
	gotRow := directionFindSession(t, read.Sessions, "agy-unlisted-1")
	if gotRow.Title != "Terminal session" || gotRow.State != proto.StateWorking {
		t.Fatalf("unlisted session read-back = %+v, want title=Terminal session state=working", gotRow)
	}
	keep, err := ft.s.directionKeep(context.Background(), ft.s.settings(context.Background()))
	if err != nil || !slices.Contains(keep, SessionRef{MachineID: "mac", SessionID: "agy-unlisted-1"}) {
		t.Fatalf("directionKeep missing unlisted filed session: keep=%+v err=%v", keep, err)
	}

	// 2. Unlisted session without title/state can be filed via local CLI direction.file RPC, derives folder title and reads back as idle (not not_listed).
	cliReply, handled, err := ft.s.NodeRequest(context.Background(), "old-mac", "direction.file", json.RawMessage(`{"session_id":"agy-unlisted-notitle","direction":"conv_lead_a"}`))
	if !handled || err != nil {
		t.Fatalf("direction.file unlisted: handled=%v err=%v", handled, err)
	}
	cm := cliReply.(map[string]any)
	if cm["status"] != "ok" || directionValue(cm["direction"].(*string)) != "conv_lead_a" || cm["changed"] != true {
		t.Fatalf("direction.file unlisted reply: %+v", cm)
	}
	readAfterCLI := directionMustRead(t, ft.s, roleFull, "conv_lead_a")
	gotCLI := directionFindSession(t, readAfterCLI.Sessions, "agy-unlisted-notitle")
	if gotCLI.Title != "fallback-title" || gotCLI.State != proto.StateIdle {
		t.Fatalf("unlisted CLI session read-back = %+v, want title=fallback-title state=idle", gotCLI)
	}

	// 3. Nonexistent sessions (error or empty payload from session.info) still return 404 session_not_found.
	for _, sid := range []string{"agy-missing", "agy-empty"} {
		res := directionFilingPut(ft.s, roleFull, "en", "mac", sid, "conv_lead_a")
		if res.Status != http.StatusNotFound || res.Code != "session_not_found" {
			t.Fatalf("%s: got %d %q, want 404 session_not_found", sid, res.Status, res.Code)
		}
	}

	// 4. Protected-space isolation and space-mismatch guards still hold for unlisted sessions.
	if res := directionFilingPut(ft.s, roleExtension, "en", "mac", "agy-health-unlisted", "conv_lead_a"); res.Status != http.StatusNotFound || res.Code != "session_not_found" {
		t.Fatalf("extension file unlisted health-dir session: %d %q, want 404 session_not_found", res.Status, res.Code)
	}
	if res := directionFilingPutBody(ft.s, roleExtension, "en", "mac", "agy-health-unlisted", `{"direction":null}`); res.Status != http.StatusNotFound || res.Code != "session_not_found" {
		t.Fatalf("extension remove unlisted health-dir session: %d %q, want 404 session_not_found", res.Status, res.Code)
	}
	if res := directionFilingPut(ft.s, roleExtension, "en", "mac", "chat-health-unlisted", "conv_lead_a"); res.Status != http.StatusNotFound || res.Code != "session_not_found" {
		t.Fatalf("extension file unlisted health conversation: %d %q, want 404 session_not_found", res.Status, res.Code)
	}
	if res := directionFilingPut(ft.s, roleFull, "en", "mac", "chat-health-unlisted", "conv_lead_a"); res.Status != http.StatusConflict || res.Code != "direction_space_mismatch" {
		t.Fatalf("full file unlisted health conversation into default direction: %d %q, want 409 direction_space_mismatch", res.Status, res.Code)
	}
	// If the owner files an unlisted health-subfolder coding session, extension read still hides it via session.info cwd.
	directionFilingMustPut(t, ft.s, "mac", "agy-health-unlisted", "conv_lead_a")
	if extAfterHealth := directionMustRead(t, ft.s, roleExtension, "conv_lead_a"); slices.Contains(directionSessionIDs(extAfterHealth.Sessions), "agy-health-unlisted") {
		t.Fatalf("extension read leaked unlisted health-subfolder session: %+v", extAfterHealth.Sessions)
	}

	// 5. Open supervised task guard and deleted-conversation guard still hold on session.info fallback.
	if res := directionFilingPut(ft.s, roleFull, "en", "mac", "agy-task-unlisted", "conv_lead_a"); res.Status != http.StatusConflict || res.Code != "direction_supervised_task" {
		t.Fatalf("unlisted supervised task session: %d %q, want 409 direction_supervised_task", res.Status, res.Code)
	}
	if res := directionFilingPut(ft.s, roleFull, "en", "mac", "deleted-conv", "conv_lead_a"); res.Status != http.StatusNotFound || res.Code != "session_not_found" {
		t.Fatalf("deleted conversation resurrected via session.info: %d %q, want 404 session_not_found", res.Status, res.Code)
	}
	if len(ft.f.modelCalls()) != 0 || len(ft.f.sends) != 0 || len(ft.f.agentSent) != 0 {
		t.Fatalf("session.info fallback filing triggered unexpected model/send side effects")
	}
}

func TestDirectionFilingAliasedSession(t *testing.T) {
	e := directionFilingEnv(t, nil)
	pane := proto.Session{
		MachineID: "box",
		SessionID: "agy-ws1-p2",
		Agent:     "agy",
		Cwd:       "/work/app",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Title:     "Live pane",
	}
	pane.SetAliases([]string{"agy-conv-uuid-1"})
	healthPane := proto.Session{
		MachineID: "box",
		SessionID: "agy-ws2-p1",
		Agent:     "agy",
		Cwd:       "/home/u/.persona/health/work",
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
		Title:     "Private pane",
	}
	healthPane.SetAliases([]string{"agy-conv-health-1"})
	e.f.setSessions("box", pane, healthPane)

	// Filing by alias succeeds and reads back the live pane's state and title (not not_listed).
	filed := directionFilingPut(e.s, roleExtension, "en", "box", "agy-conv-uuid-1", "conv_lead_a")
	if filed.Status != http.StatusOK || directionValue(filed.Direction) != "conv_lead_a" || !filed.Changed {
		t.Fatalf("file aliased session: %+v", filed)
	}
	read := directionMustRead(t, e.s, roleExtension, "conv_lead_a")
	got := directionFindSession(t, read.Sessions, "agy-conv-uuid-1")
	if got.State != proto.StateWorking || got.Title != "Live pane" {
		t.Fatalf("aliased session read-back = %+v, want state=working title=Live pane", got)
	}

	// Extension cannot file or remove an aliased session running in a protected space.
	if res := directionFilingPut(e.s, roleExtension, "en", "box", "agy-conv-health-1", "conv_lead_a"); res.Status != http.StatusNotFound || res.Code != "session_not_found" {
		t.Fatalf("extension file aliased health session: %d %q, want 404 session_not_found", res.Status, res.Code)
	}
	if res := directionFilingPutBody(e.s, roleExtension, "en", "box", "agy-conv-health-1", `{"direction":null}`); res.Status != http.StatusNotFound || res.Code != "session_not_found" {
		t.Fatalf("extension remove aliased health session: %d %q, want 404 session_not_found", res.Status, res.Code)
	}

	// When the live pane joins an open supervised task under its canonical pane ID, both filing and read honor rule 1.
	e.task("Pane task", func(todo *Todo) {
		todo.DirectionID = "conv_lead_b"
		todo.Supervision = &Supervision{Supervisor: "conv_lead_b"}
		todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "agy-ws1-p2"}}
	})
	if res := directionFilingPut(e.s, roleFull, "en", "box", "agy-conv-uuid-1", "conv_lead_b"); res.Status != http.StatusConflict || res.Code != "direction_supervised_task" {
		t.Fatalf("file aliased supervised pane: %d %q, want 409 direction_supervised_task", res.Status, res.Code)
	}
	readAfterTask := directionMustRead(t, e.s, roleFull, "conv_lead_a")
	if slices.Contains(directionSessionIDs(readAfterTask.Sessions), "agy-conv-uuid-1") {
		t.Fatalf("aliased supervised pane stayed placed in direction: %+v", readAfterTask.Sessions)
	}
}
