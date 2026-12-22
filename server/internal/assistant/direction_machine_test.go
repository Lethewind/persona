//go:build !assistant_shard || assistant_todo

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// twoComputerEnv is directionEnv on a fresh store whose assistant spans the hub (server) and an online workstation
// (box), with the sessions named known to the hub.
func twoComputerEnv(t *testing.T, known ...string) *todoEventEnv {
	e := directionEnv(t, &memStore{})
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	e.f.hello.Assistant.Machines = []string{"server", "box"}
	e.f.devices = []Device{{ID: "server", Name: "Hub", Online: true, Reachable: true}, {ID: "box", Name: "Workstation", Online: true, Reachable: true}}
	for _, id := range known {
		e.f.known[id] = true
	}
	return e
}

func TestLeaderListAllowsNonHubManagerComputerAndRejectsGuests(t *testing.T) {
	e := twoComputerEnv(t, "lead-box", "guest-box")
	ctx := t.Context()

	e.f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	e.f.setSessions("box",
		proto.Session{SessionID: "lead-box", MachineID: "box", Assistant: true, Status: proto.StatusIdle, Title: "Build Lead"},
		proto.Session{SessionID: "agent-box", MachineID: "box", Assistant: false, Agent: "claude", Status: proto.StatusIdle},
		proto.Session{SessionID: "meeting-box", MachineID: "box", Assistant: true, Origin: OriginMeeting, Status: proto.StatusIdle},
	)
	setSettings(t, e.s, func(v *Settings) {
		v.Main = "conv1"
		v.BackgroundSupervisor = "bg1"
		v.BackgroundSupervisorMachineID = "server"
	})

	cfg := e.s.settings(ctx)
	list, err := e.s.leaderList(ctx, cfg, []string{"lead-box"})
	if err != nil {
		t.Fatalf("leaderList rejected non-hub assistant conversation: %v", err)
	}
	if !slices.Equal(list, []string{"lead-box"}) {
		t.Fatalf("leaderList = %q, want [lead-box]", list)
	}

	// Non-assistant sessions, main, background supervisor, and meeting/guest sessions must be rejected.
	for _, bad := range []string{"agent-box", "conv1", "bg1", "meeting-box", "missing-id"} {
		if _, err := e.s.leaderList(ctx, cfg, []string{bad}); err == nil {
			t.Errorf("leaderList accepted %q, want error", bad)
		}
	}

	// Promote via makeDirection and verify persisted MachineID and GET /api/v1/assistant/leaders.
	view, err := e.s.makeDirection(ctx, "lead-box", "", "", "Build Direction")
	if err != nil {
		t.Fatalf("makeDirection on non-hub conversation: %v", err)
	}
	if view.ID != "lead-box" {
		t.Fatalf("makeDirection view = %+v", view)
	}
	d := e.s.directionOf("lead-box")
	if d == nil || d.MachineID != "box" {
		t.Fatalf("direction record = %+v, want MachineID=box", d)
	}

	// Verify backfill on directionsSync when an existing record has empty MachineID.
	e.s.directions.mu.Lock()
	e.s.directions.m["lead-box"].MachineID = ""
	e.s.directions.mu.Unlock()
	e.s.directionsSync(ctx)
	if d := e.s.directionOf("lead-box"); d == nil || d.MachineID != "box" {
		t.Fatalf("backfilled direction record = %+v, want MachineID=box", d)
	}

	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/leaders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant/leaders: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Leaders []leaderView `json:"leaders"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Leaders) != 1 || out.Leaders[0].ID != "lead-box" || out.Leaders[0].MachineID != "box" || out.Leaders[0].External {
		t.Fatalf("leaders response = %+v", out.Leaders)
	}
}

func TestAssistantViewAndConversationsListIncludeNonHubLeader(t *testing.T) {
	e := twoComputerEnv(t, "conv1", "lead-box-12345")
	ctx := t.Context()

	e.f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
	)
	e.f.setSessions("box",
		proto.Session{SessionID: "lead-box-12345", MachineID: "box", Assistant: true, Status: proto.StatusIdle, Title: "Box Lead", LastText: "All checks green"},
		proto.Session{SessionID: "agent-only", MachineID: "box", Assistant: false, Agent: "claude", Status: proto.StatusIdle},
	)
	setSettings(t, e.s, func(v *Settings) {
		v.Main = "conv1"
		v.Leaders = []string{"lead-box-12345"}
	})
	e.s.directionsSync(ctx)

	// 1. GET /api/v1/assistant includes both hub and non-hub leader conversations.
	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant: %d %s", rec.Code, rec.Body)
	}
	var view assistantView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	var gotIDs []string
	var leadMachine string
	for _, c := range view.Conversations {
		gotIDs = append(gotIDs, c.SessionID)
		if c.SessionID == "lead-box-12345" {
			leadMachine = c.MachineID
		}
	}
	if !slices.Contains(gotIDs, "conv1") || !slices.Contains(gotIDs, "lead-box-12345") || slices.Contains(gotIDs, "agent-only") {
		t.Fatalf("GET /api/v1/assistant conversations = %q", gotIDs)
	}
	if leadMachine != "box" {
		t.Fatalf("non-hub leader machine_id = %q, want box", leadMachine)
	}

	// 2. ownConversations includes the non-hub leader conversation.
	own, mainID, err := e.s.ownConversations(ctx, false)
	if err != nil {
		t.Fatalf("ownConversations: %v", err)
	}
	if mainID != "conv1" || !slices.ContainsFunc(own, func(c proto.Session) bool { return c.SessionID == "lead-box-12345" && c.MachineID == "box" }) {
		t.Fatalf("ownConversations = %+v", own)
	}

	// 3. conversations_list, conversation_read, and conversation_send reach the non-hub leader.
	listed, err := e.s.toolConversationsList(ctx, "conv1", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("conversations_list: %v", err)
	}
	if !strings.Contains(listed, "lead-box-12345") {
		t.Fatalf("conversations_list missing non-hub leader: %s", listed)
	}

	e.f.answerNode(DeviceSessionItems, func(machine string, _ json.RawMessage) (any, error) {
		if machine != "box" {
			t.Errorf("conversation_read targeted machine %q, want box", machine)
		}
		return map[string]any{"items": []proto.Item{{Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "Status from box"}}}, nil
	})
	readOut, err := e.s.toolConversationRead(ctx, "conv1", json.RawMessage(`{"id":"lead-box-12345"}`))
	if err != nil || !strings.Contains(readOut, "Status from box") || strings.Contains(readOut, `"segments"`) {
		t.Fatalf("conversation_read = %q, %v", readOut, err)
	}
	if got, err := e.s.toolConversationRead(ctx, "conv1", json.RawMessage(`{"id":"lead-box-12345","include_segments":false,"segment":"","query":""}`)); err != nil || got != readOut {
		t.Fatalf("explicit defaults changed the read: %q, %v", got, err)
	}

	sendOut, err := e.s.toolConversationSend(ctx, "conv1", json.RawMessage(`{"id":"lead-box-12345","text":"Check the release status"}`))
	if err != nil {
		t.Fatalf("conversation_send: %v", err)
	}
	if !strings.Contains(sendOut, "lead-box-12345") {
		t.Fatalf("conversation_send = %s", sendOut)
	}
	e.f.mu.Lock()
	var sentToBox bool
	for _, call := range e.f.calls {
		if call.Method == DeviceAssistantSend && call.Device == "box" {
			var p struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(call.Params, &p) == nil && p.SessionID == "lead-box-12345" {
				sentToBox = true
			}
		}
	}
	e.f.mu.Unlock()
	if !sentToBox {
		t.Fatal("conversation_send did not send DeviceAssistantSend to machine box")
	}
}

func TestDirectionMachineAndConversationMachineOnlineAndOffline(t *testing.T) {
	st := &memStore{}
	e := directionEnv(t, st)
	ctx := t.Context()

	e.f.mu.Lock()
	e.f.hello.Assistant.Machines = []string{"server", "box", "alt-main"}
	e.f.devices = []Device{
		{ID: "server", Name: "Hub", Online: true, Reachable: true},
		{ID: "box", Name: "Workstation", Online: true, Reachable: true},
		{ID: "alt-main", Name: "Alt", Online: true, Reachable: true},
	}
	e.f.mu.Unlock()
	e.f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true})
	e.f.setSessions("box", proto.Session{SessionID: "lead-box", MachineID: "box", Assistant: true})

	setSettings(t, e.s, func(v *Settings) {
		v.Main = "conv1"
		v.MainMachineID = "alt-main"
		v.BackgroundSupervisor = "bg1"
		v.BackgroundSupervisorMachineID = "server"
		v.Leaders = []string{"lead-box"}
	})
	e.s.directionsSync(ctx)

	cfg := e.s.settings(ctx)
	if got := e.s.directionMachine(ctx, cfg, "conv1"); got != "alt-main" {
		t.Fatalf("main directionMachine = %q, want alt-main", got)
	}
	if got := e.s.directionMachine(ctx, cfg, "bg1"); got != "server" {
		t.Fatalf("bg directionMachine = %q, want server", got)
	}
	if got := e.s.directionMachine(ctx, cfg, "lead-box"); got != "box" {
		t.Fatalf("online lead directionMachine = %q, want box", got)
	}
	if got := e.s.conversationMachine(ctx, "lead-box", ""); got != "box" {
		t.Fatalf("online lead conversationMachine = %q, want box", got)
	}

	// Simulate box going offline / no longer listing lead-box: persisted direction.MachineID still resolves it.
	e.f.setSessions("box")
	if got := e.s.directionMachine(ctx, cfg, "lead-box"); got != "box" {
		t.Fatalf("offline lead directionMachine = %q, want box", got)
	}
	if got := e.s.conversationMachine(ctx, "lead-box", ""); got != "box" {
		t.Fatalf("offline lead conversationMachine = %q, want box", got)
	}
}

func TestNonHubLeaderSupervisionDigestAskRoutePlanAndFallback(t *testing.T) {
	s, f := newQuietService(t)
	ctx := t.Context()

	f.mu.Lock()
	f.hello.Assistant.Machines = []string{"server", "box"}
	f.devices = []Device{
		{ID: "server", Name: "Hub", Online: true, Reachable: true},
		{ID: "box", Name: "Workstation", Online: true, Reachable: true},
	}
	f.known["conv1"] = true
	f.known["lead-box"] = true
	f.judge = `{"verdict":"done","reason":"Tests pass"}`
	f.mu.Unlock()

	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	f.setSessions("box",
		proto.Session{SessionID: "lead-box", MachineID: "box", Assistant: true, Status: proto.StatusIdle, Title: "Box Lead"},
		proto.Session{SessionID: "lead-no-policy", MachineID: "box", Assistant: true, SourceKind: proto.SourceRuntime, Capabilities: &proto.SessionCapabilities{SupervisionPolicy: false}, Status: proto.StatusIdle},
	)
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv1"
		v.Leaders = []string{"lead-box", "lead-no-policy"}
	})
	s.directionsSync(ctx)

	// 1. planTaskSupervisor checks policy on box, refusing lead-no-policy while accepting lead-box.
	if _, err := s.planTaskSupervisor(ctx, "lead-no-policy", PlanTask{Title: "Work"}); err == nil {
		t.Fatal("planTaskSupervisor accepted a non-hub leader whose runtime lacks supervision policy")
	}
	sup, err := s.planTaskSupervisor(ctx, "lead-box", PlanTask{Title: "Work"})
	if err != nil || sup != "lead-box" {
		t.Fatalf("planTaskSupervisor(lead-box) = (%q, %v), want (lead-box, nil)", sup, err)
	}

	// 2. Plan a task from lead-box and verify supervision digest routes to machine "box" (not "server").
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "Fix layout", "prompt": "Fix the layout and add tests", "machine": "box", "cwd": "/code/app", "readonly": true,
		"why": "repo is on box", "done_when": []string{"tests pass"}, "expect_minutes": 30,
	}}})
	if _, err := s.toolTaskPlan(ctx, "lead-box", raw); err != nil {
		t.Fatalf("toolTaskPlan: %v", err)
	}
	waitFor(t, "linked agent", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)

	// 3. askLadder resolves home == "box" for a card raised by the task's agent.
	agentRef := todo.Agents[0]
	ladder, todoID, home, ok := s.askLadder(ctx, proto.Interaction{
		ID:        "ix_box_1",
		MachineID: agentRef.MachineID,
		SessionID: agentRef.SessionID,
		Kind:      proto.IxPermission,
		ToolName:  "Bash",
	})
	if !ok || todoID != todo.ID || !slices.Equal(ladder, []string{"lead-box"}) || home != "box" {
		t.Fatalf("askLadder = (ladder=%v todo=%q home=%q ok=%v), want ([lead-box], %q, box, true)", ladder, todoID, home, ok, todo.ID)
	}

	// 4. Supervision digest reaches lead-box on machine "box" (keep lead-box listed on box alongside agent s1).
	boxSessions := func(agentStatus, agentState, lastText string) {
		f.setSessions("box",
			proto.Session{SessionID: "lead-box", MachineID: "box", Assistant: true, Status: proto.StatusIdle, Title: "Box Lead"},
			proto.Session{SessionID: "lead-no-policy", MachineID: "box", Assistant: true, SourceKind: proto.SourceRuntime, Capabilities: &proto.SessionCapabilities{SupervisionPolicy: false}, Status: proto.StatusIdle},
			proto.Session{SessionID: agentRef.SessionID, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: agentStatus, State: agentState, LastText: lastText},
		)
	}
	boxSessions(proto.StatusWorking, proto.StateWorking, "")
	s.taskWorking(ctx, "box", agentRef.SessionID, startRow{})
	boxSessions(proto.StatusDone, proto.StateUnread, "Done, all tests pass")
	s.taskTurnEnded(ctx, "box", agentRef.SessionID)
	waitFor(t, "non-hub lead supervision", func() bool { return len(f.noticesTo("lead-box")) == 1 })
	f.mu.Lock()
	var deliveredToBox bool
	for _, call := range f.calls {
		if call.Method == DeviceAssistantSend && call.Device == "box" {
			var p struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(call.Params, &p) == nil && p.SessionID == "lead-box" {
				deliveredToBox = true
			}
		}
	}
	f.mu.Unlock()
	if !deliveredToBox {
		t.Fatal("supervision digest was not sent to lead-box on machine box")
	}

	// 5. machineFallbackConversations and isFailoverEligibleOffline resolve lead-box on box.
	pairs := s.machineFallbackConversations(ctx)
	if !slices.Contains(pairs, [2]string{"box", "lead-box"}) {
		t.Fatalf("machineFallbackConversations = %v, missing [box lead-box]", pairs)
	}
	if !s.isFailoverEligibleOffline(ctx, "box", "lead-box") {
		t.Fatal("isFailoverEligibleOffline(box, lead-box) = false, want true")
	}

	// 6. conversationTopicRequestMachine and conversationTopicPersistent resolve lead-box on box.
	if got := s.conversationTopicRequestMachine(ctx, "lead-box"); got != "box" {
		t.Fatalf("conversationTopicRequestMachine(lead-box) = %q, want box", got)
	}
	if !s.conversationTopicPersistent(ctx, s.settings(ctx), "box", "lead-box") {
		t.Fatal("conversationTopicPersistent(box, lead-box) = false, want true")
	}
}

type stubPlanSwitchStore struct {
	*memStore
	logicalSwitchStore
}

func (*stubPlanSwitchStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

func (*stubPlanSwitchStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	return nil, nil
}

func TestConversationsSwitchExplicitTargetMachinePlan(t *testing.T) {
	st := &stubPlanSwitchStore{memStore: &memStore{}}
	s, f := newQuietServiceOn(t, st)
	ctx := t.Context()

	f.mu.Lock()
	f.hello.Assistant.Machines = []string{"server", "box"}
	f.devices = []Device{
		{ID: "server", Name: "Hub", Online: true, Reachable: true},
		{ID: "box", Name: "Workstation", Online: true, Reachable: true},
	}
	f.known["lead-server"] = true
	f.known["lead-box"] = true
	f.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Agent: "claude", Launcher: "claude", Status: proto.StatusIdle, State: proto.StateIdle},
		proto.Session{SessionID: "lead-server", MachineID: "server", Assistant: true, Agent: "claude", Launcher: "claude", Status: proto.StatusIdle, State: proto.StateIdle},
	)
	f.setSessions("box",
		proto.Session{SessionID: "lead-box", MachineID: "box", Assistant: true, Agent: "claude", Launcher: "claude", Status: proto.StatusIdle, State: proto.StateIdle},
	)
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv1"
		v.Leaders = []string{"lead-server", "lead-box"}
	})
	s.directionsSync(ctx)

	// Validation rejects target_machine_id with restore_batch_id or batch_id.
	invalidRestore := convswitch.ConversationsSwitchArgs{RestoreBatchID: "b1", TargetMachine: "box"}
	if err := convswitch.ValidateArgs(&invalidRestore, false); err == nil {
		t.Fatal("validate accepted target_machine_id with restore_batch_id")
	}
	invalidStatus := convswitch.ConversationsSwitchArgs{BatchID: "b1", TargetMachine: "box"}
	if err := convswitch.ValidateArgs(&invalidStatus, true); err == nil {
		t.Fatal("validate accepted target_machine_id with batch_id")
	}

	// Explicit target_machine_id via HTTP preview plans a cross-machine switch from server -> box.
	preview := func(body string) convswitch.ConversationSwitchReport {
		t.Helper()
		code, raw := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversation-switches", "", body)
		return conversationSwitchTestDecode(t, code, raw)
	}
	report := preview(`{"conversation_ids":["lead-server"],"launcher":"claude","target_machine_id":"box","preview":true}`)
	if len(report.Items) != 1 || report.Items[0].Outcome != convswitch.Ready ||
		report.Items[0].Machine != "server" || report.Items[0].Before.Machine != "server" || report.Items[0].Target.Machine != "box" {
		t.Fatalf("explicit target report = %+v", report)
	}
	summaryArgs := convswitch.ConversationsSwitchArgs{ConversationIDs: []string{"lead-server"}, Launcher: "claude", TargetMachine: "box"}
	if summary := convswitch.SwitchSummary(report.Items, summaryArgs); !strings.Contains(summary, "→ box") {
		t.Fatalf("conversationSwitchSummary missing target machine: %s", summary)
	}

	// Omitted machine_id and target_machine_id resolves a non-hub leader on box and keeps it on box by default.
	sameReport := preview(`{"conversation_ids":["lead-box"],"launcher":"claude","preview":true}`)
	if len(sameReport.Items) != 1 || sameReport.Items[0].Outcome != convswitch.Ready ||
		sameReport.Items[0].Machine != "box" || sameReport.Items[0].Before.Machine != "box" || sameReport.Items[0].Target.Machine != "box" {
		t.Fatalf("non-hub default target report = %+v", sameReport)
	}
}

func TestOrdinarySideConversationOnNonHubComputer(t *testing.T) {
	e := twoComputerEnv(t, "conv1", "side-box-12345")
	ctx := t.Context()

	e.f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
	)
	e.f.setSessions("box",
		proto.Session{SessionID: "side-box-12345", MachineID: "box", Assistant: true, Status: proto.StatusIdle, Title: "Side Discussion", LastText: "Ready to review"},
		proto.Session{SessionID: "agent-only", MachineID: "box", Assistant: false, Agent: "claude", Status: proto.StatusIdle},
		proto.Session{SessionID: "health-box", MachineID: "box", Assistant: true, Space: "health", Status: proto.StatusIdle},
	)
	setSettings(t, e.s, func(v *Settings) {
		v.Main = "conv1"
		v.Leaders = nil // ordinary side conversation: not a leader
	})

	// GET /api/v1/assistant includes the non-hub ordinary side conversation (and excludes agents and other spaces).
	rec := httptest.NewRecorder()
	e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant: %d %s", rec.Code, rec.Body)
	}
	var view assistantView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	var foundSide bool
	for _, c := range view.Conversations {
		if c.SessionID == "side-box-12345" && c.MachineID == "box" {
			foundSide = true
		}
		if c.SessionID == "agent-only" || c.SessionID == "health-box" {
			t.Fatalf("GET /api/v1/assistant unexpectedly included %s", c.SessionID)
		}
	}
	if !foundSide {
		t.Fatalf("GET /api/v1/assistant missing ordinary non-hub side conversation: %+v", view.Conversations)
	}

	// ownConversations (extension reads) includes the ordinary non-hub side conversation.
	own, _, err := e.s.ownConversations(ctx, false)
	if err != nil {
		t.Fatalf("ownConversations: %v", err)
	}
	if !slices.ContainsFunc(own, func(c proto.Session) bool { return c.SessionID == "side-box-12345" && c.MachineID == "box" }) {
		t.Fatalf("ownConversations missing side-box-12345: %+v", own)
	}

	// conversations_list MCP tool includes the ordinary non-hub side conversation.
	listed, err := e.s.toolConversationsList(ctx, "conv1", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(listed, "side-box-12345") {
		t.Fatalf("conversations_list = %q, err=%v", listed, err)
	}

	// conversation_tags_set routes to box.
	if _, err := e.s.toolConversationTagsSet(ctx, "conv1", json.RawMessage(`{"id":"side-box-12345","tags":["review"]}`)); err != nil {
		t.Fatalf("conversation_tags_set: %v", err)
	}
	recs, ok := e.s.conversationTagsRecords()
	if !ok || recs["side-box-12345"] == nil || recs["side-box-12345"].MachineID != "box" {
		t.Fatalf("tag record = %+v (ok=%v), want MachineID=box", recs["side-box-12345"], ok)
	}

	// HTTP PUT /tags also resolves the non-hub machine.
	tagRec := httptest.NewRecorder()
	e.s.ServeHTTP(tagRec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant/conversations/side-box-12345/tags", bytes.NewBufferString(`{"tags":["design"]}`)))
	if tagRec.Code != http.StatusOK {
		t.Fatalf("PUT /tags: %d %s", tagRec.Code, tagRec.Body)
	}
	recs, _ = e.s.conversationTagsRecords()
	if recs["side-box-12345"] == nil || recs["side-box-12345"].MachineID != "box" {
		t.Fatalf("HTTP tag record = %+v, want MachineID=box", recs["side-box-12345"])
	}

	// liveSideSupervisor recognizes an ordinary side conversation on a non-hub computer.
	if !e.s.liveSideSupervisor(ctx, "side-box-12345") {
		t.Fatal("liveSideSupervisor returned false for active non-hub ordinary side conversation")
	}

	// conversation_send routes directly to box.
	e.f.mu.Lock()
	e.f.calls = nil
	e.f.mu.Unlock()
	if _, err := e.s.toolConversationSend(ctx, "conv1", json.RawMessage(`{"id":"side-box-12345","text":"Please check the diff"}`)); err != nil {
		t.Fatalf("conversation_send to non-hub side conversation: %v", err)
	}
	e.f.mu.Lock()
	var sentToBox bool
	for _, call := range e.f.calls {
		if call.Device == "box" && call.Method == DeviceAssistantSend {
			sentToBox = true
		}
	}
	e.f.mu.Unlock()
	if !sentToBox {
		t.Fatalf("expected assistant.send on box, calls=%+v", e.f.calls)
	}
}

func TestConversationNewExplicitMachine(t *testing.T) {
	e := twoComputerEnv(t, "conv1")
	ctx := t.Context()

	e.f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
	)
	e.f.setSessions("box")
	setSettings(t, e.s, func(v *Settings) {
		v.Main = "conv1"
	})

	// Unknown computer is refused before starting anything.
	if _, err := e.s.toolConversationNew(ctx, "conv1", json.RawMessage(`{"text":"Check build","machine_id":"missing-box"}`)); err == nil || !strings.Contains(err.Error(), `no machine "missing-box"`) {
		t.Fatalf("conversation_new with unknown machine err = %v", err)
	}

	// Explicit connected computer starts on that computer.
	e.f.mu.Lock()
	e.f.calls = nil
	e.f.mu.Unlock()
	if _, err := e.s.toolConversationNew(ctx, "conv1", json.RawMessage(`{"text":"Check build on workstation","machine_id":"box"}`)); err != nil {
		t.Fatalf("conversation_new on box: %v", err)
	}
	e.f.mu.Lock()
	var startedOnBox bool
	var startedOnServer bool
	for _, call := range e.f.calls {
		if call.Method == DeviceAssistantSend {
			switch call.Device {
			case "box":
				startedOnBox = true
			case "server":
				startedOnServer = true
			}
		}
	}
	e.f.mu.Unlock()
	if !startedOnBox || startedOnServer {
		t.Fatalf("expected conversation_new to start on box only (startedOnBox=%v, startedOnServer=%v)", startedOnBox, startedOnServer)
	}
}

func TestSideHandoverLivenessOnNonHubComputer(t *testing.T) {
	e := twoComputerEnv(t, "conv1", "side-box")
	ctx := t.Context()

	e.f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
	)
	e.f.setSessions("box",
		proto.Session{SessionID: "side-box", MachineID: "box", Assistant: true, Status: proto.StatusWorking, Title: "Remote Side"},
	)
	e.s.originSet(ctx, "box", "side-box", OriginUser, "", "")
	setSettings(t, e.s, func(v *Settings) {
		v.Main = "conv1"
		v.Leaders = nil
	})

	now := time.Now().UTC()
	reviewStart := now.Add(-sideReviewAfter - time.Minute)
	todo := Todo{
		ID:     "todo_remote_side",
		Title:  "Verify build on workstation",
		Origin: "side-box",
		Supervision: &Supervision{
			Supervisor:       "side-box",
			SupervisorSource: "explicit",
			State:            reviewPending,
			UpdatedAt:        reviewStart,
		},
	}
	e.s.todos.mu.Lock()
	e.s.todos.loaded = true
	if e.s.todos.todos == nil {
		e.s.todos.todos = map[string]*Todo{}
	}
	e.s.todos.todos[todo.ID] = &todo
	e.s.todos.mu.Unlock()

	// 1. Live working side conversation on box must NOT be treated as gone or away.
	e.s.handOverUnreviewed(ctx, now)
	if got, ok := e.s.todoNow(todo.ID); !ok || got.Supervision == nil || got.Supervision.Supervisor != "side-box" {
		t.Fatalf("working non-hub side conversation was falsely handed over: %+v", got.Supervision)
	}

	// 2. When box temporarily disconnects, persisted origin keeps side-box bound to box so handover holds safely.
	e.f.mu.Lock()
	e.f.devices = []Device{
		{ID: "server", Name: "Hub", Online: true, Reachable: true},
		{ID: "box", Name: "Workstation", Online: false, Reachable: false},
	}
	e.f.mu.Unlock()
	e.f.setSessions("box")
	e.s.handOverUnreviewed(ctx, now)
	if got, ok := e.s.todoNow(todo.ID); !ok || got.Supervision == nil || got.Supervision.Supervisor != "side-box" {
		t.Fatalf("offline non-hub side conversation was falsely handed over: %+v", got.Supervision)
	}

	// 3. When box is online and side-box is idle past sideReviewAfter, review hands over to main.
	e.f.mu.Lock()
	e.f.devices = []Device{
		{ID: "server", Name: "Hub", Online: true, Reachable: true},
		{ID: "box", Name: "Workstation", Online: true, Reachable: true},
	}
	e.f.mu.Unlock()
	e.f.setSessions("box",
		proto.Session{SessionID: "side-box", MachineID: "box", Assistant: true, Status: proto.StatusIdle, Title: "Remote Side"},
	)
	e.s.handOverUnreviewed(ctx, now)
	if got, ok := e.s.todoNow(todo.ID); !ok || got.Supervision == nil || got.Supervision.Supervisor != "conv1" {
		t.Fatalf("idle non-hub side conversation past review timeout should hand over to main, got %+v", got.Supervision)
	}
	// 4. When box is online and side-box is gone from box's ready assistant inventory, open tasks hand over to main.
	goneTodo := Todo{
		ID:     "todo_remote_side_gone",
		Title:  "Track gone side conversation",
		Origin: "side-box",
		Supervision: &Supervision{
			Supervisor:       "side-box",
			SupervisorSource: "explicit",
			UpdatedAt:        now,
		},
	}
	e.s.todos.mu.Lock()
	e.s.todos.todos[goneTodo.ID] = &goneTodo
	e.s.todos.mu.Unlock()
	e.f.setSessions("box",
		proto.Session{SessionID: "other-box", MachineID: "box", Assistant: true, Status: proto.StatusIdle, Title: "Other"},
	)
	e.s.handOverUnreviewed(ctx, now)
	e.s.handOverUnreviewed(ctx, now.Add(superviseTick)) // two passes (#33509)
	if got, ok := e.s.todoNow(goneTodo.ID); !ok || got.Supervision == nil || got.Supervision.Supervisor != "conv1" {
		t.Fatalf("gone non-hub side conversation should hand over to main after two passes, got %+v", got.Supervision)
	}
}
