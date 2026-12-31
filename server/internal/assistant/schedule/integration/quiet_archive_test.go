// quiet_archive_test drives quiet-run archiving through the real assistant
// Service and its durable settings, without a node, hub connection or database.
package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	testMachine = "server"
	testSession = "fresh-run"
	testTask    = "rt_fresh"
)

type quietStore struct {
	*platformtest.MemStore
	mu        sync.Mutex
	human     map[[2]string]time.Time
	failHuman bool
}

func newQuietStore() *quietStore {
	return &quietStore{MemStore: new(platformtest.MemStore), human: map[[2]string]time.Time{}}
}

func (s *quietStore) LastUserMessageAt(_ context.Context, machine, session string) (time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failHuman {
		return time.Time{}, false, errHumanUnavailable
	}
	at := s.human[[2]string{machine, session}]
	return at, !at.IsZero(), nil
}

var errHumanUnavailable = &quietStoreError{"human message store unavailable"}

type quietStoreError struct{ text string }

func (e *quietStoreError) Error() string { return e.text }

type quietHub struct {
	mu       sync.Mutex
	sessions map[string][]proto.Session
}

type quietDevices struct {
	platformtest.FakeDevices
	hub *quietHub
}

func (d *quietDevices) List() []devices.Summary {
	return []devices.Summary{{ID: testMachine, Name: testMachine, Home: "/test-home", Online: true, Reachable: true}}
}

func (d *quietDevices) Summary(id string) (devices.Summary, bool) {
	for _, row := range d.List() {
		if row.ID == id {
			return row, true
		}
	}
	return devices.Summary{}, false
}

func (d *quietDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	var out []proto.Session
	for i := range d.hub.sessions[id] {
		row := d.hub.sessions[id][i]
		if keep(&row) {
			out = append(out, row)
		}
	}
	return out, true
}

func (d *quietDevices) Session(id, session string) (proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	for _, row := range d.hub.sessions[id] {
		if row.SessionID == session {
			return row, true
		}
	}
	return proto.Session{}, false
}

func (h *quietHub) Hello(context.Context) (assistantwire.Hello, error) {
	var hello assistantwire.Hello
	hello.Assistant.MachineID = testMachine
	return hello, nil
}
func (h *quietHub) DeviceCall(_ context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p.Method == assistantwire.DeviceDevicesList && p.Device == assistant.DeviceAll {
		return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: testMachine, Name: testMachine, Online: true, Reachable: true}}, "complete": true})
	}
	list := h.sessions[p.Device]
	switch p.Method {
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": list})
	case assistant.DeviceSessionGet:
		var params struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &params)
		for _, row := range list {
			if row.SessionID == params.SessionID {
				return json.Marshal(map[string]any{"session": row, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	default:
		return json.RawMessage(`{"ok":true}`), nil
	}
}
func (*quietHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*quietHub) AppCall(context.Context, assistantwire.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{"ok":true}`), nil
}
func (*quietHub) NotifyRequest(context.Context, assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{}, nil
}
func (*quietHub) Broadcast(context.Context, assistantwire.Broadcast) {}
func (*quietHub) Snapshot(context.Context, assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	return assistantwire.SnapshotResult{}, nil
}
func (*quietHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*quietHub) Tell(string, any) error                                   { return nil }

func (h *quietHub) set(row proto.Session) {
	h.mu.Lock()
	h.sessions[testMachine] = []proto.Session{row}
	h.mu.Unlock()
}

type fixture struct {
	svc   *assistant.Service
	hub   *quietHub
	store *quietStore
	task  schedule.Task
}

func newFixtureWith(t *testing.T, store *quietStore, row proto.Session, beforeInit func(*quietStore, *proto.Session)) *fixture {
	t.Helper()
	if err := store.PutSetting(context.Background(), "assistant", map[string]any{
		"main": "main-chat", "machine_id": testMachine,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(context.Background(), "assistant.origins", map[string]any{
		testSession: map[string]any{"machine_id": testMachine, "origin": "task", "ref": testTask, "by": "start"},
	}); err != nil {
		t.Fatal(err)
	}
	if beforeInit != nil {
		beforeInit(store, &row)
	}
	hub := &quietHub{sessions: map[string][]proto.Session{testMachine: {row}}}
	svc := assistant.New(assistant.Options{
		Hub: hub, Devices: &quietDevices{hub: hub}, Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
	})
	t.Cleanup(svc.Close)
	task := schedule.Task{ID: testTask, Title: "CI", Prompt: "Check CI", Repeat: schedule.RepeatInterval,
		EveryMinutes: 30, Enabled: true, FreshEachRun: true, QuietOK: true,
		RunMachineID: testMachine, RunSessionID: testSession}
	if err := store.PutSetting(context.Background(), schedule.TasksKey, []schedule.Task{task}); err != nil {
		t.Fatal(err)
	}
	// Construct the real scheduler and register its routes.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/tasks", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("initialize schedule: %d %s", rec.Code, rec.Body.String())
	}
	return &fixture{svc: svc, hub: hub, store: store, task: task}
}

func newFixture(t *testing.T, store *quietStore, row proto.Session) *fixture {
	return newFixtureWith(t, store, row, nil)
}

func quietRow() proto.Session {
	return proto.Session{
		SessionID: testSession, MachineID: testMachine, Assistant: true,
		Cwd:    "/test-home/.persona/assistant",
		Status: proto.StatusDone, State: proto.StateIdle, Rev: 7,
		UpdatedAt: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC),
	}
}

func (f *fixture) recordRun(t *testing.T, task schedule.Task, run schedule.ScheduleRun) schedule.ScheduleRun {
	t.Helper()
	sc := f.schedule(t)
	run.ID = sc.RecordRun(run)
	return run
}

func (f *fixture) quietRun() schedule.ScheduleRun {
	return schedule.ScheduleRun{ID: "run_1", RefID: testTask, Title: "CI", Status: schedule.RunOK,
		MachineID: testMachine, SessionID: testSession, Conversation: "new"}
}

func (f *fixture) schedule(t *testing.T) *schedule.Component {
	t.Helper()
	return f.svc.ScheduleComponent()
}

func (f *fixture) archived(t *testing.T) bool {
	t.Helper()
	var rows map[string]struct{}
	_, err := f.store.Setting(context.Background(), "assistant.archived", &rows)
	if err != nil {
		t.Fatal(err)
	}
	_, ok := rows[testSession]
	return ok
}

func (f *fixture) visible(t *testing.T) bool {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant?view=full", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	f.svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot: %d %s", rec.Code, rec.Body.String())
	}
	var snap struct {
		Conversations []proto.Session `json:"conversations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	for _, row := range snap.Conversations {
		if row.SessionID == testSession {
			return true
		}
	}
	return false
}

func TestQuietArchiveSafetyAndReopenIntegration(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*quietStore, *proto.Session)
	}{
		{"pinned", func(st *quietStore, _ *proto.Session) {
			_ = st.PutSetting(context.Background(), "assistant", map[string]any{
				"main": "main-chat", "machine_id": testMachine,
				"pinned_conversations": []map[string]any{{"conversation_id": testSession, "machine_id": testMachine}},
			})
		}},
		{"leader", func(st *quietStore, _ *proto.Session) {
			_ = st.PutSetting(context.Background(), "assistant", map[string]any{
				"main": "main-chat", "machine_id": testMachine, "leaders": []string{testSession},
			})
		}},
		{"main", func(st *quietStore, _ *proto.Session) {
			_ = st.PutSetting(context.Background(), "assistant", map[string]any{"main": testSession})
		}},
		{"background", func(st *quietStore, _ *proto.Session) {
			_ = st.PutSetting(context.Background(), "assistant", map[string]any{
				"main": "main-chat", "background_supervisor": testSession,
			})
		}},
		{"human older than presence", func(st *quietStore, _ *proto.Session) {
			st.human[[2]string{testMachine, testSession}] = time.Now().Add(-24 * time.Hour)
		}},
		{"human store unknown", func(st *quietStore, _ *proto.Session) { st.failHuman = true }},
		{"revision drift", func(_ *quietStore, row *proto.Session) { row.Rev++ }},
		{"unknown origin", func(st *quietStore, _ *proto.Session) {
			_ = st.PutSetting(context.Background(), "assistant.origins", map[string]any{})
		}},
		{"user origin", func(st *quietStore, _ *proto.Session) {
			_ = st.PutSetting(context.Background(), "assistant.origins", map[string]any{
				testSession: map[string]any{"machine_id": testMachine, "origin": "user", "by": "start"},
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := quietRow()
			st := newQuietStore()
			f := newFixtureWith(t, st, row, tc.edit)
			run := f.recordRun(t, f.task, f.quietRun())
			changed, err := f.schedule(t).SettleVerifiedQuietRun(run, f.task, "All clear", testMachine, quietRow())
			if err != nil || changed || f.archived(t) {
				t.Fatalf("unsafe archive: changed=%v err=%v archived=%v", changed, err, f.archived(t))
			}
		})
	}
}

func TestReportAndWaitingSessionsRemainVisible(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*proto.Session)
	}{
		{"needs you", func(row *proto.Session) { row.State = proto.StateNeedsYou }},
		{"pending card", func(row *proto.Session) { row.PendingInteractions = 1 }},
		{"awaits reply", func(row *proto.Session) { row.AwaitsReply = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := quietRow()
			tc.edit(&row)
			st := newQuietStore()
			f := newFixture(t, st, row)
			run := f.recordRun(t, f.task, f.quietRun())
			changed, err := f.schedule(t).SettleVerifiedQuietRun(run, f.task, "All clear", testMachine, row)
			if err != nil || changed || f.archived(t) {
				t.Fatalf("waiting/report session archived: changed=%v err=%v", changed, err)
			}
		})
	}
}

func TestFreshQuietRunArchivesSurvivesTrimRestartAndReopens(t *testing.T) {
	row := quietRow()
	st := newQuietStore()
	f := newFixture(t, st, row)
	run := f.recordRun(t, f.task, f.quietRun())
	changed, err := f.schedule(t).SettleVerifiedQuietRun(run, f.task, "All clear", testMachine, row)
	if err != nil || !changed || !f.archived(t) {
		t.Fatalf("quiet settlement: changed=%v err=%v archived=%v", changed, err, f.archived(t))
	}
	if f.visible(t) {
		t.Fatal("archived quiet conversation still visible in unarchived snapshot")
	}

	runs := make([]schedule.ScheduleRun, schedule.MaxRuns+10)
	for i := range runs {
		runs[i] = schedule.ScheduleRun{ID: "old_run", RefID: testTask, SessionID: "old", Status: schedule.RunOK}
	}
	if err := st.PutSetting(context.Background(), schedule.RunsKey, runs); err != nil {
		t.Fatal(err)
	}
	restarted := newFixture(t, st, row)
	if !restarted.archived(t) || restarted.visible(t) {
		t.Fatal("archive did not survive run-history trim and service restart")
	}

	restarted.svc.UserSpoke(context.Background(), assistant.SessionRef{MachineID: testMachine, SessionID: testSession})
	if restarted.archived(t) {
		t.Fatal("user message did not reopen archived conversation")
	}
	if !restarted.visible(t) {
		t.Fatal("reopened conversation absent from unarchived snapshot")
	}
}
