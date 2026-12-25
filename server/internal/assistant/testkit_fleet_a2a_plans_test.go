package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/sessionreview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// memA2AStore embeds memStore and adds an in-memory a2aStore implementation so A2A
// subagent launch, visibility decoupling, and restart-persistence tests always execute
// under `go test -race` even when PERSONA_TEST_DATABASE_URL is not configured.
type memA2AStore struct {
	memStore
	mu            sync.Mutex
	rows          map[string]db.A2ARow
	launchQueries int
	onReady       func(ctx context.Context) // runs first in each A2AReady (nil: none)
}

func newMemA2AStore() *memA2AStore {
	return &memA2AStore{rows: map[string]db.A2ARow{}}
}

func (m *memA2AStore) A2ACreate(_ context.Context, r db.A2ARow) (*db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, old := range m.rows {
		if old.Owner == r.Owner && old.Request == r.Request {
			cp := old
			return &cp, nil
		}
	}
	if r.Created.IsZero() {
		r.Created = time.Now().UTC()
	}
	if r.State == a2aSubmitted {
		for _, old := range m.rows {
			if old.TargetMachine == r.TargetMachine && old.TargetSession == r.TargetSession && !relaypriority.A2ATerminal(old.State) {
				r.State = a2aQueued
				break
			}
		}
	}
	r.Revision = 1
	m.rows[r.ID] = r
	cp := r
	return &cp, nil
}

func (m *memA2AStore) A2ARequest(_ context.Context, owner, request string) (*db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.Owner == owner && r.Request == request {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *memA2AStore) A2AGet(_ context.Context, id string) (*db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok {
		return nil, nil
	}
	cp := r
	return &cp, nil
}

func (m *memA2AStore) A2AList(_ context.Context, owner, machine, session, contextID, state, _ string, participant bool, _ *time.Time, limit int) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.A2ARow
	for _, r := range m.rows {
		ownerMatch := r.Owner == owner && (participant || machine == "" || (r.TargetMachine == machine && r.TargetSession == session))
		targetMatch := participant && r.TargetMachine == machine && r.TargetSession == session
		if !ownerMatch && !targetMatch {
			continue
		}
		if contextID != "" && r.Context != contextID {
			continue
		}
		if state != "" && r.State != state && !(state == a2aSubmitted && r.State == a2aQueued) {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *memA2AStore) A2ACount(ctx context.Context, owner, machine, session, contextID, state string, after *time.Time) (int, error) {
	rows, err := m.A2AList(ctx, owner, machine, session, contextID, state, "", false, after, 0)
	return len(rows), err
}

func (m *memA2AStore) A2AUpdate(_ context.Context, r *db.A2ARow, _ time.Time, _ *time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, ok := m.rows[r.ID]
	if !ok || old.Revision != r.Revision {
		return false, nil
	}
	r.Revision++
	m.rows[r.ID] = *r
	return true, nil
}

func (m *memA2AStore) A2AClaim(_ context.Context, limit int) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.A2ARow
	for _, r := range m.rows {
		if !relaypriority.A2ATerminal(r.State) && r.State != a2aQueued {
			out = append(out, r)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *memA2AStore) A2AReady(ctx context.Context, _, _ string) error {
	if m.onReady != nil {
		m.onReady(ctx)
	}
	return nil
}

func (m *memA2AStore) A2ADispatches(_ context.Context, owner, machine, session string, since time.Time) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.A2ARow
	for _, r := range m.rows {
		var body a2aBody
		if json.Unmarshal(r.Body, &body) != nil || body.Launch == nil {
			continue
		}
		isTarget := r.TargetMachine == machine && r.TargetSession == session
		if r.Owner != owner && !isTarget {
			continue
		}
		if isTarget || !r.Created.Before(since) || !relaypriority.A2ATerminal(r.State) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memA2AStore) A2ALaunchesForTargets(_ context.Context, machine string, sessions []string) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.launchQueries++
	want := make(map[string]bool, len(sessions))
	for _, sid := range sessions {
		want[sid] = true
	}
	var out []db.A2ARow
	for _, r := range m.rows {
		if r.TargetMachine != machine || !want[r.TargetSession] || r.SourceSession == "" {
			continue
		}
		var body a2aBody
		if json.Unmarshal(r.Body, &body) != nil || body.Launch == nil {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func memA2AFixture(t *testing.T) (*Service, *a2aTestHub, *memA2AStore, a2aCaller, a2aRef) {
	t.Helper()
	st := newMemA2AStore()
	f := newFakeHub()
	h := &a2aTestHub{fakeHub: f}
	f.hello.Agents.A2A = assistantwire.A2AConfig{} // default scope: Machines == nil, Launch == nil
	f.hello.Agents.Dispatch.Enabled = nil          // dispatch switch off by default
	from, peer := a2aRef{"mac", "caller-0001"}, a2aRef{"box", "runtime.peer-0001"}
	f.sessions[from.Machine] = []proto.Session{{SessionID: from.Session, Status: proto.StatusWorking, Agent: "claude", PermissionMode: "acceptEdits"}}
	f.sessions[peer.Machine] = []proto.Session{{SessionID: peer.Session, Status: proto.StatusIdle, Agent: "pi",
		SourceKind: "runtime", Capabilities: &proto.SessionCapabilities{Send: true, Read: true}}}
	s := New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
	s.models().AllowAllDiscovered(true)
	return s, h, st, a2aSessionCaller(from), peer
}

// a2aTestHub notes each session.a2a.send in sends and answers it sendResp (nil: {}) and sendErr; the first blockOn
// sends close entered and wait for release (or their call's end) first. With info set it answers node.info from it,
// noting the device in infoCalls: infoErr fails the call, and infoWait holds it until the call ends.
type a2aTestHub struct {
	*fakeHub
	sends            []DeviceCall
	sendResp         json.RawMessage
	sendErr          error
	wakes            chan DeviceCall
	blockOn          int
	entered, release chan struct{}
	releaseOnce      sync.Once
	info             map[string]proto.NodeInfo
	infoErr          error
	infoWait         bool
	infoCalls        []string
}

// unblock releases a send blockOn holds, once.
func (h *a2aTestHub) unblock() {
	if h.release != nil {
		h.releaseOnce.Do(func() { close(h.release) })
	}
}

func (h *a2aTestHub) DeviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	if call.Method == "node.info" && h.info != nil {
		h.mu.Lock()
		h.infoCalls = append(h.infoCalls, call.Device)
		wait, err, info := h.infoWait, h.infoErr, h.info[call.Device]
		h.mu.Unlock()
		if wait {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(info)
	}
	if call.Method == "session.a2a.send" {
		h.mu.Lock()
		block := h.blockOn > 0
		if block {
			h.blockOn--
		}
		entered, release := h.entered, h.release
		h.mu.Unlock()
		if block {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		h.mu.Lock()
		h.sends = append(h.sends, call)
		resp, sendErr := h.sendResp, h.sendErr
		h.mu.Unlock()
		if resp == nil {
			resp = json.RawMessage(`{}`)
		}
		return resp, sendErr
	}
	if call.Method == "session.a2a.wake" && h.wakes != nil {
		h.wakes <- call
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		return json.Marshal(map[string]any{"session": proto.Session{SessionID: p.SessionID}})
	}
	return h.fakeHub.DeviceCall(ctx, call)
}

func (h *a2aTestHub) sentCalls() []DeviceCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]DeviceCall, len(h.sends))
	copy(out, h.sends)
	return out
}

func (h *a2aTestHub) nodeInfoCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.infoCalls))
	copy(out, h.infoCalls)
	return out
}

// closeTestService has one idle Claude agent open in a pane on "mac" (the node's list) whose node takes session.retire.
func closeTestService(t *testing.T, edit func(*proto.Session)) (*fleetTest, proto.Session) {
	t.Helper()
	ft := newFleetTest(t)
	ft.f.mu.Lock()
	ft.f.sessions["mac"] = nil // the fake hub reaches mac's node
	ft.f.mu.Unlock()
	row := proto.Session{MachineID: "mac", SessionID: "open-claude", Agent: "claude", Title: "open", PaneID: "w1:p1",
		Status: proto.StatusIdle, State: proto.StateIdle, StartedByPersona: true, UpdatedAt: time.Now().Add(-time.Hour).UTC()}
	if edit != nil {
		edit(&row)
	}
	ft.d.setSessions("mac", []proto.Session{row})
	return ft, row
}

func retiredOf(ft *fleetTest) []string {
	ft.f.mu.Lock()
	defer ft.f.mu.Unlock()
	return append([]string(nil), ft.f.retired...)
}

func archivedIDs(t *testing.T, s *Service) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, row := range archiveRows(t, s) {
		out[row.SessionID] = true
	}
	return out
}

// answerArchiveCard answers the next card on the phone (allow or decline) and returns it; fails when none comes.
func answerArchiveCard(t *testing.T, s *Service, allow bool, shown chan<- proto.Interaction) {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) { // sleep-ok: poll interval of a deadline loop; moved unchanged from agent_archive_tools_test.go (#22546)
		if qs := s.pendingQuestions(); len(qs) == 1 {
			raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
			if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: qs[0].ID, Answer: raw}); err != nil {
				t.Error(err)
			}
			shown <- qs[0]
			return
		}
	}
	t.Error("no card on the phone")
	close(shown)
}

func archiveRequest(s *Service, mid, sid, role string, archived bool) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.SetPathValue("sid", sid)
	r.Header.Set(RoleHeader, role)
	s.setAgentSessionArchive(w, r, mid, archived)
	return w
}

func archiveRows(t *testing.T, s *Service) []proto.Session {
	t.Helper()
	w := httptest.NewRecorder()
	s.listArchivedSessions(w, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/archived", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("archives: %d %s", w.Code, w.Body)
	}
	var body struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Sessions
}

func setAgentLanguage(f *fakeHub, locale string) {
	f.mu.Lock()
	f.hello.Locale = locale
	f.mu.Unlock()
}

var _ = devicewire.AssistantModeActor

func namingReply(w http.ResponseWriter, text string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "stop_reason": "end_turn", "usage": map[string]int{"input_tokens": 100, "output_tokens": 10}})
}

func stoppedWithCause(sid string, cause proto.StopCause) proto.Session {
	c := stoppedBoxAgent(sid)
	c.Capabilities.StopCause = cause
	return c
}

// stoppedBoxAgent is agent sid of box as a node after #4754 lists it once it stopped: read-only, its terminal kept.
func stoppedBoxAgent(sid string) proto.Session {
	c := boxAgent(sid)
	c.Status, c.State = proto.StatusOffline, ""
	c.Capabilities, c.ReadOnlyReason = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}, "stopped"
	return c
}

// resumingNode has box's node answer session.start as a resume does: the same session, running again.
func resumingNode(f *fakeHub) {
	f.answerNode(DeviceSessionStart, func(_ string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		id, _ := p["resume_session_id"].(string)
		return map[string]any{"session": proto.Session{SessionID: id, Agent: "claude", Status: proto.StatusIdle}}, nil
	})
}

// startCalls are the session.start params the nodes were asked for. A resume's or a task's own route id and source
// (#26538) are left out unless routes is set.
func startCalls(f *fakeHub, routes ...bool) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, c := range f.calls {
		if c.Method != DeviceSessionStart {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(c.Params, &p)
		if len(routes) == 0 {
			delete(p, "model_source")
		}
		if id, _ := p["client_msg_id"].(string); len(routes) == 0 && (strings.HasPrefix(id, "agent-resume:") || strings.HasPrefix(id, "task-start:") || strings.HasPrefix(id, "asend_")) {
			// Routing ids (agent-resume:/task-start:) and the random per-call agent_send fallback
			// (#26924) are not part of the exact start-param contract under assertion.
			delete(p, "client_msg_id")
		}
		if src, ok := p["message_source"].(map[string]any); len(routes) == 0 && (p["message_source"] == nil || ok && src["title"] == nil) {
			delete(p, "message_source")
		}
		out = append(out, p)
	}
	return out
}

// releaseBoxLink marks sid's link on todo released and drops it from the active index, the in-memory effect of
// releaseStoppedAgents after the agent stopped.
func releaseBoxLink(t *testing.T, s *Service, todoID, sid string) {
	t.Helper()
	at := time.Now().UTC()
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	todo, ok := s.todos.todos[todoID]
	if !ok {
		t.Fatalf("no todo %s", todoID)
	}
	found := false
	for i := range todo.Agents {
		if todo.Agents[i].MachineID == "box" && todo.Agents[i].SessionID == sid {
			todo.Agents[i].ReleasedAt = &at
			found = true
		}
	}
	if !found {
		t.Fatalf("todo %s has no agent box/%s", todoID, sid)
	}
	delete(s.todos.activeBySession, [2]string{"box", sid})
}

// planMemStore is memStore with the task plans and the feed, in memory.
type planMemStore struct {
	*memStore
	pmu   sync.Mutex
	plans map[string]db.TaskPlanRow
	feed  []db.FeedRow
	onPut func(key string, v any) // sees each PutSetting before memStore writes it (nil: none)
	// onTaskPlan runs first in each TaskPlan, and onTaskPlansByID in each TaskPlansByID, which fails with its error
	// (nil: none).
	onTaskPlan      func(ctx context.Context)
	onTaskPlansByID func(ctx context.Context, ids []string) error
}

func (m *planMemStore) PutSetting(ctx context.Context, key string, v any) error {
	if m.onPut != nil {
		m.onPut(key, v)
	}
	return m.memStore.PutSetting(ctx, key, v)
}

func (m *planMemStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	m.plans[p.ID] = p
	return nil
}
func (m *planMemStore) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	if m.onTaskPlan != nil {
		m.onTaskPlan(ctx)
	}
	m.pmu.Lock()
	defer m.pmu.Unlock()
	p, ok := m.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	return &p, nil
}
func (m *planMemStore) TaskPlans(_ context.Context, conversation string) (out []db.TaskPlanRow, _ error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	for _, p := range m.plans {
		if p.Conversation == conversation {
			out = append(out, p)
		}
	}
	return out, nil
}
func memPlansByID(plans map[string]db.TaskPlanRow, ids []string) (out []db.TaskPlanRow) {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if p, ok := plans[id]; ok && !seen[id] {
			seen[id], p.Tasks = true, slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out
}
func memPlanSliceByID(plans []db.TaskPlanRow, ids []string) (out []db.TaskPlanRow) {
	seen := make(map[string]bool, len(ids))
	for _, p := range plans {
		if !seen[p.ID] && slices.Contains(ids, p.ID) {
			seen[p.ID], p.Tasks = true, slices.Clone(p.Tasks)
			out = append(out, p)
		}
	}
	return out
}
func (m *planMemStore) TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	if m.onTaskPlansByID != nil {
		if err := m.onTaskPlansByID(ctx, ids); err != nil {
			return nil, err
		}
	}
	m.pmu.Lock()
	defer m.pmu.Unlock()
	return memPlansByID(m.plans, ids), nil
}
func (m *planMemStore) StartedTaskPlansForTodo(ctx context.Context, todoID string) ([]db.TaskPlanRow, error) {
	return m.StartedTaskPlansForTodos(ctx, []string{todoID})
}
func (m *planMemStore) StartedTaskPlansForTodos(_ context.Context, todoIDs []string) (out []db.TaskPlanRow, err error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	for _, row := range m.plans {
		if plan := planFromRow(row); plan.State == planStarted && slices.ContainsFunc(plan.Tasks, func(task PlanTask) bool { return slices.Contains(todoIDs, task.TodoID) }) {
			out = append(out, row)
		}
	}
	return
}

func (m *planMemStore) TaskPlansMadeSince(_ context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range m.plans {
		if p.CreatedAt.Before(since) || p.State != planStarted && p.State != planDismissed {
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b db.TaskPlanRow) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (m *planMemStore) AppendFeed(_ context.Context, r db.FeedRow) error {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	m.feed = append(m.feed, r)
	return nil
}

func (m *planMemStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	for i := len(m.feed) - 1; i >= 0; i-- {
		if m.feed[i].ID == id {
			r := m.feed[i]
			return &r, nil
		}
	}
	return nil, nil
}

func (m *planMemStore) Feed(_ context.Context, conversation string, since time.Time, limit int) ([]db.FeedRow, error) {
	m.pmu.Lock()
	defer m.pmu.Unlock()
	var out []db.FeedRow
	for _, r := range m.feed {
		if r.Conversation == conversation && r.At.After(since) && (limit <= 0 || len(out) < limit) {
			out = append(out, r)
		}
	}
	return out, nil
}

// secretary is an agent the main conversation did not hand out (a long-lived one the user opened), working on no todo.
func secretary(f *fakeHub) {
	f.setSessions("box", proto.Session{SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude", Title: "秘书",
		Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()})
}

// taskCardWake is the wake on task todoID's card in conversation conv ("" without one, or without a body).
func taskCardWake(s *Service, conv, todoID string) string {
	items, _, _ := s.feed(context.Background(), conv, time.Time{})
	for _, it := range items {
		if it.Kind != feedTask || it.Ref != todoID {
			continue
		}
		var body taskCardBody
		if len(it.Body) > 0 && json.Unmarshal(it.Body, &body) != nil {
			return "unreadable"
		}
		return body.Wake
	}
	return ""
}

// sendArgs are agent_send's arguments to agent sid of box, with task as raw JSON ("": left out).
func sendArgs(sid, text, task string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"machine": "box", "session_id": sid, "text": text})
	if task == "" {
		return b
	}
	return json.RawMessage(strings.TrimSuffix(string(b), "}") + `,"task":` + task + `}`)
}

// boxAgent is an idle agent sid on box, its title its id.
func boxAgent(sid string) proto.Session {
	return proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/" + sid, Agent: "claude", Title: sid, Status: proto.StatusIdle,
		State: proto.StateIdle, UpdatedAt: time.Now()}
}

// onBoxTask puts agent sid of box on a new todo of origin ("": the user's own), supervised by origin when doneWhen is
// given, closed when closed.
func onBoxTask(t *testing.T, s *Service, sid, origin string, closed bool, doneWhen ...string) Todo {
	t.Helper()
	ctx := t.Context()
	todo, err := s.createTodo(ctx, "Task of "+sid, "notes of "+sid, origin, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(doneWhen) > 0 {
		s.superviseTodo(ctx, todo.ID, origin, doneWhen, 30)
	}
	if err := s.linkTodoAgent(ctx, todo.ID, "box", sid, todo.Title, "/code/"+sid, "claude"); err != nil {
		t.Fatal(err)
	}
	if closed {
		if err := s.failTodo(ctx, todo.ID, "test"); err != nil {
			t.Fatal(err)
		}
	}
	return todo
}

// speedTier11141 adds speed through JSON, as the settings and MCP callers do. Keeping the construction on the wire
// shape lets the acceptance test compile on a hub whose ModelTier does not have the field yet.
func speedTier11141(t *testing.T, tier models.ModelTier, speed string) models.ModelTier {
	t.Helper()
	raw, err := json.Marshal(tier)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if speed != "" {
		fields["speed"] = speed
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &tier); err != nil {
		t.Fatal(err)
	}
	return tier
}

func speedTask11141(t *testing.T, task PlanTask, speed string) PlanTask {
	t.Helper()
	raw, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if speed != "" {
		fields["speed"] = speed
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &task); err != nil {
		t.Fatal(err)
	}
	return task
}

func speedField11141(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	speed, _ := fields["speed"].(string)
	return speed
}

func newSpeedAgentService11141(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := healthHub()
	f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}, {Name: "claude", Agent: "claude"}, {Name: "agy", Agent: "agy"}}
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })
	return s, f
}

type speedToolOutcome11141 struct {
	result             proto.ToolResult
	card               *proto.Interaction
	startsBeforeAnswer int
}

// runSpeedTool11141 answers a card if the call makes one, but also returns a call refused before a card. It never
// leaves a watcher behind waiting for a card that a correct refusal did not create.
func runSpeedTool11141(t *testing.T, s *Service, f *fakeHub, call ToolCall, allow bool) speedToolOutcome11141 {
	t.Helper()
	call.Arguments = json.RawMessage(strings.TrimSpace(string(call.Arguments)))
	result := make(chan proto.ToolResult, 1)
	go func() { result <- s.Tool(context.Background(), call) }()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		if questions := s.pendingQuestions(); len(questions) == 1 {
			q := questions[0]
			out := speedToolOutcome11141{card: &q, startsBeforeAnswer: len(startsOf(f))}
			raw, err := json.Marshal(proto.Resolution{Allow: &allow})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
			select {
			case out.result = <-result:
				return out
			case <-timeout.C:
				t.Fatal("tool did not return after its card was answered")
			}
		}
		select {
		case res := <-result:
			return speedToolOutcome11141{result: res}
		case <-tick.C:
		case <-timeout.C:
			t.Fatal("tool neither returned nor showed its approval card")
		}
	}
}

// startedHostFixture is memA2AFixture (an Agent on mac, A2A on its default scope) with Agent dispatch on, answers in
// English and the starts answered with the session id the launch reserved. Every computer lists launchers.
func startedHostFixture(t *testing.T, launchers []proto.Launcher) (*Service, *a2aTestHub, *memA2AStore, a2aCaller) {
	t.Helper()
	s, h, st, parent, _ := memA2AFixture(t)
	h.fakeModel(t)
	on := true
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hello.Locale = string(i18n.En)
	h.hello.Agents.Dispatch.Enabled = &on
	h.launcherList = launchers
	h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
		if id, _ := args["session_id"].(string); id != "" {
			row.SessionID = id
		}
		return nil
	}
	return s, h, st, parent
}

// startedCall is the Agent's call of one of its tools.
func startedCall(ctx context.Context, s *Service, parent a2aCaller, tool, args string) proto.ToolResult {
	return s.mcpCall(ctx, parent.Ref.Machine, parent.Ref.Session, tool, json.RawMessage(args), false)
}

// switchDevs says whether the manager's computers are old: unless they are, their nodes announced
// launcher_switch_now.
type switchDevs struct{ old bool }

// switchRig is a manager with the computer "mac" whose agents s1… a test lists; the node's session.modes and
// session.send go to the fake hub (f.calls), answered by f.nodes.
func switchRig(t *testing.T) (*fleetTest, *switchDevs) {
	t.Helper()
	return switchRigOn(t, nil)
}

// switchRigOn is switchRig with st as its database (nil: none).
func switchRigOn(t *testing.T, st Store) (*fleetTest, *switchDevs) {
	t.Helper()
	f := newFakeHub()
	f.sessions["mac"] = nil
	sw, d := &switchDevs{}, overDevs(newFleetDevs())
	d.nodeAnnounced = func(id, capability string) bool {
		return !sw.old && (capability == nodeproto.LauncherSwitchNow || capability == nodeproto.LauncherSwitchIdle) && d.Has(id)
	}
	d.add("mac", "Mac")
	opts := Options{Hub: f, Logf: testLogf(t), Devices: d}
	if st != nil {
		opts.Store = func() Store { return st }
	}
	s := New(opts)
	return &fleetTest{t: t, s: s, d: d.fleetDevs, f: f}, sw
}

// nodeCalls are the session.modes and session.send calls the node got, in order.
func nodeCalls(f *fakeHub) []DeviceCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []DeviceCall
	for _, c := range f.calls {
		if c.Method == DeviceSessionModes || c.Method == DeviceSessionSend || c.Method == DeviceSessionSwitch {
			out = append(out, c)
		}
	}
	return out
}

func switchTool(ft *fleetTest, args map[string]any) (string, error) {
	raw, _ := json.Marshal(args)
	return ft.s.runTool(context.Background(), "server", "conv1", "agent_switch", raw)
}

// cardAwaited: card id's waiter is done announcing it (its route, the relay and lists that publishes) and waits on it.
func cardAwaited(s *Service, id string) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id] // await makes resolved once the announcement is done (awaitOnce)
	return p != nil && p.resolved != nil
}

func waitAgentTabNaming(t *testing.T, s *Service) {
	t.Helper()
	done := make(chan struct{})
	go func() { s.agentNaming().NamingPasses().Wait(); close(done) }()
	recvWithin(t, done, 5*time.Second, "background tab naming did not finish")
}

// agentTasksOn turns assistant.agent_tasks on.
func agentTasksOn(t *testing.T, s *Service) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.AgentTasks = ptr(true) })
}

func closeOnEnd(t *testing.T, s *Service, on bool) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.CloseEndedTerminals = &on })
}

// retireCalls are the node calls that stop or close an agent, each with what it asked.
func retireCalls(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.Method != deviceSessionStop && c.Method != nodeproto.StopIfIdle && c.Method != deviceSessionRetire && c.Method != "session.close" {
			continue
		}
		var a map[string]any
		_ = json.Unmarshal(c.Params, &a)
		out = append(out, c.Method+" "+closeArgs(a))
	}
	return out
}

func closeArgs(a map[string]any) string {
	var parts []string
	for _, k := range []string{"retire", "close_terminal", "after_exit", "stop_cause"} {
		if v, ok := a[k]; ok {
			parts = append(parts, k+"="+strings.Trim(strings.ReplaceAll(closeArgString(v), `"`, ""), " "))
		}
	}
	return strings.Join(parts, ",")
}

func closeArgString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func transferArgs(machine, sid, supervisor string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"machine": machine, "session_id": sid, "supervisor": supervisor})
	return raw
}

func assertNoAgentControlCalls(t *testing.T, f *fakeHub, callsBefore int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls[callsBefore:] {
		if slices.Contains([]string{"session.send", "session.start", "session.interrupt", "session.close", "session.resume"}, c.Method) {
			t.Fatalf("transfer controlled the Agent: %s", c.Method)
		}
	}
}

const askReply = "改了重试的逻辑，先到这。"

// askService has the triage and the status question on, and a turn on box that edited a file and ended with reply.
func askService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	s, f := workService(t)
	s.work.switches = &TriageSwitches{Enabled: true, CloseoutAsk: true}
	f.triage = `{"phase":"","line":""}` // unsure
	workedTurn(f, askReply)
	return s, f
}

// workedTurn makes the fake's latest turn one that edited a file and ended with reply.
func workedTurn(f *fakeHub, reply string) {
	f.setItems(proto.Item{Kind: proto.KindText, Role: "user", Text: "把重试改成退避"},
		proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Edit"},
		proto.Item{Kind: proto.KindText, Role: "assistant", Text: reply})
}

// justStopped is stopped with a turn that ended ago before now (a status question is not sent for an old turn).
func justStopped(id, last string, ago time.Duration) proto.Session {
	c := stopped(id, last)
	c.UpdatedAt = time.Now().Add(-ago).UTC().Truncate(time.Second)
	c.StartedByPersona = true // only an agent Persona started is asked
	return c
}

func askTick(s *Service) { s.workTick(context.Background(), time.Now().Add(time.Second)) }

// closeoutOn turns the triage and its closeout switch on.
func closeoutOn(t *testing.T, s *Service) {
	t.Helper()
	if err := s.putTriageSwitches(context.Background(), TriageSwitches{Enabled: true, Closeout: true}); err != nil {
		t.Fatal(err)
	}
}

// An explicit review belongs to an existing source Agent. The fake node already
// knows how to provide its real diff, a disposable snapshot and reviewer replies.
const (
	sessionReviewMachine  = "mac"
	sessionReviewSource   = "source"
	sessionReviewSourceWD = "/code/app"
	sessionReviewPrefix   = sessionreview.ReviewIDPrefix // the review cards' ids start with it
)

type sessionReviewFixture struct {
	ft      *fleetTest
	node    *reviewNode
	handler http.Handler
}

func sessionReviewSourceSession(agent string) proto.Session {
	return proto.Session{SessionID: sessionReviewSource, MachineID: sessionReviewMachine, Cwd: sessionReviewSourceWD,
		Agent: agent, Launcher: agent, Status: proto.StatusIdle, Title: "Fix login"}
}

func newSessionReviewFixture(t *testing.T) *sessionReviewFixture {
	t.Helper()
	return newSessionReviewFixtureOn(t, newFleetMem())
}

func newSessionReviewFixtureOn(t *testing.T, st Store) *sessionReviewFixture {
	t.Helper()
	ft := newFleetTestOn(t, st)
	switch mem := st.(type) {
	case *fleetMem:
		ft.st = mem
	case *restoreMem:
		ft.st = mem.fleetMem
	}
	ft.f.mu.Lock()
	ft.f.hello.Locale = "en"
	ft.f.mu.Unlock()
	n := &reviewNode{change: reviewChangeOf()}
	withReviewNode(ft.f, n)
	ft.f.nodes[DeviceSessionSendOnce] = func(_ string, raw json.RawMessage) (any, error) {
		if ft.f.failSend != nil {
			return nil, ft.f.failSend
		}
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		ft.f.agentSent = append(ft.f.agentSent, params)
		return map[string]any{}, nil
	}
	fx := &sessionReviewFixture{ft: ft, node: n, handler: ft.s.fleetHandler(ft.s)}
	fx.setSource(sessionReviewSourceSession("claude"))
	ft.f.setItems(
		proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "ask-1",
			Text: "Fix the login crash without changing the session API."},
		proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "SOURCE_AGENT_REASONING: I anchored on the layout cache."},
		proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, ClientMsgID: "ask-2",
			Text: "Also add a regression test for landscape."},
		proto.Item{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "SOURCE_AGENT_FINAL: everything is fixed and all tests pass."},
		proto.Item{Seq: 5, Role: "user", Kind: proto.KindText, Text: "INJECTED_NOT_A_USER_ASK",
			Injected: &proto.Injected{Kind: proto.InjectedFollowup}},
		proto.Item{Seq: 6, Role: "user", Kind: proto.KindText, From: "other-agent", Text: "OTHER_AGENT_MESSAGE"},
	)
	return fx
}

func (fx *sessionReviewFixture) setSource(sess proto.Session) {
	fx.ft.d.setSessions(sessionReviewMachine, []proto.Session{sess})
	fx.ft.f.setSessions(sessionReviewMachine, sess)
}

func (fx *sessionReviewFixture) post(t *testing.T, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var encoded bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&encoded).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, path, &encoded)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	fx.handler.ServeHTTP(w, req)
	return w
}

func (fx *sessionReviewFixture) requestReview(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return fx.post(t, "/api/v1/sessions/"+sessionReviewMachine+"/"+sessionReviewSource+"/review", nil)
}

// start chooses the review explicitly and waits for its fresh reviewer. The
// source session was already present; every session.start here is a reviewer.
func (fx *sessionReviewFixture) start(t *testing.T) (map[string]any, string) {
	t.Helper()
	before := len(startsOf(fx.ft.f))
	w := fx.requestReview(t)
	if w.Code < 200 || w.Code >= 300 {
		t.Fatalf("start review: status %d: %s", w.Code, w.Body)
	}
	waitFor(t, "the explicit session reviewer", func() bool { return len(startsOf(fx.ft.f)) == before+1 })
	starts := startsOf(fx.ft.f)
	reviewer := fmt.Sprintf("s%d", fx.ft.f.agentCount())
	return starts[len(starts)-1], reviewer
}

func sessionReviewCards(s *Service) []proto.Interaction {
	var out []proto.Interaction
	for _, ix := range s.pendingInteractions() {
		if ix.MachineID == sessionReviewMachine && ix.SessionID == sessionReviewSource {
			out = append(out, ix)
		}
	}
	return out
}

func sessionReviewOneCard(t *testing.T, s *Service) proto.Interaction {
	t.Helper()
	cards := sessionReviewCards(s)
	if len(cards) != 1 {
		t.Fatalf("source review cards = %+v, want exactly one", cards)
	}
	return cards[0]
}

// finish delivers the reviewer turn end through the same manager entry point as a node turn end, then waits for this
// result (not an older pending result) and for that turn end to finish: it stops the reviewer after the card is up.
func (fx *sessionReviewFixture) finish(t *testing.T, reviewer, raw, displayed string) proto.Interaction {
	t.Helper()
	fx.node.answer(fx.ft.f, reviewer, raw)
	fx.ft.s.TurnEnded(context.Background(), assistantwire.SessionRef{MachineID: sessionReviewMachine, SessionID: reviewer})
	waitFor(t, "the finished session-review card", func() bool {
		for _, ix := range sessionReviewCards(fx.ft.s) {
			if strings.Contains(ix.ReviewReport, displayed) {
				return fx.ft.s.sessionReviewComp().TakingCountForTest() == 0 // sessionReviewTurnEnded took this run before its card
			}
		}
		return false
	})
	return sessionReviewOneCard(t, fx.ft.s)
}

func (fx *sessionReviewFixture) resolve(t *testing.T, ix proto.Interaction, resolution proto.Resolution) *httptest.ResponseRecorder {
	t.Helper()
	return fx.post(t, "/api/v1/interactions/"+url.PathEscape(ix.ID)+"/resolve", resolution)
}

func batchSwitch(ft *fleetTest, args map[string]any) (string, error) {
	raw, _ := json.Marshal(args)
	return ft.s.runTool(context.Background(), "server", "conv1", "agents_switch", raw)
}

// agentRow is a running Claude Code agent s on mac, on launcher, in status.
func agentRow(id, launcher, status string) proto.Session {
	state := proto.StateIdle
	if status == proto.StatusWorking {
		state = proto.StateWorking
	}
	return proto.Session{SessionID: id, MachineID: "mac", Cwd: "/code/" + id, Agent: "claude", Launcher: launcher, Status: status,
		State: state, UpdatedAt: time.Now()}
}

func waitFleetOrder(t *testing.T, s *Service) {
	t.Helper()
	done := make(chan struct{})
	s.inOrder(func() { close(done) })
	recvWithin(t, done, 5*time.Second, "fleet event queue did not drain")
}

func autoContinueTextForTest(text string) string {
	return prompts.MessageSourceText(text, &proto.MessageSource{Kind: "auto-continue"})
}

func requireAutoContinueSource(t *testing.T, params map[string]any) {
	t.Helper()
	source, _ := params["message_source"].(map[string]any)
	if source["kind"] != "auto-continue" {
		t.Fatalf("message_source = %v, want kind auto-continue", params["message_source"])
	}
}

// restoredTodoCIStore keeps the completed todo and its agent separately from
// work-state writes, as the production database does across a restart.
type restoredTodoCIStore struct {
	failingDeferredWorkStore
	todoStore
	doneAt     time.Time
	reopenedAt *time.Time
	failTodo   atomic.Bool // flipped while settle timers read todos
}

func (s *restoredTodoCIStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	if s.failTodo.Load() {
		return nil, errors.New("todo database unavailable")
	}
	if s.doneAt.IsZero() {
		return nil, nil
	}
	row := db.TodoRow{ID: "done", DoneAt: &s.doneAt, ReopenedAt: s.reopenedAt}
	if s.reopenedAt != nil {
		row.DoneAt = nil
	}
	return []db.TodoRow{row}, nil
}

func (*restoredTodoCIStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (*restoredTodoCIStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return []db.TodoAgentRow{{TodoID: "done", MachineID: "box", SessionID: "ci"}}, nil
}

func (*restoredTodoCIStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, nil
}

func (*restoredTodoCIStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, nil
}

type failingDeferredWorkStore struct {
	workMemStore
	fail bool
	held func() // runs first in each PutSessionWork (nil: none)
}

func (s *failingDeferredWorkStore) PutSessionWork(ctx context.Context, w db.SessionWork) error {
	if s.held != nil {
		s.held()
	}
	if s.fail {
		return errors.New("database unavailable")
	}
	return s.workMemStore.PutSessionWork(ctx, w)
}

func workEventsOf(s *Service, kind string) []map[string]any { return availEvents(s, kind) }

const (
	recoveryFirstError = "API Error: 529 Overloaded"
	recoveryNewError   = "API Error: 503 Service Unavailable"
)

// retryDecisionFixture reaches the real exhausted-retry decision after one automatic continuation. The work tick uses
// a due timestamp; no test waits for backoff.
func retryDecisionFixture(t *testing.T, st *workMemStore) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	f.hello.Agents.Triage.MaxRetries = 1
	s := newServiceOn(t, f, st)
	if err := s.putTriageSwitches(context.Background(), TriageSwitches{Enabled: true, Decide: true, Wake: true, AutoContinue: true}); err != nil {
		t.Fatal(err)
	}
	failed := apiErrorTurn("s1", recoveryFirstError)
	failed.UpdatedAt = time.Now().UTC().Add(-2 * time.Minute)
	f.setSessions("box", failed)
	triage(t, s, "s1")
	s.workTick(context.Background(), time.Now().Add(16*time.Second))
	retryFailureAt(t, s, f, recoveryFirstError, time.Now().UTC().Add(-time.Minute))
	// Simulate a retry-decision card persisted by a previous version. New
	// transient failures never create one, but its recovery lifecycle remains supported.
	e := entryOf(t, s, "s1")
	e.WakeAt, e.Work.WakeAt = nil, time.Time{}
	e.Work.On = proto.WaitUser
	e.Work.Questions = []proto.Question{{Question: recoveryFirstError, Options: []proto.QuestionOption{{Label: answerRetry}, {Label: answerSkip}}}}
	e.InteractionID = s.openCard("box", failed, e.Work)
	e.Work.InteractionID = wireids.InteractionID(e.InteractionID)
	s.putWork(context.Background(), e)
	cards := s.workCards()
	if len(cards) != 1 || cards[0].ToolName != workCardTool || !strings.Contains(cards[0].Questions[0].Question, recoveryFirstError) {
		t.Fatalf("setup: retry decision %+v", cards)
	}
	return s, f
}

func retryFailureAt(t *testing.T, s *Service, f *fakeHub, text string, at time.Time) {
	t.Helper()
	s.workStarted(context.Background(), "box", "s1", time.Now())
	failed := apiErrorTurn("s1", text)
	failed.UpdatedAt = at
	f.setSessions("box", failed)
	triage(t, s, "s1")
}

// workStarted is workStartedObserved for a turn that just began.
func (s *Service) workStarted(ctx context.Context, machine, sid string, now time.Time) {
	s.workStartedObserved(ctx, machine, sid, now, true)
}

// The unit tests read the snapshot right after a change.
func init() { workPublishDelay = 0 }

func workService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.sessions["box"] = nil
	s := newTestService(t, f)
	s.work.switches = &TriageSwitches{Enabled: true, AutoContinue: true, Wake: true, Decide: true}
	return s, f
}

var turnEnd = time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

// stopped is a session as the hub lists it once its turn ended unseen.
func stopped(id, last string) proto.Session {
	return proto.Session{SessionID: id, Title: "修登录", Cwd: "/code/app", Status: proto.StatusDone, State: proto.StateUnread,
		UpdatedAt: turnEnd, LastText: last}
}

// apiErrorTurn is stopped with the model API error its turn ended in (the hub's turn_error).
func apiErrorTurn(id, errText string) proto.Session {
	c := stopped(id, errText)
	c.TurnError = errText
	return c
}

func entryOf(t *testing.T, s *Service, sid string) db.SessionWork {
	t.Helper()
	e, ok := s.workEntry([2]string{"box", sid})
	if !ok {
		t.Fatalf("no work entry for %s", sid)
	}
	return e
}

// triage triages sid's turn on box as the hub lists it now.
func triage(t *testing.T, s *Service, sid string) {
	t.Helper()
	ctx := context.Background()
	v := s.newWorkView(ctx)
	c, ok := v.session("box", sid)
	if !ok {
		t.Fatalf("no session %s", sid)
	}
	s.triageTurn(ctx, v, "box", c)
}

// sentToAgents are the session.send the manager made, as "session: text".
func (f *fakeHub) sentToAgents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.agentSent {
		out = append(out, p["session_id"].(string)+": "+agentWords(p))
	}
	return out
}

// answerCard is the user's answer to card id (manager.action).
func answerCard(t *testing.T, s *Service, id string, r proto.Resolution) {
	t.Helper()
	raw, _ := json.Marshal(r)
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: id, Answer: raw}); err != nil {
		t.Fatal(err)
	}
}

// serveAs is an app's request as the hub relays it, from a device with role ("" a full one).
func serveAs(s *Service, role, method, path, body string) *httptest.ResponseRecorder {
	r := asApp(httptest.NewRequest(method, path, strings.NewReader(body)))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func serve(s *Service, method, path, body string) *httptest.ResponseRecorder {
	return serveAs(s, "", method, path, body)
}

func reportOf(t *testing.T, s *Service, sid string) (proto.WorkState, bool) {
	t.Helper()
	r := s.workReport(context.Background())
	if r == nil {
		t.Fatal("no report")
	}
	for _, w := range r.Sessions {
		if w.SessionID == sid {
			return w.Work, true
		}
	}
	return proto.WorkState{}, false
}
