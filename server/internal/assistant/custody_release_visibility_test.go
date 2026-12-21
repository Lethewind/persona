//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Custody ancestors, space lead, and main execute stop (working or waiting for permission), close, and force_close
// without prompting the user; callers outside the custody chain confirm close and force_close with a card explaining
// that this is not an Agent they dispatched.
func TestCustodyReleaseStopCloseAndForceClose(t *testing.T) {
	ctx := context.Background()

	t.Run("space conversation stops a permission-blocked subagent in one call without a card", func(t *testing.T) {
		ft, row := closeTestService(t, func(s *proto.Session) {
			s.SessionID = "sub-blocked-01"
			s.Cwd = "/tmp/research"
			s.Status = proto.StatusBlocked
			s.State = proto.StateNeedsYou
			s.PendingInteractions = 1
			s.IsSubagent = true
		})
		ft.d.add("server", "Server")
		ft.d.setSessions("server", []proto.Session{
			{MachineID: "server", SessionID: "main-conv", Assistant: true, Status: proto.StatusIdle},
			{MachineID: "server", SessionID: "space-conv", Assistant: true, Space: "qa-notes", Status: proto.StatusIdle},
		})
		setSettings(t, ft.s, func(v *Settings) { v.MachineID, v.Main = "server", "main-conv" })
		ft.s.recordSubagentLink("mac", row.SessionID, "server", "space-conv", proto.SubagentOriginA2A)

		var resolved proto.Resolution
		ix := proto.Interaction{ID: "ix_sub_perm", MachineID: "mac", SessionID: row.SessionID, Kind: proto.IxPermission, ExpiresAt: time.Now().Add(time.Hour)}
		putPending(ft.s, &pending{ix: ix, local: func(_ context.Context, r proto.Resolution) error {
			resolved = r
			return nil
		}})
		ft.d.mu.Lock()
		ft.d.machines["mac"].call = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.interrupt" {
				return map[string]any{"settled": true}, nil
			}
			return map[string]any{}, nil
		}
		ft.d.mu.Unlock()

		res, err := runJSON(t, ft.s, "space-conv", "agent_interrupt", map[string]any{"machine": "mac", "session_id": row.SessionID})
		if err != nil {
			t.Fatalf("stop blocked subagent: %v", err)
		}
		if !strings.Contains(res, "Stopped") {
			t.Fatalf("stop result = %q, want Stopped", res)
		}
		if resolved.Allow == nil || *resolved.Allow {
			t.Fatalf("pending permission card was not rejected: %+v", resolved)
		}
		if len(ft.s.pendingQuestions()) != 0 {
			t.Fatalf("stopping own blocked subagent raised unexpected phone card: %+v", ft.s.pendingQuestions())
		}
	})

	t.Run("space conversation, as its node lists it, holds the agent its task_plan started elsewhere", func(t *testing.T) {
		ft, row := closeTestService(t, func(s *proto.Session) { s.SessionID, s.Cwd = "sub-plan-0001", "/tmp/elsewhere" })
		ft.d.add("server", "Server")
		ft.d.setSessions("server", []proto.Session{
			{MachineID: "server", SessionID: "main-conv", Assistant: true, Status: proto.StatusIdle},
			{MachineID: "server", SessionID: "space-conv", Cwd: "/home/u/.persona/tracks/qa-notes", Status: proto.StatusIdle},
		})
		setSettings(t, ft.s, func(v *Settings) { v.MachineID, v.Main = "server", "main-conv" })
		if !ft.s.listedAssistant("server", "space-conv") || ft.s.custodyParentKind(ctx, "server", "space-conv") != db.CustodyParentConversation {
			t.Fatal("a space conversation its node lists by directory alone is not read as a conversation")
		}
		task, err := ft.s.createTodo(ctx, "Inspect", "", "space-conv", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := ft.s.superviseTodo(ctx, task.ID, "space-conv", []string{"done"}, 30); err != nil {
			t.Fatal(err)
		}
		if err := ft.s.linkTodoAgent(ctx, task.ID, "mac", row.SessionID, "Inspect", row.Cwd, "claude"); err != nil {
			t.Fatal(err)
		}
		if !ft.s.custodyIsDescendant(ctx, "server", "space-conv", "mac", row.SessionID) {
			t.Fatal("the agent a space conversation's task started is not its custody descendant")
		}
		for _, action := range []custody.Action{custody.ActionInterrupt(), custody.ActionClose(), custody.ActionRead(), custody.ActionSend()} {
			if !ft.s.custodyAuthorize(ctx, "server", "space-conv", "mac", row.SessionID, "", action).Allows() {
				t.Fatalf("space-conv may not act on the agent its task started (action %v)", action)
			}
		}
		if list, err := runJSON(t, ft.s, "space-conv", "agents_list", map[string]any{"state": "all"}); err != nil || !strings.Contains(list, row.SessionID) {
			t.Fatalf("space-conv agents_list misses the agent its task started: %q (%v)", list, err)
		}
	})

	t.Run("space conversation closes 6 finished subagents with zero cards", func(t *testing.T) {
		ft, _ := closeTestService(t, nil)
		ft.d.add("server", "Server")
		ft.d.setSessions("server", []proto.Session{
			{MachineID: "server", SessionID: "main-conv", Assistant: true, Status: proto.StatusIdle},
			{MachineID: "server", SessionID: "space-conv", Assistant: true, Space: "qa-notes", Status: proto.StatusIdle},
		})
		setSettings(t, ft.s, func(v *Settings) { v.MachineID, v.Main = "server", "main-conv" })

		var rows []proto.Session
		for i := range 6 {
			sid := fmt.Sprintf("sub-done-000%d", i+1)
			rows = append(rows, proto.Session{MachineID: "mac", SessionID: sid, Agent: "claude", Title: fmt.Sprintf("Worker %d", i+1), Cwd: fmt.Sprintf("/tmp/work-%d", i+1), PaneID: fmt.Sprintf("w1:p%d", i+1), Status: proto.StatusIdle, State: proto.StateIdle, StartedByPersona: true, IsSubagent: true, UpdatedAt: time.Now().Add(-time.Hour).UTC()})
			ft.s.recordSubagentLink("mac", sid, "server", "space-conv", proto.SubagentOriginA2A)
		}
		ft.d.setSessions("mac", rows)
		for _, r := range rows {
			if res, err := runJSON(t, ft.s, "space-conv", "agent_archive", map[string]any{"machine": "mac", "session_id": r.SessionID, "close": true}); err != nil || !strings.Contains(res, "close: closed") {
				t.Fatalf("close %s: res=%q err=%v", r.SessionID, res, err)
			}
		}
		if len(ft.s.pendingQuestions()) != 0 {
			t.Fatalf("closing own subagents raised unexpected cards: %+v", ft.s.pendingQuestions())
		}
		if got := len(retiredOf(ft)); got != 6 {
			t.Fatalf("retired %d subagents, want 6", got)
		}
	})

	t.Run("non-chain caller force_close asks owner with not-dispatched notice", func(t *testing.T) {
		ft, row := closeTestService(t, func(s *proto.Session) { s.Status, s.State = proto.StatusBlocked, proto.StateNeedsYou })
		ft.f.hello.Locale = "en"
		ft.d.add("server", "Server")
		ft.d.setSessions("server", []proto.Session{
			{MachineID: "server", SessionID: "main-conv", Assistant: true, Status: proto.StatusIdle},
			{MachineID: "server", SessionID: "other-conv", Assistant: true, Status: proto.StatusIdle},
		})
		setSettings(t, ft.s, func(v *Settings) { v.MachineID, v.Main = "server", "main-conv" })
		shown := make(chan proto.Interaction, 1)
		go answerArchiveCard(t, ft.s, false, shown)
		if res, err := runJSON(t, ft.s, "other-conv", "agent_archive", map[string]any{"machine": "mac", "session_id": row.SessionID, "force": true}); err != nil || !strings.Contains(res, "declined") {
			t.Fatalf("non-chain force_close: res=%q err=%v", res, err)
		}
		card := <-shown
		if !strings.Contains(strings.ToLower(card.Summary), "not an agent you dispatched") {
			t.Fatalf("non-chain force_close card summary = %q, want not-dispatched notice", card.Summary)
		}
		if len(ft.d.callsTo("mac", "session.close")) != 0 {
			t.Fatal("declined force_close still called session.close")
		}
	})

	t.Run("a2a_cancel stops a running subagent via custody.Release(stop)", func(t *testing.T) {
		s, h, st, space, _, _, _ := spaceA2AFixture(t)
		h.fakeModel(t)
		h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
			row.SessionID = args["session_id"].(string)
			return nil
		}
		cfg := s.a2aConfig(ctx)
		res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": "/code/app", "launcher": "codex", "message_id": "space-cancel-1", "text": "Run long analysis."})
		if res.IsError {
			t.Fatalf("a2a_send: %s", resultText(res))
		}
		var view a2aTaskView
		if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
			t.Fatal(err)
		}
		processMemA2A(t, s, st.memA2AStore, cfg, view.ID)
		var task *a2aTask
		waitFor(t, "space launch started", func() bool {
			var err error
			task, err = decodeA2A(st.A2AGet(ctx, view.ID))
			return err == nil && task != nil && task.Launch != nil && !task.Launch.Pending
		})
		child := task.Target()
		if r := s.a2aTool(ctx, child, "a2a_report", json.RawMessage(`{"task_id":"`+view.ID+`","message_id":"prog-1","state":"progress","text":"working"}`)); r.IsError {
			t.Fatalf("a2a_report progress: %s", resultText(r))
		}
		h.mu.Lock()
		h.sessions["box"] = append(h.sessions["box"], proto.Session{MachineID: "box", SessionID: child.Session, Agent: "codex", Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking, IsSubagent: true})
		h.mu.Unlock()

		cancelRes := spaceA2ACall(t, s, space, "a2a_cancel", map[string]any{"task_id": view.ID})
		if cancelRes.IsError {
			t.Fatalf("a2a_cancel on running subagent failed: %s", resultText(cancelRes))
		}
		var canceled a2aTaskView
		if err := json.Unmarshal([]byte(resultText(cancelRes)), &canceled); err != nil {
			t.Fatal(err)
		}
		if canceled.State != a2aCanceled {
			t.Fatalf("canceled state = %q, want %q", canceled.State, a2aCanceled)
		}
		if got := h.interrupted(); len(got) != 1 || got[0] != "box/"+child.Session {
			t.Fatalf("interrupts = %v, want [box/%s]", got, child.Session)
		}
	})

	linkDoneA2A := func(t *testing.T, s *Service, st *memA2AStore, taskID, sid string, doneAt time.Time) [2]string {
		t.Helper()
		body, _ := json.Marshal(a2aBody{Events: []a2aEvent{{Seq: 1, ID: "m1", Kind: "status", State: a2aComplete, At: doneAt}}, Launch: &a2aLaunch{CWD: "/tmp/a2a-child", Subagent: true}})
		if _, err := st.A2ACreate(ctx, db.A2ARow{ID: taskID, Owner: "session:server/space-conv", Request: "req1", SourceMachine: "server", SourceSession: "space-conv", TargetMachine: "mac", TargetSession: sid, State: a2aComplete, Body: body, Created: doneAt}); err != nil {
			t.Fatal(err)
		}
		s.recordSubagentLink("mac", sid, "server", "space-conv", proto.SubagentOriginA2A)
		key := [2]string{"mac", sid}
		s.fleet.subagentsMu.Lock()
		link := s.fleet.subagents[key]
		link.A2ATaskID = taskID
		s.fleet.subagents[key] = link
		s.fleet.subagentsMu.Unlock()
		return key
	}

	t.Run("terminal a2a subagent with no to-do auto-closes after taskCloseIdle", func(t *testing.T) {
		origIdle := taskCloseIdle
		taskCloseIdle = 10 * time.Millisecond
		t.Cleanup(func() { taskCloseIdle = origIdle })
		st, ft, doneAt := newMemA2AStore(), newFleetTest(t), time.Now().UTC().Add(-time.Minute)
		ft.s = New(Options{Hub: ft.f, Store: func() Store { return st }, Logf: testLogf(t), Devices: ft.d})
		ft.f.mu.Lock()
		ft.f.sessions["mac"] = nil
		ft.f.mu.Unlock()
		row := proto.Session{MachineID: "mac", SessionID: "a2a-term-01", Agent: "claude", Title: "Done A2A child", Cwd: "/tmp/a2a-child", PaneID: "w1:p9", Status: proto.StatusIdle, State: proto.StateIdle, StartedByPersona: true, IsSubagent: true, UpdatedAt: doneAt}
		ft.d.setSessions("mac", []proto.Session{row})
		key := linkDoneA2A(t, ft.s, st, "a2a_done_1", row.SessionID, doneAt)
		ft.s.closeDoneA2ASubagents(ctx, taskCloseRefused{}, doneSeen{key: {done: doneAt, running: doneAt}})
		if got := retiredOf(ft); len(got) != 1 || got[0] != row.SessionID || !archivedIDs(t, ft.s)[row.SessionID] {
			t.Fatalf("auto-closed retired=%v archived=%v", got, archivedIDs(t, ft.s)[row.SessionID])
		}
	})
	t.Run("pending zero-gen a2a archive defers when session list fails", func(t *testing.T) {
		st, f, doneAt := newMemA2AStore(), newFakeHub(), time.Now().UTC().Add(-time.Minute)
		f.devices = []Device{{ID: "mac", Name: "Mac", Reachable: true}}
		f.setSessions("mac")
		row := proto.Session{MachineID: "mac", SessionID: "a2a-term-err-01", Agent: "claude", Cwd: "/tmp/a2a-child", PaneID: "w1:p9", Status: proto.StatusIdle, State: proto.StateIdle, StartedByPersona: true, IsSubagent: true, UpdatedAt: doneAt}
		listErr := errors.New("temporary list failure")
		f.beforeNodeCall("sessions.list", func(context.Context, DeviceCall) error { return listErr })
		s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
		key := linkDoneA2A(t, s, st, "a2a_done_err", row.SessionID, doneAt)
		seen, refused := doneSeen{key: {stopped: true, archivePending: true, archiveRow: row}}, taskCloseRefused{}
		s.closeDoneA2ASubagents(ctx, refused, seen)
		if m := s.agentArchives.snapshot.Load(); !seen[key].archivePending || (m != nil && (*m)[runtimeListID("mac", row.SessionID)].Archived) {
			t.Fatalf("sessions list error did not defer archive: pending=%v", seen[key].archivePending)
		}
		listErr = nil
		if _, err := s.noteAgentArchiveAt(idleclose.WithExpectedArchiveGen(ctx, doneAt), row, true); !errors.Is(err, idleclose.ErrArchiveGenerationChanged) {
			t.Fatalf("stale archive gen err = %v, want ErrArchiveGenerationChanged", err)
		}
		// Transient storage failure on zero-gen retry must preserve archivePending for later retry (never self-cancel).
		st.FailPuts(errors.New("transient store failure"))
		s.closeDoneA2ASubagents(ctx, refused, seen)
		if m := s.agentArchives.snapshot.Load(); !seen[key].archivePending || (m != nil && (*m)[runtimeListID("mac", row.SessionID)].Archived) {
			t.Fatalf("transient store error cleared archivePending: %+v", seen[key])
		}
		st.FailPuts(nil)
		s.closeDoneA2ASubagents(ctx, refused, seen)
		if m := s.agentArchives.snapshot.Load(); seen[key].archivePending || m == nil || !(*m)[runtimeListID("mac", row.SessionID)].Archived {
			t.Fatalf("authoritative absence did not finish archive: pending=%v", seen[key].archivePending)
		}
	})
}

// agents_list shows custody descendants (including /tmp subagents and their pending cards) and
// supports scope=mine|space|all; findAgent gives consistent visibility across tools; a2a_read allows custody
// descendants and space leads while still blocking assistant conversations; overlap omits unauthorized agent_send.
func TestCustodyVisibilityAgentsListA2AReadAndOverlap(t *testing.T) {
	ctx := context.Background()

	t.Run("space agents_list and unified findAgent", func(t *testing.T) {
		s, f := newQuietService(t)
		setSettings(t, s, func(v *Settings) {
			v.MachineID, v.Main = "server", "conv1"
		})
		spaceSupervised(s, "qa-notes", "space-lead")
		f.setSessions("server",
			proto.Session{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle},
			proto.Session{MachineID: "server", SessionID: "space-conv", Assistant: true, Space: "qa-notes", Status: proto.StatusIdle},
			proto.Session{MachineID: "server", SessionID: "space-conv2", Assistant: true, Space: "qa-notes", Status: proto.StatusIdle},
			proto.Session{MachineID: "server", SessionID: "space-lead", Assistant: true, Space: "qa-notes", Status: proto.StatusIdle},
		)
		sub1 := proto.Session{
			MachineID: "box", SessionID: "sub-tmp-0001", Title: "Tmp research", Cwd: "/tmp/research-1",
			Status: proto.StatusBlocked, State: proto.StateNeedsYou, IsSubagent: true, UpdatedAt: time.Now(),
		}
		sub1.SetFold("space-conv", "server", "", nil)
		sub2 := proto.Session{
			MachineID: "box", SessionID: "sub-tmp-0002", Title: "Other member sub", Cwd: "/tmp/research-2",
			Status: proto.StatusWorking, State: proto.StateWorking, IsSubagent: true, UpdatedAt: time.Now(),
		}
		sub2.SetFold("space-conv2", "server", "", nil)
		mainAgent := proto.Session{
			MachineID: "box", SessionID: "main-agent-01", Title: "Main worker", Cwd: "/code/main",
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now(),
		}
		f.setSessions("box", sub1, sub2, mainAgent)
		f.hubCards = []proto.Interaction{
			{ID: "ix_sub1_card", MachineID: "box", SessionID: sub1.SessionID, Cwd: "/tmp/research-1",
				FoldedUnder: "space-conv", FoldedUnderMachineID: "server", Kind: proto.IxPermission, ToolName: "Bash", Summary: "Run tests"},
			{ID: "ix_sub2_card", MachineID: "box", SessionID: sub2.SessionID, Cwd: "/tmp/research-2",
				FoldedUnder: "space-conv2", FoldedUnderMachineID: "server", Kind: proto.IxPermission, ToolName: "Bash", Summary: "Build"},
		}
		s.recordSubagentLink("box", sub1.SessionID, "server", "space-conv", proto.SubagentOriginA2A)
		s.recordSubagentLink("box", sub2.SessionID, "server", "space-conv2", proto.SubagentOriginA2A)

		// Ordinary space conversation sees its own /tmp subagent and its pending card, not sibling's or main's.
		list, err := runJSON(t, s, "space-conv", "agents_list", map[string]any{"state": "all"})
		mustDo(t, err)
		if !strings.Contains(list, sub1.SessionID) || !strings.Contains(list, "ix_sub1_card") {
			t.Fatalf("space-conv agents_list missing own subagent or card:\n%s", list)
		}
		if strings.Contains(list, sub2.SessionID) || strings.Contains(list, mainAgent.SessionID) {
			t.Fatalf("space-conv agents_list leaked sibling or main agent:\n%s", list)
		}

		// The default scope and explicit space scope expose the same custody boundary.
		for _, args := range []map[string]any{{"state": "all"}, {"state": "all", "scope": "space"}} {
			leadList, err := runJSON(t, s, "space-lead", "agents_list", args)
			mustDo(t, err)
			for _, want := range []string{sub1.SessionID, "ix_sub1_card", sub2.SessionID, "ix_sub2_card"} {
				if !strings.Contains(leadList, want) {
					t.Fatalf("space-lead scope=space missing %q:\n%s", want, leadList)
				}
			}
			if strings.Contains(leadList, mainAgent.SessionID) {
				t.Fatalf("space-lead scope=space leaked main agent:\n%s", leadList)
			}
		}

		// Main defaults to all and sees mainAgent plus custody-tracked subagents.
		mainList, err := runJSON(t, s, "conv1", "agents_list", map[string]any{"state": "all"})
		mustDo(t, err)
		for _, want := range []string{mainAgent.SessionID, sub1.SessionID, sub2.SessionID} {
			if !strings.Contains(mainList, want) {
				t.Fatalf("main default agents_list missing %q:\n%s", want, mainList)
			}
		}

		// Unified findAgent gives space-conv consistent access to its /tmp subagent across read & send.
		f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
			return map[string]any{"items": []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: "Found findings"}}}, nil
		})
		readOut, err := runJSON(t, s, "space-conv", "agent_read", map[string]any{"machine": "box", "session_id": sub1.SessionID})
		if err != nil || !strings.Contains(readOut, "Found findings") {
			t.Fatalf("space-conv agent_read own /tmp subagent: %q (%v)", readOut, err)
		}
	})

	t.Run("a2a_read allows custody descendants and space lead, blocks assistant conversations", func(t *testing.T) {
		s, h, _, space, _, _, _ := spaceA2AFixture(t)
		setSettings(t, s, func(v *Settings) {
			v.MachineID, v.Main = "mac", "main-0001"
		})
		spaceSupervised(s, "qa-notes", "space-lead-0001")
		h.mu.Lock()
		h.sessions["mac"] = append(h.sessions["mac"], proto.Session{
			MachineID: "mac", SessionID: "space-lead-0001", Assistant: true, Space: "qa-notes", Status: proto.StatusIdle, Agent: "claude",
		})
		h.sessions["box"] = append(h.sessions["box"], proto.Session{
			MachineID: "box", SessionID: "sub-read-0001", Title: "Space child", Cwd: "/tmp/sub",
			Status: proto.StatusIdle, Agent: "codex", IsSubagent: true,
		})
		h.mu.Unlock()
		h.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Child report text."})
		s.recordSubagentLink("box", "sub-read-0001", "mac", space.Session, proto.SubagentOriginA2A)

		// Space conversation reads its own subagent via a2a_read.
		r := spaceA2ACall(t, s, space, "a2a_read", map[string]any{"machine_id": "box", "session_id": "sub-read-0001"})
		if r.IsError || !strings.Contains(resultText(r), "Child report text.") {
			t.Fatalf("space a2a_read own child = %q (err=%v)", resultText(r), r.IsError)
		}

		// Space lead reads member's subagent via a2a_read.
		lead := a2aRef{Machine: "mac", Session: "space-lead-0001"}
		r = spaceA2ACall(t, s, lead, "a2a_read", map[string]any{"machine_id": "box", "session_id": "sub-read-0001"})
		if r.IsError || !strings.Contains(resultText(r), "Child report text.") {
			t.Fatalf("space lead a2a_read member child = %q (err=%v)", resultText(r), r.IsError)
		}

		// Assistant conversation remains unreadable via a2a_read.
		r = spaceA2ACall(t, s, a2aRef{Machine: "mac", Session: "main-0001"}, "a2a_read", map[string]any{"machine_id": "mac", "session_id": "space-lead-0001"})
		if !r.IsError {
			t.Fatalf("a2a_read on assistant conversation succeeded: %q", resultText(r))
		}
	})

	t.Run("overlap omits agent_send suggestion when caller lacks Authorize", func(t *testing.T) {
		s, f := newQuietService(t)
		setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "conv1" })
		f.setSessions("box", proto.Session{MachineID: "box", SessionID: "worker-main-1", Status: proto.StatusIdle})
		todo := Todo{
			ID: "todo_main_1", Title: "Main task", Origin: "conv1",
			Supervision: &Supervision{Supervisor: "conv1"},
			Agents:      []TodoAgent{{MachineID: "box", SessionID: "worker-main-1"}},
		}
		s.todos.mu.Lock()
		s.todos.todos[todo.ID] = &todo
		s.todos.activeBySession[[2]string{"box", "worker-main-1"}] = todo.ID
		s.todos.mu.Unlock()

		// Main is authorized -> suggests agent_send.
		match := s.makeOverlapMatch(ctx, 0, assistantwire.PlanOverlapCertaintySuspected, false, todo)
		mainErr := s.overlapErrorForMatch(ctx, "conv1", PlanTask{}, match)
		if !strings.Contains(mainErr.Error(), "Use agent_send to machine=box session_id=worker-main-1") {
			t.Fatalf("authorized caller overlap missing agent_send suggestion: %v", mainErr)
		}

		// Unrelated space conversation is NOT authorized -> omits agent_send suggestion.
		spaceErr := s.overlapErrorForMatch(ctx, "space-conv", PlanTask{}, match)
		if strings.Contains(spaceErr.Error(), "agent_send") {
			t.Fatalf("unauthorized caller overlap still suggested agent_send: %v", spaceErr)
		}
		if !strings.Contains(spaceErr.Error(), "continues") || !strings.Contains(spaceErr.Error(), "distinct_from") {
			t.Fatalf("unauthorized caller overlap missing valid alternatives: %v", spaceErr)
		}
	})
}
